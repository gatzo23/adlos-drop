package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/daemon"
	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/qr"
	"github.com/gatzo23/adlos-drop/internal/relay"
	"github.com/gatzo23/adlos-drop/internal/state"
	"github.com/gatzo23/adlos-drop/internal/target"
	"github.com/gatzo23/adlos-drop/internal/webui"
)

// Build metadata injected via -ldflags during release builds.
var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

type uiController struct {
	cfgPath         string
	daemon          *daemon.Daemon
	pairingActiveFn func() bool
}

func (u *uiController) QRPayload() protocol.QRPayload {
	return u.daemon.QRPayload()
}

func (u *uiController) StatusSnapshot() webui.StatusSnapshot {
	return u.daemon.StatusSnapshot(u.pairingActiveFn())
}

func (u *uiController) Config() *config.Config {
	return u.daemon.Config()
}

func (u *uiController) SaveConfig(cfg *config.Config) error {
	if err := config.Save(u.cfgPath, cfg); err != nil {
		return err
	}
	u.daemon.ApplyConfig(cfg)
	return nil
}

func (u *uiController) TestTarget(ctx context.Context, name string, candidate config.TargetsConfig) error {
	return u.daemon.TestTarget(ctx, name, candidate)
}

func (u *uiController) DeliverDirect(ctx context.Context, targetNames []string, item target.DropItem) ([]target.Result, error) {
	return u.daemon.DeliverDirect(ctx, targetNames, item)
}

func (u *uiController) EnablePairing(dur time.Duration) {
	u.daemon.EnablePairing(dur)
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	subcmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch subcmd {
	case "init":
		err = runInit(args)
	case "pair":
		err = runPair(args)
	case "run":
		err = runDaemon(args)
	case "version", "-v", "--version":
		fmt.Printf("adlos-drop %s (commit: %s, built: %s)\n", Version, Commit, BuildDate)
		return
	case "help", "-h", "--help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "Unbekanntes Kommando: %q\n\n", subcmd)
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Fehler: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`adlos-drop – Ende-zu-Ende-verschlüsselter Empfangs-Daemon für den Adlos Messenger

Verwendung:
  adlos-drop init [Optionen]     Erstellt eine Beispiel-config.yaml
  adlos-drop pair [Optionen]     Zeigt den Kopplungs-QR-Code an und koppelt ein Adlos-Gerät
  adlos-drop run  [Optionen]     Startet den Empfangs-Daemon + lokale Setup-/Upload-Web-UI
  adlos-drop version             Zeigt die Version an

Standard-Konfigurationspfad auf diesem System:
  %s
`, config.DefaultConfigPath())
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "Zielpfad für config.yaml")
	force := fs.Bool("force", false, "Bestehende config.yaml überschreiben")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if err := config.WriteExample(*cfgPath, *force); err != nil {
		return err
	}
	fmt.Printf("✅ Beispiel-Konfiguration erstellt: %s\n", *cfgPath)
	fmt.Println("Nächste Schritte:")
	fmt.Println("  1. Starte 'adlos-drop run' und öffne http://127.0.0.1:8787 im Browser, um Plattformen (Lokal, Nextcloud, Paperless-ngx, Obsidian) einzurichten.")
	fmt.Println("  2. Oder kopple direkt im Terminal mit 'adlos-drop pair'.")
	return nil
}

