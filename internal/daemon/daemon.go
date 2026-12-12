package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gatzo23/adlos-drop/internal/ai"
	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/relay"
	"github.com/gatzo23/adlos-drop/internal/room"
	"github.com/gatzo23/adlos-drop/internal/router"
	"github.com/gatzo23/adlos-drop/internal/state"
	"github.com/gatzo23/adlos-drop/internal/target"
	"github.com/gatzo23/adlos-drop/internal/updater"
	"github.com/gatzo23/adlos-drop/internal/webui"
)

var allTargetOrder = []string{"folder", "nextcloud", "paperless", "obsidian"}

// RelayAPI defines the PocketBase relay operations used by the daemon.
type RelayAPI interface {
	BaseURL() string
	HealthCheck(ctx context.Context) error
	ListHandshakes(ctx context.Context) ([]relay.Record, error)
	ListGroupInvites(ctx context.Context) ([]relay.Record, error)
	ListRoomMessages(ctx context.Context, roomIDs []string) ([]relay.Record, error)
	ListRoomMessagesNewest(ctx context.Context, roomID string, perPage int) ([]relay.Record, error)
	CreateMessage(ctx context.Context, msg relay.CreateMessageRequest) (*relay.Record, error)
	CreateFileMessage(ctx context.Context, room, sender, msgType, text, filename string, fileData []byte) (*relay.Record, error)
	DownloadFile(ctx context.Context, recordID, filename string) ([]byte, error)
	DeleteMessage(ctx context.Context, recordID string) error
}

// Daemon orchestrates Adlos onboarding, dynamic multi-room management, AI document/command
// processing, polling, decryption, routing, and backend delivery.
type Daemon struct {
	mu           sync.RWMutex
	cfg          *config.Config
	store        *state.Store
	relay        RelayAPI
	extraRelays  map[string]RelayAPI
	router       *router.Router
	backends     map[string]target.Backend
	aiProvider   ai.Provider
	roomProc     *room.Processor
	roomLocks    sync.Map // roomID -> *sync.Mutex
	logger       *log.Logger
	startedAt    time.Time
	pairingUntil time.Time
}

func buildBackends(cfg *config.Config) map[string]target.Backend {
	return map[string]target.Backend{
		"paperless": target.NewPaperless(cfg.Targets.Paperless),
		"nextcloud": target.NewNextcloud(cfg.Targets.Nextcloud),
		"folder":    target.NewFolder(cfg.Targets.Folder),
		"obsidian":  target.NewObsidian(cfg.Targets.Obsidian),
	}
}

func remoteSyncFromBackends(backends map[string]target.Backend) room.RemoteSync {
	if b, ok := backends["nextcloud"]; ok && b != nil && b.Enabled() {
		if rs, ok := b.(room.RemoteSync); ok {
			return rs
		}
	}
	return nil
}

// New constructs a Daemon with all configured target backends.
func New(cfg *config.Config, store *state.Store, relayClient RelayAPI, logger *log.Logger) *Daemon {
	return NewWithBackends(cfg, store, relayClient, buildBackends(cfg), logger)
}

// NewWithBackends constructs a Daemon with custom target backends (handy for testing).
func NewWithBackends(cfg *config.Config, store *state.Store, relayClient RelayAPI, backends map[string]target.Backend, logger *log.Logger) *Daemon {
	if logger == nil {
		logger = log.Default()
	}
	if store != nil {
		if err := store.EnsureIdentity(cfg.Server.BotID, cfg.Server.EncryptionKey); err != nil {
			logger.Printf("Warnung: Bot-Identität aus Konfiguration konnte nicht übernommen werden: %v", err)
		}
	}
	provider, err := ai.NewProvider(cfg.AI)
	if err != nil {
		logger.Printf("Warnung: KI-Provider nicht aktiv: %v", err)
	}
	enabled := make(map[string]bool, len(backends))
	for name, b := range backends {
		enabled[name] = b != nil && b.Enabled()
	}
	proc := room.NewProcessor(provider, logger)
	proc.SetRemoteSync(remoteSyncFromBackends(backends))
	return &Daemon{
		cfg:         cfg,
		store:       store,
		relay:       relayClient,
		extraRelays: make(map[string]RelayAPI),
		router:      router.New(cfg.Routing, enabled),
		backends:    backends,
		aiProvider:  provider,
		roomProc:    proc,
		logger:      logger,
		startedAt:   time.Now(),
	}
}

