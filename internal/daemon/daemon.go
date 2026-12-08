package daemon

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/relay"
	"github.com/gatzo23/adlos-drop/internal/router"
	"github.com/gatzo23/adlos-drop/internal/state"
	"github.com/gatzo23/adlos-drop/internal/target"
	"github.com/gatzo23/adlos-drop/internal/updater"
	"github.com/gatzo23/adlos-drop/internal/webui"
)

// RelayAPI defines the PocketBase relay operations used by the daemon.
type RelayAPI interface {
	BaseURL() string
	HealthCheck(ctx context.Context) error
	ListHandshakes(ctx context.Context) ([]relay.Record, error)
	ListRoomMessages(ctx context.Context, roomIDs []string) ([]relay.Record, error)
	CreateMessage(ctx context.Context, msg relay.CreateMessageRequest) (*relay.Record, error)
	DownloadFile(ctx context.Context, recordID, filename string) ([]byte, error)
	DeleteMessage(ctx context.Context, recordID string) error
}

// Daemon orchestrates Adlos pairing, polling, decryption, routing, and backend delivery.
type Daemon struct {
	cfg       *config.Config
	store     *state.Store
	relay     RelayAPI
	router    *router.Router
	backends  map[string]target.Backend
	logger    *log.Logger
	startedAt time.Time
}

// New constructs a Daemon with all configured target backends.
func New(cfg *config.Config, store *state.Store, relayClient RelayAPI, logger *log.Logger) *Daemon {
	if logger == nil {
		logger = log.Default()
	}
	backends := map[string]target.Backend{
		"paperless": target.NewPaperless(cfg.Targets.Paperless),
		"folder":    target.NewFolder(cfg.Targets.Folder),
		"obsidian":  target.NewObsidian(cfg.Targets.Obsidian),
	}
	return NewWithBackends(cfg, store, relayClient, backends, logger)
}

// NewWithBackends constructs a Daemon with custom target backends (handy for testing).
func NewWithBackends(cfg *config.Config, store *state.Store, relayClient RelayAPI, backends map[string]target.Backend, logger *log.Logger) *Daemon {
	if logger == nil {
		logger = log.Default()
	}
	enabled := make(map[string]bool, len(backends))
	for name, b := range backends {
		enabled[name] = b != nil && b.Enabled()
	}
	return &Daemon{
		cfg:       cfg,
		store:     store,
		relay:     relayClient,
		router:    router.New(cfg.Routing, enabled),
		backends:  backends,
		logger:    logger,
		startedAt: time.Now(),
	}
}

// QRPayload returns the Adlos contact QR payload for this daemon instance.
func (d *Daemon) QRPayload() protocol.QRPayload {
	return protocol.NewQRPayload(d.store.BotID(), d.cfg.Server.BotName, d.cfg.Server.URL)
}

