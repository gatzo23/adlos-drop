package qr

import (
	"fmt"

	"github.com/gatzo23/adlos-drop/internal/protocol"
	qrcode "github.com/skip2/go-qrcode"
)

// RenderTerminal returns a compact ASCII/UTF-8 QR code suitable for terminals
// on Linux, macOS, and Windows.
func RenderTerminal(payload protocol.QRPayload) (string, error) {
	raw, err := payload.MarshalJSONString()
	if err != nil {
		return "", fmt.Errorf("marshal qr payload: %w", err)
	}
	code, err := qrcode.New(raw, qrcode.Medium)
	if err != nil {
		return "", fmt.Errorf("generate qr code: %w", err)
	}
	return code.ToSmallString(false), nil
}

// RenderPNG returns a PNG-encoded QR code image for the local web status/pairing page.
func RenderPNG(payload protocol.QRPayload, size int) ([]byte, error) {
	if size <= 0 {
		size = 280
	}
	raw, err := payload.MarshalJSONString()
	if err != nil {
		return nil, fmt.Errorf("marshal qr payload: %w", err)
	}
	png, err := qrcode.Encode(raw, qrcode.Medium, size)
	if err != nil {
		return nil, fmt.Errorf("encode qr png: %w", err)
	}
	return png, nil
}
