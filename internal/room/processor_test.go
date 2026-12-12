package room

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatzo23/adlos-drop/internal/ai"
	"github.com/gatzo23/adlos-drop/internal/state"
)

type stubAIProvider struct {
	fn func(ctx context.Context, req ai.Request) (ai.Response, error)
}

func (s *stubAIProvider) Name() string { return "stub" }
func (s *stubAIProvider) Complete(ctx context.Context, req ai.Request) (ai.Response, error) {
	return s.fn(ctx, req)
}

type stubRemoteSync struct {
	ensured  []string
	uploaded map[string][]byte
}

func (r *stubRemoteSync) EnsureSubfolder(_ context.Context, subfolder string) error {
	r.ensured = append(r.ensured, subfolder)
	return nil
}

func (r *stubRemoteSync) UploadExact(_ context.Context, subfolder, filename string, data []byte) (string, error) {
	if r.uploaded == nil {
		r.uploaded = make(map[string][]byte)
	}
	key := subfolder + "/" + filename
	r.uploaded[key] = append([]byte(nil), data...)
	return "Adlos-Drop/" + key, nil
}

func TestProcessorRemoteSyncMirrorsUploadAddAndAI(t *testing.T) {
	baseDir := t.TempDir()
	rm := state.Room{
		RoomID:     "g_nc",
		RoomName:   "steuer2026",
		FolderName: "steuer2026",
	}
	now := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	syncMock := &stubRemoteSync{}
	proc := NewProcessor(&stubAIProvider{
		fn: func(_ context.Context, req ai.Request) (ai.Response, error) {
			if strings.Contains(req.SystemPrompt, "Dokumenten-Scanner") {
				return ai.Response{Text: `{"document_name":"Telekom_Rechnung","document_date":"2026-12-01"}`}, nil
			}
			if strings.Contains(req.UserPrompt, "Neuer /add-Eintrag") {
				return ai.Response{Text: `{"updated_data":{"items":["Rechnung"]},"summary":"Rechnung erfasst"}`}, nil
			}
			return ai.Response{Text: `{"mode":"document","filename":"2026-12-11_Uebersicht","markdown":"# Übersicht\nOK","answer":""}`}, nil
		},
	}, log.New(io.Discard, "", 0))
	proc.SetRemoteSync(syncMock)

	if err := proc.EnsureRemoteFolder(context.Background(), rm.FolderName); err != nil {
		t.Fatalf("EnsureRemoteFolder: %v", err)
	}
	if _, err := proc.HandleFileUpload(context.Background(), rm, baseDir, "scan.txt", []byte("Telekom"), "", now); err != nil {
		t.Fatalf("HandleFileUpload: %v", err)
	}
	if _, err := proc.HandleAddCommand(context.Background(), rm, baseDir, "Rechnung 50 EUR", "Kai", now); err != nil {
		t.Fatalf("HandleAddCommand: %v", err)
	}
	if _, err := proc.HandleAICommand(context.Background(), rm, baseDir, "erstelle eine Übersicht", "Kai", now); err != nil {
		t.Fatalf("HandleAICommand: %v", err)
	}

	for _, expected := range []string{
		"steuer2026/2026-12-01_Telekom_Rechnung.txt",
		"steuer2026/data.json",
		"steuer2026/2026-12-11_Uebersicht.md",
		"steuer2026/2026-12-11_Uebersicht.pdf",
	} {
		if _, ok := syncMock.uploaded[expected]; !ok {
			t.Fatalf("expected remote sync upload %q, got keys %v", expected, syncMock.uploaded)
		}
	}
}

func TestProcessorFileUploadNamingVisionAndFallback(t *testing.T) {
	baseDir := t.TempDir()
	rm := state.Room{
		RoomID:     "g_steuer",
		RoomName:   "Steuer 2026",
		FolderName: "Steuer 2026",
	}
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	// 1. Both name and date recognized on image (multimodal vision attachment sent).
	var sawImageAttachment bool
	proc := NewProcessor(&stubAIProvider{
		fn: func(_ context.Context, req ai.Request) (ai.Response, error) {
			if len(req.Attachments) == 1 && req.Attachments[0].MIMEType == "image/jpeg" {
				sawImageAttachment = true
			}
			return ai.Response{Text: `{"document_name":"Telekom Rechnung","document_date":"2026-11-28"}`}, nil
		},
	}, log.New(io.Discard, "", 0))

	fakeJPG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	res1, err := proc.HandleFileUpload(context.Background(), rm, baseDir, "photo.jpg", fakeJPG, "Mobilfunk", now)
	if err != nil {
		t.Fatalf("HandleFileUpload 1: %v", err)
	}
	if !sawImageAttachment {
		t.Fatalf("expected image attachment to be passed to multimodal AI")
	}
	if res1.Filename != "2026-11-28_Telekom_Rechnung.jpg" {
		t.Fatalf("got filename %q, want 2026-11-28_Telekom_Rechnung.jpg", res1.Filename)
	}
	if !strings.Contains(res1.ConfirmationText, "2026-11-28_Telekom_Rechnung.jpg") || !strings.Contains(res1.ConfirmationText, "Steuer 2026") {
		t.Fatalf("unexpected confirmation text: %q", res1.ConfirmationText)
	}

	// 2. Duplicate upload collides cleanly with _2 suffix.
	res2, err := proc.HandleFileUpload(context.Background(), rm, baseDir, "photo.jpg", fakeJPG, "", now)
	if err != nil {
		t.Fatalf("HandleFileUpload 2: %v", err)
	}
	if res2.Filename != "2026-11-28_Telekom_Rechnung_2.jpg" {
		t.Fatalf("expected _2 collision suffix, got %q", res2.Filename)
	}

	// 3. AI failure falls back gracefully to <today>.<ext> without losing data!
	failingProc := NewProcessor(&stubAIProvider{
		fn: func(_ context.Context, _ ai.Request) (ai.Response, error) {
			return ai.Response{}, errors.New("API rate limited")
		},
	}, log.New(io.Discard, "", 0))

	res3, err := failingProc.HandleFileUpload(context.Background(), rm, baseDir, "beleg.txt", []byte("Quittung 42 EUR"), "", now)
	if err != nil {
		t.Fatalf("HandleFileUpload fallback: %v", err)
	}
	if res3.Filename != "2026-12-11.txt" || !res3.UsedFallback {
		t.Fatalf("expected fallback 2026-12-11.txt, got %+v", res3)
	}
	saved, _ := os.ReadFile(res3.FullPath)
	if string(saved) != "Quittung 42 EUR" {
		t.Fatalf("fallback saved content mismatch: %q", string(saved))
	}
}

