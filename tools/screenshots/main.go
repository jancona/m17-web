// Command screenshots takes the screenshots in Cygnet's documentation
// (docs/assets/screenshots in jancona/cygnet17) from a simulated hotspot,
// so they can be taken again when the pages change. See README.md.
//
// It builds and starts m17-web -dev, sends it made-up activity through an
// MQTT broker of its own, goes through the setup wizard in a headless
// browser, and saves a PNG of each page in the list.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
)

func main() {
	log.SetFlags(0)
	browser := flag.String("browser", "", "Chrome, Chromium or Brave to use (default: the one chromedp finds)")
	out := flag.String("out", "screenshots", "folder to save the PNGs in")
	flag.Parse()
	if err := run(*browser, *out); err != nil {
		log.Fatal(err)
	}
}

func run(browser, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	mqttAddr, err := freeAddr()
	if err != nil {
		return err
	}
	webAddr, err := freeAddr()
	if err != nil {
		return err
	}
	broker, err := startBroker(mqttAddr)
	if err != nil {
		return err
	}
	defer broker.Close()
	stop, err := startWeb(ctx, webAddr, mqttAddr)
	if err != nil {
		return err
	}
	defer stop()
	if err := sendActivity(broker, time.Now()); err != nil {
		return err
	}

	opts := chromedp.DefaultExecAllocatorOptions[:]
	if browser != "" {
		opts = append(opts, chromedp.ExecPath(browser))
	}
	actx, acancel := chromedp.NewExecAllocator(ctx, opts...)
	defer acancel()
	bctx, bcancel := chromedp.NewContext(actx)
	defer bcancel()
	return capture(bctx, "http://"+webAddr, out)
}

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

func startBroker(addr string) (*mqtt.Server, error) {
	s := mqtt.New(&mqtt.Options{InlineClient: true, Logger: slog.New(slog.DiscardHandler)})
	if err := s.AddHook(new(auth.AllowHook), nil); err != nil {
		return nil, err
	}
	if err := s.AddListener(listeners.NewTCP(listeners.Config{ID: "tcp", Address: addr})); err != nil {
		return nil, err
	}
	return s, s.Serve()
}

