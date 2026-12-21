# m17-web

The web UI for [Cygnet](https://cygnet17.org), an SD card image for M17 hotspots and repeaters: the dashboard, the setup wizard and the admin pages, in one Go program. It replaced rpi-dashboard (nginx and PHP) in Cygnet 2026.11.25.4. It was called m17-admin until November 2026.

<img src="https://cygnet17.org/assets/screenshots/dashboard.png" width="800" alt="The dashboard: a station on the air now, the list of everything heard, text messages, and a map of stations">

- **Dashboard** (`/`, public): who's on the air or was last heard; the reflector, radio and gateway status; one feed of everything heard, with filters; text messages; a map of stations that sent their position; and a help page. It updates live. Each browser has its own display settings (the gear): theme, 12- or 24-hour times, units, how far back messages and the map go, and rows per page.
- **Setup wizard** (`/setup/`): admin password, WiFi, callsign, radio HAT and its firmware, frequency, reflector, automatic updates and SSH, in ten short steps that work on a phone. On a new hotspot it opens by itself from Cygnet's setup access point.
- **Admin pages** (`/admin/`, behind the admin password): Station, Radio, Firmware, Status screen, Expert (the gateway's whole ini, checked by the gateway before it's saved, and the owner's own reflector list), Network, Updates, Security, System, Backup and Logs.

How to use it is in Cygnet's [quick start](https://cygnet17.org/quick-start.html) and on the hotspot's own Help page. This README is about how it works.

## Running it

```bash
go run ./cmd/m17-web -dev
```

Then open http://127.0.0.1:8090/. `-dev` simulates an unconfigured hotspot with an MMDVM_HS_Dual_Hat and a few WiFi networks, and keeps its state in a temporary directory that's removed on exit. Add `-mqtt ""` if no MQTT broker is running on `127.0.0.1:1883`; the dashboard then says live status is off.

| Flag | |
|---|---|
| `-listen` | Address to listen on (default `127.0.0.1:8090`) |
| `-state-dir` | Where it keeps its state (default `/var/lib/m17-web`) |
| `-mqtt`, `-mqtt-name` | The MQTT broker m17-gateway publishes to (default `127.0.0.1:1883`; empty for none), and the gateway's MQTT `Name` (default `m17-gateway`) |
| `-dev`, `-debug` | Simulated hotspot; log every request |
| `-hash-password` | Read a password on stdin and print its hash for the admin password file |
| `-backup-create`, `-backup-check`, `-backup-restore`, `-keep-identity` | Make, check or restore a settings backup from the command line (Cygnet uses these at boot) |

## How it fits together

- **Behind nginx.** m17-web listens on `127.0.0.1:8090`, and Cygnet's nginx sends it every page. The old rpi-dashboard addresses (`/index.php`, `/config_gateway.php`, ...) redirect to their new pages. While the setup access point is up, it answers phones' captive-portal checks (`/generate_204`, `/hotspot-detect.html`, `/connecttest.txt`, ...) with a redirect to the wizard.
- **Live status over MQTT.** m17-web subscribes to m17-gateway's status messages (MMDVMHost's JSON schema; see jancona/m17 [`docs/mqtt-design.md`](https://github.com/jancona/m17/blob/master/docs/mqtt-design.md)), keeps the history of what was heard, messages and positions on `/data` (`lastheard.json` in the state directory), and streams changes to open dashboards with Server-Sent Events (`/dashboard/events`). Every page also works without JavaScript. It reconnects by itself if the broker goes away.
- **Sections, two ways through them.** Settings come in sections (callsign, reflector, HAT, frequency, WiFi, host name, time zone, updates, SSH, admin password), each with its fields (`templates/sections.html`), its validation (errors block, warnings don't) and its `m17-config.txt` keys (`internal/web/sections.go`). The wizard shows a few sections per step and applies everything at the end. The admin pages show each section as its own form, applied when it's saved. Panels are sections with their own actions: saved WiFi networks, SSH keys, updates, firmware, the gateway, Expert, backups.
- **Setup, then admin.** Applying the wizard writes `setup-done` in the state directory. Before that, `/` and logging in go to the wizard; after it (or on a hotspot that already has a callsign), `/` is the dashboard and logging in opens the admin pages. System → Run setup again goes through the wizard from the current settings, with every step open.
- **Settings are applied by Cygnet's `m17os-config`.** The wizard and the admin pages produce the same keys as `m17-config.txt` (`wifi_ssid`, `callsign`, `frequency`, ...), so there's one implementation of applying them, and its warnings come back to the page.
- **One admin password,** a bcrypt hash in `/var/lib/m17-web/admin-password`. Until it's set, only the wizard's first step is open; after that, a login is required for the wizard and the admin pages.
- **Wizard progress is kept on disk** (`wizard.json` in the state directory, mode 0600), so a reboot, or the switch from the setup access point to WiFi, doesn't lose it. It's deleted once the settings are applied, since it may hold the WiFi password.
- **Least privilege.** On Cygnet, m17-web runs as its own user. It reads the gateway's ini, the host files and the time zone list directly, and does everything that needs root (applying settings, WiFi scans, stopping the gateway to probe the HAT, flashing firmware, updates, restarts) through `/usr/local/libexec/m17os/admin-helper`, a fixed set of commands that `doas` lets it run.
- **The OS-specific parts** are behind `internal/platform.Platform`, so a Raspberry Pi OS implementation can be added for the installer.
- **Health cards** at the top of each admin page come from the gateway's log, the update state and the system (`internal/platform/health.go`): the gateway not running or failing, no radio HAT, no reflector, the setup access point up, an update waiting for a restart, a full disk, a hot CPU.

| Package | |
|---|---|
| `cmd/m17-web` | Flags and the HTTP server |
| `internal/web` | Routes, handlers, the sections and panels, the dashboard, templates, CSS and the little JavaScript |
| `internal/activity` | The MQTT subscription and the history of what was heard |
| `internal/wizard` | The steps, their order, and the saved progress |
| `internal/settings` | The draft, its validation, and the `m17-config.txt` keys it becomes |
| `internal/auth` | Sessions (new ID at login), CSRF tokens, slowing down wrong passwords |
| `internal/backup` | Settings backups: what's in one, checking it, and what restoring it would change |
| `internal/platform` | The interface to the OS: `Alpine` for Cygnet, and the fake used by `-dev` and the tests |
| `internal/hat` | Identifies a CC1200 HAT or MMDVM board on the serial port, and the speed it answers at (a port of the installer's probe) |
| `internal/firmware` | Reads the description built into each firmware file, picks the file for the HAT's board, and whether it's newer than what the HAT runs |

No web framework: the standard library (`net/http` routing, `html/template`, `embed`, `log/slog`), `golang.org/x/crypto/bcrypt`, and the Eclipse Paho MQTT client. The map uses [Leaflet](https://leafletjs.com/), served from the hotspot; its tiles come from OpenStreetMap. Pages have a strict Content-Security-Policy (`script-src 'self'`).

## Packaging

Cygnet installs m17-web from the [m17-apk](https://github.com/jancona/m17-apk) package repository (`m17-web` and `m17-web-openrc`), which builds a given commit of this repository.

## Screenshots

The documentation's screenshots are taken from the simulated hotspot by [`tools/screenshots`](tools/screenshots/). Take them again when the pages they show change.

## Tests

```bash
go test -race ./...
```

The web tests run whole wizards and admin pages through the HTTP handlers: the order of the steps, login and logout, CSRF rejection, a new session ID at login, validation errors that keep what was typed, warnings that don't block, the applied settings, that the WiFi password isn't kept or shown afterwards, the dashboard's feed and filters, and backups.

## License

Apache-2.0. See [LICENSE](LICENSE).
