package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/relay"
	"github.com/gatzo23/adlos-drop/internal/state"
)

type mockRelayServer struct {
	mu      sync.Mutex
	records map[string]relay.Record
	files   map[string][]byte
	deleted []string
	created []relay.Record
	nextID  int
	server  *httptest.Server
}

func newMockRelayServer(t *testing.T) *mockRelayServer {
	t.Helper()
	m := &mockRelayServer{
		records: make(map[string]relay.Record),
		files:   make(map[string][]byte),
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockRelayServer) addRecord(rec relay.Record, fileBytes []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[rec.ID] = rec
	if fileBytes != nil && rec.File != "" {
		m.files[rec.ID+"/"+rec.File] = fileBytes
	}
}

func (m *mockRelayServer) handle(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case r.URL.Path == "/api/health":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":200,"message":"API is healthy."}`))

	case r.URL.Path == "/api/collections/messages/records" && r.Method == http.MethodGet:
		filter := r.URL.Query().Get("filter")
		var items []relay.Record
		for _, rec := range m.records {
			if strings.Contains(filter, "type='handshake'") && rec.Type != "handshake" {
				continue
			}
			if strings.Contains(filter, "room='") && !strings.Contains(filter, "room='"+rec.Room+"'") {
				continue
			}
			items = append(items, rec)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(relay.ListResponse{Items: items, TotalItems: len(items)})

	case r.URL.Path == "/api/collections/messages/records" && r.Method == http.MethodPost:
		var req relay.CreateMessageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		m.nextID++
		rec := relay.Record{
			ID:     "bot_msg_" + string(rune('0'+m.nextID)),
			Room:   req.Room,
			Sender: req.Sender,
			Type:   req.Type,
			Text:   req.Text,
		}
		m.records[rec.ID] = rec
		m.created = append(m.created, rec)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rec)

	case strings.HasPrefix(r.URL.Path, "/api/collections/messages/records/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/api/collections/messages/records/")
		delete(m.records, id)
		m.deleted = append(m.deleted, id)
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

func TestDaemonHandshakeDropAndCommands(t *testing.T) {
	mockPB := newMockRelayServer(t)
	tmpDir := t.TempDir()
	dropDir := filepath.Join(tmpDir, "drops")
	vaultDir := filepath.Join(tmpDir, "vault")
	statePath := filepath.Join(tmpDir, "state.json")

	cfg := config.Default()
	cfg.Server.URL = mockPB.server.URL
	cfg.StatePath = statePath
	cfg.Security.AllowedSenders = []string{"alice_id"}
	cfg.Targets.Folder = config.FolderConfig{
		Enabled:         true,
		Path:            dropDir,
		OrganizeByMonth: true,
		SaveTextAsFile:  true,
		TextExtension:   ".txt",
	}
	cfg.Targets.Obsidian = config.ObsidianConfig{
		Enabled:           true,
		VaultPath:         vaultDir,
		Mode:              "daily",
		DailyFolder:       "Daily",
		AttachmentsFolder: "attachments",
		DateFormat:        "2006-01-02",
		TimeFormat:        "15:04",
	}

	store, err := state.Open(statePath)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	client := relay.NewClient(mockPB.server.URL)
	d := New(cfg, store, client, log.New(io.Discard, "", 0))

	// 1. Simulate incoming handshake from Alice and an unauthorized handshake from Eve.
	roomKey := make([]byte, 32)
	_, _ = rand.Read(roomKey)
	roomKeyB64, _ := protocol.EncodeRoomKey(roomKey)

	aliceRoom := protocol.DeriveRoomID("alice_id", store.BotID())
	aliceRoomAlt := protocol.DeriveRoomIDAlt("alice_id", store.BotID())
	hsAlice, _ := json.Marshal(protocol.HandshakePayload{
		Type:       "handshake",
		SenderID:   "alice_id",
		SenderName: "Alice",
		RoomKey:    roomKeyB64,
		ServerURL:  mockPB.server.URL,
	})
	mockPB.addRecord(relay.Record{
		ID:     "hs_alice",
		Room:   aliceRoom,
		Sender: "Alice",
		Type:   "handshake",
		Text:   string(hsAlice),
	}, nil)
	// Adlos Messenger may send a second handshake to the alt ("__") room ID.
	mockPB.addRecord(relay.Record{
		ID:     "hs_alice_alt",
		Room:   aliceRoomAlt,
		Sender: "Alice",
		Type:   "handshake",
		Text:   string(hsAlice),
	}, nil)

	eveRoom := protocol.DeriveRoomID("eve_id", store.BotID())
	hsEve, _ := json.Marshal(protocol.HandshakePayload{
		Type:       "handshake",
		SenderID:   "eve_id",
		SenderName: "Eve",
		RoomKey:    roomKeyB64,
	})
	mockPB.addRecord(relay.Record{
		ID:     "hs_eve",
		Room:   eveRoom,
		Sender: "Eve",
		Type:   "handshake",
		Text:   string(hsEve),
	}, nil)

	paired, err := d.PollHandshakes(context.Background(), true)
	if err != nil {
		t.Fatalf("PollHandshakes: %v", err)
	}
	if len(paired) != 1 || paired[0].SenderID != "alice_id" {
		t.Fatalf("expected only Alice to be paired, got %+v", paired)
	}
	if store.PeerCount() != 1 {
		t.Fatalf("expected 1 persisted peer, got %d", store.PeerCount())
	}

	// Verify handshake was deleted from relay and encrypted confirmation was sent.
	mockPB.mu.Lock()
	if _, stillThere := mockPB.records["hs_alice"]; stillThere {
		t.Fatalf("handshake record hs_alice should have been deleted from relay")
	}
	if len(mockPB.created) != 1 {
		t.Fatalf("expected 1 encrypted confirmation reply, got %d", len(mockPB.created))
	}
	confirmPlain, err := protocol.DecryptText(mockPB.created[0].Text, roomKey)
	mockPB.mu.Unlock()
	if err != nil || !strings.Contains(confirmPlain, "Gekoppelt") {
		t.Fatalf("confirmation decrypt failed or unexpected: err=%v text=%q", err, confirmPlain)
	}

	// 2. Simulate encrypted file + caption drop routed to folder.
	encCaption, _ := protocol.EncryptText("#folder Sprachnotiz Einkauf", roomKey)
	encAudio, _ := protocol.EncryptBytes([]byte("OGG-AUDIO-BYTES"), roomKey)
	mockPB.addRecord(relay.Record{
		ID:     "msg_file_1",
		Room:   aliceRoom,
		Sender: "Alice",
		Type:   "file",
		Text:   encCaption,
		File:   "notiz.ogg",
	}, encAudio)

	if err := d.PollMessages(context.Background()); err != nil {
		t.Fatalf("PollMessages file: %v", err)
	}

	// Verify file saved locally and record deleted from relay.
	matches, _ := filepath.Glob(filepath.Join(dropDir, "*", "*_notiz.ogg"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 decrypted file in dropDir, found %v", matches)
	}
	saved, _ := os.ReadFile(matches[0])
	if string(saved) != "OGG-AUDIO-BYTES" {
		t.Fatalf("decrypted file content mismatch: %q", string(saved))
	}
	mockPB.mu.Lock()
	if _, stillThere := mockPB.records["msg_file_1"]; stillThere {
		t.Fatalf("msg_file_1 should be deleted from relay after delivery")
	}
	mockPB.mu.Unlock()

	// 3. Test /recent and /status commands.
	for _, cmd := range []string{"/help", "/targets", "/status", "/recent"} {
		encCmd, _ := protocol.EncryptText(cmd, roomKey)
		recID := "cmd_" + strings.TrimPrefix(cmd, "/")
		mockPB.addRecord(relay.Record{
			ID:     recID,
			Room:   aliceRoom,
			Sender: "Alice",
			Type:   "text",
			Text:   encCmd,
		}, nil)
	}
	if err := d.PollMessages(context.Background()); err != nil {
		t.Fatalf("PollMessages commands: %v", err)
	}

	mockPB.mu.Lock()
	createdCount := len(mockPB.created)
	lastReplies := make([]string, 0, createdCount)
	for _, c := range mockPB.created {
		if pt, err := protocol.DecryptText(c.Text, roomKey); err == nil {
			lastReplies = append(lastReplies, pt)
		}
	}
	mockPB.mu.Unlock()

	joined := strings.Join(lastReplies, "\n---\n")
	for _, expected := range []string{"Adlos Drop Hilfe", "Konfigurierte Ziele", "Adlos Drop Status", "Letzte Drops"} {
		if !strings.Contains(joined, expected) {
			t.Errorf("expected command replies to contain %q, got:\n%s", expected, joined)
		}
	}
}
