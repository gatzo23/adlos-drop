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
	"net/url"
	"strings"
)

const (
	defaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta"
	defaultGeminiModel   = "gemini-3.5-flash-lite"
)

// GeminiProvider calls the official Google Gemini generateContent REST API directly,
// supporting multimodal vision (images) and native PDF inputs.
type GeminiProvider struct {
	apiKey     string
	model      string
	baseURL    string
	httpClient *http.Client
}

// NewGeminiProvider creates a Google Gemini AI provider.
func NewGeminiProvider(apiKey, model, baseURL string, hc *http.Client) *GeminiProvider {
	if strings.TrimSpace(model) == "" {
		model = defaultGeminiModel
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultGeminiBaseURL
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &GeminiProvider{
		apiKey:     strings.TrimSpace(apiKey),
		model:      strings.TrimPrefix(strings.TrimSpace(model), "models/"),
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: hc,
	}
}

func (p *GeminiProvider) Name() string { return "gemini" }

func (p *GeminiProvider) endpoint() string {
	return fmt.Sprintf("%s/models/%s:generateContent", p.baseURL, url.PathEscape(p.model))
}

func (p *GeminiProvider) Complete(ctx context.Context, req Request) (Response, error) {
	parts := make([]map[string]any, 0, len(req.Attachments)+1)
	if strings.TrimSpace(req.UserPrompt) != "" {
		parts = append(parts, map[string]any{
			"text": req.UserPrompt,
		})
	}
	for _, att := range req.Attachments {
		if len(att.Data) == 0 {
			continue
		}
		mime := strings.TrimSpace(att.MIMEType)
		if mime == "" {
			continue
		}
		parts = append(parts, map[string]any{
			"inline_data": map[string]any{
				"mime_type": mime,
				"data":      base64.StdEncoding.EncodeToString(att.Data),
			},
		})
	}

	payload := map[string]any{
		"contents": []map[string]any{
			{
				"role":  "user",
				"parts": parts,
			},
		},
	}
	if strings.TrimSpace(req.SystemPrompt) != "" {
		payload["system_instruction"] = map[string]any{
			"parts": []map[string]any{
				{"text": req.SystemPrompt},
			},
		}
	}

	genCfg := map[string]any{}
	if req.JSONMode {
		genCfg["responseMimeType"] = "application/json"
	}
	if req.MaxTokens > 0 {
		genCfg["maxOutputTokens"] = req.MaxTokens
	}
	if req.Temperature != nil {
		genCfg["temperature"] = *req.Temperature
	}
	if len(genCfg) > 0 {
		payload["generationConfig"] = genCfg
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Response{}, fmt.Errorf("marshal gemini request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(), bytes.NewReader(bodyBytes))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", p.apiKey)

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return Response{}, fmt.Errorf("gemini request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return Response{}, fmt.Errorf("read gemini response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, fmt.Errorf("gemini HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return Response{}, fmt.Errorf("decode gemini response: %w", err)
	}
	if len(parsed.Candidates) == 0 {
		return Response{}, errors.New("gemini response contained no candidates")
	}

	var out []string
	for _, part := range parsed.Candidates[0].Content.Parts {
		if part.Text != "" {
			out = append(out, part.Text)
		}
	}
	text := strings.Join(out, "\n")
	if strings.TrimSpace(text) == "" {
		return Response{}, errors.New("gemini response contained empty text")
	}
	return Response{Text: text}, nil
}