// SetAIProvider overrides the active AI provider (useful for testing or custom integrations).
func (d *Daemon) SetAIProvider(provider ai.Provider) {
	d.mu.Lock()
	d.aiProvider = provider
	proc := room.NewProcessor(provider, d.logger)
	proc.SetRemoteSync(remoteSyncFromBackends(d.backends))
	d.roomProc = proc
	d.mu.Unlock()
}

// Config returns a shallow copy of the current configuration.
func (d *Daemon) Config() *config.Config {
	d.mu.RLock()
	defer d.mu.RUnlock()
	cp := *d.cfg
	return &cp
}

// ApplyConfig hot-reloads configuration, target backends, relay URL, and routing rules without restart.
func (d *Daemon) ApplyConfig(newCfg *config.Config) {
	backends := buildBackends(newCfg)
	enabled := make(map[string]bool, len(backends))
	for name, b := range backends {
		enabled[name] = b != nil && b.Enabled()
	}
	newRouter := router.New(newCfg.Routing, enabled)
	newRelayURL := newCfg.EffectiveRelayURL()
	newProvider, aiErr := ai.NewProvider(newCfg.AI)
	if aiErr != nil {
		d.logger.Printf("Warnung: KI-Provider nach Konfigurationsänderung nicht aktiv: %v", aiErr)
	}

	d.mu.Lock()
	d.cfg = newCfg
	d.backends = backends
	d.router = newRouter
	d.aiProvider = newProvider
	proc := room.NewProcessor(newProvider, d.logger)
	proc.SetRemoteSync(remoteSyncFromBackends(backends))
	d.roomProc = proc
	if d.relay != nil && !strings.EqualFold(d.relay.BaseURL(), newRelayURL) {
		d.relay = relay.NewClient(newRelayURL)
	}
	d.mu.Unlock()

	d.logger.Printf("Konfiguration aktualisiert (Relay: %s, Aktive Ziele: %s)",
		protocol.DisplayRelayURL(newRelayURL), strings.Join(d.ActiveTargetNames(), ", "))
}

func (d *Daemon) currentRelay() RelayAPI {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.relay
}

// TestTarget runs a live connectivity/writability check for a single candidate target config.
func (d *Daemon) TestTarget(ctx context.Context, name string, candidate config.TargetsConfig) error {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "paperless":
		if strings.TrimSpace(candidate.Paperless.URL) == "" || strings.TrimSpace(candidate.Paperless.APIToken) == "" {
			return errors.New("Paperless-ngx URL und API-Token müssen ausgefüllt sein")
		}
		candidate.Paperless.Enabled = true
		return target.NewPaperless(candidate.Paperless).HealthCheck(ctx)
	case "nextcloud":
		if strings.TrimSpace(candidate.Nextcloud.URL) == "" ||
			strings.TrimSpace(candidate.Nextcloud.Username) == "" ||
			strings.TrimSpace(candidate.Nextcloud.AppPassword) == "" {
			return errors.New("Nextcloud URL, Benutzername und App-Passwort müssen ausgefüllt sein")
		}
		candidate.Nextcloud.Enabled = true
		return target.NewNextcloud(candidate.Nextcloud).HealthCheck(ctx)
	case "folder", "lokal":
		if strings.TrimSpace(candidate.Folder.Path) == "" {
			return errors.New("Lokaler Ordnerpfad muss ausgefüllt sein")
		}
		candidate.Folder.Enabled = true
		return target.NewFolder(candidate.Folder).HealthCheck(ctx)
	case "obsidian":
		if strings.TrimSpace(candidate.Obsidian.VaultPath) == "" {
			return errors.New("Obsidian Vault-Pfad muss ausgefüllt sein")
		}
		candidate.Obsidian.Enabled = true
		return target.NewObsidian(candidate.Obsidian).HealthCheck(ctx)
	default:
		return fmt.Errorf("unbekanntes Ziel: %q", name)
	}
}

