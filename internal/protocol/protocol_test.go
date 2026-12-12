package protocol

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestDeriveRoomID(t *testing.T) {
	idA := "user_z"
	idB := "drop_a"

	got1 := DeriveRoomID(idA, idB)
	got2 := DeriveRoomID(idB, idA)
	if got1 != got2 {
		t.Fatalf("DeriveRoomID not symmetric: %q != %q", got1, got2)
	}
	if len(got1) != 15 {
		t.Fatalf("expected length 15, got %d (%q)", len(got1), got1)
	}

	// Verify exact SHA-256 hex (lowercase) of sorted join with "_".
	sum := sha256.Sum256([]byte("drop_a_user_z"))
	want := hex.EncodeToString(sum[:])[:15]
	if got1 != want {
		t.Fatalf("DeriveRoomID mismatch: got %q, want %q", got1, want)
	}

	// Verify DeriveRoomIDAlt uses "__".
	alt := DeriveRoomIDAlt(idA, idB)
	sumAlt := sha256.Sum256([]byte("drop_a__user_z"))
	wantAlt := hex.EncodeToString(sumAlt[:])[:15]
	if alt != wantAlt {
		t.Fatalf("DeriveRoomIDAlt mismatch: got %q, want %q", alt, wantAlt)
	}
	if !MatchesRoom(got1, idA, idB) || !MatchesRoom(alt, idA, idB) {
		t.Fatalf("MatchesRoom failed for valid room IDs")
	}
	if MatchesRoom("000000000000000", idA, idB) {
		t.Fatalf("MatchesRoom unexpectedly matched invalid room ID")
	}
}

func TestQRPayload(t *testing.T) {
	encKey, err := GenerateRoomKey()
	if err != nil {
		t.Fatalf("GenerateRoomKey: %v", err)
	}
	p := NewQRPayload("adlos_drop_bot", "Adlos Drop", "https://your-pocketbase.example.com/", encKey)
	raw, err := p.MarshalJSONString()
	if err != nil {
		t.Fatalf("MarshalJSONString: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal qr json: %v", err)
	}
	if parsed["action"] != "adlos_bot" {
		t.Errorf("action = %v, want adlos_bot", parsed["action"])
	}
	if parsed["id"] != "adlos_drop_bot" {
		t.Errorf("id = %v, want adlos_drop_bot", parsed["id"])
	}
	if parsed["name"] != "Adlos Drop" {
		t.Errorf("name = %v, want Adlos Drop", parsed["name"])
	}
	if parsed["home_server"] != "https://your-pocketbase.example.com" {
		t.Errorf("home_server = %v, want https://your-pocketbase.example.com", parsed["home_server"])
	}
	if parsed["encryption_key"] != encKey {
		t.Errorf("encryption_key = %v, want %s", parsed["encryption_key"], encKey)
	}
	if parsed["group_only"] != true {
		t.Errorf("group_only = %v, want true", parsed["group_only"])
	}
}

func TestParseGroupInvite(t *testing.T) {
	gKey, err := GenerateRoomKey()
	if err != nil {
		t.Fatal(err)
	}
	valid := `{"action":"adlos_group","id":"g_abc1234567890","name":"Steuer 2026","group_key":"` + gKey + `","home_server":"https://pb.example.com/","invited_by":"Kai"}`
	inv, err := ParseGroupInvite(valid)
	if err != nil {
		t.Fatalf("ParseGroupInvite valid: %v", err)
	}
	if inv.ID != "g_abc1234567890" || inv.Name != "Steuer 2026" || inv.HomeServer != "https://pb.example.com" || inv.InvitedBy != "Kai" {
		t.Fatalf("unexpected parsed invite: %+v", inv)
	}

	if _, err := ParseGroupInvite(`{"action":"other","id":"g_1","group_key":"` + gKey + `"}`); err == nil {
		t.Fatalf("expected error for wrong action")
	}
	if _, err := ParseGroupInvite(`{"action":"adlos_group","id":"","group_key":"` + gKey + `"}`); err == nil {
		t.Fatalf("expected error for empty id")
	}
	if _, err := ParseGroupInvite(`{"action":"adlos_group","id":"g_1","group_key":"too_short"}`); err == nil {
		t.Fatalf("expected error for invalid group_key")
	}
}

