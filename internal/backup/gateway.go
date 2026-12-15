package backup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// checkGateway checks gateway settings ini with m17-gateway -check-config:
// what would stop it starting, and what it would ignore. err is set when
// it couldn't check at all.
func checkGateway(bin string, ini []byte) (errs, warns []string, err error) {
	if _, err := os.Stat(bin); err != nil {
		return nil, nil, errors.New("m17-gateway isn't installed")
	}
	f, err := os.CreateTemp("", "backup-gateway-*.ini")
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(ini); err != nil {
		f.Close()
		return nil, nil, err
	}
	if err := f.Close(); err != nil {
		return nil, nil, err
	}
	var out, stderr bytes.Buffer
	cmd := exec.Command(bin, "-check-config", "-config", f.Name())
	cmd.Stdout, cmd.Stderr = &out, &stderr
	runErr := cmd.Run()
	for _, l := range strings.Split(out.String(), "\n") {
		if m, ok := strings.CutPrefix(l, "error: "); ok {
			errs = append(errs, m)
		} else if m, ok := strings.CutPrefix(l, "warning: "); ok {
			warns = append(warns, m)
		}
	}
	var exit *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &exit) && exit.ExitCode() == 1 && len(errs) > 0:
		// errors found
	case strings.Contains(stderr.String(), "flag provided but not defined"):
		return nil, nil, errors.New("this m17-gateway is too old to check settings")
	default:
		return nil, nil, fmt.Errorf("m17-gateway -check-config: %v %s", runErr, strings.TrimSpace(stderr.String()))
	}
	return errs, warns, nil
}
