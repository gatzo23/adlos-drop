package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/relay"
	"github.com/gatzo23/adlos-drop/internal/room"
	"github.com/gatzo23/adlos-drop/internal/state"
)

const maxParallelRooms = 16

// PollGroupInvites fetches incoming group_invite messages, attempts decryption with the bot's
// encryption_key as well as any remembered handshake room keys, persists valid adlos_group rooms
// in rooms.json, and creates their sanitized subfolders under the configured base storage path.
func (d *Daemon) PollGroupInvites(ctx context.Context) ([]state.Room, error) {
	records, err := d.currentRelay().ListGroupInvites(ctx)
	if err != nil {
		return nil, err
	}

	cfg := d.Config()
	candidateKeys := d.store.CandidateInviteKeys()
	if len(candidateKeys) == 0 {
		return nil, nil
	}

	var joined []state.Room
	for _, rec := range records {
		if rec.Type != "group_invite" || strings.TrimSpace(rec.Text) == "" {
			continue
		}
		if d.isOwnRecord(cfg, rec) || d.store.IsProcessed(rec.ID) {
			continue
		}

		inv, ok := decryptGroupInvite(rec.Text, candidateKeys)
		if !ok {
			// Invite likely belongs to another bot/user on the same relay.
			continue
		}

		senderID := strings.TrimSpace(rec.Sender)
		inviter := strings.TrimSpace(inv.InvitedBy)
		if !cfg.IsSenderAllowed(senderID, inviter) {
			d.logger.Printf("Gruppeneinladung für Raum %q (%s) von %q abgelehnt: nicht in allowed_senders", inv.Name, inv.ID, inviter)
			_ = d.store.MarkProcessed(rec.ID)
			continue
		}

		homeServer := strings.TrimSpace(inv.HomeServer)
		if homeServer == "" {
			homeServer = cfg.EffectiveRelayURL()
		}

		savedRoom, roomDir, upsertErr := d.store.Rooms().Upsert(cfg.BaseStoragePath(), state.Room{
			RoomID:     inv.ID,
			RoomName:   inv.Name,
			GroupKey:   inv.GroupKey,
			HomeServer: homeServer,
			InvitedBy:  inviter,
			JoinedAt:   time.Now().UTC(),
		})
		if upsertErr != nil {
			d.logger.Printf("Drop-Raum %q (%s) konnte nicht registriert werden: %v", inv.Name, inv.ID, upsertErr)
			continue
		}

		if syncErr := d.currentRoomProcessor().EnsureRemoteFolder(ctx, savedRoom.FolderName); syncErr != nil {
			d.logger.Printf("Warnung: Remote-Ordner (Nextcloud) für Raum %q konnte nicht angelegt werden: %v", savedRoom.RoomName, syncErr)
		}

		if markErr := d.store.MarkProcessed(rec.ID); markErr != nil {
			d.logger.Printf("Warnung: Invite-ID %s konnte nicht persistiert werden: %v", rec.ID, markErr)
		}

		d.logger.Printf("Drop-Raum aktiv: %q (ID: %s, Ordner: %s, eingeladen von: %s)",
			savedRoom.RoomName, savedRoom.RoomID, roomDir, savedRoom.InvitedBy)
		joined = append(joined, savedRoom)
	}
	return joined, nil
}

func decryptGroupInvite(encrypted string, keys [][]byte) (*protocol.GroupInvitePayload, bool) {
	for _, key := range keys {
		plain, err := protocol.DecryptText(encrypted, key)
		if err != nil {
			continue
		}
		inv, err := protocol.ParseGroupInvite(plain)
		if err != nil {
			continue
		}
		return inv, true
	}
	return nil, false
}

