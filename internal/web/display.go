package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// displayPrefs are how a viewer wants the pages shown. They come from the
// Display settings page and are kept in a cookie, so each browser has its
// own and nobody needs to log in. "Automatic" times follow the browser's
// language.
type displayPrefs struct {
	Theme string // "auto" (follow the device), "light" or "dark"
	Clock string // "auto" (follow the browser's language), "12" or "24"
	Units string // "both", "metric" or "us"
	Days  int    // show messages and map pins this many days old; 0 for all
	Rows  int    // the dashboard list's page size
	// From the browser's language
	langHour12   bool
	langDayFirst bool
}

const displayCookie = "m17display"

var defaultDisplay = displayPrefs{Theme: "auto", Clock: "auto", Units: "both", Days: 30, Rows: 50}

// displayOption is a choice on the Display settings page.
type displayOption struct{ Value, Label string }

// The choices. The first value of each is not the default: see
// defaultDisplay.
var (
	themeOptions = []displayOption{{"auto", "Automatic (follow this device)"}, {"light", "Light"}, {"dark", "Dark"}}
	unitOptions  = []displayOption{{"both", "Both"}, {"metric", "Metric"}, {"us", "US"}}
	daysOptions  = []displayOption{{"1", "The last day"}, {"7", "The last 7 days"}, {"30", "The last 30 days"}, {"0", "Everything the hotspot keeps"}}
	rowsOptions  = []displayOption{{"25", "25"}, {"50", "50"}, {"100", "100"}, {"200", "200"}}
)

// displayView is what the Display settings page shows.
type displayView struct {
	Themes, Clocks, Units, Days, Rows []displayOption
	Saved                             bool
}

// choose returns v if it's one of the options, else def.
func choose(v string, opts []displayOption, def string) string {
	if slices.ContainsFunc(opts, func(o displayOption) bool { return o.Value == v }) {
		return v
	}
	return def
}

// parseDisplay reads the prefs from form or cookie values; anything
// missing or unknown is the default.
func parseDisplay(q url.Values) displayPrefs {
	d := defaultDisplay
	d.Theme = choose(q.Get("theme"), themeOptions, d.Theme)
	if c := q.Get("clock"); c == "12" || c == "24" {
		d.Clock = c
	}
	d.Units = choose(q.Get("units"), unitOptions, d.Units)
	d.Days, _ = strconv.Atoi(choose(q.Get("days"), daysOptions, strconv.Itoa(d.Days)))
	d.Rows, _ = strconv.Atoi(choose(q.Get("rows"), rowsOptions, strconv.Itoa(d.Rows)))
	return d
}

func (d displayPrefs) encode() string {
	return url.Values{"theme": {d.Theme}, "clock": {d.Clock}, "units": {d.Units},
		"days": {strconv.Itoa(d.Days)}, "rows": {strconv.Itoa(d.Rows)}}.Encode()
}

// readDisplay is the request's display prefs.
func readDisplay(r *http.Request) displayPrefs {
	d := defaultDisplay
	if c, err := r.Cookie(displayCookie); err == nil {
		if q, err := url.ParseQuery(c.Value); err == nil {
			d = parseDisplay(q)
		}
	}
	d.langHour12, d.langDayFirst = languageFormat(r.Header.Get("Accept-Language"))
	return d
}

// hour12 are the regions that write times with AM and PM (the larger ones
// of those that Unicode's CLDR lists, as browsers do).
var hour12 = []string{"US", "CA", "AU", "NZ", "IN", "PK", "BD", "PH", "MY", "SG", "HK", "TW", "KR",
	"EG", "SA", "AE", "JO", "KW", "CO", "MX", "PR", "VE", "DO", "AR", "CL", "PE", "GR", "AL"}

// languageFormat is how the first language of an Accept-Language header
// writes times and dates: with AM and PM, and with the day before the
// month. No language, or plain English, counts as US English. The pages
// are in English, so the month is always its English name.
func languageFormat(accept string) (ampm, dayFirst bool) {
	tag, _, _ := strings.Cut(accept, ",")
	tag, _, _ = strings.Cut(tag, ";")
	parts := strings.Split(strings.TrimSpace(tag), "-")
	lang, region := strings.ToLower(parts[0]), ""
	for _, p := range parts[1:] {
		if len(p) == 2 {
			region = strings.ToUpper(p)
		}
	}
	if lang == "" || lang == "*" {
		lang = "en"
	}
	if region == "" {
		// Languages whose usual region uses AM and PM
		switch lang {
		case "en":
			region = "US"
		case "ko":
			region = "KR"
		case "hi":
			region = "IN"
		case "ar":
			region = "EG"
		case "el":
			region = "GR"
		}
	}
	ampm = slices.Contains(hour12, region)
	if region == "CA" && lang == "fr" {
		ampm = false
	}
	switch lang {
	case "en":
		dayFirst = region != "US" && region != "CA" && region != "PH" && region != "PR"
	case "ja", "ko", "zh", "hu", "lt", "mn", "eu", "sq":
		dayFirst = false
	default:
		dayFirst = true
	}
	return ampm, dayFirst
}

