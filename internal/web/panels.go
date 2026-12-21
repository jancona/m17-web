package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jancona/m17-web/internal/auth"
	"github.com/jancona/m17-web/internal/platform"
	"github.com/jancona/m17-web/internal/settings"
)

// panelData is what the admin pages' panels show.
type panelData struct {
	Saved   []platform.SavedNetwork
	WiFi    platform.WiFiStatus
	Keys    []platform.SSHKey
	OS      platform.OSStatus
	Updates updatesView // the Software card
	// Hostfiles is the card for the downloaded reflector list
	Hostfiles hostfilesView
	Sys       platform.SystemInfo
	Gateway   platform.GatewayState
	// Expert: the gateway's settings file (or the text being edited), and
	// the last check of it (nil if none)
	Expert      platform.GatewayConfig
	ExpertCheck *platform.ConfigCheck
	// Hosts and HostsCheck: the same for the owner's own reflector list
	Hosts      platform.OverrideHosts
	HostsCheck *platform.ConfigCheck
	Screen     platform.StatusScreen
	LogNames   []string
	LogName    string
	LogLines   []string
	// History is how much the dashboard has kept (nil without a broker)
	History *historyView
	// Unsupported lists the panels the system is too old for
	Unsupported map[string]bool
	// NewSSID is the network name typed in the add form (kept on errors)
	NewSSID string
}

// historyView counts what the dashboard has kept.
type historyView struct{ Entries, Messages, Positions int }

// loadPanel fetches what panel id shows. q is the page's query (the Logs
// page's choice of log).
func (s *Server) loadPanel(ctx context.Context, p *page, id string, q url.Values) error {
	note := func(err error) error {
		if errors.Is(err, platform.ErrUnsupported) {
			p.Panels.Unsupported[id] = true
			return nil
		}
		return err
	}
	var err error
	switch id {
	case "wifistatus":
		p.Panels.WiFi, err = s.plat.WiFiStatus(ctx)
		return note(err)
	case "wifinets":
		if err := s.loadSections(ctx, p, "wifi"); err != nil {
			return err
		}
		p.Panels.Saved, err = s.plat.SavedWiFi(ctx)
		if err := note(err); err != nil {
			return err
		}
		if !p.Panels.Unsupported[id] {
			p.Panels.WiFi, err = s.plat.WiFiStatus(ctx)
			return note(err)
		}
	case "sshkeys":
		p.Panels.Keys, err = s.plat.SSHKeys(ctx)
		return note(err)
	case "os":
		p.Panels.OS, err = s.plat.OSStatus(ctx)
		if err := note(err); err != nil || p.Panels.Unsupported[id] {
			return err
		}
		var jobs [4]platform.JobStatus
		for i, name := range []string{"check", "os-check", "os-install", "packages"} {
			if jobs[i], err = s.plat.JobStatus(ctx, name); err != nil {
				return err
			}
		}
		p.Panels.Updates = buildUpdatesView(jobs[0], jobs[1], jobs[2], jobs[3])
		if p.Panels.Updates.Busy != "" {
			p.Refresh = 3
		}
	case "hostfiles":
		list, err := s.plat.HostList(ctx)
		if err != nil {
			return err
		}
		job, err := s.plat.JobStatus(ctx, "hostfile")
		if err := note(err); err != nil || p.Panels.Unsupported[id] {
			return err
		}
		p.Panels.Hostfiles = buildHostfilesView(list, job, time.Now())
		if p.Panels.Hostfiles.Busy {
			p.Refresh = 3
		}
	case "sysinfo":
		p.Panels.Sys, err = s.plat.SystemInfo(ctx)
		return err
	case "history":
		if s.activity != nil {
			_, entries := s.activity.Snapshot()
			p.Panels.History = &historyView{len(entries), len(s.activity.Messages(time.Time{})), len(s.activity.Positions(time.Time{}))}
		}
	case "gateway":
		p.Panels.Gateway, err = s.plat.Gateway(ctx)
		return note(err)
	case "gatewayini":
		p.Panels.Expert, err = s.plat.GatewayConfig(ctx)
		return err
	case "hosts":
		p.Panels.Hosts, err = s.plat.OverrideHosts(ctx)
		return note(err)
	case "screen":
		p.Panels.Screen, err = s.plat.StatusScreen(ctx)
		return note(err)
	case "firmware":
		if p.Firmware, err = s.adminFirmware(ctx, p.Draft); err != nil {
			return err
		}
		if p.Firmware.Status.Running() {
			p.Refresh = 3
		}
	case "backup", "restore", "copies":
		// newAdminPage loads the Backup page's view: it needs the session
	case "logs":
		p.Panels.LogNames = platform.LogNames
		p.Panels.LogName = q.Get("log")
		if !slices.Contains(platform.LogNames, p.Panels.LogName) {
			p.Panels.LogName = platform.LogNames[0]
		}
		p.Panels.LogLines, err = s.plat.Log(ctx, p.Panels.LogName)
		return note(err)
	}
	return nil
}

