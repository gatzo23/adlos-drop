package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gatzo23/adlos-drop/internal/ai"
	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/relay"
	"github.com/gatzo23/adlos-drop/internal/state"
)

type multiRoomMockRelay struct {
	mu       sync.Mutex
	records  []relay.Record
	files    map[string][]byte
	uploaded []relay.Record
	deleted  []string
	nextID   int
	server   *httptest.Server
}

func newMultiRoomMockRelay(t *testing.T) *multiRoomMockRelay {
	t.Helper()
	m := &multiRoomMockRelay{
		files: make(map[string][]byte),
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	return m
}

func (m *multiRoomMockRelay) addRecord(rec relay.Record, fileBytes []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records = append(m.records, rec)
	if fileBytes != nil && rec.File != "" {
		m.files[rec.ID+"/"+rec.File] = fileBytes
	}
}

func (m *multiRoomMockRelay) handle(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case r.URL.Path == "/api/health":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":200}`))

	case r.URL.Path == "/api/collections/messages/records" && r.Method == http.MethodGet:
		filter := r.URL.Query().Get("filter")
		sortParam := r.URL.Query().Get("sort")
		var items []relay.Record
		for _, rec := range m.records {
			if strings.Contains(filter, "type='handshake'") && rec.Type != "handshake" {
				continue
			}
			if strings.Contains(filter, "type='group_invite'") && rec.Type != "group_invite" {
				continue
			}
			if strings.Contains(filter, "room='") && !strings.Contains(filter, "room='"+rec.Room+"'") {
				continue
			}
			items = append(items, rec)
		}
		if sortParam == "-created" {
			for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
				items[i], items[j] = items[j], items[i]
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(relay.ListResponse{Items: items, TotalItems: len(items)})

	case r.URL.Path == "/api/collections/messages/records" && r.Method == http.MethodPost:
		ct := r.Header.Get("Content-Type")
		m.nextID++
		id := fmt.Sprintf("bot_rec_%d", m.nextID)
		var rec relay.Record

		if strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			rec = relay.Record{
				ID:     id,
				Room:   r.FormValue("room"),
				Sender: r.FormValue("sender"),
				Type:   r.FormValue("type"),
				Text:   r.FormValue("text"),
			}
			f, hdr, err := r.FormFile("file")
			if err == nil {
				defer f.Close()
				data, _ := io.ReadAll(f)
				rec.File = hdr.Filename
				m.files[id+"/"+hdr.Filename] = data
			}
		} else {
			var req relay.CreateMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			rec = relay.Record{
				ID:     id,
				Room:   req.Room,
				Sender: req.Sender,
				Type:   req.Type,
				Text:   req.Text,
			}
		}
		m.records = append(m.records, rec)
		m.uploaded = append(m.uploaded, rec)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rec)

	case strings.HasPrefix(r.URL.Path, "/api/collections/messages/records/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/api/collections/messages/records/")
		m.deleted = append(m.deleted, id)
		filtered := m.records[:0]
		for _, rec := range m.records {
			if rec.ID != id {
				filtered = append(filtered, rec)
			}
		}
		m.records = filtered
		w.WriteHeader(http.StatusNoContent)

	case strings.HasPrefix(r.URL.Path, "/api/files/messages/") && r.Method == http.MethodGet:
		key := strings.TrimPrefix(r.URL.Path, "/api/files/messages/")
		data, ok := m.files[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)

	default:
		http.NotFound(w, r)
	}
}

type mockAI struct{}

func (m *mockAI) Name() string { return "mock-ai" }
func (m *mockAI) Complete(_ context.Context, req ai.Request) (ai.Response, error) {
	switch {
	case strings.Contains(req.SystemPrompt, "Dokumenten-Scanner"):
		if strings.Contains(req.UserPrompt, "Telekom") {
			return ai.Response{Text: `{"document_name":"Telekom Rechnung","document_date":"2026-12-01"}`}, nil
		}
		return ai.Response{Text: `{"document_name":"Baumarkt Beleg","document_date":""}`}, nil

	case strings.Contains(req.UserPrompt, "Neuer /add-Eintrag"):
		return ai.Response{
			Text: `{"updated_data":{"stunden":[{"datum":"2026-12-11","h":4,"text":"Montage"}]},"summary":"4 Stunden Montage erfasst"}`,
		}, nil

	case strings.Contains(req.UserPrompt, "erstelle die Rechnung"):
		return ai.Response{
			Text: `{"mode":"document","filename":"2026-12-11_Rechnung_Steuer","markdown":"# Rechnung\n\n| Leistung | Stunden |\n| --- | --- |\n| Montage | 4 h |\n\nSumme: 400,00 €","answer":""}`,
		}, nil

	default:
		return ai.Response{
			Text: `{"mode":"answer","filename":"","markdown":"","answer":"Bisher sind 4 Stunden Montage angefallen."}`,
		}, nil
	}
}

