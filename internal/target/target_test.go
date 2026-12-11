package target

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
)

func TestPathTraversalProtection(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"../../../etc/passwd", "passwd"},
		{`..\..\Windows\System32\cmd.exe`, "cmd.exe"},
		{"/etc/shadow", "shadow"},
		{"..hidden..file.pdf", "hidden.file.pdf"},
		{"bad\x00name:test?.pdf", "badname_test_.pdf"},
		{"CON.txt", "_CON.txt"},
		{"...", "file"},
		{"", "file"},
	}
	for _, tc := range cases {
		got := SafeFilename(tc.in)
		if got != tc.want {
			t.Errorf("SafeFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	base := t.TempDir()
	if _, err := SafeJoin(base, "..", "escape.txt"); err == nil {
		t.Fatalf("SafeJoin should reject '..' segment")
	}
	if _, err := SafeJoin(base, "sub/../../escape.txt"); err == nil {
		t.Fatalf("SafeJoin should reject nested traversal")
	}
	if _, err := SafeJoin(base, "/etc/passwd"); err == nil {
		t.Fatalf("SafeJoin should reject absolute segment")
	}
	if _, err := SafeJoin(base, "ok\x00bad"); err == nil {
		t.Fatalf("SafeJoin should reject null byte")
	}
	valid, err := SafeJoin(base, "2026-12", "2026-12-08_120000_doc.pdf")
	if err != nil {
		t.Fatalf("SafeJoin valid failed: %v", err)
	}
	if !strings.HasPrefix(valid, base) {
		t.Fatalf("SafeJoin result %q outside base %q", valid, base)
	}
}

func TestFolderBackend(t *testing.T) {
	dir := t.TempDir()
	b := NewFolder(config.FolderConfig{
		Enabled:         true,
		Path:            dir,
		OrganizeByMonth: true,
		SaveTextAsFile:  true,
		TextExtension:   ".txt",
	})

	if err := b.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}

	ts := time.Date(2026, 12, 8, 11, 30, 0, 0, time.UTC)
	res, err := b.Handle(context.Background(), DropItem{
		SenderID:   "u1",
		SenderName: "Alice",
		Timestamp:  ts,
		Filename:   "../../../etc/beleg.pdf",
		FileData:   []byte("PDF-CONTENT"),
	})
	if err != nil {
		t.Fatalf("Folder Handle: %v", err)
	}

	expectedPath := filepath.Join(dir, "2026-12", "2026-12-08_113000_beleg.pdf")
	gotBytes, err := os.ReadFile(expectedPath)
	if err != nil {
		t.Fatalf("expected file at %s: %v", expectedPath, err)
	}
	if string(gotBytes) != "PDF-CONTENT" {
		t.Fatalf("file content mismatch: %q", string(gotBytes))
	}
	if res.Summary != "2026-12/2026-12-08_113000_beleg.pdf" {
		t.Errorf("unexpected summary: %q", res.Summary)
	}

	// Second drop with identical timestamp/name must not overwrite (gets _1 suffix).
	res2, err := b.Handle(context.Background(), DropItem{
		SenderID:  "u1",
		Timestamp: ts,
		Filename:  "beleg.pdf",
		FileData:  []byte("PDF-2"),
	})
	if err != nil {
		t.Fatalf("Folder Handle duplicate: %v", err)
	}
	if !strings.HasSuffix(res2.Summary, "_1.pdf") {
		t.Errorf("expected deduplicated suffix _1.pdf, got %q", res2.Summary)
	}
}

func TestObsidianBackend(t *testing.T) {
	vault := t.TempDir()
	b := NewObsidian(config.ObsidianConfig{
		Enabled:           true,
		VaultPath:         vault,
		Mode:              "daily",
		DailyFolder:       "Daily",
		AttachmentsFolder: "attachments",
		DateFormat:        "2006-01-02",
		TimeFormat:        "15:04",
	})

	if err := b.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}

	ts := time.Date(2026, 12, 8, 14, 15, 0, 0, time.UTC)
	res, err := b.Handle(context.Background(), DropItem{
		Timestamp: ts,
		Text:      "Whiteboard Idee",
		Tags:      []string{"projekt"},
		Filename:  "foto.png",
		FileData:  []byte("PNGDATA"),
	})
	if err != nil {
		t.Fatalf("Obsidian Handle: %v", err)
	}
	if !strings.Contains(res.Message, "Daily/2026-12-08.md") {
		t.Errorf("unexpected message: %q", res.Message)
	}

	noteContent, err := os.ReadFile(filepath.Join(vault, "Daily", "2026-12-08.md"))
	if err != nil {
		t.Fatalf("read daily note: %v", err)
	}
	s := string(noteContent)
	if !strings.Contains(s, "- **14:15** Whiteboard Idee #projekt") {
		t.Errorf("daily note missing expected entry: %q", s)
	}
	if !strings.Contains(s, "![[attachments/2026-12-08_141500_foto.png]]") {
		t.Errorf("daily note missing wikilink: %q", s)
	}

	// Verify attachment file exists
	attachBytes, err := os.ReadFile(filepath.Join(vault, "attachments", "2026-12-08_141500_foto.png"))
	if err != nil || string(attachBytes) != "PNGDATA" {
		t.Fatalf("attachment missing or corrupted: err=%v", err)
	}
}