// updateAvailable is the version an update check found ("" if none).
func updateAvailable(j platform.JobStatus) string {
	if j.State != "ok" || j.Exit != 0 {
		return ""
	}
	// m17os-upgrade --check: "Available:  2026.11.25.1 (2026-11-25)"
	for _, l := range j.Log {
		if v, ok := strings.CutPrefix(l, "Available:"); ok {
			if f := strings.Fields(v); len(f) > 0 {
				return f[0]
			}
		}
	}
	return "a new version"
}

// submitPanel handles a panel's form. It returns the problems to show on
// the page again, or answers the request itself (done).
func (s *Server) submitPanel(w http.ResponseWriter, r *http.Request, sess *auth.Session, id string, saved func(string, *platform.Result)) (probs settings.Problems, done bool) {
	ctx := r.Context()
	f := r.PostForm
	probs = settings.Problems{Errors: map[string]string{}, Warnings: map[string]string{}}
	fail := func(field string, err error) (settings.Problems, bool) {
		if errors.Is(err, platform.ErrUnsupported) {
			probs.Errors[field] = err.Error()
		} else {
			probs.Errors[field] = "That didn't work: " + err.Error()
		}
		return probs, false
	}
	reconnect := &platform.Result{NetworkChanged: true}

	switch id + "/" + f.Get("action") {
	case "wifinets/add":
		ssid := f.Get("wifi_ssid")
		if ssid == "" || ssid == "-other-" {
			ssid = strings.TrimSpace(f.Get("wifi_ssid_other"))
		}
		d := settings.Draft{UseWiFi: true, WiFiSSID: ssid, WiFiPassword: f.Get("wifi_password"), WiFiCountry: "US"}
		probs = d.CheckNetwork([]string{"US"})
		if probs.OK() && strings.ContainsAny(ssid, "\"\\") {
			probs.Errors["wifi_ssid"] = "This hotspot can't save a network name with a quote or backslash in it."
		}
		if !probs.OK() {
			return probs, false
		}
		if err := s.plat.AddWiFi(ctx, ssid, d.WiFiPassword); err != nil {
			return fail("wifi_ssid", err)
		}
		s.log.Info("WiFi network added", "ssid", ssid)
		saved("Added "+ssid+". The hotspot is reconnecting.", reconnect)
		return probs, true

	case "wifinets/remove":
		ssid := f.Get("ssid")
		if err := s.plat.RemoveWiFi(ctx, ssid); err != nil {
			return fail("saved", err)
		}
		s.log.Info("WiFi network removed", "ssid", ssid)
		saved("Removed "+ssid+".", reconnect)
		return probs, true

	case "firmware/detect":
		hat, err := s.plat.DetectHAT(ctx)
		if err != nil {
			s.log.Warn("HAT detection failed", "err", err)
		}
		s.mu.Lock()
		s.detected = &detection{HAT: hat, At: time.Now()}
		s.mu.Unlock()
		http.Redirect(w, r, "/admin/firmware", http.StatusSeeOther)
		return probs, true

	case "firmware/flash":
		d, err := s.currentDraft(ctx)
		if err != nil {
			return fail("firmware", err)
		}
		fw, err := s.adminFirmware(ctx, d)
		if err != nil {
			return fail("firmware", err)
		}
		if msg := s.startFlash(ctx, fw, f.Get("firmware")); msg != "" {
			probs.Errors["firmware"] = msg
			return probs, false
		}
		http.Redirect(w, r, "/admin/firmware", http.StatusSeeOther)
		return probs, true

	case "history/clear":
		if s.activity == nil {
			return fail("history", platform.ErrUnsupported)
		}
		if err := s.activity.Clear(); err != nil {
			return fail("history", err)
		}
		s.log.Info("dashboard history cleared")
		saved("The history is cleared.", &platform.Result{})
		return probs, true

	case "sshkeys/remove":
		if err := s.plat.RemoveSSHKey(ctx, f.Get("key")); err != nil {
			return fail("keys", err)
		}
		s.log.Info("SSH key removed")
		saved("Key removed.", nil)
		return probs, true

	case "os/check", "os/install", "os/packages":
		job := map[string]string{"check": "check", "install": "os-install", "packages": "packages"}[f.Get("action")]
		err := s.plat.StartJob(ctx, job)
		if job == "check" && errors.Is(err, platform.ErrUnsupported) {
			// An image whose helper checks the OS only
			job = "os-check"
			err = s.plat.StartJob(ctx, job)
		}
		if err != nil {
			return fail("os", err)
		}
		s.log.Info("job started", "job", job)
		http.Redirect(w, r, "/admin/updates#os", http.StatusSeeOther)
		return probs, true

	case "hostfiles/update":
		if err := s.plat.StartJob(ctx, "hostfile"); err != nil {
			return fail("hostfiles", err)
		}
		s.log.Info("job started", "job", "hostfile")
		http.Redirect(w, r, "/admin/updates#hostfiles", http.StatusSeeOther)
		return probs, true

	case "os/rollback":
		if err := s.plat.Rollback(ctx); err != nil {
			return fail("os", err)
		}
		s.log.Info("rolling back")
		s.restarting(w, r, sess, "Going back to the previous version")
		return probs, true

	case "os/reboot", "sysinfo/reboot":
		if err := s.plat.Reboot(ctx); err != nil {
			return fail(id, err)
		}
		s.log.Info("rebooting")
		s.restarting(w, r, sess, "Restarting")
		return probs, true

	case "gateway/start", "gateway/stop", "gateway/restart":
		action := f.Get("action")
		if err := s.plat.ControlGateway(ctx, action); err != nil {
			return fail(id, err)
		}
		s.log.Info("gateway "+action, "by", "admin")
		saved(map[string]string{
			"start":   "The gateway is starting.",
			"stop":    "The gateway is stopped. The hotspot is off the air until you start it again or restart the hotspot.",
			"restart": "The gateway is restarting.",
		}[action], nil)
		return probs, true

	case "gatewayini/check", "gatewayini/save":
		// Browsers send a text area's lines with CRLF
		text := strings.ReplaceAll(f.Get("ini"), "\r\n", "\n")
		var c platform.ConfigCheck
		var err error
		if f.Get("action") == "check" {
			c, err = s.plat.CheckGatewayConfig(ctx, text)
		} else {
			c, err = s.plat.SaveGatewayConfig(ctx, text)
		}
		switch {
		case err != nil:
			s.expertPage(w, r, sess, text, nil, "That didn't work: "+err.Error())
		case !c.OK() && f.Get("action") == "save":
			s.expertPage(w, r, sess, text, &c, "Not saved: the gateway wouldn't start with these settings.")
		case f.Get("action") == "check":
			msg := "The gateway would start with these settings. Not saved yet."
			if !c.OK() {
				msg = "The gateway wouldn't start with these settings."
			}
			s.expertPage(w, r, sess, text, &c, msg)
		default:
			s.log.Info("gateway settings file saved", "warnings", len(c.Warnings))
			msg := "Saved. " + s.gatewayRestarts()
			if len(c.Warnings) > 0 {
				msg += " It ignores these settings:"
			}
			saved(msg, &platform.Result{Warnings: c.Warnings})
		}
		return probs, true

	case "gatewayini/restore":
		if err := s.plat.RestoreGatewayConfig(ctx); err != nil {
			return fail(id, err)
		}
		s.log.Info("gateway settings file restored")
		saved("The previous settings file is back. "+s.gatewayRestarts(), &platform.Result{})
		return probs, true

	case "hosts/check", "hosts/save":
		text := strings.ReplaceAll(f.Get("hosts"), "\r\n", "\n")
		tidy, errs := platform.TidyHosts(text)
		if len(errs) > 0 {
			msg := "Not saved: some lines need fixing."
			if f.Get("action") == "check" {
				msg = "Some lines need fixing."
			}
			s.hostsPage(w, r, sess, text, &platform.ConfigCheck{Errors: errs}, msg)
			return probs, true
		}
		run := s.plat.SaveOverrideHosts
		if f.Get("action") == "check" {
			run = s.plat.CheckOverrideHosts
		}
		c, err := run(ctx, tidy)
		switch {
		case errors.Is(err, platform.ErrUnsupported):
			return fail(id, err)
		case err != nil:
			s.hostsPage(w, r, sess, text, nil, "That didn't work: "+err.Error())
		case !c.OK() && f.Get("action") == "save":
			s.hostsPage(w, r, sess, text, &c, "Not saved: the gateway wouldn't start with this list.")
		case !c.OK():
			s.hostsPage(w, r, sess, text, &c, "The gateway wouldn't start with this list.")
		case f.Get("action") == "check":
			s.hostsPage(w, r, sess, tidy, &c, "This list is fine. Not saved yet.")
		default:
			s.log.Info("own reflector list saved")
			saved("Saved. "+s.gatewayRestarts(), &platform.Result{Warnings: c.Warnings})
		}
		return probs, true

	case "hosts/restore":
		c, err := s.plat.RestoreOverrideHosts(ctx)
		if err != nil {
			return fail(id, err)
		}
		if !c.OK() {
			probs.Errors[id] = "Not changed: the gateway wouldn't start with the previous list: " + strings.Join(c.Errors, "; ")
			return probs, false
		}
		s.log.Info("own reflector list restored")
		saved("The previous list is back. "+s.gatewayRestarts(), &platform.Result{})
		return probs, true

	case "screen/save":
		sc := platform.StatusScreen{Kind: f.Get("screen"), Rotate: f.Get("rotate") != ""}
		msg := "Saved. The screen is starting. If it stays blank or looks wrong, try the other kind."
		switch sc.Kind {
		case platform.ScreenSH1106, platform.ScreenSSD1306:
		case platform.ScreenNone:
			msg = "Saved. The screen is off."
		case platform.ScreenOther:
			saved("Nothing changed: the screen is still as set in its settings file.", &platform.Result{})
			return probs, true
		default:
			probs.Errors[id] = "Choose a screen."
			return probs, false
		}
		if err := s.plat.SetStatusScreen(ctx, sc); err != nil {
			return fail(id, err)
		}
		s.log.Info("status screen saved", "screen", sc.Kind)
		saved(msg, &platform.Result{})
		return probs, true

	case "sysinfo/shutdown":
		if err := s.plat.Shutdown(ctx); err != nil {
			return fail(id, err)
		}
		s.log.Info("shutting down")
		s.render(w, r, http.StatusOK, "message", &page{
			Title: "Shutting down", CSRF: sess.CSRF,
			Message: "The hotspot is shutting down. Wait until its green light stops flashing before removing the power.",
		})
		return probs, true
	}
	http.Error(w, "Unknown action", http.StatusBadRequest)
	return probs, true
}

