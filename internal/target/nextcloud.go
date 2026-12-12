package target

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
)

// NextcloudBackend uploads decrypted files and notes directly to a Nextcloud instance via WebDAV.
type NextcloudBackend struct {
	cfg        config.NextcloudConfig
	baseURL    string
	httpClient *http.Client
}

// NewNextcloud creates a Nextcloud WebDAV target backend.
func NewNextcloud(cfg config.NextcloudConfig) *NextcloudBackend {
	timeout := 60 * time.Second
	if d, err := time.ParseDuration(cfg.Timeout); err == nil && d > 0 {
		timeout = d
	}
	return &NextcloudBackend{
		cfg:     cfg,
		baseURL: strings.TrimRight(strings.TrimSpace(cfg.URL), "/"),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// SetHTTPClient overrides the HTTP client (useful in unit tests).
func (n *NextcloudBackend) SetHTTPClient(hc *http.Client) {
	if hc != nil {
		n.httpClient = hc
	}
}

func (n *NextcloudBackend) Name() string  { return "nextcloud" }
func (n *NextcloudBackend) Enabled() bool { return n.cfg.Enabled }

// HealthCheck verifies Nextcloud WebDAV connectivity and credentials via PROPFIND.
func (n *NextcloudBackend) HealthCheck(ctx context.Context) error {
	if !n.cfg.Enabled {
		return nil
	}
	endpoint := n.davRootURL()
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", endpoint, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(n.cfg.Username, n.cfg.AppPassword)
	req.Header.Set("Depth", "0")

	resp, err := n.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("nextcloud nicht erreichbar: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("nextcloud Anmeldung fehlgeschlagen (HTTP %d) – Benutzername/App-Passwort prüfen", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("nextcloud WebDAV HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// Handle uploads a file (or text note) via WebDAV PUT, creating intermediate folders with MKCOL.
func (n *NextcloudBackend) Handle(ctx context.Context, item DropItem) (Result, error) {
	if !n.cfg.Enabled {
		return Result{}, errors.New("nextcloud backend ist deaktiviert")
	}

	ts := item.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}

	var data []byte
	var baseName string
	if item.HasFile() {
		data = item.FileData
		baseName = SafeFilename(item.Filename)
	} else {
		if !n.cfg.SaveTextAsFile {
			return Result{}, errors.New("nextcloud ist nicht für reine Textnachrichten konfiguriert")
		}
		text := strings.TrimSpace(item.RawText)
		if text == "" {
			text = strings.TrimSpace(item.Text)
		}
		if text == "" {
			return Result{}, errors.New("leere Nachricht kann nicht gespeichert werden")
		}
		data = []byte(text + "\n")
		ext := n.cfg.TextExtension
		if ext == "" {
			ext = ".txt"
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		baseName = "notiz" + ext
	}

	stampedName := fmt.Sprintf("%s_%s", ts.Format("2006-01-02_150405"), baseName)

	var dirSegments []string
	for _, seg := range strings.Split(strings.ReplaceAll(n.cfg.Folder, `\`, "/"), "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		dirSegments = append(dirSegments, SafeSubpathSegment(seg))
	}
	if item.UserSubfolder != "" {
		dirSegments = append(dirSegments, SafeSubpathSegment(item.UserSubfolder))
	} else if n.cfg.PerUserSubfolder {
		userSeg := item.SenderName
		if userSeg == "" {
			userSeg = item.SenderID
		}
		dirSegments = append(dirSegments, SafeSubpathSegment(userSeg))
	}
	if n.cfg.OrganizeByMonth {
		dirSegments = append(dirSegments, ts.Format("2006-01"))
	}

	// Ensure each directory level exists in Nextcloud via WebDAV MKCOL.
	if err := n.ensureFolders(ctx, dirSegments); err != nil {
		return Result{}, err
	}

	allSegments := append(append([]string{}, dirSegments...), stampedName)
	uploadURL := n.davPathURL(allSegments)

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, bytes.NewReader(data))
	if err != nil {
		return Result{}, err
	}
	req.SetBasicAuth(n.cfg.Username, n.cfg.AppPassword)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := n.httpClient.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("nextcloud Upload fehlgeschlagen: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return Result{}, fmt.Errorf("nextcloud Upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	displayPath := path.Join(allSegments...)
	return Result{
		Target:  n.Name(),
		Message: fmt.Sprintf("✅ In Nextcloud gespeichert: `%s`", displayPath),
		Summary: displayPath,
	}, nil
}

// baseFolderSegments parses the configured Nextcloud root folder into safe WebDAV segments.
func (n *NextcloudBackend) baseFolderSegments() []string {
	var segs []string
	for _, seg := range strings.Split(strings.ReplaceAll(n.cfg.Folder, `\`, "/"), "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		segs = append(segs, SafeSubpathSegment(seg))
	}
	return segs
}

// EnsureSubfolder creates <configured_folder>/<subfolder> in Nextcloud via WebDAV MKCOL.
func (n *NextcloudBackend) EnsureSubfolder(ctx context.Context, subfolder string) error {
	if !n.cfg.Enabled {
		return nil
	}
	segs := n.baseFolderSegments()
	if sf := strings.TrimSpace(subfolder); sf != "" {
		segs = append(segs, SafeSubpathSegment(sf))
	}
	if len(segs) == 0 {
		return nil
	}
	return n.ensureFolders(ctx, segs)
}

// UploadExact uploads data to <configured_folder>/<subfolder>/<filename> via WebDAV PUT,
// preserving the exact filename (used by multi-room AI naming, data.json, and /ai exports).
func (n *NextcloudBackend) UploadExact(ctx context.Context, subfolder, filename string, data []byte) (string, error) {
	if !n.cfg.Enabled {
		return "", errors.New("nextcloud backend ist deaktiviert")
	}
	segs := n.baseFolderSegments()
	if sf := strings.TrimSpace(subfolder); sf != "" {
		segs = append(segs, SafeSubpathSegment(sf))
	}
	if err := n.ensureFolders(ctx, segs); err != nil {
		return "", err
	}
	safeName := SafeFilename(filename)
	allSegs := append(append([]string{}, segs...), safeName)
	uploadURL := n.davPathURL(allSegs)

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(n.cfg.Username, n.cfg.AppPassword)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := n.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("nextcloud Upload fehlgeschlagen: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("nextcloud Upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return path.Join(allSegs...), nil
}

func (n *NextcloudBackend) ensureFolders(ctx context.Context, segments []string) error {
	for i := range segments {
		partial := segments[:i+1]
		req, err := http.NewRequestWithContext(ctx, "MKCOL", n.davPathURL(partial), nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth(n.cfg.Username, n.cfg.AppPassword)
		resp, err := n.httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("nextcloud Ordner anlegen (%s): %w", path.Join(partial...), err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		resp.Body.Close()

		// 201 Created = created; 405 Method Not Allowed / 301 / 200 = already exists.
		if resp.StatusCode == http.StatusCreated ||
			resp.StatusCode == http.StatusMethodNotAllowed ||
			resp.StatusCode == http.StatusOK ||
			resp.StatusCode == http.StatusMovedPermanently {
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("nextcloud keine Schreibrechte für %s (HTTP %d)", path.Join(partial...), resp.StatusCode)
		}
		return fmt.Errorf("nextcloud MKCOL %s HTTP %d", path.Join(partial...), resp.StatusCode)
	}
	return nil
}

func (n *NextcloudBackend) davRootURL() string {
	return fmt.Sprintf("%s/remote.php/dav/files/%s/", n.baseURL, url.PathEscape(n.cfg.Username))
}

func (n *NextcloudBackend) davPathURL(segments []string) string {
	escaped := make([]string, 0, len(segments))
	for _, s := range segments {
		escaped = append(escaped, url.PathEscape(s))
	}
	return n.davRootURL() + strings.Join(escaped, "/")
}
