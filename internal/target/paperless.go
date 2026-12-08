package target

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
)

// PaperlessBackend uploads decrypted documents and photos to Paperless-ngx.
type PaperlessBackend struct {
	cfg        config.PaperlessConfig
	baseURL    string
	httpClient *http.Client
}

// NewPaperless creates a Paperless-ngx target backend.
func NewPaperless(cfg config.PaperlessConfig) *PaperlessBackend {
	timeout := 60 * time.Second
	if d, err := time.ParseDuration(cfg.Timeout); err == nil && d > 0 {
		timeout = d
	}
	return &PaperlessBackend{
		cfg:     cfg,
		baseURL: strings.TrimRight(strings.TrimSpace(cfg.URL), "/"),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// SetHTTPClient overrides the HTTP client (useful in unit tests).
func (p *PaperlessBackend) SetHTTPClient(hc *http.Client) {
	if hc != nil {
		p.httpClient = hc
	}
}

func (p *PaperlessBackend) Name() string  { return "paperless" }
func (p *PaperlessBackend) Enabled() bool { return p.cfg.Enabled }

// HealthCheck verifies connectivity and token authentication against Paperless-ngx.
func (p *PaperlessBackend) HealthCheck(ctx context.Context) error {
	if !p.cfg.Enabled {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/api/tags/?page_size=1", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Token "+p.cfg.APIToken)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("paperless unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("paperless auth failed (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("paperless returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// Handle uploads a document attachment to /api/documents/post_document/.
func (p *PaperlessBackend) Handle(ctx context.Context, item DropItem) (Result, error) {
	if !p.cfg.Enabled {
		return Result{}, errors.New("paperless backend is disabled")
	}
	if !item.HasFile() {
		return Result{}, errors.New("paperless benötigt eine Datei oder ein Foto als Anhang")
	}

	safeName := SafeFilename(item.Filename)
	title := strings.TrimSpace(item.Text)

	// Combine configured default tags and item hashtags (deduplicated).
	tagNames := mergeUniqueTags(p.cfg.DefaultTags, item.Tags)
	tagIDs := p.resolveTagIDs(ctx, tagNames)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("document", safeName)
	if err != nil {
		return Result{}, fmt.Errorf("create multipart document field: %w", err)
	}
	if _, err := part.Write(item.FileData); err != nil {
		return Result{}, fmt.Errorf("write document payload: %w", err)
	}
	if title != "" {
		if err := writer.WriteField("title", title); err != nil {
			return Result{}, err
		}
	}
	if p.cfg.CorrespondentID > 0 {
		if err := writer.WriteField("correspondent", strconv.Itoa(p.cfg.CorrespondentID)); err != nil {
			return Result{}, err
		}
	}
	if p.cfg.DocumentTypeID > 0 {
		if err := writer.WriteField("document_type", strconv.Itoa(p.cfg.DocumentTypeID)); err != nil {
			return Result{}, err
		}
	}
	for _, id := range tagIDs {
		if err := writer.WriteField("tags", strconv.Itoa(id)); err != nil {
			return Result{}, err
		}
	}
	if err := writer.Close(); err != nil {
		return Result{}, fmt.Errorf("finalize multipart upload: %w", err)
	}

	endpoint := p.baseURL + "/api/documents/post_document/"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Authorization", "Token "+p.cfg.APIToken)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("upload to paperless: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, fmt.Errorf("paperless HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	taskID := parsePaperlessTaskID(string(respBody))
	msg := fmt.Sprintf("✅ An Paperless-ngx übergeben (Task-ID: %s)", taskID)
	if title != "" {
		msg = fmt.Sprintf("✅ An Paperless-ngx übergeben: „%s“ (Task-ID: %s)", title, taskID)
	}
	summary := safeName
	if title != "" {
		summary = title + " (" + safeName + ")"
	}
	return Result{
		Target:  p.Name(),
		Message: msg,
		Summary: summary,
	}, nil
}

func (p *PaperlessBackend) resolveTagIDs(ctx context.Context, names []string) []int {
	if len(names) == 0 {
		return nil
	}
	var resolved []int
	seen := make(map[int]struct{})
	var unresolved []string

	for _, name := range names {
		lower := strings.ToLower(strings.TrimSpace(name))
		if lower == "" {
			continue
		}
		if id, err := strconv.Atoi(lower); err == nil && id > 0 {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				resolved = append(resolved, id)
			}
			continue
		}
		if id, ok := lookupCaseInsensitive(p.cfg.TagMap, lower); ok && id > 0 {
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				resolved = append(resolved, id)
			}
			continue
		}
		unresolved = append(unresolved, lower)
	}

	if len(unresolved) == 0 || !p.cfg.ResolveTags {
		return resolved
	}

	remoteTags, err := p.fetchRemoteTags(ctx)
	if err != nil {
		return resolved
	}
	for _, name := range unresolved {
		if id, ok := remoteTags[name]; ok && id > 0 {
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				resolved = append(resolved, id)
			}
		}
	}
	return resolved
}

func (p *PaperlessBackend) fetchRemoteTags(ctx context.Context) (map[string]int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/api/tags/?page_size=500", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Token "+p.cfg.APIToken)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch tags HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Results []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	out := make(map[string]int, len(payload.Results))
	for _, t := range payload.Results {
		out[strings.ToLower(strings.TrimSpace(t.Name))] = t.ID
	}
	return out, nil
}

func parsePaperlessTaskID(body string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "ok"
	}
	var s string
	if err := json.Unmarshal([]byte(trimmed), &s); err == nil && s != "" {
		return s
	}
	return strings.Trim(trimmed, `"`)
}

func mergeUniqueTags(lists ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, list := range lists {
		for _, t := range list {
			clean := strings.TrimSpace(strings.TrimPrefix(t, "#"))
			if clean == "" {
				continue
			}
			key := strings.ToLower(clean)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				out = append(out, clean)
			}
		}
	}
	return out
}

func lookupCaseInsensitive(m map[string]int, key string) (int, bool) {
	for k, v := range m {
		if strings.ToLower(strings.TrimSpace(k)) == key {
			return v, true
		}
	}
	return 0, false
}