// ActiveTargetNames returns the sorted list of enabled target names.
func (d *Daemon) ActiveTargetNames() []string {
	var names []string
	for name, b := range d.backends {
		if b != nil && b.Enabled() {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// StatusSnapshot returns a read-only status snapshot for the optional web UI.
func (d *Daemon) StatusSnapshot(pairingActive bool) webui.StatusSnapshot {
	return webui.StatusSnapshot{
		BotName:       d.cfg.Server.BotName,
		BotID:         d.store.BotID(),
		RelayURL:      d.cfg.Server.URL,
		PairingActive: pairingActive,
		PeerCount:     d.store.PeerCount(),
		ActiveTargets: d.ActiveTargetNames(),
		RecentDrops:   d.store.RecentDrops(5),
		Uptime:        time.Since(d.startedAt).Round(time.Second).String(),
	}
}

// Pair waits until a valid handshake is received and processed, or ctx is canceled.
func (d *Daemon) Pair(ctx context.Context) (*state.Peer, error) {
	ticker := time.NewTicker(d.cfg.PollDuration())
	defer ticker.Stop()

	for {
		peers, err := d.PollHandshakes(ctx, true)
		if err != nil {
			d.logger.Printf("Handshake-Abfrage fehlgeschlagen: %v", err)
		} else if len(peers) > 0 {
			return &peers[0], nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// Run starts the main polling loop until ctx is canceled.
func (d *Daemon) Run(ctx context.Context, allowPairFlag bool) error {
	ticker := time.NewTicker(d.cfg.PollDuration())
	defer ticker.Stop()

	d.logger.Printf("adlos-drop gestartet (Bot-ID: %s, Relay: %s, Ziele: %s)",
		d.store.BotID(), d.cfg.Server.URL, strings.Join(d.ActiveTargetNames(), ", "))

	for {
		d.Tick(ctx, allowPairFlag)

		select {
		case <-ctx.Done():
			d.logger.Printf("adlos-drop wird beendet...")
			return nil
		case <-ticker.C:
		}
	}
}

// Tick executes one polling cycle for handshakes (when allowed) and room messages.
func (d *Daemon) Tick(ctx context.Context, allowPairFlag bool) {
	allowPairing := allowPairFlag || (d.cfg.Security.AllowInitialPairing && d.store.PeerCount() == 0)
	if allowPairing {
		if _, err := d.PollHandshakes(ctx, true); err != nil {
			d.logger.Printf("Handshake-Fehler: %v", err)
		}
	}
	if err := d.PollMessages(ctx); err != nil {
		d.logger.Printf("Nachrichten-Abruf fehlgeschlagen: %v", err)
	}
}

// PollHandshakes fetches and processes pending handshakes addressed to this bot.
func (d *Daemon) PollHandshakes(ctx context.Context, allowPairing bool) ([]state.Peer, error) {
	if !allowPairing {
		return nil, nil
	}
	records, err := d.relay.ListHandshakes(ctx)
	if err != nil {
		return nil, err
	}

	botID := d.store.BotID()
	var paired []state.Peer

	for _, rec := range records {
		if rec.Type != "handshake" || strings.TrimSpace(rec.Text) == "" {
			continue
		}
		hs, err := protocol.ParseHandshake(rec.Text)
		if err != nil {
			continue
		}
		if !protocol.MatchesRoom(rec.Room, hs.SenderID, botID) {
			continue
		}
		senderName := strings.TrimSpace(hs.SenderName)
		if senderName == "" {
			senderName = strings.TrimSpace(rec.Sender)
		}
		if !d.cfg.IsSenderAllowed(hs.SenderID, senderName) {
			d.logger.Printf("Handshake von %q (%s) abgelehnt: nicht in allowed_senders", senderName, hs.SenderID)
			continue
		}

		peer := state.Peer{
			SenderID:   hs.SenderID,
			SenderName: senderName,
			RoomID:     rec.Room,
			RoomKey:    hs.RoomKey,
			PairedAt:   time.Now().UTC(),
		}
		if err := d.store.UpsertPeer(peer); err != nil {
			d.logger.Printf("Peer konnte nicht gespeichert werden: %v", err)
			continue
		}

		confirmMsg := fmt.Sprintf(
			"✅ Gekoppelt mit %s!\nAktive Ziele: %s\nSende Dateien, Fotos, Sprachnotizen oder Text. Tippe /help für Befehle.",
			d.cfg.Server.BotName,
			strings.Join(d.ActiveTargetNames(), ", "),
		)
		if err := d.sendEncryptedReply(ctx, peer, confirmMsg); err != nil {
			d.logger.Printf("Bestätigung an %s fehlgeschlagen: %v", peer.SenderName, err)
		}

		// Delete handshake record from relay after local persistence.
		if err := d.relay.DeleteMessage(ctx, rec.ID); err != nil {
			d.logger.Printf("Handshake-Record %s konnte nicht vom Relay gelöscht werden: %v", rec.ID, err)
		}

		d.logger.Printf("Neuer Kontakt gekoppelt: %s (ID: %s, Room: %s)", peer.SenderName, peer.SenderID, peer.RoomID)
		paired = append(paired, peer)
	}
	return paired, nil
}

// PollMessages fetches and processes messages across all paired rooms.
func (d *Daemon) PollMessages(ctx context.Context) error {
	roomIDs := d.store.RoomIDs()
	if len(roomIDs) == 0 {
		return nil
	}
	records, err := d.relay.ListRoomMessages(ctx, roomIDs)
	if err != nil {
		return err
	}

	for _, rec := range records {
		if rec.Type == "handshake" {
			continue
		}
		if d.isOwnRecord(rec) {
			continue
		}
		peer, ok := d.store.PeerByRoom(rec.Room)
		if !ok {
			continue
		}
		if !d.cfg.IsSenderAllowed(peer.SenderID, peer.SenderName) {
			d.logger.Printf("Nachricht %s von %s ignoriert (nicht in Allowlist)", rec.ID, peer.SenderID)
			continue
		}
		d.processRecord(ctx, peer, rec)
	}
	return nil
}

func (d *Daemon) isOwnRecord(rec relay.Record) bool {
	if d.store.IsSent(rec.ID) {
		return true
	}
	if rec.Sender == d.cfg.Server.BotName || rec.Sender == d.store.BotID() {
		return true
	}
	return false
}

func (d *Daemon) processRecord(ctx context.Context, peer state.Peer, rec relay.Record) {
	roomKey, err := protocol.DecodeRoomKey(peer.RoomKey)
	if err != nil {
		d.logger.Printf("Ungültiger Room-Key für %s: %v", peer.SenderID, err)
		return
	}

	var decryptedText string
	if strings.TrimSpace(rec.Text) != "" {
		decryptedText, err = protocol.DecryptText(rec.Text, roomKey)
		if err != nil {
			d.logger.Printf("Entschlüsselung Text (Record %s) fehlgeschlagen: %v", rec.ID, err)
			return
		}
	}

	var fileData []byte
	if strings.TrimSpace(rec.File) != "" {
		encBytes, dlErr := d.relay.DownloadFile(ctx, rec.ID, rec.File)
		if dlErr != nil {
			d.logger.Printf("Download Anhang (Record %s) fehlgeschlagen: %v", rec.ID, dlErr)
			return
		}
		fileData, err = protocol.DecryptBytes(encBytes, roomKey)
		if err != nil {
			d.logger.Printf("Entschlüsselung Anhang (Record %s) fehlgeschlagen: %v", rec.ID, err)
			_ = d.sendEncryptedReply(ctx, peer, "❌ Anhang konnte nicht entschlüsselt werden.")
			return
		}
	}

	if decryptedText == "" && len(fileData) == 0 {
		_ = d.relay.DeleteMessage(ctx, rec.ID)
		return
	}

	userCfg, _ := d.cfg.UserFor(peer.SenderID, peer.SenderName)
	dec, routeErr := d.router.Route(decryptedText, rec.File, userCfg.DefaultTarget)
	if routeErr != nil {
		_ = d.sendEncryptedReply(ctx, peer, "⚠️ "+routeErr.Error())
		_ = d.relay.DeleteMessage(ctx, rec.ID)
		return
	}

	if dec.Command != "" {
		reply := d.handleCommand(ctx, dec.Command)
		if err := d.sendEncryptedReply(ctx, peer, reply); err != nil {
			d.logger.Printf("Antwort auf %s fehlgeschlagen: %v", dec.Command, err)
		}
		_ = d.relay.DeleteMessage(ctx, rec.ID)
		return
	}

	tags := append([]string{}, userCfg.DefaultTags...)
	tags = append(tags, dec.Tags...)

	item := target.DropItem{
		SenderID:      peer.SenderID,
		SenderName:    peer.SenderName,
		UserSubfolder: userCfg.Folder,
		Timestamp:     time.Now(),
		Text:          dec.CleanText,
		RawText:       decryptedText,
		Tags:          tags,
		Filename:      rec.File,
		FileData:      fileData,
	}

	var replies []string
	allSucceeded := true

	for _, targetName := range dec.Targets {
		backend := d.backends[targetName]
		if backend == nil || !backend.Enabled() {
			allSucceeded = false
			replies = append(replies, fmt.Sprintf("⚠️ Ziel %q ist nicht verfügbar.", targetName))
			continue
		}
		res, handleErr := backend.Handle(ctx, item)
		if handleErr != nil {
			allSucceeded = false
			d.logger.Printf("Backend %s Fehler für Record %s: %v", targetName, rec.ID, handleErr)
			replies = append(replies, fmt.Sprintf("❌ %s: %v", targetName, handleErr))
			_ = d.store.RecordDrop(state.DropRecord{
				Timestamp: item.Timestamp,
				Sender:    peer.SenderName,
				Target:    targetName,
				Summary:   summarizeItem(item),
				Status:    "Fehler",
			})
			continue
		}
		replies = append(replies, res.Message)
		_ = d.store.RecordDrop(state.DropRecord{
			Timestamp: item.Timestamp,
			Sender:    peer.SenderName,
			Target:    res.Target,
			Summary:   res.Summary,
			Status:    "OK",
		})
	}

	if len(replies) > 0 {
		if err := d.sendEncryptedReply(ctx, peer, strings.Join(replies, "\n")); err != nil {
			d.logger.Printf("Antwort senden fehlgeschlagen: %v", err)
		}
	}

	// Delete the record from the PocketBase relay once all targets succeeded
	// so no user data remains on the relay server.
	if allSucceeded {
		if err := d.relay.DeleteMessage(ctx, rec.ID); err != nil {
			d.logger.Printf("Record %s konnte nicht vom Relay gelöscht werden: %v", rec.ID, err)
		}
	}
}

func (d *Daemon) handleCommand(ctx context.Context, cmd string) string {
	switch cmd {
	case "/help":
		return strings.Join([]string{
			"📖 *Adlos Drop Hilfe*",
			"• Sende einfach Fotos, PDFs, Dateien, Sprachnotizen oder Text.",
			"• Explizite Zielwahl per Hashtag: #paperless, #obsidian, #folder",
			"• Beispiel: `#paperless #steuer Rechnung Handwerker` (mit Foto/PDF)",
			"",
			"Befehle:",
			"• `/help` – Diese Hilfe",
			"• `/targets` – Aktive Ziele & Routing-Regeln",
			"• `/status` – Verbindung zu Paperless, Ordnern & Vault testen",
			"• `/update` – Auf neue `adlos-drop`-Version auf GitHub prüfen",
			"• `/recent` – Letzte 5 verarbeitete Drops anzeigen",
		}, "\n")

	case "/targets":
		var lines []string
		lines = append(lines, "🎯 *Konfigurierte Ziele:*")
		for _, name := range []string{"paperless", "folder", "obsidian"} {
			b := d.backends[name]
			if b != nil && b.Enabled() {
				lines = append(lines, fmt.Sprintf("• ✅ %s (aktiv)", name))
			} else {
				lines = append(lines, fmt.Sprintf("• ⚪ %s (deaktiviert)", name))
			}
		}
		lines = append(lines, fmt.Sprintf("\nSmart-Routing: Dokumente → %s | Text → %s | Medien → %s",
			d.cfg.Routing.DocumentsTarget, d.cfg.Routing.TextTarget, d.cfg.Routing.MediaTarget))
		return strings.Join(lines, "\n")

	case "/status":
		var lines []string
		lines = append(lines, fmt.Sprintf("🩺 *Adlos Drop Status* (Uptime: %s, Gekoppelte Geräte: %d)",
			time.Since(d.startedAt).Round(time.Second), d.store.PeerCount()))
		if err := d.relay.HealthCheck(ctx); err != nil {
			lines = append(lines, fmt.Sprintf("• ❌ Relay (%s): %v", d.cfg.Server.URL, err))
		} else {
			lines = append(lines, fmt.Sprintf("• ✅ Relay (%s): erreichbar", d.cfg.Server.URL))
		}
		for _, name := range []string{"paperless", "folder", "obsidian"} {
			b := d.backends[name]
			if b == nil || !b.Enabled() {
				lines = append(lines, fmt.Sprintf("• ⚪ %s: deaktiviert", name))
				continue
			}
			if err := b.HealthCheck(ctx); err != nil {
				lines = append(lines, fmt.Sprintf("• ❌ %s: %v", name, err))
			} else {
				lines = append(lines, fmt.Sprintf("• ✅ %s: bereit", name))
			}
		}
		lines = append(lines, updater.FormatStatusLine(ctx))
		return strings.Join(lines, "\n")

	case "/update":
		r := updater.CheckLatest(ctx)
		if r.UpdateAvailable {
			return fmt.Sprintf("⬆️ *Neues adlos-drop Update verfügbar:* `%s` (installiert: `%s`)\n• Download: %s\n• Docker: `docker compose pull && docker compose up -d`", r.Latest, r.Current, r.URL)
		}
		if r.UpToDate {
			return fmt.Sprintf("✅ *adlos-drop `%s` ist aktuell* (neuestes Release: `%s`).", r.Current, r.Latest)
		}
		return fmt.Sprintf("ℹ️ Installierte Version: `%s`. Releases: %s", r.Current, r.URL)

	case "/recent":
		drops := d.store.RecentDrops(5)
		if len(drops) == 0 {
			return "📭 Noch keine Drops verarbeitet."
		}
		var lines []string
		lines = append(lines, "🕒 *Letzte Drops:*")
		for _, dr := range drops {
			icon := "✅"
			if dr.Status != "OK" {
				icon = "❌"
			}
			lines = append(lines, fmt.Sprintf("• %s %s [%s] %s",
				icon, dr.Timestamp.Format("02.01. 15:04"), dr.Target, dr.Summary))
		}
		return strings.Join(lines, "\n")

	default:
		return fmt.Sprintf("❓ Unbekannter Befehl %q. Tippe /help für eine Übersicht.", cmd)
	}
}

func (d *Daemon) sendEncryptedReply(ctx context.Context, peer state.Peer, plaintext string) error {
	roomKey, err := protocol.DecodeRoomKey(peer.RoomKey)
	if err != nil {
		return err
	}
	encrypted, err := protocol.EncryptText(plaintext, roomKey)
	if err != nil {
		return err
	}
	rec, err := d.relay.CreateMessage(ctx, relay.CreateMessageRequest{
		Room:   peer.RoomID,
		Sender: d.cfg.Server.BotName,
		Type:   "text",
		Text:   encrypted,
	})
	if err != nil {
		return err
	}
	if rec != nil {
		d.store.MarkSent(rec.ID)
	}
	return nil
}

func summarizeItem(item target.DropItem) string {
	if item.HasFile() {
		return target.SafeFilename(item.Filename)
	}
	s := strings.TrimSpace(item.Text)
	if len(s) > 40 {
		return s[:40] + "…"
	}
	if s == "" {
		return "(leer)"
	}
	return s
}
