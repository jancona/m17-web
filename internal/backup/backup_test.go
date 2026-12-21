package backup

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hotspot makes a fake hotspot root with the usual settings files.
func hotspot(t *testing.T, host, call string) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"/etc/passwd":                                 "root:x:0:0::/root:/bin/sh\nm17-gateway:x:901:901::/:/sbin/nologin\nm17-web:x:902:902::/:/sbin/nologin\nm17:x:1000:1000::/home/m17:/bin/sh\n",
		"/etc/group":                                  "root:x:0:\nm17-gateway-control:x:900:\nm17-gateway:x:901:\nm17-web:x:902:\nm17:x:1000:\n",
		"/etc/hostname":                               host + "\n",
		"/etc/m17os-release":                          "m17-hotspot-os\nVersion: 2026.12.15.1\n",
		GatewayINI:                                    "[General]\nCallsign=" + call + "\n[Modem]\nType=cc1200\n",
		"/etc/m17-gateway/m17-gateway.ini.prev":       "old\n",
		"/var/lib/m17-gateway/M17Hosts.txt":           "hosts\n",
		WPAConf:                                       "country=US\nnetwork={\n\tssid=\"Home\"\n\tpsk=abc\n}\nnetwork={\n\tssid=\"Phone\"\n}\n",
		UserConf:                                      "user_password_hash=$6$x\nenable_ssh_password=false\nhostname=" + host + "\ntimezone=America/New_York\n",
		"/etc/mmdvm-display/MMDVM-Display.ini":        "[General]\nDisplay=OLED\n",
		"/var/lib/m17os/autoupdate.conf":              "AUTO_UPDATE=auto\n",
		"/var/lib/m17os/rolled-back":                  "x\n",
		"/var/lib/m17-web/admin-password":             "$2a$hash\n",
		"/var/lib/m17-web/lastheard.json":             "[]\n",
		"/etc/dropbear/dropbear_ed25519_host_key":     host + "-key\n",
		"/etc/dropbear/dropbear_ed25519_host_key.pub": host + "-pub\n",
		AuthKeys: "ssh-ed25519 AAAA me\n",
	}
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func opts(root string) Options {
	return Options{Root: root, CopiesDir: "/data/m17os/backups", Keep: 3,
		Now: func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) }}
}

