package web

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jancona/m17-web/internal/activity"
)

func TestLanguageFormat(t *testing.T) {
	for accept, want := range map[string][2]bool{ // AM and PM, day first
		"":                        {true, false},
		"en-US,en;q=0.9":          {true, false},
		"en":                      {true, false},
		"en-GB,en;q=0.8":          {false, true},
		"en-AU":                   {true, true},
		"de-DE,de;q=0.9,en;q=0.8": {false, true},
		"en-ZA":                   {false, true},
		"es-AR":                   {true, true},
		"fr-CA":                   {false, true},
		"ja":                      {false, false},
		"zh-Hans-CN":              {false, false},
		"*":                       {true, false},
	} {
		if ampm, day := languageFormat(accept); ampm != want[0] || day != want[1] {
			t.Errorf("languageFormat(%q) = %v, %v, want %v", accept, ampm, day, want)
		}
	}
}

func TestDisplayTimesAndUnits(t *testing.T) {
	now := time.Now()
	noon := time.Date(now.Year(), now.Month(), now.Day(), 15, 4, 5, 0, time.Local)
	old := noon.AddDate(0, 0, -16)
	us := displayPrefs{Clock: "auto", langHour12: true}
	uk := displayPrefs{Clock: "auto", langDayFirst: true, Units: "metric"}
	for _, c := range []struct{ got, want string }{
		{us.when(noon, noon), "3:04:05 PM"},
		{uk.when(noon, noon), "15:04:05"},
		{us.when(old, noon), old.Format("Jan 2") + " 3:04 PM"},
		{uk.when(old, noon), old.Format("2 Jan") + " 15:04"},
		{us.when(noon.AddDate(-2, 0, 0), noon), noon.AddDate(-2, 0, 0).Format("Jan 2, 2006") + " 3:04 PM"},
		{us.when(time.Time{}, noon), ""},
		{displayPrefs{Clock: "24", langHour12: true}.Hour(3), "03:00"},
		{displayPrefs{Clock: "12"}.Hour(0), "12:00 AM"},
		{us.Altitude(ptr(100.0)), "100 m (328 ft)"},
		{uk.Altitude(ptr(100.0)), "100 m"},
		{displayPrefs{Units: "us"}.Speed(ptr(100.0), ptr(90)), "62 mph heading 90°"},
		{uk.Speed(ptr(0.0), ptr(90)), "stopped"},
		{displayPrefs{Units: "us"}.Temp(50), "122 °F"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	if d := parseDisplay(url.Values{"theme": {`"><x`}, "rows": {"9999"}, "days": {"-1"}, "clock": {"x"}}); d != defaultDisplay {
		t.Errorf("bad values: %+v", d)
	}
}

// TestDisplaySettings: saved in the cookie, without logging in, and used
// by the dashboard, the messages and the map.
func TestDisplaySettings(t *testing.T) {
	act := activity.New("", 0)
	old := time.Now().UTC().AddDate(0, 0, -10).Format(time.RFC3339)
	for _, m := range []string{
		`{"M17Packet":{"timestamp":"` + old + `","source":"rf","src_callsign":"N1ADJ","dst_callsign":"ALL","protocol":5,"text":"ten days old"}}`,
		`{"M17GNSS":{"timestamp":"` + old + `","source":"rf","src_callsign":"N1ADJ","latitude":42,"longitude":-71,"altitude":100}}`,
	} {
		if err := act.Handle([]byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	ts := activityServer(t, act)
	if code, body := fetch(t, ts.URL+"/dashboard/display"); code != 200 || !strings.Contains(body, `<option value="30" selected>`) || strings.Contains(body, "data-theme") {
		t.Errorf("display page: %d\n%s", code, body)
	}
	if _, body := fetch(t, ts.URL+"/dashboard/"); !strings.Contains(body, `href="/dashboard/display"`) {
		t.Error("the dashboard doesn't link to the display settings")
	}
	_, pins := fetch(t, ts.URL+"/dashboard/positions.json")
	if !strings.Contains(pins, `"callsign":"N1ADJ"`) || !strings.Contains(pins, `"altitude_text":"100 m (328 ft)"`) || !strings.Contains(pins, `"latitude":42`) {
		t.Errorf("positions: %s", pins)
	}

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.PostForm(ts.URL+"/dashboard/display", url.Values{"theme": {"dark"}, "clock": {"24"}, "units": {"us"}, "days": {"7"}, "rows": {"25"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("saving: %d", resp.StatusCode)
	}
	get := func(path string) string {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		for _, c := range resp.Cookies() {
			req.AddCookie(c)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return string(b)
	}
	if body := get("/dashboard/display?saved"); !strings.Contains(body, `data-theme="dark"`) || !strings.Contains(body, `<option value="7" selected>`) || !strings.Contains(body, "Saved.") {
		t.Errorf("saved display page:\n%s", body)
	}
	if body := get("/dashboard/messages"); strings.Contains(body, "ten days old") || !strings.Contains(body, "in the last 7 days") {
		t.Error("the messages page shows a message older than 7 days")
	}
	if body := get("/dashboard/positions.json"); strings.TrimSpace(body) != "[]" {
		t.Errorf("positions older than 7 days: %s", body)
	}
}

// TestPaging: pages after the first are of the list as it was, so new
// traffic doesn't move their rows.
func TestPaging(t *testing.T) {
	start := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	var es []activity.Entry // newest first
	for i := 60; i > 0; i-- {
		es = append(es, activity.Entry{Kind: "voice", Src: fmt.Sprint("S", i), Source: "rf", Time: start.Add(time.Duration(i) * time.Minute), Duration: ptr(5.0)})
	}
	p := defaultPrefs
	list, pg := p.page(es, 25, nil)
	if len(list) != 25 || list[0].Src != "S60" || pg.Page != 1 || pg.Pages != 3 || pg.Newer != "" {
		t.Fatalf("page 1: %d rows, %+v", len(list), pg)
	}
	older, err := url.ParseQuery(strings.TrimPrefix(pg.Older, "?"))
	if err != nil {
		t.Fatal(err)
	}
	// Someone is heard before the link is followed
	es = append([]activity.Entry{{Kind: "voice", Src: "NEW", Source: "rf", Time: start.Add(2 * time.Hour), Duration: ptr(5.0)}}, es...)
	list, pg = p.page(es, 25, older)
	if list[0].Src != "S35" || list[24].Src != "S11" || pg.Page != 2 || pg.Newer != "?"+p.Query() {
		t.Errorf("page 2: %s to %s, %+v", list[0].Src, list[24].Src, pg)
	}
	older, _ = url.ParseQuery(strings.TrimPrefix(pg.Older, "?"))
	list, pg = p.page(es, 25, older)
	if len(list) != 10 || list[9].Src != "S1" || pg.Older != "" || !strings.Contains(pg.Newer, "page=2") {
		t.Errorf("page 3: %d rows, %+v", len(list), pg)
	}
	older.Set("page", "99")
	if _, pg = p.page(es, 25, older); pg.Page != 3 {
		t.Errorf("past the end: %+v", pg)
	}
	if list, pg = p.page(nil, 25, url.Values{"page": {"2"}, "at": {"1"}}); len(list) != 0 || pg.Page != 1 {
		t.Errorf("nothing heard: %+v", pg)
	}
	if list, _ = p.page(es, 25, url.Values{"page": {"-3"}, "at": {"x"}}); list[0].Src != "NEW" {
		t.Errorf("a bad page isn't the first: %s", list[0].Src)
	}
}

// TestPagingClock: an entry from before the clock was set, earlier than
// those below it, doesn't make the next page skip any.
func TestPagingClock(t *testing.T) {
	start := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	es := []activity.Entry{{Kind: "voice", Src: "BOOT", Time: start}}
	for i := 30; i > 0; i-- {
		es = append(es, activity.Entry{Kind: "voice", Src: fmt.Sprint("S", i), Time: start.Add(time.Duration(i) * time.Minute)})
	}
	_, pg := defaultPrefs.page(es, 25, nil)
	q, _ := url.ParseQuery(strings.TrimPrefix(pg.Older, "?"))
	if list, pg := defaultPrefs.page(es, 25, q); pg.Page != 2 || len(list) != 6 || list[0].Src != "S6" {
		t.Errorf("page 2: %d rows, %+v", len(list), pg)
	}
}

// TestClearHistory: only after logging in.
func TestClearHistory(t *testing.T) {
	act := activity.New("", 0)
	if err := act.Handle([]byte(`{"M17Packet":{"timestamp":"2026-11-25T10:00:00Z","source":"rf","src_callsign":"N1ADJ","dst_callsign":"ALL","protocol":5,"text":"hi"}}`)); err != nil {
		t.Fatal(err)
	}
	ts := activityServer(t, act)
	resp, err := http.PostForm(ts.URL+"/admin/system/history", url.Values{"action": {"clear"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || len(act.Messages(time.Time{})) != 1 {
		t.Errorf("without logging in: %d", resp.StatusCode)
	}
}
