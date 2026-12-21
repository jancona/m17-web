// Package backup makes, checks and restores a hotspot's settings backup:
// a ZIP of a fixed list of files (Items) and a manifest.
//
// It runs as root, outside the web server: the admin helper and
// m17os-config call m17-web -backup-create, -backup-check and
// -backup-restore. Stopping the gateway, the HAT's config.txt lines and
// the reboot are theirs; this package only reads and writes files.
package backup

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Format is the backup format this package writes. It reads this format
// and older ones.
const Format = 1

// ManifestName is the manifest's name in the ZIP.
const ManifestName = "m17-backup.txt"

// MaxFile is the largest file a backup may hold; MaxSize the largest
// backup.
const (
	MaxFile = 1 << 20
	MaxSize = 5 << 20
)

// Item is a file a backup holds, by its path on the hotspot. Its owner and
// mode come from here on restore, never from the backup.
type Item struct {
	Key   string // a short name, for the check's summary
	Path  string // the absolute path; Match is used instead when set
	Match *regexp.Regexp
	Dir   string // the directory Match looks in
	Owner string
	Group string
	Mode  fs.FileMode
	// DirMode is the mode for the parent directory, if it must be made
	DirMode fs.FileMode
	// Identity: kept as it is when restoring with KeepIdentity
	Identity bool
}

// GatewayINI and UserConf are the items a restore reads.
const (
	GatewayINI = "/etc/m17-gateway/m17-gateway.ini"
	UserConf   = "/data/m17os/user.conf"
	WPAConf    = "/etc/wpa_supplicant/wpa_supplicant.conf"
	AuthKeys   = "/home/m17/.ssh/authorized_keys"
)

// Items are what a backup holds, each if it exists.
var Items = []Item{
	{Key: "gateway", Path: GatewayINI, Owner: "m17-gateway", Group: "m17-gateway-control", Mode: 0o664, DirMode: 0o775},
	{Key: "overridehosts", Path: "/var/lib/m17-gateway/OverrideHosts.txt", Owner: "m17-gateway", Group: "m17-gateway-control", Mode: 0o664, DirMode: 0o775},
	{Key: "screen", Path: "/etc/mmdvm-display/MMDVM-Display.ini", Owner: "root", Group: "root", Mode: 0o644, DirMode: 0o755},
	{Key: "wifi", Path: WPAConf, Owner: "root", Group: "root", Mode: 0o600, DirMode: 0o755},
	{Key: "system", Path: UserConf, Owner: "root", Group: "root", Mode: 0o600, DirMode: 0o755},
	{Key: "updates", Path: "/var/lib/m17os/autoupdate.conf", Owner: "root", Group: "root", Mode: 0o644, DirMode: 0o755},
	{Key: "adminpassword", Path: "/var/lib/m17-web/admin-password", Owner: "m17-web", Group: "m17-web", Mode: 0o600, DirMode: 0o700},
	{Key: "setupdone", Path: "/var/lib/m17-web/setup-done", Owner: "m17-web", Group: "m17-web", Mode: 0o600, DirMode: 0o700},
	{Key: "sshkeys", Path: AuthKeys, Owner: "m17", Group: "m17", Mode: 0o600, DirMode: 0o700},
	{Key: "hostkeys", Dir: "/etc/dropbear", Match: regexp.MustCompile(`^/etc/dropbear/dropbear_[a-z0-9]+_host_key(\.pub)?$`),
		Owner: "root", Group: "root", Mode: 0o600, DirMode: 0o700, Identity: true},
}

// itemFor is the item path p (absolute) belongs to.
func itemFor(p string) (Item, bool) {
	for _, it := range Items {
		if it.Match != nil && it.Match.MatchString(p) || it.Match == nil && it.Path == p {
			return it, true
		}
	}
	return Item{}, false
}

// Options are where a backup is made from or restored to.
type Options struct {
	// Root is prepended to every path ("" on the hotspot; a directory in
	// tests)
	Root string
	// Now is the time (time.Now if nil)
	Now func() time.Time
	// Chown sets owners on restore; off when not running as root
	Chown bool
	// Gateway checks a gateway settings file ("" for no check): the
	// m17-gateway binary
	Gateway string
	// CopiesDir is where pre-restore copies are kept; Keep how many
	CopiesDir string
	Keep      int
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o Options) path(p string) string { return filepath.Join(o.Root, filepath.FromSlash(p)) }

