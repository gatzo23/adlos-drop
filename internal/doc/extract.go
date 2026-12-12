package doc

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	dpdf "github.com/dslipak/pdf"
)

const (
	defaultMaxExtractedChars = 24000
	minMeaningfulPDFChars    = 25
)

// Extracted holds the text and multimodal metadata extracted from an arbitrary document or image.
type Extracted struct {
	Text            string
	MIMEType        string
	Extension       string
	IsImage         bool
	IsPDF           bool
	NeedsMultimodal bool
}

// Extract analyzes a file's bytes and filename in pure Go, extracting text from PDFs,
// Office files (DOCX/XLSX/ODT/ODS/DOC/XLS/RTF), and text/markup files, while flagging
// images and scanned PDFs for direct multimodal AI processing.
func Extract(filename string, data []byte, maxChars int) Extracted {
	if maxChars <= 0 {
		maxChars = defaultMaxExtractedChars
	}
	ext := DetectExtension(filename, data)
	mime := DetectMIME(ext, data)

	res := Extracted{
		MIMEType:  mime,
		Extension: ext,
	}

	if isImageExtOrMIME(ext, mime) {
		res.IsImage = true
		res.NeedsMultimodal = true
		return res
	}

	if ext == ".pdf" || mime == "application/pdf" {
		res.IsPDF = true
		text := extractPDFText(data)
		text = normalizeExtractedText(text, maxChars)
		res.Text = text
		if countNonSpaceRunes(text) < minMeaningfulPDFChars {
			res.NeedsMultimodal = true
		}
		return res
	}

	var text string
	switch ext {
	case ".txt", ".md", ".markdown", ".csv", ".tsv", ".json", ".yaml", ".yml", ".log", ".ini", ".cfg", ".eml", ".tex":
		text = string(data)
	case ".html", ".htm", ".xml":
		text = stripXMLOrHTMLTags(string(data))
	case ".docx":
		text = extractDOCXText(data)
	case ".xlsx":
		text = extractXLSXText(data)
	case ".odt", ".ods", ".odp":
		text = extractOpenDocText(data)
	case ".rtf":
		text = extractRTFText(data)
	case ".doc", ".xls":
		text = extractBinaryOfficeStrings(data)
	default:
		if utf8.Valid(data) && isMostlyPrintable(data) {
			text = string(data)
		}
	}

	res.Text = normalizeExtractedText(text, maxChars)
	return res
}

// DetectExtension returns a lowercase extension (including leading dot) from filename,
// or infers one from file magic bytes when missing.
func DetectExtension(filename string, data []byte) string {
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(filename)))
	if ext != "" && len(ext) <= 12 {
		return ext
	}
	if len(data) >= 4 && bytes.HasPrefix(data, []byte("%PDF")) {
		return ".pdf"
	}
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		brand := string(data[8:12])
		if strings.HasPrefix(brand, "heic") || strings.HasPrefix(brand, "heix") || strings.HasPrefix(brand, "mif1") {
			return ".heic"
		}
	}
	if len(data) > 0 {
		detected := http.DetectContentType(data)
		switch {
		case strings.HasPrefix(detected, "image/jpeg"):
			return ".jpg"
		case strings.HasPrefix(detected, "image/png"):
			return ".png"
		case strings.HasPrefix(detected, "image/webp"):
			return ".webp"
		case strings.HasPrefix(detected, "image/gif"):
			return ".gif"
		case strings.HasPrefix(detected, "application/pdf"):
			return ".pdf"
		case strings.HasPrefix(detected, "text/plain"):
			return ".txt"
		}
	}
	return ".bin"
}

// DetectMIME returns a reliable MIME type based on file magic bytes and extension.
func DetectMIME(ext string, data []byte) string {
	if len(data) >= 4 && bytes.HasPrefix(data, []byte("%PDF")) {
		return "application/pdf"
	}
	if len(data) > 0 {
		sniffed := strings.Split(http.DetectContentType(data), ";")[0]
		switch sniffed {
		case "image/jpeg", "image/png", "image/webp", "image/gif", "application/pdf":
			return sniffed
		}
	}
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".heic", ".heif":
		return "image/heic"
	case ".pdf":
		return "application/pdf"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".doc":
		return "application/msword"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".md", ".markdown":
		return "text/markdown"
	case ".csv":
		return "text/csv"
	case ".txt":
		return "text/plain"
	default:
		return "application/octet-stream"
	}
}

func isImageExtOrMIME(ext, mime string) bool {
	if strings.HasPrefix(mime, "image/") {
		return true
	}
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".heic", ".heif", ".bmp", ".tif", ".tiff":
		return true
	default:
		return false
	}
}

