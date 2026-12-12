package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gatzo23/adlos-drop/internal/target"
)

// Room represents a dynamically joined Adlos group room persisted in rooms.json.
type Room struct {
	RoomID     string    `json:"room_id"`
	RoomName   string    `json:"room_name"`
	GroupKey   string    `json:"group_key"`
	HomeServer string    `json:"home_server"`
	FolderName string    `json:"folder_name"`
	InvitedBy  string    `json:"invited_by,omitempty"`
	JoinedAt   time.Time `json:"joined_at"`
}

type persistedRooms struct {
	Rooms map[string]*Room `json:"rooms"`
}

// RoomStore manages thread-safe persistence of joined Adlos drop rooms in rooms.json.
type RoomStore struct {
	mu   sync.RWMutex
	path string
	data persistedRooms
}

// OpenRoomStore loads rooms.json or initializes an empty store if it does not exist yet.
func OpenRoomStore(path string) (*RoomStore, error) {
	rs := &RoomStore{
		path: path,
		data: persistedRooms{
			Rooms: make(map[string]*Room),
		},
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rs, nil
		}
		return nil, fmt.Errorf("read rooms %s: %w", path, err)
	}

	if len(strings.TrimSpace(string(raw))) == 0 {
		return rs, nil
	}
	if err := json.Unmarshal(raw, &rs.data); err != nil {
		return nil, fmt.Errorf("parse rooms %s: %w", path, err)
	}
	if rs.data.Rooms == nil {
		rs.data.Rooms = make(map[string]*Room)
	}
	return rs, nil
}

// Path returns the filesystem path to rooms.json.
func (rs *RoomStore) Path() string {
	return rs.path
}

// Count returns the number of registered drop rooms.
func (rs *RoomStore) Count() int {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return len(rs.data.Rooms)
}

// List returns all registered rooms sorted deterministically by RoomID.
func (rs *RoomStore) List() []Room {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	out := make([]Room, 0, len(rs.data.Rooms))
	for _, r := range rs.data.Rooms {
		if r != nil {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].RoomID < out[j].RoomID
	})
	return out
}

// Get returns a room by its room_id.
func (rs *RoomStore) Get(roomID string) (Room, bool) {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	r, ok := rs.data.Rooms[roomID]
	if !ok || r == nil {
		return Room{}, false
	}
	return *r, true
}

// Upsert registers or updates a room, ensures its sanitized subfolder exists directly
// beneath basePath with strict path-traversal protection, and persists rooms.json atomically.
func (rs *RoomStore) Upsert(basePath string, room Room) (Room, string, error) {
	room.RoomID = strings.TrimSpace(room.RoomID)
	if room.RoomID == "" {
		return Room{}, "", errors.New("room_id is required")
	}
	room.RoomName = strings.TrimSpace(room.RoomName)
	if room.RoomName == "" {
		room.RoomName = room.RoomID
	}
	room.GroupKey = strings.TrimSpace(room.GroupKey)
	if room.GroupKey == "" {
		return Room{}, "", errors.New("group_key is required")
	}
	room.HomeServer = strings.TrimRight(strings.TrimSpace(room.HomeServer), "/")

	rs.mu.Lock()
	defer rs.mu.Unlock()

	if existing, exists := rs.data.Rooms[room.RoomID]; exists && existing != nil {
		if room.FolderName == "" && existing.FolderName != "" {
			room.FolderName = existing.FolderName
		}
		if room.JoinedAt.IsZero() {
			room.JoinedAt = existing.JoinedAt
		}
		if room.InvitedBy == "" {
			room.InvitedBy = existing.InvitedBy
		}
	}

	if room.FolderName == "" {
		baseFolder := SanitizeRoomFolderName(room.RoomName, room.RoomID)
		room.FolderName = rs.uniqueFolderNameLocked(baseFolder, room.RoomID)
	} else {
		room.FolderName = SanitizeRoomFolderName(room.FolderName, room.RoomID)
	}

	if room.JoinedAt.IsZero() {
		room.JoinedAt = time.Now().UTC()
	}

	roomDir, err := EnsureRoomDir(basePath, room.FolderName)
	if err != nil {
		return Room{}, "", err
	}

	cp := room
	rs.data.Rooms[room.RoomID] = &cp
	if err := rs.saveLocked(); err != nil {
		return Room{}, "", err
	}
	return cp, roomDir, nil
}

