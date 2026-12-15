package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// backupHelper is an admin helper that answers the backup commands.
func backupHelper(t *testing.T) (*Alpine, string) {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "helper"), []byte(`#!/bin/sh
echo "$*" >> `+filepath.Join(dir, "calls")+`
case "$1" in
	backup-check)
		in=$(cat)
		case "$in" in
			GOOD*) printf 'format=1\ncreated=2026-12-15T12:00:00Z\nhostname=first\ncallsign=N1ADJ\nhat=cc1200\nssh_keys=2\nitem=gateway\nitem=wifi\nmissing=hostkeys\nwifi=Home\nwifi=Phone\ncurrent_hostname=second\ncurrent_callsign=W1AW\nwifi_added=Phone\nwifi_removed=Shack\nssh_key_added=ssh-ed25519 SHA256:abc jim@example\nssh_key_removed=ssh-rsa SHA256:def fred@foobar\nhostkeys=replaced\nwarning: The gateway would ignore a setting: [General] Extra\n' ;;
			*) echo "error: this isn't a ZIP file"; exit 1 ;;
		esac ;;
	restore-start) cat > `+filepath.Join(dir, "restored")+`; echo started=1 ;;
	backup-copies) printf 'pre-restore-20261215-120000.zip\t1234\t1795047609\nbad line\n' ;;
	backup-copy) echo "copy $2" ;;
	*) echo "admin-helper: unknown command: $1" >&2; exit 2 ;;
esac
`), 0o755)
	a := NewAlpine()
	a.Helper = []string{filepath.Join(dir, "helper")}
	return a, dir
}

func TestAlpineBackups(t *testing.T) {
	a, dir := backupHelper(t)
	ctx := t.Context()

	c, err := a.CheckBackup(ctx, []byte("GOOD zip"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.OK() || c.Hostname != "first" || c.Callsign != "N1ADJ" || c.HAT != "cc1200" || c.SSHKeys != 2 ||
		strings.Join(c.WiFi, ",") != "Home,Phone" || !c.Has("wifi") || c.Has("hostkeys") || len(c.Warnings) != 1 ||
		c.Created.IsZero() {
		t.Errorf("CheckBackup = %+v", c)
	}
	// No "system" item, so the name stays; the host keys change
	if c.CurrentHostname != "second" || c.NameChanges() || c.HostKeys != "replaced" || !c.IdentityChanges() ||
		strings.Join(c.WiFiAdded, ",") != "Phone" || strings.Join(c.WiFiRemoved, ",") != "Shack" ||
		len(c.SSHAdded) != 1 || c.SSHAdded[0].Comment != "jim@example" || c.SSHRemoved[0].Fingerprint != "SHA256:def" ||
		!c.CallsignChanges() {
		t.Errorf("CheckBackup changes = %+v", c)
	}
	c, err = a.CheckBackup(ctx, []byte("junk"))
	if err != nil || c.OK() || c.Errors[0] != "this isn't a ZIP file" {
		t.Errorf("CheckBackup(junk) = %+v, %v", c, err)
	}

	if err := a.StartRestore(ctx, []byte("GOOD zip"), true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "restored")); string(b) != "GOOD zip" {
		t.Errorf("restore got %q", b)
	}
	if c := calls(t, dir); c[len(c)-1] != "restore-start keep-identity" {
		t.Errorf("restore-start called as %q", c[len(c)-1])
	}

	cs, err := a.BackupCopies(ctx)
	if err != nil || len(cs) != 1 || cs[0].Name != "pre-restore-20261215-120000.zip" || cs[0].Size != 1234 || cs[0].ModTime.Unix() != 1795047609 {
		t.Errorf("BackupCopies = %+v, %v", cs, err)
	}
	if b, err := a.BackupCopy(ctx, "pre-restore-20261215-120000.zip"); err != nil || string(b) != "copy pre-restore-20261215-120000.zip\n" {
		t.Errorf("BackupCopy = %q, %v", b, err)
	}
	if _, err := a.BackupCopy(ctx, "../etc/shadow"); err == nil {
		t.Error("BackupCopy took a path")
	}
	if _, err := a.CreateBackup(ctx); err != ErrUnsupported {
		t.Errorf("old helper: CreateBackup = %v, want ErrUnsupported", err)
	}
}

func TestHealthFailedBackup(t *testing.T) {
	a, dir := backupHelper(t)
	a.HealthPaths.BootDir = filepath.Join(dir, "boot")
	os.MkdirAll(a.HealthPaths.BootDir, 0o755)
	has := func() bool {
		ps, _ := a.Health(t.Context())
		for _, p := range ps {
			if strings.Contains(p.Title, "couldn't be restored") {
				return true
			}
		}
		return false
	}
	if has() {
		t.Error("problem without a failed backup")
	}
	os.WriteFile(filepath.Join(a.HealthPaths.BootDir, "m17-backup-x.zip.failed"), nil, 0o644)
	if !has() {
		t.Error("no problem for a failed backup")
	}
}
