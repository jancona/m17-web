package platform

import (
	"context"
	"fmt"
)

// The status screens the Expert page offers. ScreenOther is one set up in
// the settings file itself, such as a Nextion.
const (
	ScreenNone    = "none"
	ScreenSH1106  = "sh1106"
	ScreenSSD1306 = "ssd1306"
	ScreenOther   = "other"
)

// oledTypes are MMDVM-Display's numbers for the OLEDs.
var oledTypes = map[string]string{ScreenSH1106: "6", ScreenSSD1306: "3"}

// StatusScreen is the small screen that shows what the hotspot is doing
// (MMDVM-Display).
type StatusScreen struct {
	Kind string // ScreenNone, ...
	// Name is what the settings file calls a ScreenOther
	Name string
	// Rotate: an OLED's picture is upside down
	Rotate bool
}

// parseStatusScreen reads the helper's display-status.
func parseStatusScreen(out string) StatusScreen {
	kv, _ := parseKV(out)
	s := StatusScreen{Kind: ScreenOther, Name: kv["display"], Rotate: kv["rotate"] == "1"}
	switch kv["display"] {
	case "", "Dummy":
		s.Kind, s.Name = ScreenNone, ""
	case "OLED":
		s.Name = "OLED type " + kv["type"]
		for kind, n := range oledTypes {
			if kv["type"] == n {
				s.Kind, s.Name = kind, ""
			}
		}
	}
	return s
}

func (a *Alpine) StatusScreen(ctx context.Context) (StatusScreen, error) {
	out, err := a.helper(ctx, "", "display-status")
	if err != nil {
		return StatusScreen{}, unsupported(err)
	}
	return parseStatusScreen(out), nil
}

func (a *Alpine) SetStatusScreen(ctx context.Context, s StatusScreen) error {
	args := []string{"display-set", "off"}
	if s.Kind != ScreenNone {
		n, ok := oledTypes[s.Kind]
		if !ok {
			return fmt.Errorf("unknown screen %q", s.Kind)
		}
		args = []string{"display-set", "oled", n, "0"}
		if s.Rotate {
			args[3] = "1"
		}
	}
	_, err := a.helper(ctx, "", args...)
	return unsupported(err)
}

func (f *Fake) StatusScreen(ctx context.Context) (StatusScreen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sys.screen, f.unsupported()
}

func (f *Fake) SetStatusScreen(ctx context.Context, s StatusScreen) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.unsupported(); err != nil {
		return err
	}
	if s.Kind == ScreenNone {
		// The system keeps an OLED's other settings
		s.Rotate = f.sys.screen.Rotate
	}
	f.sys.screen = s
	return nil
}

// SetScreen sets the screen as if in the settings file, for tests.
func (f *Fake) SetScreen(s StatusScreen) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sys.screen = s
}