// startWeb builds m17-web from the repository this tool is in and starts it
// as a simulated hotspot. It returns once the pages answer.
func startWeb(ctx context.Context, addr, mqttAddr string) (stop func(), err error) {
	dir, err := os.MkdirTemp("", "m17-web-screenshots-")
	if err != nil {
		return nil, err
	}
	bin := filepath.Join(dir, "m17-web")
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/m17-web")
	build.Dir = filepath.Join("..", "..")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("building m17-web (run this from tools/screenshots): %w", err)
	}
	cmd := exec.CommandContext(ctx, bin, "-dev", "-listen", addr, "-mqtt", mqttAddr)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	stop = func() {
		cmd.Process.Signal(os.Interrupt)
		cmd.Wait()
		os.RemoveAll(dir)
	}
	for range 50 {
		if r, err := http.Get("http://" + addr + "/dashboard/"); err == nil {
			r.Body.Close()
			return stop, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop()
	return nil, fmt.Errorf("m17-web didn't answer on %s", addr)
}

// sendActivity publishes what a gateway would have said over the last hour.
// The callsigns are made up: the FCC doesn't assign suffixes that are Q
// signals, so they can't be anyone's. Positions are city centers.
func sendActivity(b *mqtt.Server, now time.Time) error {
	type msg = map[string]any
	var err error
	send := func(topic string, retain bool, typ string, ago time.Duration, m msg) {
		m["timestamp"] = now.Add(-ago).UTC().Format("2006-01-02T15:04:05.000Z")
		p, e := json.Marshal(msg{typ: m})
		if e == nil {
			e = b.Publish("m17-gateway/"+topic, p, retain, 1)
		}
		if err == nil {
			err = e
		}
	}
	state := func(name, typ string, m msg) { send("state/"+name, true, typ, 6*time.Hour, m) }
	event := func(typ string, ago time.Duration, m msg) { send("json", false, typ, ago, m) }
	voice := func(src, dst, source string, ago time.Duration, secs, ber float64) {
		event("M17", ago, msg{"src_callsign": src, "dst_callsign": dst, "source": source, "action": "start", "traffic_type": "audio", "can": 0})
		end := msg{"source": source, "action": "end", "duration": secs}
		if source == "rf" {
			end["ber"] = ber
		}
		event("M17", ago-time.Duration(secs*float64(time.Second)), end)
	}
	sms := func(src, dst, source, text string, ago time.Duration) {
		event("M17Packet", ago, msg{"src_callsign": src, "dst_callsign": dst, "source": source, "protocol": 5, "length": len(text) + 2, "text": text, "can": 0})
	}
	at := func(src, source string, ago time.Duration, lat, lon float64) {
		event("M17GNSS", ago, msg{"src_callsign": src, "source": source, "data_source": 1, "station_type": 2, "latitude": lat, "longitude": lon})
	}

	state("status", "status", msg{"message": "m17-gateway is starting"})
	state("modem", "Modem", msg{"open": true, "protocol": 1, "description": "MMDVM_HS_Dual_Hat-v1.6.1 20261116 14.7456MHz dual ADF7021 FW by CA6JAU (M17) GitID #02e5646"})
	state("link", "link", msg{"action": "linking", "reason": "established", "reflector": "M17-M17", "module": "C", "protocol": "m17"})

	const refl = "M17-M17 C"
	at("W6QTH", "network", 58*time.Minute, 37.7749, -122.4194)
	voice("W6QTH", refl, "network", 58*time.Minute, 41.2, 0)
	voice("KD4QSO", refl, "network", 52*time.Minute, 23.6, 0)
	sms("KD4QSO", "ALL", "network", "Net starts at 8 tonight on module C", 47*time.Minute)
	voice("K1QSL", refl, "network", 36*time.Minute, 17.9, 0)
	at("K1QSL", "network", 36*time.Minute, 42.3601, -71.0589)
	sms("N0CALL", "ALL", "rf", "I'll be there. Testing the new hotspot", 31*time.Minute)
	voice("W2QRP", refl, "network", 22*time.Minute, 64.3, 0)
	at("W2QRP", "network", 21*time.Minute, 40.7128, -74.0060)
	voice("KF0QRM", refl, "network", 15*time.Minute, 12.4, 0)
	at("KF0QRM", "network", 15*time.Minute, 39.7392, -104.9903)
	sms("K1QSL", "N0CALL", "network", "Good signal here. 73", 11*time.Minute)
	voice("W2QRP", refl, "network", 7*time.Minute, 35.8, 0)
	voice("N0CALL", refl, "rf", 5*time.Minute, 18.6, 0.4)
	voice("KD4QSO", refl, "network", 3*time.Minute, 27.1, 0)
	at("KD4QSO", "network", 3*time.Minute, 33.7490, -84.3880)
	voice("N0CALL", refl, "rf", 2*time.Minute, 9.3, 0.3)
	// On the air as the screenshots are taken
	event("M17", 14*time.Second, msg{"src_callsign": "K1QSL", "dst_callsign": refl, "source": "network", "action": "start", "traffic_type": "audio", "can": 0})
	at("K1QSL", "network", 10*time.Second, 42.3601, -71.0589)
	return err
}

// stepTime is how long one step in the browser may take.
const stepTime = 10 * time.Second

// where adds the page the browser is on to a step's error.
func where(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	url, _ := chromedp.Run(ctx, chromedp.Location())
	return fmt.Errorf("at %s: %w", url, err)
}

// capture goes through the wizard once, as a new user would, and takes the
// screenshots on the way and afterwards.
func capture(ctx context.Context, base, out string) error {
	// The first error stops everything after it
	var err error
	do := func(steps ...chromedp.Action[chromedp.Void]) {
		if err == nil {
			sctx, cancel := context.WithTimeout(ctx, stepTime)
			defer cancel()
			err = where(ctx, chromedp.Do(sctx, steps...))
		}
	}
	click := func(button string) { // and wait for the page it leads to
		if err == nil {
			sctx, cancel := context.WithTimeout(ctx, stepTime)
			defer cancel()
			_, e := chromedp.RunResponse(sctx, chromedp.Click(button))
			err = where(ctx, e)
		}
	}
	next := func() { click("main form .actions button[type=submit]") }
	shot := func(name string) {
		do(chromedp.Sleep(500 * time.Millisecond))
		if err != nil {
			return
		}
		var b []byte
		if b, err = chromedp.Run(ctx, chromedp.CaptureScreenshot()); err == nil {
			p := filepath.Join(out, name+".png")
			log.Print("saved ", p)
			err = os.WriteFile(p, b, 0o644)
		}
	}

	// The first action starts the browser, which lives as long as its
	// context, so it can't have a step's time limit
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(390, 844, chromedp.EmulateScale(2))); err != nil {
		return err
	}
	// A fixed time zone and light mode, whatever this computer uses
	if _, err := chromedp.Call(ctx, emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "America/New_York"}); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "light"}},
	}); err != nil {
		return err
	}

	// Phone: the wizard, then the dashboard
	pw := rand.Text()
	do(chromedp.Navigate(base+"/setup/"), chromedp.SendKeys("#password", pw), chromedp.SendKeys("#confirm", pw))
	next()
	do(chromedp.Click("input[name=wifi_ssid][value=HomeNetwork]"), chromedp.SendKeys("#wifi_password", rand.Text()))
	next()
	do(chromedp.SetValue("#callsign", "N0CALL"), chromedp.SetValue("#timezone", "America/New_York"))
	next()
	shot("wizard-hat")
	next()
	click("button[value=continue]") // not flashing the firmware
	do(chromedp.Click("#duplex"),
		chromedp.SetValue("#rx_mhz", "433.500"), chromedp.SetValue("#tx_mhz", "438.500"))
	next()
	next() // reflector
	next() // updates
	next() // SSH
	next() // review: apply
	do(chromedp.Navigate(base + "/dashboard/"))
	shot("dashboard-phone")

	// Desktop
	do(chromedp.EmulateViewport(1200, 860, chromedp.EmulateScale(2)), chromedp.Navigate(base+"/dashboard/"),
		chromedp.Sleep(3*time.Second)) // the map's tiles
	shot("dashboard")
	do(chromedp.EmulateViewport(1000, 1190, chromedp.EmulateScale(2)), chromedp.Navigate(base+"/admin/updates"))
	shot("updates")
	return err
}
