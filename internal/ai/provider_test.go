package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gatzo23/adlos-drop/internal/config"
)

func TestOpenAIProviderVisionAndJSON(t *testing.T) {
	var capturedAuth string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"document_name\":\"Telekom\",\"document_date\":\"2026-12-11\"}"}}]}`))
	}))
	defer srv.Close()

	p := NewOpenAIProvider("sk-test", "gpt-4o-mini", srv.URL, srv.Client())
	resp, err := p.Complete(context.Background(), Request{
		SystemPrompt: "Return JSON",
		UserPrompt:   "Analyze image",
		JSONMode:     true,
		Attachments: []Attachment{
			{Filename: "scan.jpg", MIMEType: "image/jpeg", Data: []byte("JPEGDATA")},
		},
	})
	if err != nil {
		t.Fatalf("OpenAI Complete: %v", err)
	}
	if capturedAuth != "Bearer sk-test" {
		t.Fatalf("unexpected auth header: %q", capturedAuth)
	}
	rawReq, _ := json.Marshal(capturedBody)
	if !strings.Contains(string(rawReq), "data:image/jpeg;base64,") {
		t.Fatalf("expected base64 image_url in request: %s", string(rawReq))
	}
	if !strings.Contains(resp.Text, "Telekom") {
		t.Fatalf("unexpected response text: %q", resp.Text)
	}
}

func TestGeminiProviderMultimodalPDF(t *testing.T) {
	var capturedKey string
	var capturedPath string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedKey = r.Header.Get("x-goog-api-key")
		capturedPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"mode\":\"answer\",\"answer\":\"42 Stunden\"}"}]}}]}`))
	}))
	defer srv.Close()

	p := NewGeminiProvider("gem-key", "", srv.URL, srv.Client())
	resp, err := p.Complete(context.Background(), Request{
		SystemPrompt: "Be helpful",
		UserPrompt:   "Read scanned PDF",
		JSONMode:     true,
		Attachments: []Attachment{
			{Filename: "scan.pdf", MIMEType: "application/pdf", Data: []byte("%PDF-1.4")},
		},
	})
	if err != nil {
		t.Fatalf("Gemini Complete: %v", err)
	}
	if capturedKey != "gem-key" {
		t.Fatalf("unexpected x-goog-api-key: %q", capturedKey)
	}
	if !strings.Contains(capturedPath, "/models/gemini-3.5-flash-lite:generateContent") {
		t.Fatalf("unexpected path: %q", capturedPath)
	}
	rawReq, _ := json.Marshal(capturedBody)
	if !strings.Contains(string(rawReq), `"mime_type":"application/pdf"`) {
		t.Fatalf("expected inline_data pdf in request: %s", string(rawReq))
	}
	if !strings.Contains(resp.Text, "42 Stunden") {
		t.Fatalf("unexpected response: %q", resp.Text)
	}
}

func TestAnthropicProviderMultimodal(t *testing.T) {
	var capturedKey string
	var capturedVer string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedKey = r.Header.Get("x-api-key")
		capturedVer = r.Header.Get("anthropic-version")
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"document_name\":\"Finanzamt\",\"document_date\":\"2026-10-01\"}"}]}`))
	}))
	defer srv.Close()

	p := NewAnthropicProvider("ant-key", "claude-sonnet-4-20250514", srv.URL, srv.Client())
	resp, err := p.Complete(context.Background(), Request{
		SystemPrompt: "Extract JSON",
		UserPrompt:   "Analyze document",
		Attachments: []Attachment{
			{Filename: "bescheid.pdf", MIMEType: "application/pdf", Data: []byte("%PDF-1.7")},
		},
	})
	if err != nil {
		t.Fatalf("Anthropic Complete: %v", err)
	}
	if capturedKey != "ant-key" || capturedVer != anthropicAPIVersion {
		t.Fatalf("unexpected headers: key=%q ver=%q", capturedKey, capturedVer)
	}
	rawReq, _ := json.Marshal(capturedBody)
	if !strings.Contains(string(rawReq), `"type":"document"`) {
		t.Fatalf("expected document block in anthropic request: %s", string(rawReq))
	}
	if !strings.Contains(resp.Text, "Finanzamt") {
		t.Fatalf("unexpected response: %q", resp.Text)
	}
}

func TestNewProviderFactoryAndExtractJSON(t *testing.T) {
	p, err := NewProvider(config.AIConfig{})
	if err != nil || p != nil {
		t.Fatalf("empty AI config should return (nil, nil), got (%v, %v)", p, err)
	}
	if _, err := NewProvider(config.AIConfig{Provider: "unknown", APIKey: "x"}); err == nil {
		t.Fatalf("expected error for unknown provider")
	}

	fenced := "Hier ist das Ergebnis:\n```json\n{\"a\": 1, \"b\": \"ok\"}\n```\nFertig."
	got := ExtractJSON(fenced)
	if got != `{"a": 1, "b": "ok"}` {
		t.Fatalf("ExtractJSON failed: got %q", got)
	}
}
