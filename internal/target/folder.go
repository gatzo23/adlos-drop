package target

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
)

// FolderBackend stores decrypted files and optional text notes in a local or NAS folder.
type FolderBackend struct {
	cfg config.FolderConfig
}

// NewFolder creates a local folder / NAS-Drop target backend.
func NewFolder(cfg config.FolderConfig) *FolderBackend {
	return &FolderBackend{cfg: cfg}
}

func (f *FolderBackend) Name() string  { return "folder" }
func (f *FolderBackend) Enabled() bool { return f.cfg.Enabled }

// HealthCheck verifies the target directory exists (or can be created) and is writable.
func (f *FolderBackend) HealthCheck(_ context.Context) error {
	if !f.cfg.Enabled {
		return nil
	}
	if err := os.MkdirAll(f.cfg.Path, 0o755); err != nil {
		return fmt.Errorf("folder cannot be created: %w", err)
	}
	tmp, err := os.CreateTemp(f.cfg.Path, ".adlos-drop-health-*")
	if err != nil {
		return fmt.Errorf("folder not writable: %w", err)
	}
	name := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(name)
	return nil
}

// Handle writes the decrypted file (or text note) into the configured directory
// with strict path-traversal protection and clean timestamp organization.
func (f *FolderBackend) Handle(_ context.Context, item DropItem) (Result, error) {
	if !f.cfg.Enabled {
		return Result{}, errors.New("folder backend is disabled")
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
		if !f.cfg.SaveTextAsFile {
			return Result{}, errors.New("folder backend is not configured to save text-only messages")
		}
		text := strings.TrimSpace(item.RawText)
		if text == "" {
			text = strings.TrimSpace(item.Text)
		}
		if text == "" {
			return Result{}, errors.New("leere Nachricht kann nicht gespeichert werden")
		}
		data = []byte(text + "\n")
		ext := f.cfg.TextExtension
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		baseName = "notiz" + ext
	}

	stampedName := fmt.Sprintf("%s_%s", ts.Format("2006-01-02_150405"), baseName)

	var pathParts []string
	if item.UserSubfolder != "" {
		pathParts = append(pathParts, SafeSubpathSegment(item.UserSubfolder))
	} else if f.cfg.PerUserSubfolder {
		userSeg := item.SenderName
		if userSeg == "" {
			userSeg = item.SenderID
		}
		pathParts = append(pathParts, SafeSubpathSegment(userSeg))
	}
	if f.cfg.OrganizeByMonth {
		pathParts = append(pathParts, ts.Format("2006-01"))
	}
	pathParts = append(pathParts, stampedName)

	destPath, err := SafeJoin(f.cfg.Path, pathParts...)
	if err != nil {
		return Result{}, fmt.Errorf("unsafe destination path: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return Result{}, fmt.Errorf("create destination directory: %w", err)
	}

	destPath = ensureUniquePath(destPath)
	if err := os.WriteFile(destPath, data, 0o644); err != nil {
		return Result{}, fmt.Errorf("write file: %w", err)
	}

	relDisplay, err := filepath.Rel(f.cfg.Path, destPath)
	if err != nil {
		relDisplay = filepath.Base(destPath)
	}
	relDisplay = filepath.ToSlash(relDisplay)

	return Result{
		Target:  f.Name(),
		Message: fmt.Sprintf("✅ Gespeichert in Ordner: `%s`", relDisplay),
		Summary: relDisplay,
	}, nil
}

func ensureUniquePath(path string) string {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return path
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 1; i < 10000; i++ {
		candidate := fmt.Sprintf("%s_%d%s", stem, i, ext)
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return path
}
