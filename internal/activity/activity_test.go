package activity

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// replay feeds a file of messages, one per line, to the log.
func replay(t *testing.T, l *Log, file string) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if err := l.Handle(sc.Bytes()); err != nil {
			t.Fatalf("%s: %v", sc.Text(), err)
		}
	}
}

// TestGatewaySession replays m17-gateway's sample session (a copy of its
// cmd/m17-gateway/testdata/mqtt/session.jsonl).
func TestGatewaySession(t *testing.T) {
	l := New("", 0)
	replay(t, l, "testdata/session.jsonl")
	st, entries := l.Snapshot()

	if st.Gateway != "m17-gateway is stopping" || st.ModemOpen == nil || *st.ModemOpen || st.Mode != "M17" {
		t.Errorf("status = %+v", st)
	}
	if st.ModemState() != "closed" || (Status{}).ModemState() != "unknown" {
		t.Errorf("ModemState = %q", st.ModemState())
	}
	if st.Link == nil || st.Link.Action != "unlinked" || st.Link.Describe() != "unlinked from M17-M17 C" {
		t.Errorf("link = %+v", st.Link)
	}
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}
	// Newest first: data packet, SMS, network voice, RF voice
	data, sms, net, rf := entries[0], entries[1], entries[2], entries[3]
	if data.Kind != "packet" || data.Data != "81DEAD" || *data.Protocol != 129 || data.Text != nil || data.BER != nil {
		t.Errorf("data packet = %+v", data)
	}
	if sms.Kind != "packet" || sms.Text == nil || *sms.Text != "hi" || sms.Dst != "PARROT" || sms.Source != "rf" || sms.BER == nil || *sms.BER != 7.25 {
		t.Errorf("SMS = %+v", sms)
	}
	if net.Src != "AA5RL" || !net.LateEntry || !net.Lost || net.Active || *net.Duration != 1.6 || net.BER != nil {
		t.Errorf("network voice = %+v", net)
	}
	if rf.Src != "N1ADJ" || rf.Dst != "ALL" || rf.Lost || *rf.Duration != 6 || *rf.BER != 1.5 || *rf.CAN != 2 {
		t.Errorf("RF voice = %+v", rf)
	}
	if rf.Position == nil || rf.Position.Latitude != 43.878414 || *rf.Position.Bearing != 35 {
		t.Errorf("RF voice position = %+v", rf.Position)
	}
}

