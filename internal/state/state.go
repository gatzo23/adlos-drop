package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gatzo23/adlos-drop/internal/protocol"
)

const (
	maxRecentDrops   = 20
	maxTrackedSentID = 500
)

// Peer represents a paired Adlos Messenger contact and its shared room key.
type Peer struct {
	SenderID   string    `json:"sender_id"`
	SenderName string    `json:"sender_name"`
	RoomID     string    `json:"room_id"`
	RoomKey    string    `json:"room_key"` // 32-byte Base64Url
	PairedAt   time.Time `json:"paired_at"`
}

// DropRecord stores a summary of a processed drop for the /recent command.
type DropRecord struct {
	Timestamp time.Time `json:"timestamp"`
	Sender    string    `json:"sender"`
	Target    string    `json:"target"`
	Summary   string    `json:"summary"`
	Status    string    `json:"status"`
}

type persistedState struct {
	BotID       string           `json:"bot_id"`
	Peers       map[string]*Peer `json:"peers"`
	RecentDrops []DropRecord     `json:"recent_drops,omitempty"`
}

// Store manages thread-safe persistence of bot identity, paired peers, and recent drops.
type Store struct {
	mu          sync.RWMutex
	path        string
	data        persistedState
	sentIDs     map[string]struct{}
	sentIDOrder []string
}

// Open loads an existing state file or initializes a new one with a fresh BotID.
func Open(path string) (*Store, error) {
	s := &Store{
		path: path,
		data: persistedState{
			Peers: make(map[string]*Peer),
		},
		sentIDs: make(map[string]struct{}),
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read state %s: %w", path, err)
		}
		botID, genErr := protocol.GenerateBotID()
		if genErr != nil {
			return nil, genErr
		}
		s.data.BotID = botID
		if saveErr := s.saveLocked(); saveErr != nil {
			return nil, saveErr
		}
		return s, nil
	}

	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if s.data.Peers == nil {
		s.data.Peers = make(map[string]*Peer)
	}
	if s.data.BotID == "" {
		botID, genErr := protocol.GenerateBotID()
		if genErr != nil {
			return nil, genErr
		}
		s.data.BotID = botID
		if saveErr := s.saveLocked(); saveErr != nil {
			return nil, saveErr
		}
	}
	return s, nil
}

// BotID returns the stable bot contact identifier.
func (s *Store) BotID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.BotID
}

// PeerCount returns the number of paired peers.
func (s *Store) PeerCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.data.Peers)
}

// Peers returns a snapshot slice of all paired peers.
func (s *Store) Peers() []Peer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Peer, 0, len(s.data.Peers))
	for _, p := range s.data.Peers {
		out = append(out, *p)
	}
	return out
}

// RoomIDs returns all room IDs (both canonical "_" and alt "__") for currently paired peers.
func (s *Store) RoomIDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]struct{}, len(s.data.Peers)*2)
	out := make([]string, 0, len(s.data.Peers)*2)
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	for _, p := range s.data.Peers {
		add(p.RoomID)
		if p.SenderID != "" && s.data.BotID != "" {
			add(protocol.DeriveRoomID(p.SenderID, s.data.BotID))
			add(protocol.DeriveRoomIDAlt(p.SenderID, s.data.BotID))
		}
	}
	return out
}

// PeerByRoom looks up a paired peer by room ID (matching canonical "_" or alt "__").
func (s *Store) PeerByRoom(roomID string) (Peer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.data.Peers {
		if p.RoomID == roomID || (p.SenderID != "" && s.data.BotID != "" && protocol.MatchesRoom(roomID, p.SenderID, s.data.BotID)) {
			return *p, true
		}
	}
	return Peer{}, false
}

// PeerBySender looks up a paired peer by sender ID.
func (s *Store) PeerBySender(senderID string) (Peer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.data.Peers[senderID]
	if !ok {
		return Peer{}, false
	}
	return *p, true
}

// UpsertPeer saves or updates a paired peer and persists state atomically.
func (s *Store) UpsertPeer(peer Peer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if peer.PairedAt.IsZero() {
		peer.PairedAt = time.Now().UTC()
	}
	cp := peer
	s.data.Peers[peer.SenderID] = &cp
	return s.saveLocked()
}

// RecordDrop appends a processed drop entry to the recent history.
func (s *Store) RecordDrop(rec DropRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Timestamp.IsZero() {
		rec.Timestamp = time.Now()
	}
	s.data.RecentDrops = append(s.data.RecentDrops, rec)
	if len(s.data.RecentDrops) > maxRecentDrops {
		s.data.RecentDrops = s.data.RecentDrops[len(s.data.RecentDrops)-maxRecentDrops:]
	}
	return s.saveLocked()
}

// RecentDrops returns up to limit most recent drops (newest first).
func (s *Store) RecentDrops(limit int) []DropRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := len(s.data.RecentDrops)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]DropRecord, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, s.data.RecentDrops[i])
	}
	return out
}

// MarkSent records an outgoing message record ID so the daemon never processes its own replies.
func (s *Store) MarkSent(recordID string) {
	if recordID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.sentIDs[recordID]; exists {
		return
	}
	s.sentIDs[recordID] = struct{}{}
	s.sentIDOrder = append(s.sentIDOrder, recordID)
	if len(s.sentIDOrder) > maxTrackedSentID {
		oldest := s.sentIDOrder[0]
		s.sentIDOrder = s.sentIDOrder[1:]
		delete(s.sentIDs, oldest)
	}
}

// IsSent returns true if the record ID was created by this daemon.
func (s *Store) IsSent(recordID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.sentIDs[recordID]
	return ok
}

func (s *Store) saveLocked() error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write temp state: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("commit state: %w", err)
	}
	return nil
}