// PollGroupRooms polls all registered multi-room Drop rooms in parallel.
// Messages within the same room are processed sequentially under a per-room lock,
// while distinct rooms execute concurrently without blocking one another.
func (d *Daemon) PollGroupRooms(ctx context.Context) error {
	rooms := d.store.Rooms().List()
	if len(rooms) == 0 {
		return nil
	}

	sem := make(chan struct{}, maxParallelRooms)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error

	for _, rm := range rooms {
		rm := rm
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := d.pollSingleGroupRoom(ctx, rm); err != nil {
				d.logger.Printf("Fehler beim Abrufen von Raum %q (%s): %s", rm.RoomName, rm.RoomID, protocol.RedactRelayError(err))
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}
		}()
	}

	wg.Wait()
	return firstErr
}

func (d *Daemon) pollSingleGroupRoom(ctx context.Context, rm state.Room) error {
	mu := d.roomLock(rm.RoomID)
	mu.Lock()
	defer mu.Unlock()

	client := d.relayForServer(rm.HomeServer)
	records, err := client.ListRoomMessagesNewest(ctx, rm.RoomID, 100)
	if err != nil {
		return err
	}

	cfg := d.Config()
	for _, rec := range records {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rec.Type == "handshake" || rec.Type == "group_invite" {
			continue
		}
		if d.isOwnRecord(cfg, rec) || d.store.IsProcessed(rec.ID) {
			continue
		}
		d.processGroupRecord(ctx, client, rm, rec)
	}
	return nil
}

