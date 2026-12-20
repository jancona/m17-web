package web

import (
	"strings"
	"time"

	"github.com/jancona/m17-web/internal/platform"
)

// updatesView is what the Software card shows, worked out from the update
// jobs: "check" (OS and packages; m17os-autoupdate --check), "os-check"
// (OS only: images whose admin helper has no "check" job), "os-install"
// and "packages".
type updatesView struct {
	// Busy is the job running ("" if none) and its log
	Busy    string // "check", "os-install" or "packages"
	BusyLog []string

	// From the latest check, unless something installed since makes it
	// stale. Checked is false when there's no current check result.
	Checked           bool
	OSAvailable       string // the version available ("" if none)
	PackagesAvailable string // "m17-gateway 0.10.1, ..." ("" if none)
	// PackagesUnknown: the check said nothing about packages (OS-only
	// check), so Update packages is offered anyway
	PackagesUnknown bool
	CheckError      string
	CheckLog        []string

	// Results of the last installs, when newer than the check
	InstallFailed  bool
	InstallLog     []string
	PackagesResult string // packagesResult's summary ("" if none)
	PackagesFailed bool
	PackagesLog    []string
}

// UpToDate reports whether the check found nothing to install.
func (v updatesView) UpToDate() bool {
	return v.Checked && v.CheckError == "" && v.OSAvailable == "" && v.PackagesAvailable == "" && !v.PackagesUnknown
}

// buildUpdatesView works out the card from the jobs' statuses.
func buildUpdatesView(check, osCheck, install, packages platform.JobStatus) updatesView {
	var v updatesView
	for _, j := range []struct {
		name string
		s    platform.JobStatus
	}{{"check", check}, {"check", osCheck}, {"os-install", install}, {"packages", packages}} {
		if j.s.Running() {
			v.Busy, v.BusyLog = j.name, j.s.Log
			return v
		}
	}

	// The latest check: the combined one, or an OS-only one from an older
	// helper
	c, osOnly := check, false
	if osCheck.State != "" && osCheck.Started > check.Started {
		c, osOnly = osCheck, true
	}
	if c.State != "" {
		v.Checked = true
		v.CheckLog = c.Log
		switch {
		case c.State == "failed":
			v.CheckError = "The check didn't work. Is the hotspot online?"
		case osOnly:
			v.OSAvailable = updateAvailable(c)
			if c.Exit != 0 {
				v.OSAvailable = ""
			}
			v.PackagesUnknown = true
		default:
			for _, l := range c.Log {
				k, val, _ := strings.Cut(l, "=")
				switch k {
				case "OS_AVAILABLE":
					v.OSAvailable = val
				case "PACKAGES_AVAILABLE":
					v.PackagesAvailable = val
				case "OS_ERROR", "PACKAGES_ERROR":
					v.CheckError = "Part of the check didn't work: " + val
				}
			}
		}
	}

	// Installs since the check settle what it found
	if install.State != "" && install.Started >= c.Started {
		v.OSAvailable = ""
		if install.State == "failed" {
			v.InstallFailed, v.InstallLog = true, install.Log
		}
	}
	if packages.State != "" && packages.Started >= c.Started {
		v.PackagesAvailable, v.PackagesUnknown = "", false
		v.PackagesResult = packagesResult(packages)
		v.PackagesFailed = packages.State == "failed"
		v.PackagesLog = packages.Log
	}
	return v
}

// hostfilesView is what the Hostfiles card shows.
type hostfilesView struct {
	platform.HostList
	Busy bool // it's being updated now
	// Result is how the last Update now went ("" if none lately), from
	// hostsResult
	Result string
	Failed bool
	Log    []string // of the job, running or done
}

// hostsResultShown is how long the result of Update now stays on the card.
// The nightly update doesn't change it, so it would soon be out of date.
const hostsResultShown = time.Hour

// buildHostfilesView works out the card from the list and the "hostfile"
// job's status.
func buildHostfilesView(list platform.HostList, job platform.JobStatus, now time.Time) hostfilesView {
	v := hostfilesView{HostList: list}
	switch {
	case job.Running():
		v.Busy, v.Log = true, job.Log
	case job.State != "" && now.Sub(time.Unix(job.Started, 0)) < hostsResultShown:
		v.Result, v.Failed = hostsResult(job)
		v.Log = job.Log
	}
	return v
}

// hostsResult sums up an update of the list from its output (m17os-hostfile
// --web), and whether something went wrong.
func hostsResult(j platform.JobStatus) (result string, failed bool) {
	kv := map[string]string{}
	for _, l := range j.Log {
		if k, v, ok := strings.Cut(l, "="); ok {
			kv[k] = v
		}
	}
	switch {
	case j.State == "failed" || kv["HOSTFILE"] == "failed":
		return "The reflector list wasn't updated, so the hotspot keeps the one it has. Is the hotspot online?", true
	case kv["HOSTFILE"] == "unchanged":
		result = "The reflector list is already up to date."
	case kv["HOSTFILE"] == "updated":
		result = "The reflector list is updated."
	default:
		return "The reflector list update didn't say how it went.", true
	}
	switch kv["GATEWAY"] {
	case "restarted":
		result += " The gateway restarted to use it."
	case "busy":
		result += " The gateway stayed busy, so it wasn't restarted: it uses the new list after its next restart, tonight if it's idle then."
	case "stopped":
		result += " The gateway isn't running; it uses the new list when it starts."
	case "reboot":
		result += " The gateway uses the new list after you restart the hotspot."
	case "failed":
		return result + " But the gateway didn't restart: see the System page.", true
	}
	return result, false
}