// DefaultOptions are the hotspot's.
func DefaultOptions() Options {
	return Options{
		Chown:     os.Geteuid() == 0,
		Gateway:   "/opt/m17/m17-gateway/m17-gateway",
		CopiesDir: "/data/m17os/backups",
		Keep:      3,
	}
}

// Manifest describes a backup.
type Manifest struct {
	Format   int
	Created  time.Time
	Hostname string
	Callsign string
	Image    string // the OS version it was made on
	MadeBy   string // the m17-web version that made it
	Files    []File
}

// File is a file in a backup.
type File struct {
	Path   string // absolute
	SHA256 string
	Size   int64
}

// Version is m17-web's version, recorded in the manifests it writes.
var Version = "dev"

// Create writes a backup of the hotspot's settings to w.
func Create(w io.Writer, o Options) (Manifest, error) {
	m := Manifest{Format: Format, Created: o.now().UTC().Truncate(time.Second), MadeBy: Version}
	type entry struct {
		path string
		data []byte
	}
	var files []entry
	for _, it := range Items {
		var paths []string
		if it.Match != nil {
			ents, err := os.ReadDir(o.path(it.Dir))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return m, err
			}
			for _, e := range ents {
				p := path.Join(it.Dir, e.Name())
				if e.Type().IsRegular() && it.Match.MatchString(p) {
					paths = append(paths, p)
				}
			}
		} else {
			paths = []string{it.Path}
		}
		for _, p := range paths {
			fi, err := os.Lstat(o.path(p))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return m, err
			}
			if !fi.Mode().IsRegular() {
				// The gateway ini is a real file in /etc/m17-gateway;
				// anything else here would be odd: skip it
				continue
			}
			if fi.Size() > MaxFile {
				return m, fmt.Errorf("%s is too big for a backup", p)
			}
			b, err := os.ReadFile(o.path(p))
			if err != nil {
				return m, err
			}
			files = append(files, entry{p, b})
			sum := sha256.Sum256(b)
			m.Files = append(m.Files, File{Path: p, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))})
		}
	}
	for _, f := range files {
		switch f.path {
		case GatewayINI:
			m.Callsign = iniGet(f.data, "General", "Callsign")
		case UserConf:
			m.Hostname = confGet(f.data, "hostname")
		}
	}
	if m.Hostname == "" {
		m.Hostname = strings.TrimSpace(readString(o.path("/etc/hostname")))
	}
	m.Image = osVersion(o.path("/etc/m17os-release"))

	zw := zip.NewWriter(w)
	mw, err := zw.CreateHeader(&zip.FileHeader{Name: ManifestName, Method: zip.Deflate, Modified: m.Created})
	if err != nil {
		return m, err
	}
	if _, err := mw.Write(m.encode()); err != nil {
		return m, err
	}
	for _, f := range files {
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: strings.TrimPrefix(f.path, "/"), Method: zip.Deflate, Modified: m.Created})
		if err != nil {
			return m, err
		}
		if _, err := fw.Write(f.data); err != nil {
			return m, err
		}
	}
	return m, zw.Close()
}

// FileName is a backup's usual file name.
func (m Manifest) FileName() string {
	host := m.Hostname
	if host == "" {
		host = "hotspot"
	}
	return fmt.Sprintf("m17-backup-%s-%s.zip", host, m.Created.Format("20060102-1504"))
}

func (m Manifest) encode() []byte {
	var b bytes.Buffer
	b.WriteString("# Cygnet settings backup\n")
	fmt.Fprintf(&b, "format=%d\n", m.Format)
	fmt.Fprintf(&b, "created=%s\n", m.Created.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "hostname=%s\n", m.Hostname)
	fmt.Fprintf(&b, "callsign=%s\n", m.Callsign)
	fmt.Fprintf(&b, "image=%s\n", m.Image)
	fmt.Fprintf(&b, "made-by=m17-web %s\n", m.MadeBy)
	for _, f := range m.Files {
		fmt.Fprintf(&b, "file=%s sha256=%s size=%d\n", strings.TrimPrefix(f.Path, "/"), f.SHA256, f.Size)
	}
	return b.Bytes()
}

