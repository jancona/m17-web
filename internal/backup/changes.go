package backup

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
)

// Changes is what restoring a backup would change on this hotspot, for the
// things people recognize: its name, callsign, WiFi networks, who can log
// in with SSH, and its SSH identity. Each is set only when the backup holds
// that item.
type Changes struct {
	// The hotspot's name and callsign now ("" if not known)
	CurrentHostname string
	CurrentCallsign string
	WiFiAdded       []string
	WiFiRemoved     []string
	// SSH keys: the backup's authorized_keys replaces this hotspot's
	SSHAdded   []SSHKey
	SSHRemoved []SSHKey
	// HostKeys: "" (not in the backup), "same", "replaced" (the backup's
	// differ from this hotspot's) or "new" (this hotspot has none)
	HostKeys string
	// Same lists the items whose files are the same as this hotspot's, so
	// restoring them changes nothing
	Same []string
}

// SSHKey is an authorized key, as a check describes it.
type SSHKey struct {
	Type        string
	Fingerprint string // SHA256:..., as ssh-keygen -l shows it
	Comment     string
}

func (k SSHKey) String() string {
	return strings.TrimSpace(k.Type + " " + k.Fingerprint + " " + k.Comment)
}

// ParseSSHKey reads an SSHKey's String.
func ParseSSHKey(s string) SSHKey {
	f := strings.SplitN(s, " ", 3)
	var k SSHKey
	if len(f) > 0 {
		k.Type = f[0]
	}
	if len(f) > 1 {
		k.Fingerprint = f[1]
	}
	if len(f) > 2 {
		k.Comment = f[2]
	}
	return k
}

// compare works out what restoring b would change on the hotspot at o.Root.
func compare(b *Backup, o Options) Changes {
	var c Changes
	c.CurrentHostname = confGet([]byte(readString(o.path(UserConf))), "hostname")
	if c.CurrentHostname == "" {
		c.CurrentHostname = strings.TrimSpace(readString(o.path("/etc/hostname")))
	}
	c.CurrentCallsign = iniGet([]byte(readString(o.path(GatewayINI))), "General", "Callsign")

	if w := b.data[WPAConf]; w != nil {
		c.WiFiAdded, c.WiFiRemoved = diff(wifiNames(w), wifiNames([]byte(readString(o.path(WPAConf)))))
	}
	if k := b.data[AuthKeys]; k != nil {
		added, removed := diffKeys(authorizedKeys(k), authorizedKeys([]byte(readString(o.path(AuthKeys)))))
		c.SSHAdded, c.SSHRemoved = added, removed
	}
	c.HostKeys = compareHostKeys(b, o)
	c.Same = sameItems(b, o)
	return c
}

// sameItems are the keys of the items whose every file in the backup is
// the same as this hotspot's.
func sameItems(b *Backup, o Options) []string {
	same := map[string]bool{}
	for p, d := range b.data {
		it, _ := itemFor(p)
		cur, err := os.ReadFile(o.path(p))
		eq := err == nil && string(cur) == string(d)
		if v, seen := same[it.Key]; !seen || v {
			same[it.Key] = eq
		}
	}
	var keys []string
	for _, it := range Items {
		if same[it.Key] {
			keys = append(keys, it.Key)
		}
	}
	return keys
}

// diff is what's in want and not in have, and what's in have and not in
// want.
func diff(want, have []string) (added, removed []string) {
	for _, w := range want {
		if !slices.Contains(have, w) {
			added = append(added, w)
		}
	}
	for _, h := range have {
		if !slices.Contains(want, h) {
			removed = append(removed, h)
		}
	}
	return added, removed
}

func diffKeys(want, have []SSHKey) (added, removed []SSHKey) {
	has := func(ks []SSHKey, k SSHKey) bool {
		return slices.ContainsFunc(ks, func(o SSHKey) bool { return o.Fingerprint == k.Fingerprint })
	}
	for _, w := range want {
		if !has(have, w) {
			added = append(added, w)
		}
	}
	for _, h := range have {
		if !has(want, h) {
			removed = append(removed, h)
		}
	}
	return added, removed
}

// authorizedKeys reads an authorized_keys file. Options before the key
// type (from="...", ...) are skipped.
func authorizedKeys(data []byte) []SSHKey {
	var ks []SSHKey
	for _, l := range strings.Split(string(data), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == '#' {
			continue
		}
		f := strings.Fields(l)
		for i := 0; i+1 < len(f); i++ {
			if !strings.HasPrefix(f[i], "ssh-") && !strings.HasPrefix(f[i], "ecdsa-") && !strings.HasPrefix(f[i], "sk-") {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(f[i+1])
			if err != nil {
				continue
			}
			sum := sha256.Sum256(raw)
			ks = append(ks, SSHKey{
				Type:        f[i],
				Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]),
				Comment:     strings.Join(f[i+2:], " "),
			})
			break
		}
	}
	return ks
}

// compareHostKeys compares the backup's SSH host keys with this hotspot's.
func compareHostKeys(b *Backup, o Options) string {
	var it Item
	for _, i := range Items {
		if i.Key == "hostkeys" {
			it = i
		}
	}
	theirs := map[string]string{}
	for p, d := range b.data {
		if it.Match.MatchString(p) && !strings.HasSuffix(p, ".pub") {
			theirs[path.Base(p)] = hashOf(d)
		}
	}
	if len(theirs) == 0 {
		return ""
	}
	ents, _ := os.ReadDir(o.path(it.Dir))
	ours := map[string]string{}
	for _, e := range ents {
		p := path.Join(it.Dir, e.Name())
		if it.Match.MatchString(p) && !strings.HasSuffix(p, ".pub") {
			ours[e.Name()] = hashOf([]byte(readString(o.path(p))))
		}
	}
	if len(ours) == 0 {
		return "new"
	}
	for n, h := range theirs {
		if ours[n] != h {
			return "replaced"
		}
	}
	return "same"
}

func hashOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// encode writes c as -backup-check lines.
func (c Changes) encode(w io.Writer) {
	fmt.Fprintf(w, "current_hostname=%s\ncurrent_callsign=%s\n", c.CurrentHostname, c.CurrentCallsign)
	for _, n := range c.WiFiAdded {
		fmt.Fprintf(w, "wifi_added=%s\n", n)
	}
	for _, n := range c.WiFiRemoved {
		fmt.Fprintf(w, "wifi_removed=%s\n", n)
	}
	for _, k := range c.SSHAdded {
		fmt.Fprintf(w, "ssh_key_added=%s\n", k)
	}
	for _, k := range c.SSHRemoved {
		fmt.Fprintf(w, "ssh_key_removed=%s\n", k)
	}
	if c.HostKeys != "" {
		fmt.Fprintf(w, "hostkeys=%s\n", c.HostKeys)
	}
	for _, k := range c.Same {
		fmt.Fprintf(w, "same=%s\n", k)
	}
}