func TestProcessorAddCommandAndAICommandExport(t *testing.T) {
	baseDir := t.TempDir()
	rm := state.Room{
		RoomID:     "g_projekt",
		RoomName:   "Projekt Büro",
		FolderName: "Projekt Büro",
	}
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)

	// Step 1: /add via AI builds structured data.json.
	proc := NewProcessor(&stubAIProvider{
		fn: func(_ context.Context, req ai.Request) (ai.Response, error) {
			if strings.Contains(req.UserPrompt, "Neuer /add-Eintrag") {
				return ai.Response{
					Text: `{
						"updated_data": {
							"stunden": [
								{"datum": "2026-12-11", "dauer_h": 3.5, "taetigkeit": "Architektur & Prüfung", "absender": "Kai"}
							]
						},
						"summary": "3,5 Stunden für Architektur & Prüfung erfasst."
					}`,
				}, nil
			}
			// /ai document generation
			if !strings.Contains(req.UserPrompt, "Architektur & Prüfung") {
				t.Errorf("expected /ai context to contain data.json contents")
			}
			return ai.Response{
				Text: `{
					"mode": "document",
					"filename": "2026-12-11_Rechnung_Projekt_Büro",
					"markdown": "# Rechnung – Projekt Büro\n\n| Position | Stunden | Betrag |\n| --- | --- | --- |\n| Architektur & Prüfung | 3,5 h | 420,00 € |\n\n**Gesamt:** 420,00 €",
					"answer": ""
				}`,
			}, nil
		},
	}, log.New(io.Discard, "", 0))

	addRes, err := proc.HandleAddCommand(context.Background(), rm, baseDir, "3,5 Stunden Architektur & Prüfung", "Kai", now)
	if err != nil {
		t.Fatalf("HandleAddCommand: %v", err)
	}
	rawJSON, err := os.ReadFile(addRes.DataPath)
	if err != nil {
		t.Fatalf("read data.json: %v", err)
	}
	if !json.Valid(rawJSON) || !strings.Contains(string(rawJSON), "Architektur & Prüfung") {
		t.Fatalf("invalid or missing data.json content: %s", string(rawJSON))
	}

	// Step 2: /add fallback when AI fails must preserve existing JSON and append entry cleanly.
	failingProc := NewProcessor(&stubAIProvider{
		fn: func(_ context.Context, _ ai.Request) (ai.Response, error) {
			return ai.Response{}, errors.New("timeout")
		},
	}, log.New(io.Discard, "", 0))

	fbRes, err := failingProc.HandleAddCommand(context.Background(), rm, baseDir, "Fahrtkosten 25 EUR", "Kai", now)
	if err != nil {
		t.Fatalf("HandleAddCommand fallback: %v", err)
	}
	if !fbRes.UsedFallback {
		t.Fatalf("expected UsedFallback=true")
	}
	rawJSON2, _ := os.ReadFile(fbRes.DataPath)
	if !json.Valid(rawJSON2) || !strings.Contains(string(rawJSON2), "Architektur & Prüfung") || !strings.Contains(string(rawJSON2), "Fahrtkosten 25 EUR") {
		t.Fatalf("fallback data.json should preserve prior keys AND append new entry: %s", string(rawJSON2))
	}

	// Step 3: /ai document mode creates BOTH .md and valid .pdf in the room folder.
	aiRes, err := proc.HandleAICommand(context.Background(), rm, baseDir, "erstelle die Rechnung zu diesem Raum", "Kai", now)
	if err != nil {
		t.Fatalf("HandleAICommand: %v", err)
	}
	if aiRes.Mode != "document" {
		t.Fatalf("expected mode=document, got %q", aiRes.Mode)
	}
	if filepath.Dir(aiRes.MarkdownPath) != filepath.Join(baseDir, rm.FolderName) {
		t.Fatalf("markdown stored in wrong dir: %s", aiRes.MarkdownPath)
	}
	if filepath.Dir(aiRes.PDFPath) != filepath.Join(baseDir, rm.FolderName) {
		t.Fatalf("pdf stored in wrong dir: %s", aiRes.PDFPath)
	}
	mdBytes, err := os.ReadFile(aiRes.MarkdownPath)
	if err != nil || !strings.Contains(string(mdBytes), "Rechnung – Projekt Büro") {
		t.Fatalf("unexpected markdown file: err=%v content=%q", err, string(mdBytes))
	}
	pdfBytes, err := os.ReadFile(aiRes.PDFPath)
	if err != nil || !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("invalid rendered PDF file: err=%v len=%d", err, len(pdfBytes))
	}
}