func TestRoomKeyBase64Url(t *testing.T) {
	rawKey := make([]byte, 32)
	if _, err := rand.Read(rawKey); err != nil {
		t.Fatal(err)
	}
	unpadded := base64.RawURLEncoding.EncodeToString(rawKey)
	padded := base64.URLEncoding.EncodeToString(rawKey)

	k1, err := DecodeRoomKey(unpadded)
	if err != nil || !bytes.Equal(k1, rawKey) {
		t.Fatalf("DecodeRoomKey(unpadded) failed: err=%v", err)
	}
	k2, err := DecodeRoomKey(padded)
	if err != nil || !bytes.Equal(k2, rawKey) {
		t.Fatalf("DecodeRoomKey(padded) failed: err=%v", err)
	}
	if _, err := DecodeRoomKey(base64.RawURLEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Fatalf("expected error for short room key")
	}
}

func TestTextCryptoRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	cases := []string{
		"",
		"Hallo Welt!",
		"1234567890123456", // exact 16-byte AES block boundary
		"#paperless #steuer Rechnung Handwerker 🧾✅",
		strings.Repeat("Langer Text mit Umlauten äöüß ", 50),
	}

	for _, tc := range cases {
		enc1, err := EncryptText(tc, key)
		if err != nil {
			t.Fatalf("EncryptText(%q): %v", tc, err)
		}
		parts := strings.Split(enc1, ":")
		if len(parts) != 2 {
			t.Fatalf("expected <iv_b64>:<ct_b64>, got %q", enc1)
		}
		iv, err := base64.StdEncoding.DecodeString(parts[0])
		if err != nil || len(iv) != 16 {
			t.Fatalf("invalid IV in encrypted text: len=%d err=%v", len(iv), err)
		}

		enc2, err := EncryptText(tc, key)
		if err != nil {
			t.Fatalf("EncryptText second call: %v", err)
		}
		if enc1 == enc2 {
			t.Fatalf("expected different random IVs for repeated encryption")
		}

		dec, err := DecryptText(enc1, key)
		if err != nil {
			t.Fatalf("DecryptText(%q): %v", tc, err)
		}
		if dec != tc {
			t.Fatalf("roundtrip mismatch: got %q, want %q", dec, tc)
		}
	}

	// Wrong key must fail.
	otherKey := make([]byte, 32)
	_, _ = rand.Read(otherKey)
	enc, _ := EncryptText("secret", key)
	if _, err := DecryptText(enc, otherKey); err == nil {
		t.Fatalf("expected decryption error with wrong key")
	}

	// Malformed payload must fail.
	if _, err := DecryptText("not-a-valid-format", key); err == nil {
		t.Fatalf("expected error on missing colon separator")
	}
}

func TestBytesCryptoRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	payloads := [][]byte{
		{},
		[]byte("PDF-1.7 binary content"),
		bytes.Repeat([]byte{0xAB, 0xCD, 0xEF, 0x01}, 4096),
	}

	for _, p := range payloads {
		enc, err := EncryptBytes(p, key)
		if err != nil {
			t.Fatalf("EncryptBytes: %v", err)
		}
		if len(enc) < 32 {
			t.Fatalf("encrypted bytes too short: %d", len(enc))
		}
		dec, err := DecryptBytes(enc, key)
		if err != nil {
			t.Fatalf("DecryptBytes: %v", err)
		}
		if !bytes.Equal(dec, p) {
			t.Fatalf("bytes roundtrip mismatch: got %d bytes, want %d bytes", len(dec), len(p))
		}
	}

	if _, err := DecryptBytes([]byte("too-short"), key); err == nil {
		t.Fatalf("expected error for truncated encrypted bytes")
	}
}

func TestParseHandshake(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	keyB64, _ := EncodeRoomKey(key)

	valid := `{"type":"handshake","sender_id":"u123","sender_name":"Alice","room_key":"` + keyB64 + `","server_url":"https://your-pocketbase.example.com"}`
	hs, err := ParseHandshake(valid)
	if err != nil {
		t.Fatalf("ParseHandshake valid: %v", err)
	}
	if hs.SenderID != "u123" || hs.SenderName != "Alice" {
		t.Fatalf("unexpected handshake parsed: %+v", hs)
	}

	if _, err := ParseHandshake(`{"type":"text","sender_id":"u1","room_key":"` + keyB64 + `"}`); err == nil {
		t.Fatalf("expected error for non-handshake type")
	}
	if _, err := ParseHandshake(`{"type":"handshake","sender_id":"","room_key":"` + keyB64 + `"}`); err == nil {
		t.Fatalf("expected error for empty sender_id")
	}
}