func parseManifest(b []byte) (Manifest, error) {
	var m Manifest
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return m, fmt.Errorf("manifest: bad line %q", line)
		}
		switch k {
		case "format":
			n, err := strconv.Atoi(v)
			if err != nil {
				return m, fmt.Errorf("manifest: bad format %q", v)
			}
			m.Format = n
		case "created":
			m.Created, _ = time.Parse(time.RFC3339, v)
		case "hostname":
			m.Hostname = v
		case "callsign":
			m.Callsign = v
		case "image":
			m.Image = v
		case "made-by":
			m.MadeBy = v
		case "file":
			f := File{}
			fields := strings.Fields(v)
			if len(fields) == 0 {
				return m, fmt.Errorf("manifest: bad file line %q", line)
			}
			f.Path = "/" + fields[0]
			for _, kv := range fields[1:] {
				fk, fv, _ := strings.Cut(kv, "=")
				switch fk {
				case "sha256":
					f.SHA256 = fv
				case "size":
					f.Size, _ = strconv.ParseInt(fv, 10, 64)
				}
			}
			m.Files = append(m.Files, f)
		}
		// Other keys: from a newer version, ignored
	}
	if m.Format == 0 {
		return m, errors.New("not a hotspot backup: its manifest has no format")
	}
	return m, sc.Err()
}

// Backup is a backup that has been read and checked.
type Backup struct {
	Manifest
	data map[string][]byte // by absolute path
}

// Has reports whether the backup holds path p.
func (b *Backup) Has(p string) bool { _, ok := b.data[p]; return ok }

// Data is file p's contents.
func (b *Backup) Data(p string) []byte { return b.data[p] }

// Read reads and checks a backup: the manifest, its format, that every
// file is one of Items and matches its hash. It doesn't check the
// gateway settings (see Check).
func Read(r io.ReaderAt, size int64) (*Backup, error) {
	if size > MaxSize {
		return nil, fmt.Errorf("this file is too big to be a backup (over %d MB)", MaxSize>>20)
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, errors.New("this isn't a ZIP file")
	}
	b := &Backup{data: map[string][]byte{}}
	var manifest []byte
	for _, zf := range zr.File {
		name := zf.Name
		if zf.FileInfo().IsDir() {
			continue
		}
		if !zf.Mode().IsRegular() {
			return nil, fmt.Errorf("%s isn't a plain file", name)
		}
		if zf.UncompressedSize64 > MaxFile {
			return nil, fmt.Errorf("%s is too big", name)
		}
		data, err := readZipFile(zf)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if name == ManifestName {
			manifest = data
			continue
		}
		p := "/" + name
		if strings.Contains(name, "\\") || path.Clean(p) != p {
			return nil, fmt.Errorf("%s isn't a file a backup holds", name)
		}
		if _, ok := itemFor(p); !ok {
			return nil, fmt.Errorf("%s isn't a file a backup holds", name)
		}
		if _, dup := b.data[p]; dup {
			return nil, fmt.Errorf("%s is in the file twice", name)
		}
		b.data[p] = data
	}
	if manifest == nil {
		return nil, errors.New("not a hotspot backup: it has no " + ManifestName)
	}
	if b.Manifest, err = parseManifest(manifest); err != nil {
		return nil, err
	}
	if b.Format > Format {
		return nil, errors.New("this backup was made by a newer version: update this hotspot first")
	}
	listed := map[string]bool{}
	for _, f := range b.Files {
		data, ok := b.data[f.Path]
		if !ok {
			return nil, fmt.Errorf("%s is listed but missing", strings.TrimPrefix(f.Path, "/"))
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			return nil, fmt.Errorf("%s is damaged: its checksum doesn't match", strings.TrimPrefix(f.Path, "/"))
		}
		listed[f.Path] = true
	}
	for p := range b.data {
		if !listed[p] {
			return nil, fmt.Errorf("%s isn't listed in the manifest", strings.TrimPrefix(p, "/"))
		}
	}
	return b, nil
}

func readZipFile(zf *zip.File) ([]byte, error) {
	rc, err := zf.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, MaxFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFile {
		return nil, errors.New("too big")
	}
	return b, nil
}

// ReadFile reads and checks the backup in file name.
func ReadFile(name string) (*Backup, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return Read(f, fi.Size())
}

// Summary is what a check says about a backup.
type Summary struct {
	Manifest
	Items   []string // the keys of the items it holds
	Missing []string // the keys of the items it doesn't
	WiFi    []string // the saved networks' names
	SSHKeys int
	HAT     string // [Modem] Type
	// Changes: what restoring it would change on this hotspot
	Changes       Changes
	GatewayErrors []string
	Warnings      []string
}