func (rs *RoomStore) uniqueFolderNameLocked(candidate, roomID string) string {
	isTaken := func(name string) bool {
		for id, existing := range rs.data.Rooms {
			if id == roomID || existing == nil {
				continue
			}
			if strings.EqualFold(existing.FolderName, name) {
				return true
			}
		}
		return false
	}
	if !isTaken(candidate) {
		return candidate
	}
	for i := 2; i < 10000; i++ {
		next := fmt.Sprintf("%s_%d", candidate, i)
		if !isTaken(next) {
			return next
		}
	}
	return fmt.Sprintf("%s_%s", candidate, SanitizeRoomFolderName(roomID, "room"))
}

func (rs *RoomStore) saveLocked() error {
	dir := filepath.Dir(rs.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create rooms state dir: %w", err)
	}
	raw, err := json.MarshalIndent(rs.data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal rooms: %w", err)
	}
	tmp := rs.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write temp rooms: %w", err)
	}
	if err := os.Rename(tmp, rs.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("commit rooms: %w", err)
	}
	return nil
}

var windowsReservedFolders = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SanitizeRoomFolderName turns an untrusted Adlos group room name into a clean,
// readable, single-segment directory name while neutralizing path traversal and
// filesystem-forbidden characters across Linux, macOS, and Windows.
func SanitizeRoomFolderName(roomName, fallbackID string) string {
	clean := sanitizeSingleSegment(roomName)
	if clean != "" {
		return clean
	}
	clean = sanitizeSingleSegment(fallbackID)
	if clean != "" {
		return clean
	}
	return "room"
}

func sanitizeSingleSegment(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip null bytes and neutralize any path traversal sequences.
	s = strings.ReplaceAll(s, "\x00", "")
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", "_")
	}

	var b strings.Builder
	b.Grow(len(s))
	lastWasUnderscore := false
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f || !unicode.IsPrint(r):
			continue
		case strings.ContainsRune(`<>:"/\|?*`, r):
			if !lastWasUnderscore {
				b.WriteByte('_')
				lastWasUnderscore = true
			}
		default:
			b.WriteRune(r)
			lastWasUnderscore = (r == '_')
		}
	}

	out := strings.TrimSpace(b.String())
	// Collapse repeated spaces to single space.
	out = strings.Join(strings.Fields(out), " ")
	// Strip leading/trailing dots, underscores, and spaces.
	out = strings.Trim(out, " ._")
	if out == "" || out == "." || out == ".." {
		return ""
	}

	// Guard against Windows reserved device names.
	if _, reserved := windowsReservedFolders[strings.ToUpper(out)]; reserved {
		out = "_" + out
	}

	// Enforce reasonable UTF-8 rune length limit.
	runes := []rune(out)
	if len(runes) > 100 {
		out = strings.TrimRight(string(runes[:100]), " ._")
	}
	return out
}

// RoomDirPath resolves the absolute path for a room folder directly beneath basePath
// and guarantees the resolved directory stays strictly inside basePath.
func RoomDirPath(basePath, folderName string) (string, error) {
	if strings.TrimSpace(basePath) == "" {
		return "", errors.New("base storage path is empty")
	}
	seg := strings.TrimSpace(folderName)
	if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, `/\`) || strings.Contains(seg, "..") {
		return "", fmt.Errorf("invalid room folder name: %q", folderName)
	}
	return target.SafeJoin(basePath, seg)
}

// EnsureRoomDir validates and creates <basePath>/<folderName>.
func EnsureRoomDir(basePath, folderName string) (string, error) {
	dir, err := RoomDirPath(basePath, folderName)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create room directory %s: %w", dir, err)
	}
	return dir, nil
}