func extractPDFText(data []byte) (out string) {
	if len(data) == 0 {
		return ""
	}
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()

	r, err := dpdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	plainReader, err := r.GetPlainText()
	if err == nil && plainReader != nil {
		b, readErr := io.ReadAll(io.LimitReader(plainReader, 2<<20))
		if readErr == nil && len(bytes.TrimSpace(b)) > 0 {
			return string(b)
		}
	}

	// Fallback: page-by-page extraction if GetPlainText returned empty.
	var sb strings.Builder
	numPages := r.NumPage()
	for i := 1; i <= numPages && i <= 50; i++ {
		p := r.Page(i)
		if p.V.IsNull() {
			continue
		}
		txt, err := p.GetPlainText(nil)
		if err == nil && strings.TrimSpace(txt) != "" {
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			sb.WriteString(txt)
		}
	}
	return sb.String()
}

func extractDOCXText(data []byte) string {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	var targets []*zip.File
	for _, f := range zr.File {
		name := strings.ToLower(f.Name)
		if name == "word/document.xml" ||
			(strings.HasPrefix(name, "word/header") && strings.HasSuffix(name, ".xml")) ||
			(strings.HasPrefix(name, "word/footer") && strings.HasSuffix(name, ".xml")) {
			targets = append(targets, f)
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		// Put document.xml first for clean reading order.
		if targets[i].Name == "word/document.xml" {
			return true
		}
		if targets[j].Name == "word/document.xml" {
			return false
		}
		return targets[i].Name < targets[j].Name
	})

	var sb strings.Builder
	for _, f := range targets {
		rc, err := f.Open()
		if err != nil {
			continue
		}
		dec := xml.NewDecoder(io.LimitReader(rc, 10<<20))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "p", "br":
					if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
						sb.WriteByte('\n')
					}
				case "tab", "tc":
					if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") && !strings.HasSuffix(sb.String(), "\t") {
						sb.WriteByte('\t')
					}
				}
			case xml.CharData:
				txt := string(t)
				if txt != "" {
					sb.WriteString(txt)
				}
			}
		}
		_ = rc.Close()
		sb.WriteByte('\n')
	}
	return sb.String()
}

func extractXLSXText(data []byte) string {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}

	var sharedStrings []string
	var sheets []*zip.File
	for _, f := range zr.File {
		name := strings.ToLower(f.Name)
		switch {
		case name == "xl/sharedstrings.xml":
			sharedStrings = parseXLSXSharedStrings(f)
		case strings.HasPrefix(name, "xl/worksheets/sheet") && strings.HasSuffix(name, ".xml"):
			sheets = append(sheets, f)
		}
	}
	sort.Slice(sheets, func(i, j int) bool {
		return sheets[i].Name < sheets[j].Name
	})

	var sb strings.Builder
	for idx, f := range sheets {
		rows := parseXLSXSheetRows(f, sharedStrings)
		if len(rows) == 0 {
			continue
		}
		if len(sheets) > 1 {
			fmt.Fprintf(&sb, "--- Tabelle %d ---\n", idx+1)
		}
		for _, row := range rows {
			sb.WriteString(strings.Join(row, "\t"))
			sb.WriteByte('\n')
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

func parseXLSXSharedStrings(f *zip.File) []string {
	rc, err := f.Open()
	if err != nil {
		return nil
	}
	defer rc.Close()

	dec := xml.NewDecoder(io.LimitReader(rc, 10<<20))
	var out []string
	var cur strings.Builder
	inSI := false
	inT := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "t":
				if inSI {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				out = append(out, cur.String())
				inSI = false
			case "t":
				inT = false
			}
		case xml.CharData:
			if inSI && inT {
				cur.Write(t)
			}
		}
	}
	return out
}

func parseXLSXSheetRows(f *zip.File, shared []string) [][]string {
	rc, err := f.Open()
	if err != nil {
		return nil
	}
	defer rc.Close()

	dec := xml.NewDecoder(io.LimitReader(rc, 10<<20))
	var rows [][]string
	var curRow []string
	var cellType string
	var cellVal strings.Builder
	inRow := false
	inVal := false

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				inRow = true
				curRow = curRow[:0]
			case "c":
				cellType = ""
				cellVal.Reset()
				for _, a := range t.Attr {
					if a.Name.Local == "t" {
						cellType = a.Value
					}
				}
			case "v", "t":
				inVal = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inVal = false
			case "c":
				if inRow {
					val := strings.TrimSpace(cellVal.String())
					if cellType == "s" {
						if idx, convErr := strconv.Atoi(val); convErr == nil && idx >= 0 && idx < len(shared) {
							val = shared[idx]
						}
					}
					if val != "" {
						curRow = append(curRow, val)
					}
				}
			case "row":
				if inRow && len(curRow) > 0 {
					cp := make([]string, len(curRow))
					copy(cp, curRow)
					rows = append(rows, cp)
				}
				inRow = false
			}
		case xml.CharData:
			if inVal {
				cellVal.Write(t)
			}
		}
	}
	return rows
}