// DeliverDirect delivers a drop directly from the local Web UI to one or more selected targets.
func (d *Daemon) DeliverDirect(ctx context.Context, targetNames []string, item target.DropItem) ([]target.Result, error) {
	if len(targetNames) == 0 {
		return nil, errors.New("bitte mindestens ein Ziel auswählen")
	}
	if item.Timestamp.IsZero() {
		item.Timestamp = time.Now()
	}

	d.mu.RLock()
	backends := d.backends
	d.mu.RUnlock()

	var results []target.Result
	var errs []string

	for _, rawName := range targetNames {
		name := strings.ToLower(strings.TrimSpace(rawName))
		b := backends[name]
		if b == nil || !b.Enabled() {
			errs = append(errs, fmt.Sprintf("%s: nicht aktiviert", name))
			continue
		}
		res, err := b.Handle(ctx, item)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			_ = d.store.RecordDrop(state.DropRecord{
				Timestamp: item.Timestamp,
				Sender:    item.SenderName,
				Target:    name,
				Summary:   summarizeItem(item),
				Status:    "Fehler",
			})
			continue
		}
		results = append(results, res)
		_ = d.store.RecordDrop(state.DropRecord{
			Timestamp: item.Timestamp,
			Sender:    item.SenderName,
			Target:    res.Target,
			Summary:   res.Summary,
			Status:    "OK",
		})
	}

	if len(errs) > 0 {
		return results, errors.New(strings.Join(errs, "; "))
	}
	return results, nil
}

// QRPayload returns the Adlos group-only bot onboarding QR payload for this daemon instance.
func (d *Daemon) QRPayload() protocol.QRPayload {
	cfg := d.Config()
	return protocol.NewQRPayload(d.store.BotID(), cfg.Server.BotName, cfg.EffectiveRelayURL(), d.store.EncryptionKey())
}

// ActiveTargetNames returns the sorted list of enabled target names.
func (d *Daemon) ActiveTargetNames() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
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
	cfg := d.Config()
	rooms := d.store.Rooms().List()
	roomSummaries := make([]webui.RoomSummary, 0, len(rooms))
	for _, r := range rooms {
		roomSummaries = append(roomSummaries, webui.RoomSummary{
			RoomID:     r.RoomID,
			RoomName:   r.RoomName,
			FolderName: r.FolderName,
			InvitedBy:  r.InvitedBy,
			JoinedAt:   r.JoinedAt,
		})
	}
	d.mu.RLock()
	aiActive := d.aiProvider != nil
	aiName := ""
	if d.aiProvider != nil {
		aiName = d.aiProvider.Name()
	}
	d.mu.RUnlock()
	return webui.StatusSnapshot{
		BotName:       cfg.Server.BotName,
		BotID:         d.store.BotID(),
		RelayURL:      protocol.DisplayRelayURL(cfg.EffectiveRelayURL()),
		PairingActive: pairingActive,
		PeerCount:     d.store.PeerCount(),
		RoomCount:     len(roomSummaries),
		Rooms:         roomSummaries,
		AIActive:      aiActive,
		AIProvider:    aiName,
		ActiveTargets: d.ActiveTargetNames(),
		RecentDrops:   d.store.RecentDrops(10),
		Uptime:        time.Since(d.startedAt).Round(time.Second).String(),
	}
}

