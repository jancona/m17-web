package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTidyHosts(t *testing.T) {
	typed := "\uFEFF# Mine\r\n\r\n  m17-abc   192.0.2.1\t17000  \r\nM17-SIX [2001:db8::1] 17000\r\nM17-DNS m17.example.com 17001 # at home\r\n\r\n"
	want := "# Mine\n\nM17-ABC 192.0.2.1 17000\nM17-SIX 2001:db8::1 17000\n# at home\nM17-DNS m17.example.com 17001\n"
	got, errs := TidyHosts(typed)
	if got != want || len(errs) != 0 {
		t.Errorf("tidied to %q %q, want %q", got, errs, want)
	}
	if again, errs := TidyHosts(got); again != got || len(errs) != 0 {
		t.Errorf("tidying twice: %q %q", again, errs)
	}
	for _, empty := range []string{"", " \r\n\r\n"} {
		if got, errs := TidyHosts(empty); got != "" || len(errs) != 0 {
			t.Errorf("empty list %q: %q %q", empty, got, errs)
		}
	}
	for line, want := range map[string]string{
		"M17-ABC 192.0.2.1":         "Line 2: it needs a name",
		"M17-ABC":                   "Line 2: it needs a name",
		"M17-ABC 192.0.2.1 17000 x": "Line 2: it needs a name",
		"N1ADJ 192.0.2.1 17000":     "Line 2: N1ADJ isn't a reflector name",
		"M17-ABCDE 192.0.2.1 17000": "Line 2: M17-ABCDE isn't a reflector name",
		"M17-ABC 192.0.2 17000":     "Line 2: 192.0.2 isn't an IP address",
		"M17-ABC 2001:zz::1 17000":  "Line 2: 2001:zz::1 isn't an IP address",
		"M17-ABC 192.0.2.1 1700O":   "Line 2: 1700O isn't a port",
		"M17-ABC 192.0.2.1 0":       "Line 2: 0 isn't a port",
		"M17-ABC 192.0.2.1 65536":   "Line 2: 65536 isn't a port",
		"m17-one 192.0.2.1 17000":   "Line 2: M17-ONE is already on line 1",
	} {
		_, errs := TidyHosts("M17-ONE 192.0.2.9 17000\n" + line)
		if len(errs) != 1 || !strings.HasPrefix(errs[0], want) {
			t.Errorf("%q: %q, want %q", line, errs, want)
		}
	}
}

// TestAlpineOverrideHosts: reading the file, the helper's results, and a
// helper too old for them.
func TestAlpineOverrideHosts(t *testing.T) {
	dir := t.TempDir()
	helper := func(script string) []string {
		p := filepath.Join(dir, "helper")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		return []string{p}
	}
	a := NewAlpine()
	a.OverrideHostFile = filepath.Join(dir, "OverrideHosts.txt")
	a.Helper = helper(`in=$(cat)
case "$1:$in" in
	override-hosts-status:) echo previous=yes ;;
	override-hosts-restore:|*:*GONE*) echo "error: reflector M17-XYZ isn't in the host files"; exit 1 ;;
	override-hosts-save:*) echo saved ;;
	override-hosts-check:*) ;;
	*) exit 2 ;;
esac
`)
	ctx := t.Context()
	if o, err := a.OverrideHosts(ctx); err != nil || o.Text != "" || !o.HasPrevious {
		t.Errorf("no file yet: %+v %v", o, err)
	}
	os.WriteFile(a.OverrideHostFile, []byte("M17-XYZ 192.0.2.1 17000\n"), 0o644)
	if o, err := a.OverrideHosts(ctx); err != nil || o.Text != "M17-XYZ 192.0.2.1 17000\n" {
		t.Errorf("file: %+v %v", o, err)
	}
	if c, err := a.SaveOverrideHosts(ctx, "M17-XYZ 192.0.2.1 17000\n"); err != nil || !c.OK() {
		t.Errorf("save: %+v %v", c, err)
	}
	if c, err := a.CheckOverrideHosts(ctx, "# GONE\n"); err != nil || c.OK() {
		t.Errorf("check, refused: %+v %v", c, err)
	}
	if c, err := a.RestoreOverrideHosts(ctx); err != nil || c.OK() {
		t.Errorf("restore, refused: %+v %v", c, err)
	}
	a.Helper = helper(`echo "admin-helper: unknown command: $1" >&2; exit 2`)
	if _, err := a.OverrideHosts(ctx); !errors.Is(err, ErrUnsupported) {
		t.Errorf("old helper: %v", err)
	}
}