func extractOpenDocText(data []byte) string {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, "content.xml") {
			rc, err := f.Open()
			if err != nil {
				return ""
			}
			defer rc.Close()
			dec := xml.NewDecoder(io.LimitReader(rc, 10<<20))
			var sb strings.Builder
			for {
				tok, err := dec.Token()
				if err != nil {
					break
				}
				switch t := tok.(type) {
				case xml.StartElement:
					if t.Name.Local == "p" || t.Name.Local == "h" || t.Name.Local == "table-row" {
						if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
							sb.WriteByte('\n')
						}
					} else if t.Name.Local == "table-cell" {
						if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
							sb.WriteByte('\t')
						}
					}
				case xml.CharData:
					sb.Write(t)
				}
			}
			return sb.String()
		}
	}
	return ""
}

func extractRTFText(data []byte) string {
	s := string(data)
	var sb strings.Builder
	sb.Grow(len(s) / 2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '{', '}':
			continue
		case '\\':
			i++
			if i >= len(s) {
				break
			}
			if s[i] == '\\' || s[i] == '{' || s[i] == '}' {
				sb.WriteByte(s[i])
				continue
			}
			if s[i] == '\'' && i+2 < len(s) {
				if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
					sb.WriteRune(rune(v))
				}
				i += 2
				continue
			}
			start := i
			for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z')) {
				i++
			}
			word := s[start:i]
			if i < len(s) && (s[i] == '-' || (s[i] >= '0' && s[i] <= '9')) {
				for i < len(s) && (s[i] == '-' || (s[i] >= '0' && s[i] <= '9')) {
					i++
				}
			}
			if i < len(s) && s[i] != ' ' {
				i--
			}
			if word == "par" || word == "line" {
				sb.WriteByte('\n')
			} else if word == "tab" {
				sb.WriteByte('\t')
			}
		default:
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// extractBinaryOfficeStrings heuristically pulls readable UTF-16LE and ASCII/Latin-1 text runs
// out of legacy binary .doc/.xls files without external native tools.
func extractBinaryOfficeStrings(data []byte) string {
	var runs []string

	// Scan UTF-16LE text runs (used by Word .doc and Excel BIFF8 .xls).
	var u16 []uint16
	flushU16 := func() {
		if len(u16) >= 6 {
			s := strings.TrimSpace(string(utf16.Decode(u16)))
			if len(s) >= 6 {
				runs = append(runs, s)
			}
		}
		u16 = u16[:0]
	}
	for i := 0; i+1 < len(data); i += 2 {
		v := binary.LittleEndian.Uint16(data[i : i+2])
		r := rune(v)
		if (r >= 0x20 && r <= 0x7e) || (r >= 0x00A0 && r <= 0x024F) || r == '\n' || r == '\r' || r == '\t' || r == 0x20AC {
			u16 = append(u16, v)
		} else {
			flushU16()
		}
	}
	flushU16()

	if len(runs) > 0 {
		return strings.Join(runs, "\n")
	}

	// Fallback: printable ASCII runs.
	var cur strings.Builder
	for _, b := range data {
		if (b >= 0x20 && b <= 0x7e) || b == '\n' || b == '\t' {
			cur.WriteByte(b)
		} else {
			if cur.Len() >= 8 {
				runs = append(runs, strings.TrimSpace(cur.String()))
			}
			cur.Reset()
		}
	}
	if cur.Len() >= 8 {
		runs = append(runs, strings.TrimSpace(cur.String()))
	}
	return strings.Join(runs, "\n")
}

func stripXMLOrHTMLTags(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
			sb.WriteByte(' ')
		case r == '>':
			inTag = false
		case !inTag:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func isMostlyPrintable(data []byte) bool {
	sample := data
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	if len(sample) == 0 {
		return false
	}
	bad := 0
	total := 0
	for _, r := range string(sample) {
		total++
		if r == 0 || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') {
			bad++
		}
	}
	return total > 0 && bad*20 < total
}

func countNonSpaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func normalizeExtractedText(raw string, maxChars int) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	lines := strings.Split(raw, "\n")
	cleaned := make([]string, 0, len(lines))
	emptyRun := 0
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			emptyRun++
			if emptyRun <= 1 && len(cleaned) > 0 {
				cleaned = append(cleaned, "")
			}
			continue
		}
		emptyRun = 0
		cleaned = append(cleaned, ln)
	}
	out := strings.TrimSpace(strings.Join(cleaned, "\n"))
	if maxChars > 0 {
		runes := []rune(out)
		if len(runes) > maxChars {
			out = string(runes[:maxChars]) + "\n[… gekürzt]"
		}
	}
	return out
}