func TestDaemonMultiRoomInviteUploadAddAIAndLoopProtection(t *testing.T) {
	mockPB := newMultiRoomMockRelay(t)
	tmpDir := t.TempDir()
	baseDropsDir := filepath.Join(tmpDir, "drops")
	statePath := filepath.Join(tmpDir, "state.json")

	cfg := config.Default()
	cfg.Server.URL = mockPB.server.URL
	cfg.StatePath = statePath
	cfg.Targets.Folder.Enabled = true
	cfg.Targets.Folder.Path = baseDropsDir

	store, err := state.Open(statePath)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	d := New(cfg, store, relay.NewClient(mockPB.server.URL), log.New(io.Discard, "", 0))
	d.SetAIProvider(&mockAI{})

	// 1. Verify QR payload format has action=adlos_bot and group_only=true.
	qrPayload := d.QRPayload()
	if qrPayload.Action != protocol.ActionAdlosBot || !qrPayload.GroupOnly || qrPayload.EncryptionKey == "" {
		t.Fatalf("invalid bot QR payload: %+v", qrPayload)
	}

	// 2. Send two group_invite messages:
	//    - Room A ("Steuer 2026") encrypted with bot's encryption_key
	//    - Room B ("../../evil/Baustelle") encrypted with a handshake room_key
	botEncKeyBytes, _ := protocol.DecodeRoomKey(store.EncryptionKey())
	roomAKeyB64, _ := protocol.GenerateRoomKey()
	roomAKeyBytes, _ := protocol.DecodeRoomKey(roomAKeyB64)
	roomBKeyB64, _ := protocol.GenerateRoomKey()
	roomBKeyBytes, _ := protocol.DecodeRoomKey(roomBKeyB64)

	hsKeyB64, _ := protocol.GenerateRoomKey()
	hsKeyBytes, _ := protocol.DecodeRoomKey(hsKeyB64)
	directRoom := protocol.DeriveRoomID("kai_user", store.BotID())
	hsJSON, _ := json.Marshal(protocol.HandshakePayload{
		Type:       "handshake",
		SenderID:   "kai_user",
		SenderName: "Kai",
		RoomKey:    hsKeyB64,
		ServerURL:  mockPB.server.URL,
	})
	mockPB.addRecord(relay.Record{
		ID:     "hs_kai",
		Room:   directRoom,
		Sender: "Kai",
		Type:   "handshake",
		Text:   string(hsJSON),
	}, nil)

	invAJSON, _ := json.Marshal(protocol.GroupInvitePayload{
		Action:     protocol.ActionAdlosGroup,
		ID:         "g_steuer_01",
		Name:       "Steuer 2026",
		GroupKey:   roomAKeyB64,
		HomeServer: mockPB.server.URL,
		InvitedBy:  "Kai",
	})
	encInvA, _ := protocol.EncryptText(string(invAJSON), botEncKeyBytes)
	mockPB.addRecord(relay.Record{
		ID:     "inv_a",
		Room:   store.BotID(),
		Sender: "Kai",
		Type:   "group_invite",
		Text:   encInvA,
	}, nil)

	invBJSON, _ := json.Marshal(protocol.GroupInvitePayload{
		Action:     protocol.ActionAdlosGroup,
		ID:         "g_baustelle_02",
		Name:       "../../evil/Baustelle",
		GroupKey:   roomBKeyB64,
		HomeServer: mockPB.server.URL,
		InvitedBy:  "Kai",
	})
	encInvB, _ := protocol.EncryptText(string(invBJSON), hsKeyBytes)
	mockPB.addRecord(relay.Record{
		ID:     "inv_b",
		Room:   directRoom,
		Sender: "Kai",
		Type:   "group_invite",
		Text:   encInvB,
	}, nil)

	// Run one Tick: handshake + both group_invites should register both rooms!
	d.Tick(context.Background(), true)

	if store.Rooms().Count() != 2 {
		t.Fatalf("expected 2 registered rooms, got %d", store.Rooms().Count())
	}
	roomA, okA := store.Rooms().Get("g_steuer_01")
	roomB, okB := store.Rooms().Get("g_baustelle_02")
	if !okA || !okB {
		t.Fatalf("missing registered rooms: okA=%v okB=%v", okA, okB)
	}
	dirA := filepath.Join(baseDropsDir, roomA.FolderName)
	dirB := filepath.Join(baseDropsDir, roomB.FolderName)
	if _, err := os.Stat(dirA); err != nil {
		t.Fatalf("roomA dir missing: %v", err)
	}
	if _, err := os.Stat(dirB); err != nil {
		t.Fatalf("roomB dir missing: %v", err)
	}
	if strings.Contains(roomB.FolderName, "..") || strings.ContainsAny(roomB.FolderName, `/\`) {
		t.Fatalf("unsafe folder name for roomB: %q", roomB.FolderName)
	}

	// Reset uploaded tracker after handshake confirmation.
	mockPB.mu.Lock()
	mockPB.uploaded = nil
	mockPB.deleted = nil
	mockPB.mu.Unlock()

	// 3. Post messages into Room A and Room B simultaneously:
	//    - Room A: encrypted file upload + normal chat message (ignored!) + /add + /ai (document) + /ai (question)
	//    - Room B: unencrypted file fallback upload
	encDocA, _ := protocol.EncryptBytes([]byte("Telekom Rechnung Dezember 2026"), roomAKeyBytes)
	mockPB.addRecord(relay.Record{
		ID:     "msg_file_a",
		Room:   roomA.RoomID,
		Sender: "Kai",
		Type:   "file",
		File:   "scan.txt",
	}, encDocA)

	encChatA, _ := protocol.EncryptText("Hallo zusammen, hast du den Beleg schon gesehen?", roomAKeyBytes)
	mockPB.addRecord(relay.Record{
		ID:     "msg_chat_ignore",
		Room:   roomA.RoomID,
		Sender: "Anna",
		Type:   "text",
		Text:   encChatA,
	}, nil)

	encAddA, _ := protocol.EncryptText("/add 4 Stunden Montage heute", roomAKeyBytes)
	mockPB.addRecord(relay.Record{
		ID:     "msg_add_a",
		Room:   roomA.RoomID,
		Sender: "Kai",
		Type:   "text",
		Text:   encAddA,
	}, nil)

	encAIDoc, _ := protocol.EncryptText("/ai erstelle die Rechnung zu diesem Raum", roomAKeyBytes)
	mockPB.addRecord(relay.Record{
		ID:     "msg_ai_doc",
		Room:   roomA.RoomID,
		Sender: "Kai",
		Type:   "text",
		Text:   encAIDoc,
	}, nil)

	encAIAsk, _ := protocol.EncryptText("/ai wie viele Stunden sind bisher angefallen?", roomAKeyBytes)
	mockPB.addRecord(relay.Record{
		ID:     "msg_ai_ask",
		Room:   roomA.RoomID,
		Sender: "Anna",
		Type:   "text",
		Text:   encAIAsk,
	}, nil)

	// Room B unencrypted file fallback!
	mockPB.addRecord(relay.Record{
		ID:     "msg_file_b_plain",
		Room:   roomB.RoomID,
		Sender: "Kai",
		Type:   "file",
		File:   "beleg.txt",
	}, []byte("Quittung Baumarkt unverschlüsselt"))

	// Execute group room poll!
	if err := d.PollGroupRooms(context.Background()); err != nil {
		t.Fatalf("PollGroupRooms: %v", err)
	}

	// Verify Room A files:
	// - 2026-12-01_Telekom_Rechnung.txt
	// - data.json
	// - 2026-12-11_Rechnung_Steuer.md
	// - 2026-12-11_Rechnung_Steuer.pdf
	for _, fname := range []string{
		"2026-12-01_Telekom_Rechnung.txt",
		"data.json",
		"2026-12-11_Rechnung_Steuer.md",
		"2026-12-11_Rechnung_Steuer.pdf",
	} {
		p := filepath.Join(dirA, fname)
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected file %s in Room A folder: %v", fname, err)
		}
	}

	// Verify Room B isolated file (unencrypted fallback worked):
	matchesB, _ := filepath.Glob(filepath.Join(dirB, "*_Baumarkt_Beleg.txt"))
	if len(matchesB) != 1 {
		t.Fatalf("expected 1 file in Room B folder, got %v", matchesB)
	}
	bData, _ := os.ReadFile(matchesB[0])
	if string(bData) != "Quittung Baumarkt unverschlüsselt" {
		t.Fatalf("Room B file content mismatch: %q", string(bData))
	}

	// Verify outgoing messages in Room A:
	// Expect EXACTLY 4 outgoing records in Room A:
	//   1) text confirmation for msg_file_a
	//   2) text confirmation for /add
	//   3) file upload (type="file") for /ai document — WITH NO EXTRA TEXT CONFIRMATION!
	//   4) text answer for /ai question
	//   (and ZERO reply for msg_chat_ignore!)
	mockPB.mu.Lock()
	var roomATextReplies []string
	var roomAFileUploads []relay.Record
	var roomBTextReplies []string
	deletedCount := len(mockPB.deleted)
	for _, up := range mockPB.uploaded {
		if up.Room == roomA.RoomID {
			if up.Type == "file" {
				roomAFileUploads = append(roomAFileUploads, up)
			} else if up.Type == "text" {
				pt, decErr := protocol.DecryptText(up.Text, roomAKeyBytes)
				if decErr != nil {
					t.Errorf("failed to decrypt Room A text reply: %v", decErr)
				}
				roomATextReplies = append(roomATextReplies, pt)
			}
		} else if up.Room == roomB.RoomID && up.Type == "text" {
			pt, decErr := protocol.DecryptText(up.Text, roomBKeyBytes)
			if decErr != nil {
				t.Errorf("failed to decrypt Room B text reply: %v", decErr)
			}
			roomBTextReplies = append(roomBTextReplies, pt)
		}
	}
	uploadedPDFBytes := mockPB.files[roomAFileUploads[0].ID+"/"+roomAFileUploads[0].File]
	mockPB.mu.Unlock()

	if deletedCount != 0 {
		t.Fatalf("group room messages must NEVER be deleted from PocketBase, got %d deletes", deletedCount)
	}
	if len(roomATextReplies) != 3 {
		t.Fatalf("expected exactly 3 text replies in Room A (upload confirm + /add confirm + /ai answer, NO reply for chat or /ai doc), got %d: %v",
			len(roomATextReplies), roomATextReplies)
	}
	if len(roomAFileUploads) != 1 {
		t.Fatalf("expected 1 file upload in Room A, got %d", len(roomAFileUploads))
	}
	if roomAFileUploads[0].File != "2026-12-11_Rechnung_Steuer.pdf" {
		t.Fatalf("unexpected uploaded PDF filename: %q", roomAFileUploads[0].File)
	}
	decFileTitle, err := protocol.DecryptText(roomAFileUploads[0].Text, roomAKeyBytes)
	if err != nil || decFileTitle != "2026-12-11_Rechnung_Steuer.pdf" {
		t.Fatalf("unexpected encrypted text on uploaded PDF: err=%v text=%q", err, decFileTitle)
	}
	decPDF, err := protocol.DecryptBytes(uploadedPDFBytes, roomAKeyBytes)
	if err != nil || !bytes.HasPrefix(decPDF, []byte("%PDF-")) {
		t.Fatalf("uploaded PDF bytes could not be decrypted into valid PDF: err=%v len=%d", err, len(decPDF))
	}
	if len(roomBTextReplies) != 1 || !strings.Contains(roomBTextReplies[0], "Gespeichert:") {
		t.Fatalf("expected 1 upload confirmation in Room B, got %v", roomBTextReplies)
	}

	// 4. Loop protection: running Tick() again must NOT reprocess any messages or own bot uploads!
	mockPB.mu.Lock()
	prevUploaded := len(mockPB.uploaded)
	mockPB.mu.Unlock()

	d.Tick(context.Background(), false)

	mockPB.mu.Lock()
	afterUploaded := len(mockPB.uploaded)
	mockPB.mu.Unlock()
	if afterUploaded != prevUploaded {
		t.Fatalf("loop protection failed: expected no new messages on second tick, got %d new", afterUploaded-prevUploaded)
	}
}
