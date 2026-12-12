package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultHTTPTimeout = 30 * time.Second
	defaultMaxFileSize = 100 << 20 // 100 MiB
)

// Record represents a PocketBase record in the "messages" collection.
type Record struct {
	ID             string `json:"id"`
	CollectionID   string `json:"collectionId,omitempty"`
	CollectionName string `json:"collectionName,omitempty"`
	Room           string `json:"room"`
	Sender         string `json:"sender"`
	Type           string `json:"type"`
	Text           string `json:"text"`
	File           string `json:"file"`
	Created        string `json:"created"`
	Updated        string `json:"updated"`
}

// ListResponse is the paginated PocketBase list response.
type ListResponse struct {
	Page       int      `json:"page"`
	PerPage    int      `json:"perPage"`
	TotalItems int      `json:"totalItems"`
	TotalPages int      `json:"totalPages"`
	Items      []Record `json:"items"`
}

// CreateMessageRequest is the payload for posting a message to PocketBase.
type CreateMessageRequest struct {
	Room   string `json:"room"`
	Sender string `json:"sender"`
	Type   string `json:"type"`
	Text   string `json:"text"`
}

// Client communicates with an Adlos PocketBase relay server.
type Client struct {
	baseURL     string
	httpClient  *http.Client
	maxFileSize int64
}

// NewClient creates a PocketBase relay client.
func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: &http.Client{
			Timeout: defaultHTTPTimeout,
		},
		maxFileSize: defaultMaxFileSize,
	}
}

// BaseURL returns the normalized relay URL.
func (c *Client) BaseURL() string {
	return c.baseURL
}

// SetHTTPClient allows injecting a custom HTTP client (e.g., in tests).
func (c *Client) SetHTTPClient(hc *http.Client) {
	if hc != nil {
		c.httpClient = hc
	}
}

// HealthCheck checks the PocketBase /api/health endpoint.
func (c *Client) HealthCheck(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/health", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("relay health check failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("relay health check returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// ListMessages fetches records from the PocketBase "messages" collection.
func (c *Client) ListMessages(ctx context.Context, filter, sort string, perPage int) ([]Record, error) {
	if perPage <= 0 {
		perPage = 50
	}
	q := url.Values{}
	q.Set("perPage", fmt.Sprintf("%d", perPage))
	if filter != "" {
		q.Set("filter", filter)
	}
	if sort != "" {
		q.Set("sort", sort)
	}
	endpoint := fmt.Sprintf("%s/api/collections/messages/records?%s", c.baseURL, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("list messages HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var list ListResponse
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, fmt.Errorf("decode messages response: %w", err)
	}
	return list.Items, nil
}

// ListHandshakes fetches pending handshake records from the relay.
func (c *Client) ListHandshakes(ctx context.Context) ([]Record, error) {
	return c.ListMessages(ctx, `type='handshake'`, "created", 50)
}

// ListGroupInvites fetches recent group_invite records from the relay (returned in chronological order).
func (c *Client) ListGroupInvites(ctx context.Context) ([]Record, error) {
	items, err := c.ListMessages(ctx, `type='group_invite'`, "-created", 100)
	if err != nil {
		return nil, err
	}
	reverseRecords(items)
	return items, nil
}

// ListRoomMessages fetches messages for the given room IDs.
func (c *Client) ListRoomMessages(ctx context.Context, roomIDs []string) ([]Record, error) {
	if len(roomIDs) == 0 {
		return nil, nil
	}
	parts := make([]string, 0, len(roomIDs))
	for _, id := range roomIDs {
		escaped := strings.ReplaceAll(id, `'`, `\'`)
		parts = append(parts, fmt.Sprintf("room='%s'", escaped))
	}
	filter := "(" + strings.Join(parts, " || ") + ")"
	return c.ListMessages(ctx, filter, "created", 100)
}

// ListRoomMessagesNewest fetches the most recent messages for a single room (sorted newest-first
// on PocketBase, then reversed into chronological order so long-lived group rooms never stall).
func (c *Client) ListRoomMessagesNewest(ctx context.Context, roomID string, perPage int) ([]Record, error) {
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return nil, nil
	}
	if perPage <= 0 {
		perPage = 100
	}
	escaped := strings.ReplaceAll(roomID, `'`, `\'`)
	items, err := c.ListMessages(ctx, fmt.Sprintf("room='%s'", escaped), "-created", perPage)
	if err != nil {
		return nil, err
	}
	reverseRecords(items)
	return items, nil
}

func reverseRecords(items []Record) {
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
}

// CreateMessage posts a new message record to the PocketBase relay.
func (c *Client) CreateMessage(ctx context.Context, msg CreateMessageRequest) (*Record, error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	endpoint := c.baseURL + "/api/collections/messages/records"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("create message: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("create message HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var rec Record
	if err := json.NewDecoder(resp.Body).Decode(&rec); err != nil {
		return nil, fmt.Errorf("decode created message: %w", err)
	}
	return &rec, nil
}

// CreateFileMessage posts a multipart message record with an attached (encrypted) file to PocketBase.
func (c *Client) CreateFileMessage(ctx context.Context, room, sender, msgType, text, filename string, fileData []byte) (*Record, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	fields := map[string]string{
		"room":   room,
		"sender": sender,
		"type":   msgType,
		"text":   text,
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return nil, fmt.Errorf("write multipart field %s: %w", k, err)
		}
	}

	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, fmt.Errorf("create multipart file field: %w", err)
	}
	if _, err := fw.Write(fileData); err != nil {
		return nil, fmt.Errorf("write multipart file bytes: %w", err)
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("close multipart body: %w", err)
	}

	endpoint := c.baseURL + "/api/collections/messages/records"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("create file message: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("create file message HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var rec Record
	if err := json.NewDecoder(resp.Body).Decode(&rec); err != nil {
		return nil, fmt.Errorf("decode created file message: %w", err)
	}
	return &rec, nil
}

// DownloadFile downloads an encrypted attachment from /api/files/messages/<record_id>/<filename>.
func (c *Client) DownloadFile(ctx context.Context, recordID, filename string) ([]byte, error) {
	endpoint := fmt.Sprintf(
		"%s/api/files/messages/%s/%s",
		c.baseURL,
		url.PathEscape(recordID),
		url.PathEscape(filename),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("download file HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	limited := io.LimitReader(resp.Body, c.maxFileSize+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read file body: %w", err)
	}
	if int64(len(data)) > c.maxFileSize {
		return nil, fmt.Errorf("downloaded file exceeds max size limit (%d bytes)", c.maxFileSize)
	}
	return data, nil
}

// DeleteMessage deletes a record from the PocketBase relay so no data persists there.
func (c *Client) DeleteMessage(ctx context.Context, recordID string) error {
	endpoint := fmt.Sprintf("%s/api/collections/messages/records/%s", c.baseURL, url.PathEscape(recordID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("delete message: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("delete message HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
