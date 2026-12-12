package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatzo23/adlos-drop/internal/protocol"
)

func TestStoreStableIdentityAndProcessedPersistence(t *testing.T) {
	tmp := t.TempDir()
	statePath := filepath.Join(tmp, "state.json")

	s1, err := Open(statePath)
	if err != nil {
		t.Fatalf("Open 1: %v", err)
	}
	botID1 := s1.BotID()
	encKey1 := s1.EncryptionKey()
	if botID1 == "" || encKey1 == "" {
		t.Fatalf("expected non-empty botID and encryptionKey")
	}
	if _, err := protocol.DecodeRoomKey(encKey1); err != nil {
		t.Fatalf("generated encryption key invalid: %v", err)
	}
	if err := s1.MarkProcessed("rec_001"); err != nil {
		t.Fatalf("MarkProcessed: %v", err)
	}

	// Re-open from disk: identity and processed IDs must persist across restarts.
	s2, err := Open(statePath)
	if err != nil {
		t.Fatalf("Open 2: %v", err)
	}
	if s2.BotID() != botID1 {
		t.Fatalf("BotID changed across restart: %q != %q", s2.BotID(), botID1)
	}
	if s2.EncryptionKey() != encKey1 {
		t.Fatalf("EncryptionKey changed across restart: %q != %q", s2.EncryptionKey(), encKey1)
	}
	if !s2.IsProcessed("rec_001") {
		t.Fatalf("expected rec_001 to remain processed after restart")
	}
	if s2.IsProcessed("rec_002") {
		t.Fatalf("rec_002 should not be processed")
	}
}

func TestRoomStoreSanitizationPathTraversalAndPersistence(t *testing.T) {
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "drops")
	roomsPath := filepath.Join(tmp, "rooms.json")

	// Path traversal & special characters sanitization tests.
	cases := []struct {
		in       string
		fallback string
		want     string
	}{
		{"Steuer 2026 - Büro", "g_1", "Steuer 2026 - Büro"},
		{"../../../etc/passwd", "g_2", "etc_passwd"},
		{`C:\Windows\System32`, "g_3", "C_Windows_System32"},
		{"Rechnungen: 2026 / Q4?", "g_4", "Rechnungen_ 2026 _ Q4"},
		{"...", "g_fallback", "g_fallback"},
		{"CON", "g_5", "_CON"},
	}
	for _, tc := range cases {
		got := SanitizeRoomFolderName(tc.in, tc.fallback)
		if strings.Contains(got, "..") || strings.ContainsAny(got, `/\:*"<>|?`) {
			t.Fatalf("SanitizeRoomFolderName(%q) produced unsafe segment %q", tc.in, got)
		}
		if got != tc.want {
			t.Errorf("SanitizeRoomFolderName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// RoomDirPath must reject traversal even if someone passes a tampered folderName directly.
	for _, bad := range []string{"../escape", "a/b", `a\b`, "..", ".", ""} {
		if _, err := RoomDirPath(baseDir, bad); err == nil {
			t.Fatalf("expected RoomDirPath to reject %q", bad)
		}
	}

	rs, err := OpenRoomStore(roomsPath)
	if err != nil {
		t.Fatalf("OpenRoomStore: %v", err)
	}
	key1, _ := protocol.GenerateRoomKey()
	key2, _ := protocol.GenerateRoomKey()

	rm1, dir1, err := rs.Upsert(baseDir, Room{
		RoomID:     "g_room1",
		RoomName:   "Steuer 2026 - Büro",
		GroupKey:   key1,
		HomeServer: "https://pb.example.com",
		InvitedBy:  "Kai",
	})
	if err != nil {
		t.Fatalf("Upsert rm1: %v", err)
	}
	if rm1.FolderName != "Steuer 2026 - Büro" {
		t.Fatalf("unexpected folder name: %q", rm1.FolderName)
	}
	if st, statErr := os.Stat(dir1); statErr != nil || !st.IsDir() {
		t.Fatalf("expected room directory %s to be created", dir1)
	}

	// Second room with the same display name gets a non-colliding folder (_2).
	rm2, dir2, err := rs.Upsert(baseDir, Room{
		RoomID:     "g_room2",
		RoomName:   "Steuer 2026 - Büro",
		GroupKey:   key2,
		HomeServer: "https://pb.example.com",
	})
	if err != nil {
		t.Fatalf("Upsert rm2: %v", err)
	}
	if rm2.FolderName != "Steuer 2026 - Büro_2" {
		t.Fatalf("expected collision-protected folder name, got %q", rm2.FolderName)
	}
	if st, statErr := os.Stat(dir2); statErr != nil || !st.IsDir() {
		t.Fatalf("expected second room directory %s to be created", dir2)
	}

	// Traversal attempt in RoomName must stay strictly inside baseDir.
	rm3, dir3, err := rs.Upsert(baseDir, Room{
		RoomID:   "g_evil",
		RoomName: "../../etc/shadow",
		GroupKey: key1,
	})
	if err != nil {
		t.Fatalf("Upsert rm3: %v", err)
	}
	absBase, _ := filepath.Abs(baseDir)
	if !strings.HasPrefix(dir3, absBase+string(filepath.Separator)) {
		t.Fatalf("room dir %q escaped base %q (folder=%q)", dir3, absBase, rm3.FolderName)
	}

	// Reload rooms.json from disk and verify persistence.
	rsReloaded, err := OpenRoomStore(roomsPath)
	if err != nil {
		t.Fatalf("OpenRoomStore reload: %v", err)
	}
	if rsReloaded.Count() != 3 {
		t.Fatalf("expected 3 persisted rooms, got %d", rsReloaded.Count())
	}
	got1, ok := rsReloaded.Get("g_room1")
	if !ok || got1.GroupKey != key1 || got1.FolderName != "Steuer 2026 - Büro" {
		t.Fatalf("reloaded room mismatch: %+v", got1)
	}
}
