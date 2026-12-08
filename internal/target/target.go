package target

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// DropItem represents a decrypted incoming message and/or attachment ready for a target backend.
type DropItem struct {
	SenderID      string
	SenderName    string
	UserSubfolder string
	Timestamp     time.Time
	Text          string   // Cleaned text (routing prefixes stripped)
	RawText       string   // Original decrypted text
	Tags          []string // Extracted hashtags + user default tags
	Filename      string   // Original attachment filename (empty for text-only drops)
	FileData      []byte   // Decrypted attachment bytes (nil for text-only drops)
}

// HasFile returns true if this drop carries a file attachment.
func (d DropItem) HasFile() bool {
	return len(d.FileData) > 0 && strings.TrimSpace(d.Filename) != ""
}

// Result describes the outcome of delivering a DropItem to a target backend.
type Result struct {
	Target  string
	Message string // Human-readable confirmation sent back in Adlos chat
	Summary string // Compact summary stored in /recent
}

// Backend is implemented by every modular destination (Paperless-ngx, Folder, Obsidian).
type Backend interface {
	Name() string
	Enabled() bool
	Handle(ctx context.Context, item DropItem) (Result, error)
	HealthCheck(ctx context.Context) error
}

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SafeFilename sanitizes an untrusted filename so it cannot escape a directory
// or contain invalid characters on Windows, macOS, or Linux.
func SafeFilename(name string) string {
	// Replace both Unix and Windows path separators before taking base name.
	normalized := strings.ReplaceAll(name, "\\", "/")
	normalized = strings.ReplaceAll(normalized, "\x00", "")
	// Take the last non-empty path segment so "../../../etc/passwd" -> "passwd".
	parts := strings.Split(normalized, "/")
	base := ""
	for i := len(parts) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg != "" && seg != "." && seg != ".." {
			base = seg
			break
		}
	}
	if base == "" {
		return "file"
	}

	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		switch {
		case r < 0x20 || r == 0x7f || !unicode.IsPrint(r):
			continue
		case strings.ContainsRune(`<>:"/\|?*`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}

	cleaned := strings.Trim(b.String(), " .")
	// Collapse any leftover ".." sequences.
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", ".")
	}
	cleaned = strings.Trim(cleaned, " .")
	if cleaned == "" {
		return "file"
	}

	// Guard against Windows reserved device names (e.g. CON.txt -> _CON.txt).
	ext := filepath.Ext(cleaned)
	stem := strings.TrimSuffix(cleaned, ext)
	if _, reserved := windowsReservedNames[strings.ToUpper(stem)]; reserved {
		cleaned = "_" + cleaned
	}

	// Enforce a reasonable filename length limit.
	if len(cleaned) > 180 {
		ext = filepath.Ext(cleaned)
		if len(ext) > 20 {
			ext = ""
		}
		cleaned = cleaned[:180-len(ext)] + ext
	}
	return cleaned
}

// SafeSubpathSegment sanitizes a single directory segment (such as a user folder name).
func SafeSubpathSegment(seg string) string {
	s := SafeFilename(seg)
	s = strings.Trim(s, ".")
	if s == "" || s == "." || s == ".." {
		return "user"
	}
	return s
}

// SafeJoin joins elems under baseDir and guarantees the resolved absolute path
// stays strictly within baseDir (preventing any path traversal).
func SafeJoin(baseDir string, elems ...string) (string, error) {
	if strings.TrimSpace(baseDir) == "" {
		return "", errors.New("base directory is empty")
	}
	absBase, err := filepath.Abs(filepath.Clean(baseDir))
	if err != nil {
		return "", fmt.Errorf("resolve base dir: %w", err)
	}

	cleanedElems := make([]string, 0, len(elems)+1)
	cleanedElems = append(cleanedElems, absBase)
	for _, el := range elems {
		if strings.ContainsRune(el, '\x00') {
			return "", errors.New("path traversal rejected: null byte in path")
		}
		if filepath.IsAbs(el) || strings.HasPrefix(el, "/") || strings.HasPrefix(el, `\`) {
			return "", fmt.Errorf("path traversal rejected: absolute segment %q", el)
		}
		for _, part := range strings.FieldsFunc(el, func(r rune) bool { return r == '/' || r == '\\' }) {
			if part == ".." {
				return "", fmt.Errorf("path traversal rejected: parent reference in %q", el)
			}
		}
		cleanedElems = append(cleanedElems, el)
	}

	joined := filepath.Join(cleanedElems...)
	absTarget, err := filepath.Abs(filepath.Clean(joined))
	if err != nil {
		return "", fmt.Errorf("resolve target path: %w", err)
	}

	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return "", fmt.Errorf("verify containment: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path traversal rejected: %q escapes %q", absTarget, absBase)
	}
	return absTarget, nil
}
