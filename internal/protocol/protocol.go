package protocol

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// DefaultRelayURL is the default Adlos PocketBase relay server.
// Can be overridden at build time via -ldflags "-X github.com/gatzo23/adlos-drop/internal/protocol.DefaultRelayURL=...".
var DefaultRelayURL = "https://pb.adlos.de"

// IsDefaultRelay reports whether rawURL is empty or matches the built-in default relay.
func IsDefaultRelay(rawURL string) bool {
	u := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	def := strings.TrimRight(strings.TrimSpace(DefaultRelayURL), "/")
	return u == "" || strings.EqualFold(u, def)
}

// DisplayRelayURL returns a safe display label for UI, logs, and chat.
// The built-in default relay URL is never exposed.
func DisplayRelayURL(rawURL string) string {
	if IsDefaultRelay(rawURL) {
		return "Standard-Relay"
	}
	return strings.TrimRight(strings.TrimSpace(rawURL), "/")
}

// RedactRelayError scrubs the built-in default relay host/URL from error messages
// so it never leaks into logs, API responses, or chat replies.
func RedactRelayError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	def := strings.TrimRight(strings.TrimSpace(DefaultRelayURL), "/")
	if def != "" {
		msg = strings.ReplaceAll(msg, def, "Standard-Relay")
		host := strings.TrimPrefix(strings.TrimPrefix(def, "https://"), "http://")
		if host != "" {
			msg = strings.ReplaceAll(msg, host, "Standard-Relay")
		}
	}
	return msg
}

const (
	// DefaultBotName is the default display name shown in Adlos Messenger.
	DefaultBotName = "Adlos Drop"

	// ActionAdlosContact is the legacy QR action identifier for pairing a 1:1 contact.
	ActionAdlosContact = "adlos_contact"

	// ActionAdlosBot is the QR action identifier for onboarding a bot (group_only).
	ActionAdlosBot = "adlos_bot"

	// ActionAdlosGroup is the action identifier inside a decrypted group_invite payload.
	ActionAdlosGroup = "adlos_group"

	// RoomIDLength is the truncated SHA-256 hex length for Adlos room IDs.
	RoomIDLength = 15

	// RoomKeySize is the required AES-256 key size in bytes.
	RoomKeySize = 32
)

// QRPayload is the JSON payload encoded into the Adlos bot onboarding QR code.
type QRPayload struct {
	Action        string `json:"action"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	HomeServer    string `json:"home_server"`
	EncryptionKey string `json:"encryption_key"`
	GroupOnly     bool   `json:"group_only"`
}

// NewQRPayload constructs a valid Adlos group-only bot QR payload.
func NewQRPayload(botID, name, homeServer, encryptionKey string) QRPayload {
	if strings.TrimSpace(name) == "" {
		name = DefaultBotName
	}
	if strings.TrimSpace(homeServer) == "" {
		homeServer = DefaultRelayURL
	}
	return QRPayload{
		Action:        ActionAdlosBot,
		ID:            strings.TrimSpace(botID),
		Name:          strings.TrimSpace(name),
		HomeServer:    strings.TrimRight(strings.TrimSpace(homeServer), "/"),
		EncryptionKey: strings.TrimSpace(encryptionKey),
		GroupOnly:     true,
	}
}

// GroupInvitePayload represents the decrypted JSON body of an Adlos group_invite message.
type GroupInvitePayload struct {
	Action     string `json:"action"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	GroupKey   string `json:"group_key"`
	HomeServer string `json:"home_server"`
	InvitedBy  string `json:"invited_by"`
}

// ParseGroupInvite parses and validates a decrypted group_invite JSON payload.
func ParseGroupInvite(raw string) (*GroupInvitePayload, error) {
	var inv GroupInvitePayload
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &inv); err != nil {
		return nil, fmt.Errorf("parse group invite json: %w", err)
	}
	if inv.Action != ActionAdlosGroup {
		return nil, fmt.Errorf("unexpected group invite action: %q", inv.Action)
	}
	inv.ID = strings.TrimSpace(inv.ID)
	if inv.ID == "" {
		return nil, errors.New("group invite missing id")
	}
	inv.Name = strings.TrimSpace(inv.Name)
	inv.GroupKey = strings.TrimSpace(inv.GroupKey)
	if inv.GroupKey == "" {
		return nil, errors.New("group invite missing group_key")
	}
	if _, err := DecodeRoomKey(inv.GroupKey); err != nil {
		return nil, fmt.Errorf("invalid group_key: %w", err)
	}
	inv.HomeServer = strings.TrimRight(strings.TrimSpace(inv.HomeServer), "/")
	inv.InvitedBy = strings.TrimSpace(inv.InvitedBy)
	return &inv, nil
}