// OK reports whether the backup can be restored.
func (s Summary) OK() bool { return len(s.GatewayErrors) == 0 }

// Check sums up backup b and checks its gateway settings with the gateway
// (o.Gateway), if it holds them.
func Check(b *Backup, o Options) Summary {
	s := Summary{Manifest: b.Manifest}
	for _, it := range Items {
		has := false
		for p := range b.data {
			if i, _ := itemFor(p); i.Key == it.Key {
				has = true
			}
		}
		if has {
			s.Items = append(s.Items, it.Key)
		} else {
			s.Missing = append(s.Missing, it.Key)
		}
	}
	if w := b.data[WPAConf]; w != nil {
		s.WiFi = wifiNames(w)
	}
	if k := b.data[AuthKeys]; k != nil {
		for _, l := range strings.Split(string(k), "\n") {
			if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
				s.SSHKeys++
			}
		}
	}
	s.Changes = compare(b, o)
	if ini := b.data[GatewayINI]; ini != nil {
		s.HAT = iniGet(ini, "Modem", "Type")
		if o.Gateway != "" {
			errs, warns, err := checkGateway(o.Gateway, ini)
			if err != nil {
				s.Warnings = append(s.Warnings, "The gateway settings couldn't be checked: "+err.Error())
			}
			s.GatewayErrors = errs
			for _, w := range warns {
				s.Warnings = append(s.Warnings, "The gateway would ignore a setting: "+w)
			}
		}
	}
	return s
}

// Encode writes s as the -backup-check output: key=value lines, then
// "error: " and "warning: " lines.
func (s Summary) Encode(w io.Writer) {
	fmt.Fprintf(w, "format=%d\n", s.Format)
	if !s.Created.IsZero() {
		fmt.Fprintf(w, "created=%s\n", s.Created.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(w, "hostname=%s\ncallsign=%s\nimage=%s\nhat=%s\nssh_keys=%d\n", s.Hostname, s.Callsign, s.Image, s.HAT, s.SSHKeys)
	for _, i := range s.Items {
		fmt.Fprintf(w, "item=%s\n", i)
	}
	for _, i := range s.Missing {
		fmt.Fprintf(w, "missing=%s\n", i)
	}
	for _, n := range s.WiFi {
		fmt.Fprintf(w, "wifi=%s\n", n)
	}
	s.Changes.encode(w)
	for _, e := range s.GatewayErrors {
		fmt.Fprintf(w, "error: %s\n", e)
	}
	for _, e := range s.Warnings {
		fmt.Fprintf(w, "warning: %s\n", e)
	}
}

// RestoreOptions change what a restore does.
type RestoreOptions struct {
	// KeepIdentity keeps this hotspot's hostname and SSH host keys
	KeepIdentity bool
	// NoCopy skips the pre-restore copy
	NoCopy bool
}

// Restore writes backup b's files over the hotspot's, after saving a
// pre-restore copy. A file the backup doesn't hold is left as it is. It
// returns the copy's path ("" if none).
func Restore(b *Backup, o Options, ro RestoreOptions) (string, error) {
	var copyPath string
	if !ro.NoCopy && o.CopiesDir != "" {
		var err error
		if copyPath, err = saveCopy(o); err != nil {
			return "", fmt.Errorf("couldn't save a copy of the current settings first: %w", err)
		}
	}
	ids, err := loadIDs(o)
	if err != nil && o.Chown {
		return copyPath, err
	}
	paths := make([]string, 0, len(b.data))
	for p := range b.data {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		it, _ := itemFor(p)
		data := b.data[p]
		if ro.KeepIdentity {
			if it.Identity {
				continue
			}
			if p == UserConf {
				data = keepHostname(data, o)
			}
		}
		if err := writeItem(o, ids, it, p, data); err != nil {
			return copyPath, fmt.Errorf("%s: %w", p, err)
		}
	}
	return copyPath, nil
}

// keepHostname is user.conf data with this hotspot's hostname.
func keepHostname(data []byte, o Options) []byte {
	cur := confGet([]byte(readString(o.path(UserConf))), "hostname")
	if cur == "" {
		cur = strings.TrimSpace(readString(o.path("/etc/hostname")))
	}
	var out []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "hostname=") {
			l = "hostname=" + cur
		}
		out = append(out, l)
	}
	return []byte(strings.Join(out, "\n"))
}