func (d *Daemon) processGroupRecord(ctx context.Context, client RelayAPI, rm state.Room, rec relay.Record) {
	groupKey, err := protocol.DecodeRoomKey(rm.GroupKey)
	if err != nil {
		d.logger.Printf("Ungültiger group_key für Raum %q (%s): %v", rm.RoomName, rm.RoomID, err)
		return
	}

	var decryptedText string
	if strings.TrimSpace(rec.Text) != "" {
		pt, decErr := protocol.DecryptText(rec.Text, groupKey)
		if decErr == nil {
			decryptedText = pt
		} else if strings.TrimSpace(rec.File) == "" {
			// Non-file message that cannot be decrypted (e.g. control message) -> mark processed to avoid looping.
			d.logger.Printf("Text in Raum %q (Record %s) konnte nicht entschlüsselt werden: %v", rm.RoomName, rec.ID, decErr)
			_ = d.store.MarkProcessed(rec.ID)
			return
		}
	}

	cfg := d.Config()
	proc := d.currentRoomProcessor()

	// Case 1: Message with file attachment -> Download, decrypt (fallback raw), AI scan & save, mandatory chat reply.
	if strings.TrimSpace(rec.File) != "" {
		rawBytes, dlErr := client.DownloadFile(ctx, rec.ID, rec.File)
		if dlErr != nil {
			d.logger.Printf("Download Anhang in Raum %q (Record %s, Datei %q) fehlgeschlagen: %v",
				rm.RoomName, rec.ID, rec.File, dlErr)
			// Do not mark processed on transient download failure so next tick can retry.
			return
		}

		fileBytes, decErr := protocol.DecryptBytes(rawBytes, groupKey)
		if decErr != nil {
			// Spec: fallback to raw bytes if the attachment arrived unencrypted.
			d.logger.Printf("Hinweis: Anhang %q in Raum %q nicht mit group_key entschlüsselbar (%v) – speichere Rohdaten.",
				rec.File, rm.RoomName, decErr)
			fileBytes = rawBytes
		}

		res, saveErr := proc.HandleFileUpload(ctx, rm, cfg.BaseStoragePath(), rec.File, fileBytes, decryptedText, time.Now())
		if saveErr != nil {
			d.logger.Printf("Speichern der Datei %q in Raum %q fehlgeschlagen: %v", rec.File, rm.RoomName, saveErr)
			_ = d.sendGroupEncryptedText(ctx, client, rm, fmt.Sprintf("❌ Datei konnte nicht gespeichert werden: %v", saveErr))
			_ = d.store.MarkProcessed(rec.ID)
			return
		}

		_ = d.store.MarkProcessed(rec.ID)
		_ = d.store.RecordDrop(state.DropRecord{
			Timestamp: time.Now(),
			Sender:    rec.Sender,
			Target:    "room:" + rm.FolderName,
			Summary:   res.Filename,
			Status:    "OK",
		})

		if sendErr := d.sendGroupEncryptedText(ctx, client, rm, res.ConfirmationText); sendErr != nil {
			d.logger.Printf("Bestätigung in Raum %q fehlgeschlagen: %v", rm.RoomName, sendErr)
		}
		return
	}

	// Case 2: Text-only message -> only /add and /ai commands are handled; normal chat messages are ignored!
	cmd, arg := parseRoomCommand(decryptedText)
	switch cmd {
	case "/add":
		if arg == "" {
			_ = d.sendGroupEncryptedText(ctx, client, rm, "ℹ️ Verwendung: /add <Inhalt>")
			_ = d.store.MarkProcessed(rec.ID)
			return
		}
		addRes, addErr := proc.HandleAddCommand(ctx, rm, cfg.BaseStoragePath(), arg, rec.Sender, time.Now())
		_ = d.store.MarkProcessed(rec.ID)
		if addErr != nil {
			d.logger.Printf("/add in Raum %q fehlgeschlagen: %v", rm.RoomName, addErr)
			_ = d.sendGroupEncryptedText(ctx, client, rm, fmt.Sprintf("❌ /add fehlgeschlagen: %v", addErr))
			return
		}
		if sendErr := d.sendGroupEncryptedText(ctx, client, rm, addRes.ConfirmationText); sendErr != nil {
			d.logger.Printf("/add Bestätigung in Raum %q fehlgeschlagen: %v", rm.RoomName, sendErr)
		}

	case "/ai":
		if arg == "" {
			_ = d.sendGroupEncryptedText(ctx, client, rm, "ℹ️ Verwendung: /ai <Auftrag oder Frage>")
			_ = d.store.MarkProcessed(rec.ID)
			return
		}
		aiRes, aiErr := proc.HandleAICommand(ctx, rm, cfg.BaseStoragePath(), arg, rec.Sender, time.Now())
		_ = d.store.MarkProcessed(rec.ID)
		if aiErr != nil {
			d.logger.Printf("/ai in Raum %q fehlgeschlagen: %v", rm.RoomName, aiErr)
			_ = d.sendGroupEncryptedText(ctx, client, rm, fmt.Sprintf("❌ /ai fehlgeschlagen: %v", aiErr))
			return
		}

		if aiRes.Mode == "document" {
			// Spec: Upload encrypted PDF directly into the room chat WITHOUT any additional text reply!
			if uploadErr := d.sendGroupEncryptedFile(ctx, client, rm, aiRes.PDFFilename, aiRes.PDFBytes); uploadErr != nil {
				d.logger.Printf("PDF-Upload %q in Raum %q fehlgeschlagen: %v", aiRes.PDFFilename, rm.RoomName, uploadErr)
				_ = d.sendGroupEncryptedText(ctx, client, rm, fmt.Sprintf("❌ Dokument %s wurde lokal gespeichert, konnte aber nicht hochgeladen werden: %v", aiRes.PDFFilename, uploadErr))
				return
			}
			_ = d.store.RecordDrop(state.DropRecord{
				Timestamp: time.Now(),
				Sender:    cfg.Server.BotName,
				Target:    "room:" + rm.FolderName,
				Summary:   aiRes.PDFFilename,
				Status:    "OK",
			})
			return
		}

		// Case 2: Direct Q&A answer as encrypted text reply.
		if sendErr := d.sendGroupEncryptedText(ctx, client, rm, aiRes.Answer); sendErr != nil {
			d.logger.Printf("/ai Antwort in Raum %q fehlgeschlagen: %v", rm.RoomName, sendErr)
		}

	default:
		// Normal chat messages without command and without attachment are silently ignored.
		_ = d.store.MarkProcessed(rec.ID)
	}
}