func create(t *testing.T, root string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := Create(&buf, opts(root)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func read(t *testing.T, b []byte) *Backup {
	t.Helper()
	bk, err := Read(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	return bk
}

func TestCreateHoldsTheItemsOnly(t *testing.T) {
	root := hotspot(t, "first", "N1ADJ")
	var buf bytes.Buffer
	m, err := Create(&buf, opts(root))
	if err != nil {
		t.Fatal(err)
	}
	if m.Hostname != "first" || m.Callsign != "N1ADJ" || m.Image != "2026.12.15.1" {
		t.Errorf("manifest = %+v", m)
	}
	if got, want := m.FileName(), "m17-backup-first-20261215-1200.zip"; got != want {
		t.Errorf("FileName = %q, want %q", got, want)
	}
	bk := read(t, buf.Bytes())
	for _, p := range []string{GatewayINI, WPAConf, UserConf, AuthKeys, "/var/lib/m17-web/admin-password",
		"/etc/mmdvm-display/MMDVM-Display.ini", "/var/lib/m17os/autoupdate.conf", "/etc/dropbear/dropbear_ed25519_host_key", "/etc/dropbear/dropbear_ed25519_host_key.pub"} {
		if !bk.Has(p) {
			t.Errorf("backup lacks %s", p)
		}
	}
	for _, p := range []string{"/etc/m17-gateway/m17-gateway.ini.prev", "/var/lib/m17-gateway/M17Hosts.txt",
		"/var/lib/m17os/rolled-back", "/var/lib/m17-web/lastheard.json", "/etc/hostname"} {
		if bk.Has(p) {
			t.Errorf("backup has %s", p)
		}
	}
	s := Check(bk, Options{})
	if !s.OK() || s.HAT != "cc1200" || s.SSHKeys != 1 || strings.Join(s.WiFi, ",") != "Home,Phone" {
		t.Errorf("summary = %+v", s)
	}
	if strings.Join(s.Missing, ",") != "overridehosts,setupdone" {
		t.Errorf("missing = %v", s.Missing)
	}
}

func TestRestoreRoundTrip(t *testing.T) {
	src := hotspot(t, "first", "N1ADJ")
	b := create(t, src)
	dst := hotspot(t, "second", "W1AW")
	// A new card has no SSH keys yet
	os.RemoveAll(filepath.Join(dst, "/home/m17/.ssh"))

	copyPath, err := Restore(read(t, b), opts(dst), RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{GatewayINI, UserConf, AuthKeys, "/etc/dropbear/dropbear_ed25519_host_key"} {
		want, _ := os.ReadFile(filepath.Join(src, p))
		got, _ := os.ReadFile(filepath.Join(dst, p))
		if !bytes.Equal(got, want) {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
	if fi, err := os.Stat(filepath.Join(dst, AuthKeys)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("authorized_keys mode: %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(filepath.Join(dst, "/home/m17/.ssh")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf(".ssh mode: %v %v", fi.Mode(), err)
	}
	if fi, _ := os.Stat(filepath.Join(dst, GatewayINI)); fi.Mode().Perm() != 0o664 {
		t.Errorf("gateway ini mode %v", fi.Mode())
	}
	// Left alone: not in the backup
	if got, _ := os.ReadFile(filepath.Join(dst, "/var/lib/m17-web/lastheard.json")); string(got) != "[]\n" {
		t.Errorf("lastheard changed")
	}
	// The pre-restore copy holds the old settings
	if copyPath == "" {
		t.Fatal("no pre-restore copy")
	}
	cb, _ := os.ReadFile(copyPath)
	if c := read(t, cb); c.Callsign != "W1AW" || c.Hostname != "second" {
		t.Errorf("copy = %+v", c.Manifest)
	}
}

func TestRestoreKeepIdentity(t *testing.T) {
	src := hotspot(t, "first", "N1ADJ")
	b := create(t, src)
	dst := hotspot(t, "second", "W1AW")
	if _, err := Restore(read(t, b), opts(dst), RestoreOptions{KeepIdentity: true, NoCopy: true}); err != nil {
		t.Fatal(err)
	}
	uc, _ := os.ReadFile(filepath.Join(dst, UserConf))
	if !strings.Contains(string(uc), "hostname=second\n") || !strings.Contains(string(uc), "timezone=America/New_York") {
		t.Errorf("user.conf = %q", uc)
	}
	if k, _ := os.ReadFile(filepath.Join(dst, "/etc/dropbear/dropbear_ed25519_host_key")); string(k) != "second-key\n" {
		t.Errorf("host key = %q", k)
	}
	if ini, _ := os.ReadFile(filepath.Join(dst, GatewayINI)); !strings.Contains(string(ini), "N1ADJ") {
		t.Errorf("gateway ini not restored: %q", ini)
	}
}

func TestCopiesKeepNewest(t *testing.T) {
	root := hotspot(t, "h", "N1ADJ")
	o := opts(root)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for i := range 5 {
		o.Now = func() time.Time { return at.Add(time.Duration(i) * time.Minute) }
		if _, err := saveCopy(o); err != nil {
			t.Fatal(err)
		}
	}
	cs, err := Copies(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 3 || cs[0].Name != "pre-restore-20261215-120400.zip" || cs[2].Name != "pre-restore-20261215-120200.zip" {
		t.Errorf("copies = %+v", cs)
	}
}

// zipOf makes a ZIP from name -> contents.
func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, c := range files {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(c))
	}
	zw.Close()
	return buf.Bytes()
}

func TestReadRefuses(t *testing.T) {
	good := "format=1\nfile=etc/m17-gateway/m17-gateway.ini sha256=0d1b08c34858921bc7c662b228acb7ba4a6a0ec5b1bd9a5e4b0d8da0f3e2c5ea size=1\n"
	cases := map[string]struct {
		files map[string]string
		want  string
	}{
		"no manifest":     {map[string]string{"etc/m17-gateway/m17-gateway.ini": "x"}, "no m17-backup.txt"},
		"newer format":    {map[string]string{ManifestName: "format=2\n"}, "newer version"},
		"other path":      {map[string]string{ManifestName: "format=1\n", "etc/shadow": "x"}, "isn't a file a backup holds"},
		"dot dot":         {map[string]string{ManifestName: "format=1\n", "etc/m17-gateway/../shadow": "x"}, "isn't a file a backup holds"},
		"bad hash":        {map[string]string{ManifestName: good, "etc/m17-gateway/m17-gateway.ini": "y"}, "damaged"},
		"unlisted":        {map[string]string{ManifestName: "format=1\n", "etc/m17-gateway/m17-gateway.ini": "y"}, "isn't listed"},
		"listed, missing": {map[string]string{ManifestName: good}, "missing"},
		"host key glob":   {map[string]string{ManifestName: "format=1\n", "etc/dropbear/dropbear_x_host_key/../../shadow": "x"}, "isn't a file"},
	}
	for name, c := range cases {
		b := zipOf(t, c.files)
		_, err := Read(bytes.NewReader(b), int64(len(b)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if _, err := Read(strings.NewReader("not a zip"), 9); err == nil || !strings.Contains(err.Error(), "ZIP") {
		t.Errorf("not a zip: %v", err)
	}
}

func TestSummaryEncode(t *testing.T) {
	root := hotspot(t, "first", "N1ADJ")
	s := Check(read(t, create(t, root)), Options{})
	var buf bytes.Buffer
	s.Encode(&buf)
	out := buf.String()
	for _, want := range []string{"format=1\n", "hostname=first\n", "callsign=N1ADJ\n", "hat=cc1200\n", "wifi=Home\n", "item=gateway\n", "missing=setupdone\n", "ssh_keys=1\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestCheckChanges(t *testing.T) {
	src := hotspot(t, "first", "N1ADJ")
	os.WriteFile(filepath.Join(src, AuthKeys), []byte("ssh-ed25519 AAAAC3Nz jim@example\nssh-rsa AAAAB3Nz shared\n"), 0o600)
	b := read(t, create(t, src))

	// The same hotspot: nothing changes
	c := Check(b, opts(src)).Changes
	if c.CurrentHostname != "first" || c.HostKeys != "same" || c.WiFiAdded != nil || c.WiFiRemoved != nil || c.SSHAdded != nil || c.SSHRemoved != nil {
		t.Errorf("same hotspot: %+v", c)
	}
	if got := strings.Join(c.Same, ","); got != "gateway,screen,wifi,system,updates,adminpassword,sshkeys,hostkeys" {
		t.Errorf("same items = %s", got)
	}

	dst := hotspot(t, "second", "W1AW")
	os.WriteFile(filepath.Join(dst, AuthKeys), []byte("from=\"10.0.0.0/8\" ssh-ed25519 AAAAC3Ny fred@foobar\nssh-rsa AAAAB3Nz shared\n"), 0o600)
	os.WriteFile(filepath.Join(dst, WPAConf), []byte("network={\n\tssid=\"Home\"\n}\nnetwork={\n\tssid=\"Shack\"\n}\n"), 0o600)
	c = Check(b, opts(dst)).Changes
	if c.CurrentHostname != "second" || c.CurrentCallsign != "W1AW" || c.HostKeys != "replaced" {
		t.Errorf("other hotspot: %+v", c)
	}
	if got := strings.Join(c.Same, ","); got != "screen,updates,adminpassword" {
		t.Errorf("same items on another hotspot = %s", got)
	}
	if strings.Join(c.WiFiAdded, ",") != "Phone" || strings.Join(c.WiFiRemoved, ",") != "Shack" {
		t.Errorf("wifi: +%v -%v", c.WiFiAdded, c.WiFiRemoved)
	}
	if len(c.SSHAdded) != 1 || c.SSHAdded[0].Comment != "jim@example" || len(c.SSHRemoved) != 1 || c.SSHRemoved[0].Comment != "fred@foobar" {
		t.Errorf("ssh: +%v -%v", c.SSHAdded, c.SSHRemoved)
	}
	if k := ParseSSHKey(c.SSHAdded[0].String()); k != c.SSHAdded[0] {
		t.Errorf("ParseSSHKey(%q) = %+v", c.SSHAdded[0].String(), k)
	}

	os.RemoveAll(filepath.Join(dst, "/etc/dropbear"))
	if c := Check(b, opts(dst)).Changes; c.HostKeys != "new" {
		t.Errorf("no host keys yet: %q", c.HostKeys)
	}
}
