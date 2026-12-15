package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jancona/m17-web/internal/backup"
)

// Backups is what the Backup page needs: settings backups, made, checked
// and restored by the admin helper with m17-web -backup-*.
type Backups interface {
	// CreateBackup is a backup of the hotspot's settings (a ZIP).
	CreateBackup(ctx context.Context) ([]byte, error)
	// CheckBackup says what backup data holds and whether it can be
	// restored.
	CheckBackup(ctx context.Context, data []byte) (BackupCheck, error)
	// StartRestore restores backup data in the background (job
	// "restore"), then the hotspot restarts. keepIdentity keeps this
	// hotspot's name and SSH host keys.
	StartRestore(ctx context.Context, data []byte, keepIdentity bool) error
	// BackupCopies lists the copies saved before restores, newest first.
	BackupCopies(ctx context.Context) ([]BackupCopy, error)
	// BackupCopy is one of them.
	BackupCopy(ctx context.Context, name string) ([]byte, error)
}

// MaxBackup is the largest backup the pages take.
const MaxBackup = backup.MaxSize

// BackupCheck is what a backup holds, from m17-web -backup-check.
type BackupCheck struct {
	Created  time.Time
	Hostname string
	Callsign string
	Image    string
	HAT      string
	SSHKeys  int
	Items    []string // item keys (backup.Items)
	Missing  []string
	WiFi     []string

	// What restoring it would change here
	CurrentHostname string
	CurrentCallsign string
	WiFiAdded       []string
	WiFiRemoved     []string
	SSHAdded        []backup.SSHKey // the backup's SSH keys replace this hotspot's
	SSHRemoved      []backup.SSHKey
	HostKeys        string   // "", "same", "replaced" or "new"
	Same            []string // items the same as this hotspot's

	// Errors: why it can't be restored (a damaged file, settings the
	// gateway wouldn't start with)
	Errors   []string
	Warnings []string
}

// OK reports whether the backup can be restored.
func (c BackupCheck) OK() bool { return len(c.Errors) == 0 }

// NameChanges reports whether restoring changes the hotspot's name.
func (c BackupCheck) NameChanges() bool {
	return c.Has("system") && c.Hostname != "" && c.CurrentHostname != "" && c.Hostname != c.CurrentHostname
}

// CallsignChanges reports whether restoring changes the callsign.
func (c BackupCheck) CallsignChanges() bool {
	return c.Has("gateway") && c.Callsign != c.CurrentCallsign
}

// WiFiChanges and SSHChanges report whether restoring changes the saved
// WiFi networks, or who can log in with SSH.
func (c BackupCheck) WiFiChanges() bool { return len(c.WiFiAdded)+len(c.WiFiRemoved) > 0 }
func (c BackupCheck) SSHChanges() bool  { return len(c.SSHAdded)+len(c.SSHRemoved) > 0 }

// NoticeableChanges reports whether restoring changes anything the
// "what changes" list names.
func (c BackupCheck) NoticeableChanges() bool {
	return c.CallsignChanges() || c.NameChanges() || c.WiFiChanges() || c.SSHChanges() || c.HostKeys == "replaced"
}

// IdentityChanges reports whether restoring would change the hotspot's
// name or SSH host keys: what "keep this hotspot's name and SSH host keys"
// keeps.
func (c BackupCheck) IdentityChanges() bool { return c.NameChanges() || c.HostKeys == "replaced" }

// IsSame reports whether item key is the same in the backup as on this
// hotspot, so restoring it changes nothing.
func (c BackupCheck) IsSame(key string) bool {
	for _, i := range c.Same {
		if i == key {
			return true
		}
	}
	return false
}

// Has reports whether the backup holds item key.
func (c BackupCheck) Has(key string) bool {
	for _, i := range c.Items {
		if i == key {
			return true
		}
	}
	return false
}

