package target

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
)

// ObsidianBackend appends timestamped notes and attachment wikilinks to an Obsidian vault.
type ObsidianBackend struct {
	cfg config.ObsidianConfig
	mu  sync.Mutex
}

// NewObsidian creates an Obsidian / Markdown-Vault target backend.
func NewObsidian(cfg config.ObsidianConfig) *ObsidianBackend {
	return &ObsidianBackend{cfg: cfg}
}

func (o *ObsidianBackend) Name() string  { return "obsidian" }
func (o *ObsidianBackend) Enabled() bool { return o.cfg.Enabled }

// HealthCheck verifies the Obsidian vault directory exists and is writable.
func (o *ObsidianBackend) HealthCheck(_ context.Context) error {
	if !o.cfg.Enabled {
		return nil
	}
	if err := os.MkdirAll(o.cfg.VaultPath, 0o755); err != nil {
		return fmt.Errorf("obsidian vault unavailable: %w", err)
	}
	tmp, err := os.CreateTemp(o.cfg.VaultPath, ".adlos-drop-health-*")
	if err != nil {
		return fmt.Errorf("obsidian vault not writable: %w", err)
	}
	name := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(name)
	return nil
}

// Handle appends a timestamped entry to the daily note (YYYY-MM-DD.md) or Inbox.md,
// saving any media attachment safely into attachments/ and linking it via wikilink.
func (o *ObsidianBackend) Handle(_ context.Context, item DropItem) (Result, error) {
	if !o.cfg.Enabled {
		return Result{}, errors.New("obsidian backend is disabled")
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	ts := item.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}

	var attachmentRel string
	if item.HasFile() {
		safeName := SafeFilename(item.Filename)
		stampedName := fmt.Sprintf("%s_%s", ts.Format("2006-01-02_150405"), safeName)

		var attachParts []string
		if o.cfg.AttachmentsFolder != "" {
			attachParts = append(attachParts, o.cfg.AttachmentsFolder)
		}
		if item.UserSubfolder != "" {
			attachParts = append(attachParts, SafeSubpathSegment(item.UserSubfolder))
		} else if o.cfg.PerUserSubfolder {
			userSeg := item.SenderName
			if userSeg == "" {
				userSeg = item.SenderID
			}
			attachParts = append(attachParts, SafeSubpathSegment(userSeg))
		}
		attachParts = append(attachParts, stampedName)

		attachPath, err := SafeJoin(o.cfg.VaultPath, attachParts...)
		if err != nil {
			return Result{}, fmt.Errorf("unsafe attachment path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(attachPath), 0o755); err != nil {
			return Result{}, fmt.Errorf("create attachments dir: %w", err)
		}
		attachPath = ensureUniquePath(attachPath)
		if err := os.WriteFile(attachPath, item.FileData, 0o644); err != nil {
			return Result{}, fmt.Errorf("write attachment: %w", err)
		}
		rel, err := filepath.Rel(o.cfg.VaultPath, attachPath)
		if err != nil {
			rel = filepath.Base(attachPath)
		}
		attachmentRel = filepath.ToSlash(rel)
	}

	noteRelParts := o.resolveNoteParts(ts, item)
	notePath, err := SafeJoin(o.cfg.VaultPath, noteRelParts...)
	if err != nil {
		return Result{}, fmt.Errorf("unsafe note path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(notePath), 0o755); err != nil {
		return Result{}, fmt.Errorf("create note dir: %w", err)
	}

	entry := formatObsidianEntry(ts.Format(o.cfg.TimeFormat), item, attachmentRel)
	if err := appendMarkdownEntry(notePath, entry); err != nil {
		return Result{}, fmt.Errorf("append obsidian note: %w", err)
	}

	noteDisplay, err := filepath.Rel(o.cfg.VaultPath, notePath)
	if err != nil {
		noteDisplay = filepath.Base(notePath)
	}
	noteDisplay = filepath.ToSlash(noteDisplay)

	summary := noteDisplay
	if attachmentRel != "" {
		summary = fmt.Sprintf("%s (+ %s)", noteDisplay, filepath.Base(attachmentRel))
	}
	return Result{
		Target:  o.Name(),
		Message: fmt.Sprintf("✅ In Obsidian gespeichert: `%s`", noteDisplay),
		Summary: summary,
	}, nil
}

func (o *ObsidianBackend) resolveNoteParts(ts time.Time, item DropItem) []string {
	var parts []string
	if item.UserSubfolder != "" {
		parts = append(parts, SafeSubpathSegment(item.UserSubfolder))
	} else if o.cfg.PerUserSubfolder {
		userSeg := item.SenderName
		if userSeg == "" {
			userSeg = item.SenderID
		}
		parts = append(parts, SafeSubpathSegment(userSeg))
	}

	if strings.EqualFold(o.cfg.Mode, "inbox") {
		parts = append(parts, o.cfg.InboxFile)
		return parts
	}
	if o.cfg.DailyFolder != "" {
		parts = append(parts, o.cfg.DailyFolder)
	}
	parts = append(parts, ts.Format(o.cfg.DateFormat)+".md")
	return parts
}

func formatObsidianEntry(timeStr string, item DropItem, attachmentRel string) string {
	var line strings.Builder
	line.WriteString("- **")
	line.WriteString(timeStr)
	line.WriteString("** ")

	text := strings.TrimSpace(item.Text)
	if text != "" {
		line.WriteString(text)
	}
	if len(item.Tags) > 0 {
		if text != "" {
			line.WriteString(" ")
		}
		for i, tag := range item.Tags {
			if i > 0 {
				line.WriteString(" ")
			}
			line.WriteString("#")
			line.WriteString(strings.TrimPrefix(tag, "#"))
		}
	}
	if attachmentRel != "" {
		if text != "" || len(item.Tags) > 0 {
			line.WriteString("\n  ")
		}
		if isEmbeddableObsidianMedia(attachmentRel) {
			line.WriteString("![[")
		} else {
			line.WriteString("[[")
		}
		line.WriteString(attachmentRel)
		line.WriteString("]]")
	}
	line.WriteString("\n")
	return line.String()
}

func isEmbeddableObsidianMedia(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".pdf", ".mp3", ".m4a", ".ogg", ".opus", ".wav", ".mp4", ".webm":
		return true
	default:
		return false
	}
}

func appendMarkdownEntry(path, entry string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(entry)
	return err
}
