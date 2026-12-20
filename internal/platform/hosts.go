package platform

import (
	"context"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// OverrideHosts is the owner's own reflector list, OverrideHosts.txt. Its
// entries win over the downloaded list's.
type OverrideHosts struct {
	Text string
	// HasPrevious: a previous file was kept, so it can be restored
	HasPrevious bool
}

var (
	// What the gateway takes as a reflector name
	reflectorNameRE = regexp.MustCompile(`^[A-Z][-A-Z0-9]{5,6}$`)
	hostLabelRE     = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?$`)
	numericHostRE   = regexp.MustCompile(`^[0-9.]+$`)
)

// TidyHosts checks a reflector list as typed and puts it in the form every
// m17-gateway reads: one space between the name, address and port, and
// comments on lines of their own. (Older ones misread extra spaces and
// crash on a missing port.) The errors give the line numbers; with any, the
// text returned isn't to be used.
func TidyHosts(text string) (string, []string) {
	var out, errs []string
	seen := map[string]int{}
	text = strings.TrimPrefix(text, "\uFEFF")
	for i, line := range strings.Split(strings.TrimRight(text, " \t\r\n"), "\n") {
		n := i + 1
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			out = append(out, line)
			continue
		}
		line, comment, _ := strings.Cut(line, "#")
		if comment = strings.TrimSpace(comment); comment != "" {
			out = append(out, "# "+comment)
		}
		bad := func(format string, args ...any) {
			errs = append(errs, fmt.Sprintf("Line %d: ", n)+fmt.Sprintf(format, args...))
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			bad("it needs a name, an address and a port, such as M17-XYZ 192.0.2.10 17000.")
			continue
		}
		name, addr := strings.ToUpper(f[0]), strings.TrimSuffix(strings.TrimPrefix(f[1], "["), "]")
		switch first, dup := seen[name]; {
		case !reflectorNameRE.MatchString(name):
			bad("%s isn't a reflector name. It's 6 or 7 letters, digits or dashes, starting with a letter, such as M17-XYZ.", f[0])
		case dup:
			bad("%s is already on line %d.", name, first)
		default:
			seen[name] = n
		}
		if !validHost(addr) {
			bad("%s isn't an IP address or a host name.", f[1])
		}
		port, err := strconv.ParseUint(f[2], 10, 16)
		if err != nil || port == 0 {
			bad("%s isn't a port. It's a number from 1 to 65535, usually 17000.", f[2])
		}
		out = append(out, fmt.Sprintf("%s %s %d", name, addr, port))
	}
	tidy := strings.Join(out, "\n")
	if tidy != "" {
		tidy += "\n"
	}
	return tidy, errs
}

// validHost reports whether s is an IP address or could be a host name.
func validHost(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	if len(s) > 253 || numericHostRE.MatchString(s) {
		return false
	}
	for _, l := range strings.Split(strings.TrimSuffix(s, "."), ".") {
		if !hostLabelRE.MatchString(l) {
			return false
		}
	}
	return true
}

// HostList is the downloaded reflector list, M17Hosts.txt.
type HostList struct {
	// Updated is when it was last downloaded, also if nothing in it had
	// changed (zero if there's no list)
	Updated    time.Time
	Reflectors int
}

// HostList reads it directly: anyone may.
func (a *Alpine) HostList(ctx context.Context) (HostList, error) {
	fi, err := os.Stat(a.HostListFile)
	if os.IsNotExist(err) {
		return HostList{}, nil
	}
	if err != nil {
		return HostList{}, err
	}
	rs, err := readHostFile(a.HostListFile)
	if err != nil {
		return HostList{}, err
	}
	return HostList{Updated: fi.ModTime(), Reflectors: len(rs)}, nil
}

func (a *Alpine) OverrideHosts(ctx context.Context) (OverrideHosts, error) {
	out, err := a.helper(ctx, "", "override-hosts-status")
	if err != nil {
		return OverrideHosts{}, unsupported(err)
	}
	b, err := os.ReadFile(a.OverrideHostFile)
	if err != nil && !os.IsNotExist(err) {
		return OverrideHosts{}, err
	}
	return OverrideHosts{Text: string(b), HasPrevious: strings.TrimSpace(out) == "previous=yes"}, nil
}

func (a *Alpine) CheckOverrideHosts(ctx context.Context, text string) (ConfigCheck, error) {
	return a.gatewayConfig(ctx, "override-hosts-check", text)
}

func (a *Alpine) SaveOverrideHosts(ctx context.Context, text string) (ConfigCheck, error) {
	return a.gatewayConfig(ctx, "override-hosts-save", text)
}

func (a *Alpine) RestoreOverrideHosts(ctx context.Context) (ConfigCheck, error) {
	return a.gatewayConfig(ctx, "override-hosts-restore", "")
}