func TestPaperlessBackendMock(t *testing.T) {
	var gotAuth string
	var gotTitle string
	var gotTags []string
	var gotDocBytes []byte
	var gotDocFilename string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/api/tags/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"id":4,"name":"steuer"},{"id":9,"name":"adlos-drop"}]}`))
		case "/api/documents/post_document/":
			if err := r.ParseMultipartForm(10 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			gotTitle = r.FormValue("title")
			gotTags = r.MultipartForm.Value["tags"]
			f, hdr, err := r.FormFile("document")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer f.Close()
			gotDocFilename = hdr.Filename
			gotDocBytes, _ = io.ReadAll(f)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"task-uuid-1234"`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := NewPaperless(config.PaperlessConfig{
		Enabled:     true,
		URL:         srv.URL,
		APIToken:    "secret-token",
		DefaultTags: []string{"adlos-drop"},
		ResolveTags: true,
		Timeout:     "10s",
	})

	if err := b.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}

	res, err := b.Handle(context.Background(), DropItem{
		Text:     "Rechnung Handwerker",
		Tags:     []string{"steuer"},
		Filename: "rechnung.pdf",
		FileData: []byte("%PDF-1.4-TEST"),
	})
	if err != nil {
		t.Fatalf("Paperless Handle: %v", err)
	}
	if gotAuth != "Token secret-token" {
		t.Errorf("Authorization = %q, want Token secret-token", gotAuth)
	}
	if gotTitle != "Rechnung Handwerker" {
		t.Errorf("title = %q, want Rechnung Handwerker", gotTitle)
	}
	if gotDocFilename != "rechnung.pdf" || string(gotDocBytes) != "%PDF-1.4-TEST" {
		t.Errorf("uploaded doc mismatch: name=%q data=%q", gotDocFilename, string(gotDocBytes))
	}
	if len(gotTags) != 2 {
		t.Errorf("expected 2 resolved tag IDs, got %v", gotTags)
	}
	if !strings.Contains(res.Message, "task-uuid-1234") {
		t.Errorf("expected task ID in confirmation message, got %q", res.Message)
	}

	// Text-only drop to paperless must return a clear error.
	if _, err := b.Handle(context.Background(), DropItem{Text: "Nur Text"}); err == nil {
		t.Fatalf("expected error for text-only drop to paperless")
	}
}

func TestNextcloudBackendMock(t *testing.T) {
	var mkcolPaths []string
	var putPath string
	var putBody []byte
	var gotUser, gotPass string
	var propfindCalled bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, gotPass, _ = r.BasicAuth()
		switch r.Method {
		case "PROPFIND":
			propfindCalled = true
			if gotUser != "alice" || gotPass != "app-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusMultiStatus)
		case "MKCOL":
			mkcolPaths = append(mkcolPaths, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			putPath = r.URL.Path
			putBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	b := NewNextcloud(config.NextcloudConfig{
		Enabled:         true,
		URL:             srv.URL,
		Username:        "alice",
		AppPassword:     "app-secret",
		Folder:          "Adlos-Drop",
		OrganizeByMonth: true,
		SaveTextAsFile:  true,
		TextExtension:   ".txt",
		Timeout:         "10s",
	})

	if err := b.HealthCheck(context.Background()); err != nil {
		t.Fatalf("Nextcloud HealthCheck: %v", err)
	}
	if !propfindCalled {
		t.Fatalf("expected PROPFIND during HealthCheck")
	}

	ts := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	res, err := b.Handle(context.Background(), DropItem{
		SenderID:  "u1",
		Timestamp: ts,
		Filename:  "../../etc/vertrag.pdf",
		FileData:  []byte("NEXTCLOUD-PDF"),
	})
	if err != nil {
		t.Fatalf("Nextcloud Handle: %v", err)
	}
	if len(mkcolPaths) != 2 {
		t.Errorf("expected 2 MKCOL calls (Adlos-Drop + 2026-12), got %v", mkcolPaths)
	}
	wantPath := "/remote.php/dav/files/alice/Adlos-Drop/2026-12/2026-12-11_093000_vertrag.pdf"
	if putPath != wantPath {
		t.Errorf("PUT path = %q, want %q", putPath, wantPath)
	}
	if string(putBody) != "NEXTCLOUD-PDF" {
		t.Errorf("PUT body = %q, want NEXTCLOUD-PDF", string(putBody))
	}
	if !strings.Contains(res.Message, "Adlos-Drop/2026-12/2026-12-11_093000_vertrag.pdf") {
		t.Errorf("unexpected confirmation message: %q", res.Message)
	}
}