// parseBackupCheck reads -backup-check's output.
func parseBackupCheck(out string) BackupCheck {
	var c BackupCheck
	for _, l := range strings.Split(out, "\n") {
		if m, ok := strings.CutPrefix(l, "error: "); ok {
			c.Errors = append(c.Errors, m)
			continue
		}
		if m, ok := strings.CutPrefix(l, "warning: "); ok {
			c.Warnings = append(c.Warnings, m)
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch k {
		case "created":
			c.Created, _ = time.Parse(time.RFC3339, v)
		case "hostname":
			c.Hostname = v
		case "callsign":
			c.Callsign = v
		case "image":
			c.Image = v
		case "hat":
			c.HAT = v
		case "ssh_keys":
			c.SSHKeys, _ = strconv.Atoi(v)
		case "item":
			c.Items = append(c.Items, v)
		case "missing":
			c.Missing = append(c.Missing, v)
		case "wifi":
			c.WiFi = append(c.WiFi, v)
		case "current_hostname":
			c.CurrentHostname = v
		case "current_callsign":
			c.CurrentCallsign = v
		case "wifi_added":
			c.WiFiAdded = append(c.WiFiAdded, v)
		case "wifi_removed":
			c.WiFiRemoved = append(c.WiFiRemoved, v)
		case "ssh_key_added":
			c.SSHAdded = append(c.SSHAdded, backup.ParseSSHKey(v))
		case "ssh_key_removed":
			c.SSHRemoved = append(c.SSHRemoved, backup.ParseSSHKey(v))
		case "hostkeys":
			c.HostKeys = v
		case "same":
			c.Same = append(c.Same, v)
		}
	}
	return c
}

// summaryCheck turns a backup.Summary into a BackupCheck (for the fake).
func summaryCheck(s backup.Summary) BackupCheck {
	var b bytes.Buffer
	s.Encode(&b)
	return parseBackupCheck(b.String())
}

// BackupCopy is a copy of the settings saved before a restore.
type BackupCopy struct {
	Name    string
	Size    int64
	ModTime time.Time
}

func (a *Alpine) CreateBackup(ctx context.Context) ([]byte, error) {
	out, err := a.helper(ctx, "", "backup-create")
	if err != nil {
		return nil, unsupported(err)
	}
	return []byte(out), nil
}

func (a *Alpine) CheckBackup(ctx context.Context, data []byte) (BackupCheck, error) {
	if len(data) == 0 {
		return BackupCheck{}, errors.New("the file is empty")
	}
	if len(data) > MaxBackup {
		return BackupCheck{Errors: []string{fmt.Sprintf("this file is too big to be a backup (over %d MB)", MaxBackup>>20)}}, nil
	}
	out, err := a.helper(ctx, string(data), "backup-check")
	c := parseBackupCheck(out)
	if err != nil && c.OK() {
		return c, unsupported(err)
	}
	return c, nil
}

func (a *Alpine) StartRestore(ctx context.Context, data []byte, keepIdentity bool) error {
	args := []string{"restore-start"}
	if keepIdentity {
		args = append(args, "keep-identity")
	}
	_, err := a.helper(ctx, string(data), args...)
	return unsupported(err)
}

func (a *Alpine) BackupCopies(ctx context.Context) ([]BackupCopy, error) {
	out, err := a.helper(ctx, "", "backup-copies")
	if err != nil {
		return nil, unsupported(err)
	}
	var cs []BackupCopy
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 3 {
			continue
		}
		size, _ := strconv.ParseInt(f[1], 10, 64)
		mt, _ := strconv.ParseInt(f[2], 10, 64)
		cs = append(cs, BackupCopy{Name: f[0], Size: size, ModTime: time.Unix(mt, 0)})
	}
	return cs, nil
}

func (a *Alpine) BackupCopy(ctx context.Context, name string) ([]byte, error) {
	if !backup.CopyName.MatchString(name) {
		return nil, fmt.Errorf("no such copy: %s", name)
	}
	out, err := a.helper(ctx, "", "backup-copy", name)
	if err != nil {
		return nil, unsupported(err)
	}
	return []byte(out), nil
}