func TestVoiceInProgress(t *testing.T) {
	l := New("", 0)
	msg := func(s string) {
		if err := l.Handle([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	msg(`{"M17":{"timestamp":"2026-11-20T01:00:00.000Z","src_callsign":"N1ADJ","dst_callsign":"ALL","source":"rf","action":"start"}}`)
	_, e := l.Snapshot()
	if len(e) != 1 || !e[0].Active {
		t.Fatalf("after start: %+v", e)
	}
	// A new start without an end: the first one was lost
	msg(`{"M17":{"timestamp":"2026-11-20T01:00:05.000Z","src_callsign":"W1AW","dst_callsign":"ALL","source":"rf","action":"start"}}`)
	// An end on the other source belongs to nothing
	msg(`{"M17":{"timestamp":"2026-11-20T01:00:06.000Z","source":"network","action":"end","duration":1}}`)
	_, e = l.Snapshot()
	if len(e) != 2 || !e[0].Active || e[1].Active || !e[1].Lost {
		t.Fatalf("after second start: %+v", e)
	}
	// A position long after the transmission ended isn't attached
	msg(`{"M17GNSS":{"timestamp":"2026-11-20T01:05:00.000Z","source":"rf","src_callsign":"N1ADJ","latitude":1,"longitude":2}}`)
	// One for the transmission in progress is
	msg(`{"M17GNSS":{"timestamp":"2026-11-20T01:00:07.000Z","source":"rf","src_callsign":"W1AW","latitude":3,"longitude":4}}`)
	_, e = l.Snapshot()
	if e[1].Position != nil || e[0].Position == nil || e[0].Position.Latitude != 3 {
		t.Errorf("positions: %+v / %+v", e[0].Position, e[1].Position)
	}
}

func TestMaxAndSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lastheard.json")
	l := New(path, 3)
	for i := range 5 {
		ts := time.Date(2026, 11, 20, 1, 0, i, 0, time.UTC).Format(time.RFC3339)
		if err := l.Handle([]byte(`{"M17Packet":{"timestamp":"` + ts + `","source":"rf","src_callsign":"N1ADJ","dst_callsign":"ALL","protocol":5,"text":"x"}}`)); err != nil {
			t.Fatal(err)
		}
	}
	// One left in progress: saved, but no longer active once loaded
	if err := l.Handle([]byte(`{"M17":{"timestamp":"2026-11-20T01:00:09.000Z","src_callsign":"W1AW","dst_callsign":"ALL","source":"rf","action":"start"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := l.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi == nil {
		t.Fatal("not saved")
	}
	// Nothing changed: not written again
	os.Remove(path)
	if err := l.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("saved again without a change")
	}
	l.dirty = true
	if err := l.Save(); err != nil {
		t.Fatal(err)
	}

	l2 := New(path, 3)
	if err := l2.Load(); err != nil {
		t.Fatal(err)
	}
	_, e := l2.Snapshot()
	if len(e) != 3 || e[0].Src != "W1AW" || e[0].Active || e[2].Time.Second() != 3 {
		t.Errorf("loaded: %+v", e)
	}
	// Text messages are kept apart, so all five survive
	if m := l2.Messages(time.Time{}); len(m) != 5 || m[0].Time.Second() != 4 || m[4].Time.Second() != 0 {
		t.Errorf("loaded messages: %+v", m)
	}
	if err := New(filepath.Join(t.TempDir(), "none.json"), 0).Load(); err != nil {
		t.Errorf("missing file: %v", err)
	}
}

func TestMessages(t *testing.T) {
	l := New("", 2)
	msg := func(s string) {
		t.Helper()
		if err := l.Handle([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	msg(`{"M17Packet":{"timestamp":"2026-11-20T01:00:00Z","source":"rf","src_callsign":"N1ADJ","dst_callsign":"@ALL","protocol":5,"text":"hello"}}`)
	msg(`{"M17Packet":{"timestamp":"2026-11-20T01:00:01Z","source":"rf","src_callsign":"N1ADJ","dst_callsign":"ALL","protocol":129,"data":"81DEAD"}}`)
	for i := range MaxMessages + 5 {
		ts := time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		msg(`{"M17":{"timestamp":"` + ts + `","src_callsign":"W1AW","dst_callsign":"ALL","source":"network","action":"start"}}`)
	}
	m := l.Messages(time.Time{})
	if len(m) != 1 || *m[0].Text != "hello" || m[0].Dst != "@ALL" {
		t.Fatalf("messages after voice traffic: %+v", m)
	}
	for i := range MaxMessages + 5 {
		msg(`{"M17Packet":{"timestamp":"2026-11-20T03:00:00Z","source":"network","src_callsign":"AA5RL","dst_callsign":"N1ADJ","protocol":5,"text":"` + string(rune('a'+i%26)) + `"}}`)
	}
	if m := l.Messages(time.Time{}); len(m) != MaxMessages || m[0].Src != "AA5RL" {
		t.Errorf("got %d messages, want %d", len(m), MaxMessages)
	}

	// A log saved before messages were kept apart
	path := filepath.Join(t.TempDir(), "lastheard.json")
	os.WriteFile(path, []byte(`{"entries":[{"time":"2026-11-20T01:00:00Z","kind":"packet","src":"N1ADJ","dst":"ALL","text":"old"},{"time":"2026-11-20T01:00:01Z","kind":"voice","src":"N1ADJ","dst":"ALL"}]}`), 0o600)
	old := New(path, 0)
	if err := old.Load(); err != nil {
		t.Fatal(err)
	}
	if m := old.Messages(time.Time{}); len(m) != 1 || *m[0].Text != "old" {
		t.Errorf("messages from an old log: %+v", m)
	}
}

func TestBadMessages(t *testing.T) {
	l := New("", 0)
	if err := l.Handle([]byte(`not json`)); err == nil {
		t.Error("no error for bad JSON")
	}
	if err := l.Handle([]byte(`{"M17":"x"}`)); err == nil {
		t.Error("no error for a bad M17 object")
	}
	if err := l.Handle([]byte(`{"DMR":{"action":"start"}}`)); err != nil {
		t.Errorf("other modes should be ignored: %v", err)
	}
}

// TestGatewayRestartEndsVoice: a transmission still in progress when the
// gateway starts again (or stops) ends as lost, since that gateway will
// never report its end; the retained copy of the message, arriving again
// later, leaves a newer one alone.
func TestGatewayRestartEndsVoice(t *testing.T) {
	l := New("", 0)
	msg := func(s string) {
		t.Helper()
		if err := l.Handle([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	starting := `{"status":{"timestamp":"2026-11-28T19:17:58.000Z","message":"m17-gateway is starting"}}`
	msg(`{"M17":{"timestamp":"2026-11-28T19:11:58.000Z","src_callsign":"YITO.P7T4","dst_callsign":"UJM4SJNX/","source":"rf","action":"start"}}`)
	msg(starting)
	_, e := l.Snapshot()
	if len(e) != 1 || e[0].Active || !e[0].Lost {
		t.Fatalf("after the gateway started: %+v", e)
	}
	msg(`{"M17":{"timestamp":"2026-11-28T19:20:00.000Z","src_callsign":"N1ADJ","dst_callsign":"ALL","source":"rf","action":"start"}}`)
	msg(starting) // the retained copy, after reconnecting to the broker
	msg(`{"MMDVM":{"timestamp":"2026-11-28T19:17:58.000Z","message":"m17-gateway is starting"}}`)
	_, e = l.Snapshot()
	if len(e) != 2 || !e[0].Active {
		t.Fatalf("a newer transmission was ended: %+v", e)
	}
	msg(`{"status":{"timestamp":"2026-11-28T19:21:00.000Z","message":"m17-gateway is stopping"}}`)
	_, e = l.Snapshot()
	if e[0].Active || !e[0].Lost {
		t.Errorf("after the gateway stopped: %+v", e[0])
	}
}

func TestGatewayRunning(t *testing.T) {
	status := `{"status":{"timestamp":"2026-11-20T01:02:03.004Z","message":"m17-gateway is starting"}}`
	modem := `{"Modem":{"timestamp":"2026-11-20T01:02:03.004Z","open":true,"description":"x"}}`
	// Either order: retained messages on different topics arrive in any
	for _, order := range [][]string{{status, modem}, {modem, status}} {
		l := New("", 0)
		for _, m := range order {
			if err := l.Handle([]byte(m)); err != nil {
				t.Fatal(err)
			}
		}
		if st, _ := l.Snapshot(); st.Gateway != "running" {
			t.Errorf("Gateway = %q, want running", st.Gateway)
		}
	}
}

// TestChanged: a message wakes every watcher; nothing else does.
func TestChanged(t *testing.T) {
	l := New("", 0)
	a, b := l.Changed(), l.Changed()
	select {
	case <-a:
		t.Fatal("woken without a change")
	default:
	}
	if err := l.Handle([]byte(`{"MMDVM":{"timestamp":"2026-11-25T12:00:00Z","mode":"idle"}}`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []<-chan struct{}{a, b} {
		select {
		case <-c:
		default:
			t.Error("a watcher wasn't woken")
		}
	}
	c := l.Changed()
	l.SetBroker(true)
	select {
	case <-c:
	default:
		t.Error("the broker coming up didn't wake the watcher")
	}
}

func TestPositions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lastheard.json")
	l := New(path, 0)
	replay(t, l, "testdata/session.jsonl")
	p := l.Positions(time.Time{})
	if len(p) != 1 || p[0].Callsign != "N1ADJ" || p[0].Latitude != 43.878414 || p[0].Source != "rf" {
		t.Fatalf("positions from the session: %+v", p)
	}
	msg := func(s string) {
		t.Helper()
		if err := l.Handle([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	// A position with no transmission heard here still counts
	msg(`{"M17GNSS":{"timestamp":"2026-11-21T01:00:00Z","source":"network","src_callsign":"W1AW    ","latitude":41.7,"longitude":-72.7,"station_type":0}}`)
	// An older one for the same station doesn't replace it
	msg(`{"M17GNSS":{"timestamp":"2026-11-21T00:00:00Z","source":"network","src_callsign":"w1aw","latitude":1,"longitude":1,"station_type":0}}`)
	p = l.Positions(time.Time{})
	if len(p) != 2 || p[0].Callsign != "W1AW" || p[0].Latitude != 41.7 {
		t.Fatalf("positions: %+v", p)
	}
	if p := l.Positions(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)); len(p) != 1 || p[0].Callsign != "W1AW" {
		t.Errorf("positions since: %+v", p)
	}
	if err := l.Save(); err != nil {
		t.Fatal(err)
	}
	l2 := New(path, 0)
	if err := l2.Load(); err != nil {
		t.Fatal(err)
	}
	if p := l2.Positions(time.Time{}); len(p) != 2 {
		t.Errorf("loaded positions: %+v", p)
	}

	// No more than MaxStations
	for i := range MaxStations + 3 {
		ts := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		msg(`{"M17GNSS":{"timestamp":"` + ts + `","source":"rf","src_callsign":"T` + strconv.Itoa(i) + `","latitude":1,"longitude":1,"station_type":0}}`)
	}
	if p := l.Positions(time.Time{}); len(p) != MaxStations || p[len(p)-1].Callsign != "T3" {
		t.Errorf("got %d positions, oldest %+v", len(p), p[len(p)-1])
	}

	// A log saved before positions were kept apart
	old := filepath.Join(t.TempDir(), "old.json")
	os.WriteFile(old, []byte(`{"entries":[{"time":"2026-11-20T01:00:00Z","kind":"voice","source":"rf","src":"N1ADJ","dst":"ALL","position":{"latitude":43.8,"longitude":-70,"station_type":0}}]}`), 0o600)
	l3 := New(old, 0)
	if err := l3.Load(); err != nil {
		t.Fatal(err)
	}
	if p := l3.Positions(time.Time{}); len(p) != 1 || p[0].Callsign != "N1ADJ" || p[0].Longitude != -70 {
		t.Errorf("positions from an old log: %+v", p)
	}
}

// TestClear: everything heard goes, on disk too, but a transmission in
// progress stays and still gets its end.
func TestClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.json")
	l := New(path, 0)
	for _, m := range []string{
		`{"M17Packet":{"timestamp":"2026-11-25T10:00:00Z","source":"rf","src_callsign":"N1ADJ","dst_callsign":"ALL","protocol":5,"text":"hi"}}`,
		`{"M17GNSS":{"timestamp":"2026-11-25T10:00:01Z","source":"rf","src_callsign":"N1ADJ","latitude":42,"longitude":-71}}`,
		`{"M17":{"timestamp":"2026-11-25T10:01:00Z","src_callsign":"DK1MI","dst_callsign":"ALL","source":"network","action":"start"}}`,
	} {
		if err := l.Handle([]byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	if len(l.Messages(day)) != 1 || len(l.Messages(day.Add(24*time.Hour))) != 0 || len(l.Positions(day)) != 1 {
		t.Fatalf("before: %d messages, %d positions", len(l.Messages(day)), len(l.Positions(day)))
	}
	changed := l.Changed()
	if err := l.Clear(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Error("the watchers weren't told")
	}
	if err := l.Handle([]byte(`{"M17":{"timestamp":"2026-11-25T10:01:05Z","source":"network","action":"end","duration":5}}`)); err != nil {
		t.Fatal(err)
	}
	if _, es := l.Snapshot(); len(es) != 1 || es[0].Src != "DK1MI" || es[0].Active {
		t.Errorf("entries after: %+v", es)
	}
	l2 := New(path, 0)
	if err := l2.Load(); err != nil {
		t.Fatal(err)
	}
	if _, es := l2.Snapshot(); len(es) != 1 || len(l2.Messages(time.Time{})) != 0 || len(l2.Positions(time.Time{})) != 0 {
		t.Errorf("saved: %d entries, %d messages, %d positions", len(es), len(l2.Messages(time.Time{})), len(l2.Positions(time.Time{})))
	}
}

// TestReflector: what came through which reflector is kept, across a change
// of reflector and a restart, and not claimed for the radio or the gateway's
// own transmissions.
func TestReflector(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.json")
	l := New(path, 0)
	l.Callsign = func() string { return "N1ADJ H" }
	msg := func(s string) {
		t.Helper()
		if err := l.Handle([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	link := func(action, reason, name string) {
		msg(`{"link":{"action":"` + action + `","reason":"` + reason + `","reflector":"` + name + `","module":"C"}}`)
	}
	sms := func(source, src string) {
		msg(`{"M17Packet":{"timestamp":"2026-12-19T01:00:00Z","source":"` + source + `","src_callsign":"` + src + `","dst_callsign":"ALL","protocol":5,"text":"` + src + `"}}`)
	}
	link("linking", "startup", "M17-M17")
	sms("network", "EARLY")
	link("linking", "established", "M17-M17")
	msg(`{"M17":{"timestamp":"2026-12-19T01:00:00Z","source":"network","src_callsign":"DK1MI","dst_callsign":"ALL","action":"start"}}`)
	msg(`{"M17GNSS":{"timestamp":"2026-12-19T01:00:01Z","source":"network","src_callsign":"DK1MI","latitude":1,"longitude":2}}`)
	sms("rf", "N1ADJ")
	sms("network", "N1ADJ    H")
	sms("network", "N1ADJ")
	link("unlinked", "user", "M17-M17")
	link("linking", "established", "M17-USA")
	sms("network", "AA5RL")

	want := []string{"AA5RL:M17-USA C", "N1ADJ:M17-M17 C", "N1ADJ    H:Gateway", "N1ADJ:", "DK1MI:M17-M17 C", "EARLY:"}
	check := func(l *Log) {
		t.Helper()
		var got []string
		_, es := l.Snapshot()
		for _, e := range es {
			got = append(got, e.Src+":"+e.Via.Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("entries %q, want %q", got, want)
		}
		if p := l.positions["DK1MI"]; p == nil || p.Reflector != "M17-M17 C" {
			t.Errorf("position %+v", p)
		}
	}
	check(l)
	if err := l.Save(); err != nil {
		t.Fatal(err)
	}
	l = New(path, 0)
	if err := l.Load(); err != nil {
		t.Fatal(err)
	}
	check(l)
}