// expertPage shows the Expert page with text being edited, its check (nil
// if none) and msg, keeping what was typed.
func (s *Server) expertPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, text string, c *platform.ConfigCheck, msg string) {
	s.editedPage(w, r, sess, "gatewayini", c, msg, func(p *panelData) { p.Expert.Text, p.ExpertCheck = text, c })
}

// hostsPage does the same for the owner's own reflector list.
func (s *Server) hostsPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, text string, c *platform.ConfigCheck, msg string) {
	s.editedPage(w, r, sess, "hosts", c, msg, func(p *panelData) { p.Hosts.Text, p.HostsCheck = text, c })
}

// editedPage shows the Expert page with msg in section, after set has put
// in what's being edited.
func (s *Server) editedPage(w http.ResponseWriter, r *http.Request, sess *auth.Session, section string, c *platform.ConfigCheck, msg string, set func(*panelData)) {
	ctx := r.Context()
	ap, _ := findAdminPage("expert")
	d, err := s.currentDraft(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.newAdminPage(ctx, sess, ap, d, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	set(&p.Panels)
	var res *platform.Result
	status := http.StatusOK
	if c != nil && c.OK() {
		res = &platform.Result{Warnings: c.Warnings}
	} else {
		status = http.StatusUnprocessableEntity
	}
	p.Notice = &notice{Section: section, Message: msg, Result: res}
	s.render(w, r, status, "admin", p)
}

// gatewayRestarts says what happens to the gateway after its settings file
// changed: it restarts, unless the hotspot has to first.
func (s *Server) gatewayRestarts() string {
	if s.plat.RestartPending() {
		return "The gateway uses the new settings after the hotspot restarts."
	}
	return "The gateway is restarting."
}

// restarting shows that the hotspot is restarting; the page reloads the
// admin pages until they answer again.
func (s *Server) restarting(w http.ResponseWriter, r *http.Request, sess *auth.Session, what string) {
	s.render(w, r, http.StatusOK, "message", &page{
		Title: what, CSRF: sess.CSRF, Refresh: 20, RefreshURL: "/admin/system",
		Message: what + ": this takes about a minute. This page reloads by itself; if it doesn't, open it again.",
	})
}

// updateResult says what an automatic update run's RESULT means.
func updateResult(r string) string {
	switch r {
	case "current":
		return "up to date"
	case "available":
		return "an update is available"
	case "installed":
		return "a new system version was installed"
	case "updated":
		return "M17 packages were updated"
	case "busy":
		return "postponed: the gateway was busy"
	case "failed":
		return "failed"
	case "skipped":
		return "skipped"
	}
	return r
}

// formatUptime is a duration as days, hours and minutes.
func formatUptime(d time.Duration) string {
	d = d.Truncate(time.Minute)
	days := int(d.Hours()) / 24
	h := int(d.Hours()) % 24
	m := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%d d %d h", days, h)
	case h > 0:
		return fmt.Sprintf("%d h %d min", h, m)
	}
	return fmt.Sprintf("%d min", m)
}

// formatBytes is a size in MB or GB.
func formatBytes(n uint64) string {
	if n >= 10<<30 {
		return fmt.Sprintf("%.0f GB", float64(n)/(1<<30))
	}
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
}

var logTitles = map[string]string{
	"events":  "Events",
	"gateway": "Gateway",
	"system":  "System",
	"web":     "Web pages",
}

var logHelps = map[string]string{
	"events":  "Updates, rollbacks, health checks, setup changes: the hotspot's own diary, kept across restarts.",
	"gateway": "m17-gateway's log since it last started.",
	"system":  "Everything the system logs, since the last restart.",
	"web":     "These pages' own log since they last started.",
}

// packagesResult sums up an "Update now" of the M17 packages from its
// output (m17os-autoupdate --packages).
func packagesResult(j platform.JobStatus) string {
	for _, l := range j.Log {
		switch {
		case strings.HasPrefix(l, "updated packages: "):
			return "Updated: " + strings.TrimPrefix(l, "updated packages: ")
		case strings.Contains(l, "up to date"):
			return "The M17 software is up to date."
		case strings.Contains(l, "gateway stayed busy"):
			return "Not updated: the gateway stayed busy. Try again when nobody is transmitting."
		}
	}
	return "Done."
}