// Hour12 reports whether times are shown with AM and PM.
func (d displayPrefs) Hour12() bool {
	switch d.Clock {
	case "12":
		return true
	case "24":
		return false
	}
	return d.langHour12
}

// Time is a time of day, to the minute.
func (d displayPrefs) Time(t time.Time) string {
	if d.Hour12() {
		return t.Local().Format("3:04 PM")
	}
	return t.Local().Format("15:04")
}

// Hour is an hour of the day, 0 to 23.
func (d displayPrefs) Hour(h int) string {
	return d.Time(time.Date(2026, 1, 1, h, 0, 0, 0, time.Local))
}

// DateTime is a date and time, to the minute, in the hotspot's time zone.
// The year is shown only when the date is long ago enough to need it.
func (d displayPrefs) DateTime(t time.Time) string {
	layout := "Jan 2"
	if d.langDayFirst {
		layout = "2 Jan"
	}
	if time.Since(t) > 300*24*time.Hour {
		if d.langDayFirst {
			layout += " 2006"
		} else {
			layout += ", 2006"
		}
	}
	return t.Local().Format(layout) + " " + d.Time(t)
}

// When is the time alone, with seconds, for today, else the date and time.
// "" for no time.
func (d displayPrefs) When(t time.Time) string {
	return d.when(t, time.Now())
}

func (d displayPrefs) when(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t, now = t.Local(), now.Local()
	if t.Year() != now.Year() || t.YearDay() != now.YearDay() {
		return d.DateTime(t)
	}
	if d.Hour12() {
		return t.Format("3:04:05 PM")
	}
	return t.Format("15:04:05")
}

// units picks the metric or US form of a quantity, or both.
func (d displayPrefs) units(metric, us string) string {
	switch d.Units {
	case "metric":
		return metric
	case "us":
		return us
	}
	return metric + " (" + us + ")"
}

// Altitude is an altitude in meters ("" for none).
func (d displayPrefs) Altitude(m *float64) string {
	if m == nil {
		return ""
	}
	return d.units(fmt.Sprintf("%.0f m", *m), fmt.Sprintf("%.0f ft", *m*3.28084))
}

// Speed is a speed in km/h, and the heading if there is one.
func (d displayPrefs) Speed(kmh *float64, bearing *int) string {
	if kmh == nil {
		return ""
	}
	if *kmh == 0 {
		return "stopped"
	}
	s := d.units(fmt.Sprintf("%.0f km/h", *kmh), fmt.Sprintf("%.0f mph", *kmh*0.621371))
	if bearing != nil {
		s += fmt.Sprintf(" heading %d°", *bearing)
	}
	return s
}

// Temp is a temperature in °C.
func (d displayPrefs) Temp(c float64) string {
	return d.units(fmt.Sprintf("%.0f °C", c), fmt.Sprintf("%.0f °F", c*9/5+32))
}

// Since is the time from which messages and map pins are shown (zero for
// all of them).
func (d displayPrefs) Since() time.Time {
	if d.Days == 0 {
		return time.Time{}
	}
	return time.Now().Add(-time.Duration(d.Days) * 24 * time.Hour)
}

// Period says how far back messages and map pins are shown: " in the last
// 30 days", or "" for all of them.
func (d displayPrefs) Period() string {
	switch d.Days {
	case 0:
		return ""
	case 1:
		return " in the last day"
	}
	return fmt.Sprintf(" in the last %d days", d.Days)
}

type displayKey struct{}

// displayFrom is the display prefs of the request ctx belongs to.
func displayFrom(ctx context.Context) displayPrefs {
	if d, ok := ctx.Value(displayKey{}).(displayPrefs); ok {
		return d
	}
	return defaultDisplay
}

// displayPage is the Display settings page. Like the dashboard it needs no
// login: it changes only what this browser shows.
func (s *Server) displayPage(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.Get(w, r)
	d := displayFrom(r.Context())
	auto := d
	auto.Clock = "auto"
	now := time.Now()
	v := &displayView{Themes: themeOptions, Units: unitOptions, Days: daysOptions, Rows: rowsOptions, Saved: r.URL.Query().Has("saved"),
		Clocks: []displayOption{
			{"auto", "Automatic (" + auto.Time(now) + ", from this browser's language)"},
			{"12", "12-hour (" + now.Format("3:04 PM") + ")"},
			{"24", "24-hour (" + now.Format("15:04") + ")"},
		}}
	s.render(w, r, http.StatusOK, "display", &page{Title: "Display settings", Public: true, Display: v, LoggedIn: sess.LoggedIn, CSRF: sess.CSRF})
}

// saveDisplay keeps the settings in the browser's cookie. It changes
// nothing on the hotspot, so it has no CSRF token to expire.
func (s *Server) saveDisplay(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "That form couldn't be read.", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: displayCookie, Value: parseDisplay(r.PostForm).encode(), Path: "/",
		MaxAge: 365 * 24 * 3600, SameSite: http.SameSiteLaxMode, HttpOnly: true})
	http.Redirect(w, r, "/dashboard/display?saved", http.StatusSeeOther)
}