func parseRoomCommand(text string) (cmd string, arg string) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return "", ""
	}
	// Split on first whitespace (spaces, tabs, newlines) so multiline /add or /ai arguments are preserved!
	idx := strings.IndexAny(trimmed, " \t\r\n")
	if idx < 0 {
		lower := strings.ToLower(trimmed)
		if lower == "/add" || lower == "/ai" {
			return lower, ""
		}
		return "", ""
	}
	lower := strings.ToLower(trimmed[:idx])
	if lower != "/add" && lower != "/ai" {
		return "", ""
	}
	return lower, strings.TrimSpace(trimmed[idx+1:])
}

func (d *Daemon) sendGroupEncryptedText(ctx context.Context, client RelayAPI, rm state.Room, plaintext string) error {
	groupKey, err := protocol.DecodeRoomKey(rm.GroupKey)
	if err != nil {
		return err
	}
	encrypted, err := protocol.EncryptText(plaintext, groupKey)
	if err != nil {
		return err
	}
	rec, err := client.CreateMessage(ctx, relay.CreateMessageRequest{
		Room:   rm.RoomID,
		Sender: d.Config().Server.BotName,
		Type:   "text",
		Text:   encrypted,
	})
	if err != nil {
		return err
	}
	if rec != nil {
		d.store.MarkSent(rec.ID)
		_ = d.store.MarkProcessed(rec.ID)
	}
	return nil
}

func (d *Daemon) sendGroupEncryptedFile(ctx context.Context, client RelayAPI, rm state.Room, filename string, plainBytes []byte) error {
	groupKey, err := protocol.DecodeRoomKey(rm.GroupKey)
	if err != nil {
		return err
	}
	encFile, err := protocol.EncryptBytes(plainBytes, groupKey)
	if err != nil {
		return err
	}
	encText, err := protocol.EncryptText(filename, groupKey)
	if err != nil {
		return err
	}
	rec, err := client.CreateFileMessage(ctx, rm.RoomID, d.Config().Server.BotName, "file", encText, filename, encFile)
	if err != nil {
		return err
	}
	if rec != nil {
		d.store.MarkSent(rec.ID)
		_ = d.store.MarkProcessed(rec.ID)
	}
	return nil
}

func (d *Daemon) currentRoomProcessor() *room.Processor {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.roomProc != nil {
		return d.roomProc
	}
	proc := room.NewProcessor(d.aiProvider, d.logger)
	proc.SetRemoteSync(remoteSyncFromBackends(d.backends))
	return proc
}

func (d *Daemon) ensureExistingRoomFolders(ctx context.Context) {
	cfg := d.Config()
	proc := d.currentRoomProcessor()
	for _, rm := range d.store.Rooms().List() {
		if _, err := state.EnsureRoomDir(cfg.BaseStoragePath(), rm.FolderName); err != nil {
			d.logger.Printf("Warnung: Lokaler Ordner für Raum %q konnte nicht erstellt werden: %v", rm.RoomName, err)
		}
		if err := proc.EnsureRemoteFolder(ctx, rm.FolderName); err != nil {
			d.logger.Printf("Warnung: Nextcloud-Ordner für Raum %q konnte nicht erstellt werden: %v", rm.RoomName, err)
		}
	}
}

func (d *Daemon) roomLock(roomID string) *sync.Mutex {
	val, _ := d.roomLocks.LoadOrStore(roomID, &sync.Mutex{})
	return val.(*sync.Mutex)
}

func (d *Daemon) relayForServer(serverURL string) RelayAPI {
	norm := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	primary := d.currentRelay()
	if norm == "" || (primary != nil && strings.EqualFold(strings.TrimRight(primary.BaseURL(), "/"), norm)) {
		return primary
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.extraRelays == nil {
		d.extraRelays = make(map[string]RelayAPI)
	}
	if existing, ok := d.extraRelays[norm]; ok {
		return existing
	}
	client := relay.NewClient(norm)
	d.extraRelays[norm] = client
	return client
}