// MarshalJSONString returns the compact JSON string for QR encoding.
func (p QRPayload) MarshalJSONString() (string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// HandshakePayload represents the JSON body of an Adlos handshake message.
type HandshakePayload struct {
	Type       string `json:"type"`
	SenderID   string `json:"sender_id"`
	SenderName string `json:"sender_name"`
	RoomKey    string `json:"room_key"`
	ServerURL  string `json:"server_url"`
}

// ParseHandshake parses and validates a handshake JSON string.
func ParseHandshake(raw string) (*HandshakePayload, error) {
	var h HandshakePayload
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		return nil, fmt.Errorf("parse handshake json: %w", err)
	}
	if h.Type != "handshake" {
		return nil, fmt.Errorf("unexpected handshake type: %q", h.Type)
	}
	if strings.TrimSpace(h.SenderID) == "" {
		return nil, errors.New("handshake missing sender_id")
	}
	if strings.TrimSpace(h.RoomKey) == "" {
		return nil, errors.New("handshake missing room_key")
	}
	if _, err := DecodeRoomKey(h.RoomKey); err != nil {
		return nil, fmt.Errorf("invalid handshake room_key: %w", err)
	}
	return &h, nil
}

// GenerateBotID generates a stable random contact identifier for the daemon.
func GenerateBotID() (string, error) {
	b := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("generate bot id: %w", err)
	}
	return "adlos_drop_" + hex.EncodeToString(b), nil
}

// GenerateRoomKey generates a cryptographically random 32-byte key encoded as Base64Url.
func GenerateRoomKey() (string, error) {
	b := make([]byte, RoomKeySize)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("generate room key: %w", err)
	}
	return EncodeRoomKey(b)
}

// DeriveRoomID derives the canonical 15-character lowercase hex Adlos room ID
// by lexicographically sorting [idA, idB], joining with "_", and taking the
// first 15 hex characters of SHA-256.
func DeriveRoomID(idA, idB string) string {
	return deriveRoomIDWithSep(idA, idB, "_")
}

// DeriveRoomIDAlt derives the alternative 15-character lowercase hex Adlos room ID
// using "__" as separator.
func DeriveRoomIDAlt(idA, idB string) string {
	return deriveRoomIDWithSep(idA, idB, "__")
}

func deriveRoomIDWithSep(idA, idB, sep string) string {
	a, b := idA, idB
	if a > b {
		a, b = b, a
	}
	sum := sha256.Sum256([]byte(a + sep + b))
	return hex.EncodeToString(sum[:])[:RoomIDLength]
}

// MatchesRoom checks whether roomID matches either DeriveRoomID or DeriveRoomIDAlt.
func MatchesRoom(roomID, idA, idB string) bool {
	return roomID == DeriveRoomID(idA, idB) || roomID == DeriveRoomIDAlt(idA, idB)
}

// DecodeRoomKey decodes a 32-byte Base64Url-encoded room key (padded or unpadded).
func DecodeRoomKey(encoded string) ([]byte, error) {
	s := strings.TrimSpace(encoded)
	if s == "" {
		return nil, errors.New("empty room key")
	}
	// Strip optional '=' padding so RawURLEncoding accepts both padded and unpadded Base64Url.
	trimmed := strings.TrimRight(s, "=")
	key, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil {
		// Fallback for standard base64 if a client ever emits '+' or '/'.
		key, err = base64.RawStdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, fmt.Errorf("decode room key: %w", err)
		}
	}
	if len(key) != RoomKeySize {
		return nil, fmt.Errorf("invalid room key length: got %d bytes, want %d", len(key), RoomKeySize)
	}
	return key, nil
}

