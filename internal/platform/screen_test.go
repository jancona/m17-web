package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestParseStatusScreen(t *testing.T) {
	for out, want := range map[string]StatusScreen{
		"display=Dummy\ntype=3\nrotate=0\n":   {Kind: ScreenNone},
		"display=\ntype=\nrotate=\n":          {Kind: ScreenNone},
		"display=OLED\ntype=6\nrotate=1\n":    {Kind: ScreenSH1106, Rotate: true},
		"display=OLED\ntype=3\nrotate=0\n":    {Kind: ScreenSSD1306},
		"display=OLED\ntype=5\nrotate=0\n":    {Kind: ScreenOther, Name: "OLED type 5"},
		"display=Nextion\ntype=3\nrotate=0\n": {Kind: ScreenOther, Name: "Nextion"},
	} {
		if got := parseStatusScreen(out); got != want {
			t.Errorf("%q: %+v, want %+v", out, got, want)
		}
	}
}

// TestAlpineStatusScreen: what the helper is asked, and a helper too old
// for it.
func TestAlpineStatusScreen(t *testing.T) {
	dir := t.TempDir()
	p, log := filepath.Join(dir, "helper"), filepath.Join(dir, "log")
	helper := func(script string) {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	helper(`echo "$*" > ` + log + "\necho saved\n")
	a := NewAlpine()
	a.Helper = []string{p}
	for want, s := range map[string]StatusScreen{
		"display-set off\n":      {Kind: ScreenNone, Rotate: true},
		"display-set oled 6 1\n": {Kind: ScreenSH1106, Rotate: true},
		"display-set oled 3 0\n": {Kind: ScreenSSD1306},
	} {
		err := a.SetStatusScreen(t.Context(), s)
		if got, _ := os.ReadFile(log); err != nil || string(got) != want {
			t.Errorf("%+v: ran %q, %v", s, got, err)
		}
	}
	if err := a.SetStatusScreen(t.Context(), StatusScreen{Kind: ScreenOther}); err == nil {
		t.Error("an unknown screen was sent to the helper")
	}
	helper(`echo "admin-helper: unknown command: $1" >&2; exit 2`)
	if _, err := a.StatusScreen(t.Context()); !errors.Is(err, ErrUnsupported) {
		t.Errorf("old helper: %v", err)
	}
}
