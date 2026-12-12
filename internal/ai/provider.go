package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
)

// Attachment represents a multimodal binary attachment passed directly to an AI provider
// (e.g., images for vision or scanned PDFs).
type Attachment struct {
	Filename string
	MIMEType string
	Data     []byte
}

// Request defines a provider-agnostic AI completion request.
type Request struct {
	SystemPrompt string
	UserPrompt   string
	Attachments  []Attachment
	JSONMode     bool
	MaxTokens    int
	Temperature  *float64
}

// Response holds the text returned by an AI provider.
type Response struct {
	Text string
}

// Provider is the clean interface implemented by all direct AI API backends
// (OpenAI / OpenAI-compatible, Google Gemini, Anthropic Claude).
type Provider interface {
	Name() string
	Complete(ctx context.Context, req Request) (Response, error)
}

// NewProvider constructs the configured AI provider.
// If neither provider nor api_key is configured, it returns (nil, nil) so the daemon
// can run cleanly with non-AI fallbacks.
func NewProvider(cfg config.AIConfig) (Provider, error) {
	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	apiKey := strings.TrimSpace(cfg.APIKey)
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	model := strings.TrimSpace(cfg.Model)

	if provider == "" && apiKey == "" && baseURL == "" {
		return nil, nil
	}
	if provider == "" {
		// Sensible default when user sets AI_BASE_URL or AI_API_KEY without AI_PROVIDER.
		provider = "openai"
	}

	timeout := 120 * time.Second
	if strings.TrimSpace(cfg.Timeout) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(cfg.Timeout)); err == nil && d > 0 {
			timeout = d
		}
	}
	hc := &http.Client{Timeout: timeout}

	switch provider {
	case "openai", "openrouter", "ollama", "vllm", "azure", "openai-compatible":
		if apiKey == "" && baseURL == "" {
			return nil, errors.New("ai.api_key (AI_API_KEY) ist für OpenAI erforderlich (oder AI_BASE_URL für lokale Endpunkte)")
		}
		return NewOpenAIProvider(apiKey, model, baseURL, hc), nil

	case "gemini", "google":
		if apiKey == "" {
			return nil, errors.New("ai.api_key (AI_API_KEY) ist für Gemini erforderlich")
		}
		return NewGeminiProvider(apiKey, model, baseURL, hc), nil

	case "anthropic", "claude":
		if apiKey == "" {
			return nil, errors.New("ai.api_key (AI_API_KEY) ist für Anthropic erforderlich")
		}
		return NewAnthropicProvider(apiKey, model, baseURL, hc), nil

	default:
		return nil, fmt.Errorf("unbekannter AI_PROVIDER %q (unterstützt: openai, gemini, anthropic)", cfg.Provider)
	}
}

// ExtractJSON strips optional Markdown code fences and isolates the outermost JSON object
// or array from an LLM response so downstream json.Unmarshal calls are resilient.
func ExtractJSON(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if json.Valid([]byte(s)) {
		return s
	}

	// Strip ```json ... ``` or ``` ... ``` fences if present.
	if idx := strings.Index(s, "```"); idx >= 0 {
		rest := s[idx+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.LastIndex(rest, "```"); end >= 0 {
			candidate := strings.TrimSpace(rest[:end])
			if json.Valid([]byte(candidate)) {
				return candidate
			}
			s = candidate
		}
	}

	// Locate outermost JSON object or array.
	objStart := strings.IndexByte(s, '{')
	arrStart := strings.IndexByte(s, '[')
	start := -1
	var closeChar byte
	switch {
	case objStart >= 0 && (arrStart < 0 || objStart < arrStart):
		start = objStart
		closeChar = '}'
	case arrStart >= 0:
		start = arrStart
		closeChar = ']'
	}
	if start >= 0 {
		if end := strings.LastIndexByte(s, closeChar); end > start {
			candidate := strings.TrimSpace(s[start : end+1])
			if json.Valid([]byte(candidate)) {
				return candidate
			}
		}
	}
	return s
}

func isImageMIME(mime string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mime)), "image/")
}
