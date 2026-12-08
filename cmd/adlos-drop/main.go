package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/daemon"
	"github.com/gatzo23/adlos-drop/internal/qr"
	"github.com/gatzo23/adlos-drop/internal/relay"
	"github.com/gatzo23/adlos-drop/internal/state"
	"github.com/gatzo23/adlos-drop/internal/webui"
)

// Build metadata injected via -ldflags during release builds.
var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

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
  adlos-drop run  [Optionen]     Startet den Empfangs-Daemon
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
	fmt.Println("  1. Passe Ziele (Paperless-ngx, Ordner, Obsidian) in der config.yaml an.")
	fmt.Println("  2. Starte 'adlos-drop pair' und scanne den QR-Code im Adlos Messenger.")
	fmt.Println("  3. Starte 'adlos-drop run'.")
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

	cfg, store, d, err := loadRuntime(*cfgPath)
	if err != nil {
		return err
	}
	_ = store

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
		srv := webui.New(addr, d.QRPayload, func() webui.StatusSnapshot {
			return d.StatusSnapshot(true)
		})
		if url, err := srv.Start(ctx); err != nil {
			log.Printf("Warnung: lokale QR-Webseite konnte nicht gestartet werden: %v", err)
		} else {
			fmt.Printf("🌐 Lokale QR-Seite verfügbar unter: %s\n\n", url)
		}
	}

	rawJSON, _ := payload.MarshalJSONString()
	fmt.Println("Scanne diesen QR-Code im Adlos Messenger (Kontakt hinzufügen):")
	fmt.Println(asciiQR)
	fmt.Printf("Bot-ID: %s | Relay: %s\n", payload.ID, payload.Server)
	fmt.Printf("QR-JSON: %s\n\n", rawJSON)
	fmt.Println("Warte auf Handshake aus dem Adlos Messenger (Abbruch mit Strg+C)...")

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
	webFlag := fs.Bool("web", false, "Optionale lokale Status-/QR-Webseite starten")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, store, d, err := loadRuntime(*cfgPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pairingActive := *allowPair || (cfg.Security.AllowInitialPairing && store.PeerCount() == 0)
	if pairingActive {
		if asciiQR, err := qr.RenderTerminal(d.QRPayload()); err == nil {
			fmt.Println("Noch kein Gerät gekoppelt (oder --pair aktiv). QR-Code zum Koppeln:")
			fmt.Println(asciiQR)
		}
	}

	if *webFlag || cfg.WebUI.Enabled {
		srv := webui.New(cfg.WebUI.Listen, d.QRPayload, func() webui.StatusSnapshot {
			isPair := *allowPair || (cfg.Security.AllowInitialPairing && store.PeerCount() == 0)
			return d.StatusSnapshot(isPair)
		})
		if url, err := srv.Start(ctx); err != nil {
			log.Printf("Warnung: lokale Status-Seite konnte nicht gestartet werden: %v", err)
		} else {
			log.Printf("Lokale Status-Seite aktiv unter %s", url)
		}
	}

	return d.Run(ctx, *allowPair)
}

func loadRuntime(cfgPath string) (*config.Config, *state.Store, *daemon.Daemon, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, nil, nil, err
	}
	store, err := state.Open(cfg.StatePath)
	if err != nil {
		return nil, nil, nil, err
	}
	client := relay.NewClient(cfg.Server.URL)
	d := daemon.New(cfg, store, client, log.Default())
	return cfg, store, d, nil
}