// Pair waits until a valid handshake is received and processed, or ctx is canceled.
func (d *Daemon) Pair(ctx context.Context) (*state.Peer, error) {
	ticker := time.NewTicker(d.Config().PollDuration())
	defer ticker.Stop()

	for {
		peers, err := d.PollHandshakes(ctx, true)
		if err != nil {
			d.logger.Printf("Handshake-Abfrage fehlgeschlagen: %s", protocol.RedactRelayError(err))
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
	cfg := d.Config()
	ticker := time.NewTicker(cfg.PollDuration())
	defer ticker.Stop()

	d.logger.Printf("adlos-drop gestartet (Bot-ID: %s, Relay: %s, Ziele: %s)",
		d.store.BotID(), protocol.DisplayRelayURL(cfg.EffectiveRelayURL()), strings.Join(d.ActiveTargetNames(), ", "))

	// Ensure local and optional remote (Nextcloud) folders exist for all already-registered rooms.
	d.ensureExistingRoomFolders(ctx)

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

// EnablePairing temporarily enables pairing mode for new devices for the given duration.
func (d *Daemon) EnablePairing(dur time.Duration) {
	if dur <= 0 {
		dur = 5 * time.Minute
	}
	d.mu.Lock()
	d.pairingUntil = time.Now().Add(dur)
	d.mu.Unlock()
	d.logger.Printf("Pairing-Modus für %s aktiviert.", dur.Round(time.Second))
}

// IsPairingActive reports whether pairing for new unknown devices is currently active.
func (d *Daemon) IsPairingActive(allowPairFlag bool) bool {
	d.mu.RLock()
	cfg := d.cfg
	until := d.pairingUntil
	d.mu.RUnlock()
	return allowPairFlag || time.Now().Before(until) || (cfg.Security.AllowInitialPairing && d.store.PeerCount() == 0)
}

// Tick executes one polling cycle for handshakes, group invites, active drop rooms, and legacy 1:1 messages.
func (d *Daemon) Tick(ctx context.Context, allowPairFlag bool) {
	allowNewPeers := d.IsPairingActive(allowPairFlag)
	// Always poll handshakes: new unknown peers are only accepted when allowNewPeers is true,
	// while already-paired (allowlisted) peers may re-pair (key rotation / re-added contact).
	if _, err := d.PollHandshakes(ctx, allowNewPeers); err != nil {
		d.logger.Printf("Handshake-Fehler: %s", protocol.RedactRelayError(err))
	}
	if _, err := d.PollGroupInvites(ctx); err != nil {
		d.logger.Printf("Gruppeneinladungs-Fehler: %s", protocol.RedactRelayError(err))
	}
	if err := d.PollGroupRooms(ctx); err != nil {
		d.logger.Printf("Drop-Raum-Abruf fehlgeschlagen: %s", protocol.RedactRelayError(err))
	}
	if err := d.PollMessages(ctx); err != nil {
		d.logger.Printf("Nachrichten-Abruf fehlgeschlagen: %s", protocol.RedactRelayError(err))
	}
}

// PollHandshakes fetches and processes pending handshakes addressed to this bot.
// When allowNewPeers is false, only already-paired peers may re-pair (e.g. after re-scanning the QR code).
func (d *Daemon) PollHandshakes(ctx context.Context, allowNewPeers bool) ([]state.Peer, error) {
	if !allowNewPeers && d.store.PeerCount() == 0 {
		return nil, nil
	}
	records, err := d.currentRelay().ListHandshakes(ctx)
	if err != nil {
		return nil, err
	}

	cfg := d.Config()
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
		if !cfg.IsSenderAllowed(hs.SenderID, senderName) {
			d.logger.Printf("Handshake von %q (%s) abgelehnt: nicht in allowed_senders", senderName, hs.SenderID)
			continue
		}

		canonicalRoom := protocol.DeriveRoomID(hs.SenderID, botID)
		existing, alreadyPaired := d.store.PeerBySender(hs.SenderID)
		if !alreadyPaired && !allowNewPeers {
			d.logger.Printf("Neuer Handshake von %q (%s) ignoriert: Pairing-Modus nicht aktiv", senderName, hs.SenderID)
			continue
		}
		isDuplicateAltHandshake := alreadyPaired && existing.RoomKey == hs.RoomKey

		peer := state.Peer{
			SenderID:   hs.SenderID,
			SenderName: senderName,
			RoomID:     canonicalRoom,
			RoomKey:    hs.RoomKey,
			PairedAt:   time.Now().UTC(),
		}
		if err := d.store.UpsertPeer(peer); err != nil {
			d.logger.Printf("Peer konnte nicht gespeichert werden: %v", err)
			continue
		}

		if !isDuplicateAltHandshake {
			confirmMsg := fmt.Sprintf(
				"✅ Gekoppelt mit %s!\nAktive Ziele: %s\nSende Dateien, Fotos, Sprachnotizen oder Text. Tippe /help für Befehle.",
				cfg.Server.BotName,
				strings.Join(d.ActiveTargetNames(), ", "),
			)
			if err := d.sendEncryptedReply(ctx, peer, rec.Room, confirmMsg); err != nil {
				d.logger.Printf("Bestätigung an %s fehlgeschlagen: %v", peer.SenderName, err)
			}
			d.logger.Printf("Neuer Kontakt gekoppelt: %s (ID: %s, Room: %s)", peer.SenderName, peer.SenderID, peer.RoomID)
			paired = append(paired, peer)
		}

		if err := d.currentRelay().DeleteMessage(ctx, rec.ID); err != nil {
			d.logger.Printf("Handshake-Record %s konnte nicht vom Relay gelöscht werden: %v", rec.ID, err)
		}
	}
	return paired, nil
}

// PollMessages fetches and processes messages across all paired rooms.
func (d *Daemon) PollMessages(ctx context.Context) error {
	roomIDs := d.store.RoomIDs()
	if len(roomIDs) == 0 {
		return nil
	}
	records, err := d.currentRelay().ListRoomMessages(ctx, roomIDs)
	if err != nil {
		return err
	}

	cfg := d.Config()
	for _, rec := range records {
		if rec.Type == "handshake" || rec.Type == "group_invite" {
			continue
		}
		if d.isOwnRecord(cfg, rec) {
			continue
		}
		if _, isGroupRoom := d.store.Rooms().Get(rec.Room); isGroupRoom {
			continue
		}
		peer, ok := d.store.PeerByRoom(rec.Room)
		if !ok {
			continue
		}
		if !cfg.IsSenderAllowed(peer.SenderID, peer.SenderName) {
			d.logger.Printf("Nachricht %s von %s ignoriert (nicht in Allowlist)", rec.ID, peer.SenderID)
			continue
		}
		d.processRecord(ctx, peer, rec)
	}
	return nil
}

func (d *Daemon) isOwnRecord(cfg *config.Config, rec relay.Record) bool {
	if d.store.IsSent(rec.ID) {
		return true
	}
	if rec.Sender == cfg.Server.BotName || rec.Sender == d.store.BotID() {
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
			// If there is no file and text is not in <iv>:<ct> format (e.g. Adlos JSON/control/unpair record),
			// clean it up from the relay so it neither loops forever nor breaks re-pairing.
			trimmedText := strings.TrimSpace(rec.Text)
			if strings.TrimSpace(rec.File) == "" && (strings.Count(trimmedText, ":") != 1 || strings.HasPrefix(trimmedText, "{")) {
				d.logger.Printf("Nicht-verschlüsselter Steuer-Record %s (type=%q) vom Relay bereinigt.", rec.ID, rec.Type)
				_ = d.currentRelay().DeleteMessage(ctx, rec.ID)
				return
			}
			d.logger.Printf("Entschlüsselung Text (Record %s, type=%q) fehlgeschlagen: %v", rec.ID, rec.Type, err)
			return
		}
	}

	var fileData []byte
	if strings.TrimSpace(rec.File) != "" {
		encBytes, dlErr := d.currentRelay().DownloadFile(ctx, rec.ID, rec.File)
		if dlErr != nil {
			d.logger.Printf("Download Anhang (Record %s) fehlgeschlagen: %v", rec.ID, dlErr)
			return
		}
		fileData, err = protocol.DecryptBytes(encBytes, roomKey)
		if err != nil {
			d.logger.Printf("Entschlüsselung Anhang (Record %s) fehlgeschlagen: %v", rec.ID, err)
			_ = d.sendEncryptedReply(ctx, peer, rec.Room, "❌ Anhang konnte nicht entschlüsselt werden.")
			return
		}
	}

	if decryptedText == "" && len(fileData) == 0 {
		_ = d.currentRelay().DeleteMessage(ctx, rec.ID)
		return
	}

	d.mu.RLock()
	cfg := d.cfg
	rt := d.router
	backends := d.backends
	d.mu.RUnlock()

	userCfg, _ := cfg.UserFor(peer.SenderID, peer.SenderName)
	dec, routeErr := rt.Route(decryptedText, rec.File, userCfg.DefaultTarget)
	if routeErr != nil {
		_ = d.sendEncryptedReply(ctx, peer, rec.Room, "⚠️ "+routeErr.Error())
		_ = d.currentRelay().DeleteMessage(ctx, rec.ID)
		return
	}

	if dec.Command != "" {
		reply := d.handleCommand(ctx, dec.Command)
		if err := d.sendEncryptedReply(ctx, peer, rec.Room, reply); err != nil {
			d.logger.Printf("Antwort auf %s fehlgeschlagen: %v", dec.Command, err)
		}
		_ = d.currentRelay().DeleteMessage(ctx, rec.ID)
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
		backend := backends[targetName]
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
		if err := d.sendEncryptedReply(ctx, peer, rec.Room, strings.Join(replies, "\n")); err != nil {
			d.logger.Printf("Antwort senden fehlgeschlagen: %v", err)
		}
	}

	if allSucceeded {
		if err := d.currentRelay().DeleteMessage(ctx, rec.ID); err != nil {
			d.logger.Printf("Record %s konnte nicht vom Relay gelöscht werden: %v", rec.ID, err)
		}
	}
}

func (d *Daemon) handleCommand(ctx context.Context, cmd string) string {
	d.mu.RLock()
	cfg := d.cfg
	backends := d.backends
	d.mu.RUnlock()

	switch cmd {
	case "/help":
		return strings.Join([]string{
			"📖 *Adlos Drop Hilfe*",
			"• Sende einfach Fotos, PDFs, Dateien, Sprachnotizen oder Text.",
			"• Explizite Zielwahl per Hashtag: #paperless, #nextcloud, #obsidian, #lokal (bzw. #folder)",
			"• Beispiel: `#paperless #steuer Rechnung Handwerker` (mit Foto/PDF)",
			"",
			"Befehle:",
			"• `/help` – Diese Hilfe",
			"• `/targets` – Aktive Ziele & Routing-Regeln",
			"• `/status` – Verbindung zu Paperless, Nextcloud, Ordnern & Vault testen",
			"• `/update` – Auf neue `adlos-drop`-Version auf GitHub prüfen",
			"• `/recent` – Letzte 5 verarbeitete Drops anzeigen",
		}, "\n")

	case "/targets":
		var lines []string
		lines = append(lines, "🎯 *Konfigurierte Ziele:*")
		for _, name := range allTargetOrder {
			b := backends[name]
			if b != nil && b.Enabled() {
				lines = append(lines, fmt.Sprintf("• ✅ %s (aktiv)", name))
			} else {
				lines = append(lines, fmt.Sprintf("• ⚪ %s (deaktiviert)", name))
			}
		}
		lines = append(lines, fmt.Sprintf("\nSmart-Routing: Dokumente → %s | Text → %s | Medien → %s",
			cfg.Routing.DocumentsTarget, cfg.Routing.TextTarget, cfg.Routing.MediaTarget))
		return strings.Join(lines, "\n")

	case "/status":
		var lines []string
		lines = append(lines, fmt.Sprintf("🩺 *Adlos Drop Status* (Uptime: %s, Gekoppelte Geräte: %d)",
			time.Since(d.startedAt).Round(time.Second), d.store.PeerCount()))
		relayLabel := protocol.DisplayRelayURL(cfg.EffectiveRelayURL())
		if err := d.currentRelay().HealthCheck(ctx); err != nil {
			lines = append(lines, fmt.Sprintf("• ❌ Relay (%s): %s", relayLabel, protocol.RedactRelayError(err)))
		} else {
			lines = append(lines, fmt.Sprintf("• ✅ Relay (%s): erreichbar", relayLabel))
		}
		for _, name := range allTargetOrder {
			b := backends[name]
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

func (d *Daemon) sendEncryptedReply(ctx context.Context, peer state.Peer, roomID, plaintext string) error {
	if roomID == "" {
		roomID = peer.RoomID
	}
	roomKey, err := protocol.DecodeRoomKey(peer.RoomKey)
	if err != nil {
		return err
	}
	encrypted, err := protocol.EncryptText(plaintext, roomKey)
	if err != nil {
		return err
	}
	rec, err := d.currentRelay().CreateMessage(ctx, relay.CreateMessageRequest{
		Room:   roomID,
		Sender: d.Config().Server.BotName,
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
