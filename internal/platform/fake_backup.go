package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jancona/m17-web/internal/backup"
)

// CreateBackup makes a real backup of a few simulated settings files.
func (f *Fake) CreateBackup(ctx context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.unsupported(); err != nil {
		return nil, err
	}
	return f.fakeBackup()
}

func (f *Fake) fakeBackup() ([]byte, error) {
	root, err := f.fakeRoot()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	var b bytes.Buffer
	if _, err := backup.Create(&b, backup.Options{Root: root}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// fakeRoot writes the Fake's settings as files in a new directory, as
// they'd be on a hotspot. The caller removes it.
func (f *Fake) fakeRoot() (string, error) {
	root, err := os.MkdirTemp("", "m17-web-fake-backup-")
	if err != nil {
		return "", err
	}
	var wifi, keys strings.Builder
	for _, n := range f.sys.saved {
		fmt.Fprintf(&wifi, "network={\n\tssid=%q\n}\n", n.SSID)
	}
	for _, k := range f.sys.keys {
		fmt.Fprintf(&keys, "%s %s %s\n", k.Type, k.Key, k.Comment)
	}
	files := map[string]string{
		backup.GatewayINI: fmt.Sprintf("[General]\nCallsign=%s\n[Modem]\nType=%s\n", f.current.Callsign, f.current.HATType),
		backup.UserConf:   "hostname=" + f.current.Hostname + "\ntimezone=" + f.current.TimeZone + "\n",
		backup.WPAConf:    "country=US\n" + wifi.String(),
		backup.AuthKeys:   keys.String(),
		"/etc/dropbear/dropbear_ed25519_host_key": "host key of " + f.current.Hostname + "\n",
		"/etc/hostname":      f.current.Hostname + "\n",
		"/etc/m17os-release": "m17-hotspot-os\nVersion: " + f.sys.os.Running + "\n",
	}
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			os.RemoveAll(root)
			return "", err
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			os.RemoveAll(root)
			return "", err
		}
	}
	return root, nil
}

func (f *Fake) CheckBackup(ctx context.Context, data []byte) (BackupCheck, error) {
	if err := f.unsupported(); err != nil {
		return BackupCheck{}, err
	}
	if len(data) == 0 {
		return BackupCheck{}, errors.New("the file is empty")
	}
	b, err := backup.Read(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return BackupCheck{Errors: []string{err.Error()}}, nil
	}
	f.mu.Lock()
	root, err := f.fakeRoot()
	f.mu.Unlock()
	if err != nil {
		return BackupCheck{}, err
	}
	defer os.RemoveAll(root)
	return summaryCheck(backup.Check(b, backup.Options{Root: root})), nil
}

// StartRestore runs a simulated restore: running, then ok, then a
// "restart" (counted in Reboots).
func (f *Fake) StartRestore(ctx context.Context, data []byte, keepIdentity bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.unsupported(); err != nil {
		return err
	}
	if f.sys.jobs["restore"].Running() {
		return errors.New("admin helper restore-start: restore is already running")
	}
	b, err := backup.Read(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	cp, err := f.fakeBackup()
	if err != nil {
		return err
	}
	now := time.Now()
	f.sys.copies = append([]fakeCopy{{name: "pre-restore-" + now.UTC().Format("20060102-150405") + ".zip", data: cp, at: now}}, f.sys.copies...)
	if len(f.sys.copies) > 3 {
		f.sys.copies = f.sys.copies[:3]
	}
	f.RestoredKeepIdentity = keepIdentity
	f.sys.jobs["restore"] = JobStatus{State: "running", Started: now.Unix(), Log: []string{"Stopping the gateway"}}
	finish := func() {
		f.sys.jobs["restore"] = JobStatus{State: "ok", Started: now.Unix(), Log: []string{"Stopping the gateway", "restored", "Restarting the hotspot"}}
		if c := b.Callsign; c != "" {
			f.current.Callsign = c
		}
		f.sys.Reboots++
	}
	if f.RestoreTime == 0 {
		finish()
		return nil
	}
	time.AfterFunc(f.RestoreTime, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		finish()
	})
	return nil
}

func (f *Fake) BackupCopies(ctx context.Context) ([]BackupCopy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.unsupported(); err != nil {
		return nil, err
	}
	var cs []BackupCopy
	for _, c := range f.sys.copies {
		cs = append(cs, BackupCopy{Name: c.name, Size: int64(len(c.data)), ModTime: c.at})
	}
	return cs, nil
}

func (f *Fake) BackupCopy(ctx context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.sys.copies {
		if c.name == name {
			return c.data, nil
		}
	}
	return nil, fmt.Errorf("admin helper backup-copy: no such copy: %s", name)
}

type fakeCopy struct {
	name string
	data []byte
	at   time.Time
}