func writeItem(o Options, ids idMap, it Item, p string, data []byte) error {
	dst := o.path(p)
	uid, gid := ids.user[it.Owner], ids.group[it.Group]
	dir := filepath.Dir(dst)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, it.DirMode); err != nil {
			return err
		}
		if o.Chown {
			if err := os.Chown(dir, uid, gid); err != nil {
				return err
			}
		}
	}
	tmp, err := os.CreateTemp(dir, ".restore-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), it.Mode); err != nil {
		return err
	}
	if o.Chown {
		if err := os.Chown(tmp.Name(), uid, gid); err != nil {
			return err
		}
	}
	return os.Rename(tmp.Name(), dst)
}

// saveCopy saves a backup of the current settings in o.CopiesDir, keeping
// the newest o.Keep.
func saveCopy(o Options) (string, error) {
	dir := o.path(o.CopiesDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Join(dir, "pre-restore-"+o.now().UTC().Format("20060102-150405")+".zip")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := Create(f, o); err != nil {
		f.Close()
		os.Remove(name)
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	copies, _ := Copies(o)
	for i, c := range copies {
		if i >= max(o.Keep, 1) {
			os.Remove(filepath.Join(dir, c.Name))
		}
	}
	return name, nil
}

// Copy is a pre-restore copy.
type Copy struct {
	Name    string
	Size    int64
	ModTime time.Time
}

// CopyName matches a pre-restore copy's file name.
var CopyName = regexp.MustCompile(`^pre-restore-[0-9]{8}-[0-9]{6}\.zip$`)

// Copies lists the pre-restore copies, newest first.
func Copies(o Options) ([]Copy, error) {
	ents, err := os.ReadDir(o.path(o.CopiesDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cs []Copy
	for _, e := range ents {
		if !CopyName.MatchString(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		cs = append(cs, Copy{Name: e.Name(), Size: fi.Size(), ModTime: fi.ModTime()})
	}
	// The name holds the time, so newest first is by name
	slices.SortFunc(cs, func(a, b Copy) int { return strings.Compare(b.Name, a.Name) })
	return cs, nil
}

// ── helpers ───────────────────────────────────────────────────────────

func readString(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

// iniGet is key in section of an INI file ("" if not there).
func iniGet(data []byte, section, key string) string {
	sec := ""
	for _, l := range strings.Split(string(data), "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "" || l[0] == ';' || l[0] == '#':
		case l[0] == '[' && strings.HasSuffix(l, "]"):
			sec = strings.TrimSpace(l[1 : len(l)-1])
		case sec == section:
			if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == key {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// confGet is key in a key=value file.
func confGet(data []byte, key string) string {
	for _, l := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), key+"="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func osVersion(p string) string {
	for _, l := range strings.Split(readString(p), "\n") {
		if v, ok := strings.CutPrefix(l, "Version:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var ssidLine = regexp.MustCompile(`^\s*ssid="(.*)"\s*$`)

// wifiNames are the networks in a wpa_supplicant.conf.
func wifiNames(data []byte) []string {
	var n []string
	for _, l := range strings.Split(string(data), "\n") {
		if m := ssidLine.FindStringSubmatch(l); m != nil {
			n = append(n, m[1])
		}
	}
	return n
}

type idMap struct{ user, group map[string]int }

// loadIDs reads the user and group IDs from o's /etc/passwd and /etc/group.
func loadIDs(o Options) (idMap, error) {
	ids := idMap{user: map[string]int{}, group: map[string]int{}}
	parse := func(file string, m map[string]int) error {
		b, err := os.ReadFile(o.path(file))
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, ":")
			if len(f) >= 3 {
				if id, err := strconv.Atoi(f[2]); err == nil {
					m[f[0]] = id
				}
			}
		}
		return nil
	}
	if err := parse("/etc/passwd", ids.user); err != nil {
		return ids, err
	}
	if err := parse("/etc/group", ids.group); err != nil {
		return ids, err
	}
	for _, it := range Items {
		if _, ok := ids.user[it.Owner]; !ok {
			return ids, fmt.Errorf("no user %s on this hotspot", it.Owner)
		}
		if _, ok := ids.group[it.Group]; !ok {
			return ids, fmt.Errorf("no group %s on this hotspot", it.Group)
		}
	}
	return ids, nil
}