func runPair(args []string) error {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "Pfad zur config.yaml")
	webFlag := fs.Bool("web", false, "Optionale lokale Status-/QR-Webseite starten")
	listenFlag := fs.String("listen", "", "Listen-Adresse für die lokale QR-Webseite (Standard aus config.yaml)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, _, d, err := loadRuntime(*cfgPath, true)
	if err != nil {
		return err
	}

	payload := d.QRPayload()
	asciiQR, err := qr.RenderTerminal(payload)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *webFlag || cfg.WebUI.Enabled {
		addr := cfg.WebUI.Listen
		if *listenFlag != "" {
			addr = *listenFlag
		}
		ctrl := &uiController{
			cfgPath:         *cfgPath,
			daemon:          d,
			pairingActiveFn: func() bool { return true },
		}
		srv := webui.New(addr, ctrl)
		if url, err := srv.Start(ctx); err != nil {
			log.Printf("Warnung: lokale QR-Webseite konnte nicht gestartet werden: %v", err)
		} else {
			fmt.Printf("🌐 Lokale Setup- & QR-Seite verfügbar unter: %s\n\n", url)
		}
	}

	fmt.Println("Scanne diesen QR-Code im Adlos Messenger (Bot hinzufügen – als Gruppenmitglied verfügbar):")
	fmt.Println(asciiQR)
	fmt.Printf("Bot-ID: %s | Relay: %s | group_only: %v\n\n", payload.ID, protocol.DisplayRelayURL(payload.HomeServer), payload.GroupOnly)
	fmt.Println("Warte auf Handshake oder Gruppeneinladung aus dem Adlos Messenger (Abbruch mit Strg+C)...")

	peer, err := d.Pair(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("\n✅ Erfolgreich gekoppelt mit %s (Sender-ID: %s, Room: %s)\n", peer.SenderName, peer.SenderID, peer.RoomID)
	fmt.Println("Du kannst jetzt den Daemon mit 'adlos-drop run' starten.")
	return nil
}

func runDaemon(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "Pfad zur config.yaml")
	allowPair := fs.Bool("pair", false, "Neue Kopplungen auch während des Daemon-Betriebs zulassen")
	webFlag := fs.Bool("web", false, "Lokale Setup-/Upload-Web-UI erzwingen")
	listenFlag := fs.String("listen", "", "Listen-Adresse für die lokale Web-UI überschreiben (z. B. 0.0.0.0:8787)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, store, d, err := loadRuntime(*cfgPath, true)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	payload := d.QRPayload()
	if asciiQR, err := qr.RenderTerminal(payload); err == nil {
		fmt.Println("Adlos Drop Bot QR-Code (im Adlos Messenger scannen, um den Bot zu Gruppen hinzuzufügen):")
		fmt.Println(asciiQR)
		fmt.Printf("Bot-ID: %s | Relay: %s | Basis-Ordner: %s | Aktive Räume: %d\n\n",
			payload.ID, protocol.DisplayRelayURL(payload.HomeServer), cfg.BaseStoragePath(), store.Rooms().Count())
	}

	if *webFlag || cfg.WebUI.Enabled {
		addr := cfg.WebUI.Listen
		if *listenFlag != "" {
			addr = *listenFlag
		}
		ctrl := &uiController{
			cfgPath: *cfgPath,
			daemon:  d,
			pairingActiveFn: func() bool {
				return d.IsPairingActive(*allowPair)
			},
		}
		srv := webui.New(addr, ctrl)
		if url, err := srv.Start(ctx); err != nil {
			log.Printf("Warnung: lokale Web-UI konnte nicht gestartet werden: %v", err)
		} else {
			log.Printf("🌐 Setup- & Upload-Oberfläche aktiv unter %s", url)
		}
	}

	return d.Run(ctx, *allowPair)
}

func loadRuntime(cfgPath string, autoInit bool) (*config.Config, *state.Store, *daemon.Daemon, error) {
	if autoInit {
		if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
			if writeErr := config.WriteExample(cfgPath, false); writeErr != nil {
				return nil, nil, nil, writeErr
			}
			log.Printf("Neue Standard-Konfiguration angelegt: %s", cfgPath)
		}
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, nil, nil, err
	}
	store, err := state.Open(cfg.StatePath)
	if err != nil {
		return nil, nil, nil, err
	}
	client := relay.NewClient(cfg.EffectiveRelayURL())
	d := daemon.New(cfg, store, client, log.Default())
	return cfg, store, d, nil
}