// EncodeRoomKey encodes a 32-byte room key using Base64Url (unpadded).
func EncodeRoomKey(key []byte) (string, error) {
	if len(key) != RoomKeySize {
		return "", fmt.Errorf("invalid room key length: got %d bytes, want %d", len(key), RoomKeySize)
	}
	return base64.RawURLEncoding.EncodeToString(key), nil
}

// EncryptText encrypts UTF-8 text with AES-256-CBC (PKCS7 padding) and a random
// 16-byte IV, formatted as "<iv_base64>:<ciphertext_base64>".
func EncryptText(plaintext string, roomKey []byte) (string, error) {
	if len(roomKey) != RoomKeySize {
		return "", fmt.Errorf("invalid room key length: %d", len(roomKey))
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return "", fmt.Errorf("generate iv: %w", err)
	}
	ct, err := encryptCBC([]byte(plaintext), roomKey, iv)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(iv) + ":" + base64.StdEncoding.EncodeToString(ct), nil
}

// DecryptText decrypts an Adlos encrypted text payload formatted as
// "<iv_base64>:<ciphertext_base64>".
func DecryptText(encoded string, roomKey []byte) (string, error) {
	if len(roomKey) != RoomKeySize {
		return "", fmt.Errorf("invalid room key length: %d", len(roomKey))
	}
	parts := strings.Split(strings.TrimSpace(encoded), ":")
	if len(parts) != 2 {
		return "", errors.New("invalid encrypted text format: expected <iv_base64>:<ciphertext_base64>")
	}
	iv, err := decodeFlexibleBase64(parts[0])
	if err != nil {
		return "", fmt.Errorf("decode iv: %w", err)
	}
	if len(iv) != aes.BlockSize {
		return "", fmt.Errorf("invalid iv length: got %d, want %d", len(iv), aes.BlockSize)
	}
	ct, err := decodeFlexibleBase64(parts[1])
	if err != nil {
		return "", fmt.Errorf("decode ciphertext: %w", err)
	}
	pt, err := decryptCBC(ct, roomKey, iv)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

// EncryptBytes encrypts binary file/media content with AES-256-CBC (PKCS7 padding),
// prefixing the random 16-byte IV directly before the ciphertext.
func EncryptBytes(plaintext []byte, roomKey []byte) ([]byte, error) {
	if len(roomKey) != RoomKeySize {
		return nil, fmt.Errorf("invalid room key length: %d", len(roomKey))
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return nil, fmt.Errorf("generate iv: %w", err)
	}
	ct, err := encryptCBC(plaintext, roomKey, iv)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(iv)+len(ct))
	out = append(out, iv...)
	out = append(out, ct...)
	return out, nil
}

// DecryptBytes decrypts binary file/media content where the first 16 bytes are the IV
// and the remaining bytes are AES-256-CBC (PKCS7 padded) ciphertext.
func DecryptBytes(data []byte, roomKey []byte) ([]byte, error) {
	if len(roomKey) != RoomKeySize {
		return nil, fmt.Errorf("invalid room key length: %d", len(roomKey))
	}
	if len(data) < aes.BlockSize*2 {
		return nil, fmt.Errorf("encrypted payload too short: %d bytes", len(data))
	}
	iv := data[:aes.BlockSize]
	ct := data[aes.BlockSize:]
	return decryptCBC(ct, roomKey, iv)
}

func encryptCBC(plaintext, key, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("new aes cipher: %w", err)
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return ct, nil
}

func decryptCBC(ciphertext, key, iv []byte) ([]byte, error) {
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("invalid ciphertext length: %d", len(ciphertext))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("new aes cipher: %w", err)
	}
	pt := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ciphertext)
	return pkcs7Unpad(pt, aes.BlockSize)
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+padLen)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(padLen)
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid padded data length")
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > blockSize || padLen > len(data) {
		return nil, errors.New("invalid pkcs7 padding")
	}
	// Verify all padding bytes without early exit.
	var diff byte
	for i := len(data) - padLen; i < len(data); i++ {
		diff |= data[i] ^ byte(padLen)
	}
	if diff != 0 {
		return nil, errors.New("invalid pkcs7 padding")
	}
	return data[:len(data)-padLen], nil
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}
