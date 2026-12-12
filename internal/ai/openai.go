package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	defaultOpenAIBaseURL = "https://api.openai.com/v1"
	defaultOpenAIModel   = "gpt-4o-mini"
)

// OpenAIProvider calls the OpenAI Chat Completions API or any OpenAI-compatible
// endpoint (OpenRouter, Azure OpenAI, local Ollama, vLLM) configured via BaseURL.
type OpenAIProvider struct {
	apiKey     string
	model      string
	baseURL    string
	httpClient *http.Client
}

// NewOpenAIProvider creates an OpenAI / OpenAI-compatible AI provider.
func NewOpenAIProvider(apiKey, model, baseURL string, hc *http.Client) *OpenAIProvider {
	if strings.TrimSpace(model) == "" {
		model = defaultOpenAIModel
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultOpenAIBaseURL
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &OpenAIProvider{
		apiKey:     strings.TrimSpace(apiKey),
		model:      strings.TrimSpace(model),
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: hc,
	}
}

func (p *OpenAIProvider) Name() string { return "openai" }

func (p *OpenAIProvider) endpoint() string {
	if strings.HasSuffix(strings.ToLower(p.baseURL), "/chat/completions") ||
		strings.Contains(strings.ToLower(p.baseURL), "/chat/completions?") {
		return p.baseURL
	}
	return p.baseURL + "/chat/completions"
}

func (p *OpenAIProvider) Complete(ctx context.Context, req Request) (Response, error) {
	messages := make([]map[string]any, 0, 2)
	if strings.TrimSpace(req.SystemPrompt) != "" {
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": req.SystemPrompt,
		})
	}

	if len(req.Attachments) == 0 {
		messages = append(messages, map[string]any{
			"role":    "user",
			"content": req.UserPrompt,
		})
	} else {
		parts := make([]map[string]any, 0, len(req.Attachments)+1)
		if strings.TrimSpace(req.UserPrompt) != "" {
			parts = append(parts, map[string]any{
				"type": "text",
				"text": req.UserPrompt,
			})
		}
		for _, att := range req.Attachments {
			if len(att.Data) == 0 {
				continue
			}
			b64 := base64.StdEncoding.EncodeToString(att.Data)
			mime := strings.TrimSpace(att.MIMEType)
			if isImageMIME(mime) {
				parts = append(parts, map[string]any{
					"type": "image_url",
					"image_url": map[string]any{
						"url": fmt.Sprintf("data:%s;base64,%s", mime, b64),
					},
				})
			} else if strings.EqualFold(mime, "application/pdf") {
				fname := strings.TrimSpace(att.Filename)
				if fname == "" {
					fname = "document.pdf"
				}
				parts = append(parts, map[string]any{
					"type": "file",
					"file": map[string]any{
						"filename":  fname,
						"file_data": fmt.Sprintf("data:application/pdf;base64,%s", b64),
					},
				})
			}
		}
		messages = append(messages, map[string]any{
			"role":    "user",
			"content": parts,
		})
	}

	payload := map[string]any{
		"model":    p.model,
		"messages": messages,
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.JSONMode {
		payload["response_format"] = map[string]string{"type": "json_object"}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Response{}, fmt.Errorf("marshal openai request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(), bytes.NewReader(bodyBytes))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		if strings.Contains(strings.ToLower(p.baseURL), "azure.com") {
			httpReq.Header.Set("api-key", p.apiKey)
		} else {
			httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
		}
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return Response{}, fmt.Errorf("openai request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return Response{}, fmt.Errorf("read openai response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, fmt.Errorf("openai HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return Response{}, fmt.Errorf("decode openai response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return Response{}, errors.New("openai response contained no choices")
	}

	text := extractOpenAIContent(parsed.Choices[0].Message.Content)
	if strings.TrimSpace(text) == "" {
		return Response{}, errors.New("openai response contained empty text")
	}
	return Response{Text: text}, nil
}

func extractOpenAIContent(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}
