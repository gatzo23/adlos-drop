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
	defaultAnthropicBaseURL = "https://api.anthropic.com/v1"
	defaultAnthropicModel   = "claude-sonnet-4-20250514"
	anthropicAPIVersion     = "2023-06-01"
	defaultAnthropicTokens  = 4096
)

// AnthropicProvider calls the official Anthropic Claude Messages API directly,
// supporting multimodal vision (images) and native PDF documents.
type AnthropicProvider struct {
	apiKey     string
	model      string
	baseURL    string
	httpClient *http.Client
}

// NewAnthropicProvider creates an Anthropic Claude AI provider.
func NewAnthropicProvider(apiKey, model, baseURL string, hc *http.Client) *AnthropicProvider {
	if strings.TrimSpace(model) == "" {
		model = defaultAnthropicModel
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultAnthropicBaseURL
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &AnthropicProvider{
		apiKey:     strings.TrimSpace(apiKey),
		model:      strings.TrimSpace(model),
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: hc,
	}
}

func (p *AnthropicProvider) Name() string { return "anthropic" }

func (p *AnthropicProvider) endpoint() string {
	if strings.HasSuffix(strings.ToLower(p.baseURL), "/messages") {
		return p.baseURL
	}
	return p.baseURL + "/messages"
}

func (p *AnthropicProvider) Complete(ctx context.Context, req Request) (Response, error) {
	blocks := make([]map[string]any, 0, len(req.Attachments)+1)
	for _, att := range req.Attachments {
		if len(att.Data) == 0 {
			continue
		}
		mime := strings.TrimSpace(att.MIMEType)
		b64 := base64.StdEncoding.EncodeToString(att.Data)
		if isImageMIME(mime) {
			blocks = append(blocks, map[string]any{
				"type": "image",
				"source": map[string]any{
					"type":       "base64",
					"media_type": mime,
					"data":       b64,
				},
			})
		} else if strings.EqualFold(mime, "application/pdf") {
			blocks = append(blocks, map[string]any{
				"type": "document",
				"source": map[string]any{
					"type":       "base64",
					"media_type": "application/pdf",
					"data":       b64,
				},
			})
		}
	}
	if strings.TrimSpace(req.UserPrompt) != "" {
		blocks = append(blocks, map[string]any{
			"type": "text",
			"text": req.UserPrompt,
		})
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicTokens
	}

	payload := map[string]any{
		"model":      p.model,
		"max_tokens": maxTokens,
		"messages": []map[string]any{
			{
				"role":    "user",
				"content": blocks,
			},
		},
	}
	if strings.TrimSpace(req.SystemPrompt) != "" {
		payload["system"] = req.SystemPrompt
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Response{}, fmt.Errorf("marshal anthropic request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(), bytes.NewReader(bodyBytes))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", p.apiKey)
	httpReq.Header.Set("anthropic-version", anthropicAPIVersion)

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return Response{}, fmt.Errorf("anthropic request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return Response{}, fmt.Errorf("read anthropic response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, fmt.Errorf("anthropic HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return Response{}, fmt.Errorf("decode anthropic response: %w", err)
	}

	var out []string
	for _, block := range parsed.Content {
		if block.Type == "text" && block.Text != "" {
			out = append(out, block.Text)
		}
	}
	text := strings.Join(out, "\n")
	if strings.TrimSpace(text) == "" {
		return Response{}, errors.New("anthropic response contained empty text")
	}
	return Response{Text: text}, nil
}
