package doc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/gatzo23/adlos-drop/internal/target"
)

var ignoredDocNames = map[string]struct{}{
	"null": {}, "none": {}, "n/a": {}, "na": {}, "nil": {},
	"unknown": {}, "unbekannt": {}, "kein": {}, "keine": {},
	"untitled": {}, "dokument": {}, "document": {}, "file": {}, "datei": {},
}

var commonDocExtensions = []string{
	".pdf", ".jpg", ".jpeg", ".png", ".webp", ".heic", ".heif",
	".doc", ".docx", ".xls", ".xlsx", ".csv", ".txt", ".md", ".odt", ".ods", ".rtf",
}

// FormatDocumentFilename constructs the target filename according to the Adlos Drop rules:
//   - Name + valid YYYY-MM-DD date -> "<YYYY-MM-DD>_<sanitized_name><ext>"
//   - Name only (no valid date)    -> "<today_YYYY-MM-DD>_<sanitized_name><ext>"
//   - Valid date only (no name)    -> "<YYYY-MM-DD><ext>"
//   - Neither (or AI failure)      -> "<today_YYYY-MM-DD><ext>"
func FormatDocumentFilename(docName, docDate, ext string, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	cleanExt := normalizeExt(ext)
	cleanDate := ValidateDocumentDate(docDate)
	cleanName := SanitizeDocumentName(docName, cleanExt)
	today := now.Format("2006-01-02")

	switch {
	case cleanName != "" && cleanDate != "":
		return fmt.Sprintf("%s_%s%s", cleanDate, cleanName, cleanExt)
	case cleanName != "" && cleanDate == "":
		return fmt.Sprintf("%s_%s%s", today, cleanName, cleanExt)
	case cleanName == "" && cleanDate != "":
		return fmt.Sprintf("%s%s", cleanDate, cleanExt)
	default:
		return fmt.Sprintf("%s%s", today, cleanExt)
	}
}

// ValidateDocumentDate returns date unchanged if it is a valid YYYY-MM-DD date
// within a sensible calendar year range, or "" otherwise.
func ValidateDocumentDate(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) != 10 {
		return ""
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return ""
	}
	if t.Year() < 1900 || t.Year() > 2100 {
		return ""
	}
	return t.Format("2006-01-02")
}

// SanitizeDocumentName turns an AI-extracted document subject/issuer or generated filename stem
// into a clean, portable, path-safe filename component (without extension).
func SanitizeDocumentName(raw, ext string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip matching or common trailing extensions if the model included one.
	lower := strings.ToLower(s)
	if ext != "" && strings.HasSuffix(lower, strings.ToLower(ext)) {
		s = s[:len(s)-len(ext)]
		lower = strings.ToLower(s)
	}
	for _, ce := range commonDocExtensions {
		if strings.HasSuffix(lower, ce) {
			s = s[:len(s)-len(ce)]
			break
		}
	}

	s = strings.TrimSpace(s)
	if _, ignore := ignoredDocNames[strings.ToLower(s)]; ignore {
		return ""
	}

	// Replace unsafe / whitespace / punctuation characters with underscores while keeping
	// letters (including umlauts), digits, and hyphens readable.
	var b strings.Builder
	b.Grow(len(s))
	lastUnderscore := false
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastUnderscore = false
		case r == '-':
			if b.Len() > 0 && !lastUnderscore {
				b.WriteRune('-')
				lastUnderscore = false
			}
		case r == ' ' || r == '_' || r == '/' || r == '\\' || r == '.' || r == ':' || r == ',' || r == ';' || r == '&' || r == '+':
			if !lastUnderscore && b.Len() > 0 {
				b.WriteByte('_')
				lastUnderscore = true
			}
		}
	}

	out := strings.Trim(b.String(), "_-.")
	if out == "" {
		return ""
	}
	if _, ignore := ignoredDocNames[strings.ToLower(out)]; ignore {
		return ""
	}
	runes := []rune(out)
	if len(runes) > 80 {
		out = strings.Trim(string(runes[:80]), "_-.")
	}
	return out
}

func normalizeExt(ext string) string {
	e := strings.ToLower(strings.TrimSpace(ext))
	if e == "" {
		return ".bin"
	}
	if !strings.HasPrefix(e, ".") {
		e = "." + e
	}
	var b strings.Builder
	b.WriteByte('.')
	for _, r := range e[1:] {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() <= 1 {
		return ".bin"
	}
	return b.String()
}

// EnsureUniquePath returns a collision-free path directly inside dir.
// If filename already exists, it appends _2, _3, ... before the extension so existing files
// are never overwritten.
func EnsureUniquePath(dir, filename string) (fullPath string, finalName string, err error) {
	safeName := target.SafeFilename(filename)
	candidate, err := target.SafeJoin(dir, safeName)
	if err != nil {
		return "", "", err
	}
	if _, statErr := os.Stat(candidate); errors.Is(statErr, os.ErrNotExist) {
		return candidate, safeName, nil
	}

	ext := filepath.Ext(safeName)
	stem := strings.TrimSuffix(safeName, ext)
	for i := 2; i < 100000; i++ {
		nextName := fmt.Sprintf("%s_%d%s", stem, i, ext)
		nextPath, joinErr := target.SafeJoin(dir, nextName)
		if joinErr != nil {
			return "", "", joinErr
		}
		if _, statErr := os.Stat(nextPath); errors.Is(statErr, os.ErrNotExist) {
			return nextPath, nextName, nil
		}
	}
	return "", "", fmt.Errorf("could not allocate unique filename for %q", safeName)
}

// EnsureUniqueBaseName returns a collision-free base filename (without extension) inside dir
// such that none of base+ext exist yet. Appends _2, _3, ... on collision.
func EnsureUniqueBaseName(dir, baseName string, exts ...string) (string, error) {
	clean := SanitizeDocumentName(baseName, "")
	if clean == "" {
		clean = time.Now().Format("2006-01-02") + "_Dokument"
	}
	if len(exts) == 0 {
		exts = []string{".md", ".pdf"}
	}

	isFree := func(stem string) (bool, error) {
		for _, ext := range exts {
			p, err := target.SafeJoin(dir, stem+normalizeExt(ext))
			if err != nil {
				return false, err
			}
			if _, statErr := os.Stat(p); !errors.Is(statErr, os.ErrNotExist) {
				return false, nil
			}
		}
		return true, nil
	}

	if ok, err := isFree(clean); err != nil {
		return "", err
	} else if ok {
		return clean, nil
	}

	for i := 2; i < 100000; i++ {
		candidate := fmt.Sprintf("%s_%d", clean, i)
		ok, err := isFree(candidate)
		if err != nil {
			return "", err
		}
		if ok {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not allocate unique base name for %q", clean)
}

// WriteFileAtomic writes data to a temporary file in the same directory and atomically
// renames it to destPath so readers never observe partial files.
func WriteFileAtomic(destPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".adlos-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, destPath); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	cleanup = false
	return nil
}
