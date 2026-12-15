// m17-web is the M17 hotspot's web UI: the setup wizard now, its system
// and admin pages and its dashboard later. It listens on localhost behind nginx, which sends
// it /setup/ (and, while the setup access point is up, every captive-portal
// check).
//
//	m17-web -dev     run on a workstation against a simulated hotspot
//
// As root, for the admin helper and m17os-config, it also makes, checks
// and restores settings backups (see internal/backup):
//
//	m17-web -backup-create > FILE
//	m17-web -backup-check FILE
//	m17-web -backup-restore FILE [-keep-identity]
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/jancona/m17-web/internal/activity"
	"github.com/jancona/m17-web/internal/backup"
	"github.com/jancona/m17-web/internal/platform"
	"github.com/jancona/m17-web/internal/web"
	"github.com/jancona/m17-web/internal/wizard"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8090", "address to listen on")
	stateDir := flag.String("state-dir", "/var/lib/m17-web", "where the wizard keeps its progress")
	dev := flag.Bool("dev", false, "run against a simulated hotspot, with state in a temporary directory")
	debug := flag.Bool("debug", false, "log every request")
	mqttBroker := flag.String("mqtt", "127.0.0.1:1883", "MQTT broker (host:port) m17-gateway publishes its status to; empty for none")
	mqttName := flag.String("mqtt-name", "m17-gateway", "m17-gateway's MQTT Name (its topic prefix)")
	hashPassword := flag.Bool("hash-password", false, "read a password from stdin, print its hash for the admin password file, and exit")
	backupCreate := flag.Bool("backup-create", false, "write a backup of the hotspot's settings (a ZIP) to stdout, and exit")
	backupCheck := flag.String("backup-check", "", "check the backup in this file, print what it holds, and exit (1 if it can't be restored)")
	backupRestore := flag.String("backup-restore", "", "check the backup in this file and restore it, after saving a copy of the current settings, and exit")
	keepIdentity := flag.Bool("keep-identity", false, "with -backup-restore: keep this hotspot's hostname and SSH host keys")
	backupRoot := flag.String("backup-root", "", "with the -backup flags: a directory to use as the root file system (for tests)")
	flag.Parse()

	if *backupCreate || *backupCheck != "" || *backupRestore != "" {
		os.Exit(runBackup(*backupCreate, *backupCheck, *backupRestore, *keepIdentity, *backupRoot))
	}

	if *hashPassword {
		// For m17os-config, setting the password from m17-config.txt
		pw, err := bufio.NewReader(os.Stdin).ReadString('\n')
		pw = strings.TrimRight(pw, "\r\n")
		if pw == "" {
			fmt.Fprintln(os.Stderr, "m17-web: no password on stdin", err)
			os.Exit(2)
		}
		h, err := platform.HashPassword(pw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "m17-web:", err)
			os.Exit(1)
		}
		fmt.Println(h)
		return
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	var plat platform.Platform
	if *dev {
		fake := platform.NewFake()
		fake.FlashTime = 10 * time.Second // long enough to see the progress page
		fake.RestoreTime = 5 * time.Second
		plat = fake
		dir, err := os.MkdirTemp("", "m17-web-dev-")
		if err != nil {
			fail(log, err)
		}
		defer os.RemoveAll(dir)
		*stateDir = dir
		log.Info("development mode: simulated hotspot", "state", dir)
	} else {
		plat = platform.NewAlpine()
	}

	srv, err := web.New(plat, wizard.NewStore(*stateDir), log)
	if err != nil {
		fail(log, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Recent activity, heard from m17-gateway over MQTT
	subscribed := make(chan struct{})
	if *mqttBroker != "" {
		act := activity.New(filepath.Join(*stateDir, "lastheard.json"), activity.DefaultMax)
		if err := act.Load(); err != nil {
			log.Warn("activity: starting with an empty log", "err", err)
		}
		srv.SetActivity(act)
		go func() {
			defer close(subscribed)
			act.Subscribe(ctx, *mqttBroker, *mqttName, log)
		}()
	} else {
		close(subscribed)
	}

	hs := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(shutdown)
	}()

	log.Info("listening", "addr", "http://"+*listen+"/setup/")
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fail(log, err)
	}
	<-subscribed // the activity log is saved
}

// runBackup does one of the -backup commands; it returns the exit code.
func runBackup(create bool, check, restore string, keepIdentity bool, root string) int {
	if bi, ok := debug.ReadBuildInfo(); ok {
		backup.Version = bi.Main.Version
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				backup.Version = s.Value[:7]
			}
		}
	}
	o := backup.DefaultOptions()
	if root != "" {
		o.Root = root
		o.Chown = false
		o.Gateway = ""
	}
	failed := func(err error) int {
		fmt.Fprintln(os.Stderr, "m17-web:", err)
		return 1
	}
	switch {
	case create:
		if _, err := backup.Create(os.Stdout, o); err != nil {
			return failed(err)
		}
		return 0
	case check != "":
		b, err := backup.ReadFile(check)
		if err != nil {
			fmt.Printf("error: %s\n", err)
			return 1
		}
		s := backup.Check(b, o)
		s.Encode(os.Stdout)
		if !s.OK() {
			return 1
		}
		return 0
	default:
		b, err := backup.ReadFile(restore)
		if err != nil {
			fmt.Printf("error: %s\n", err)
			return 1
		}
		s := backup.Check(b, o)
		s.Encode(os.Stdout)
		if !s.OK() {
			fmt.Println("error: not restored: the gateway wouldn't start with these settings")
			return 1
		}
		cp, err := backup.Restore(b, o, backup.RestoreOptions{KeepIdentity: keepIdentity})
		if cp != "" {
			fmt.Printf("copy=%s\n", cp)
		}
		if err != nil {
			fmt.Printf("error: %s\n", err)
			return 1
		}
		fmt.Println("restored")
		return 0
	}
}

func fail(log *slog.Logger, err error) {
	log.Error(err.Error())
	fmt.Fprintln(os.Stderr, "m17-web:", err)
	os.Exit(1)
}
