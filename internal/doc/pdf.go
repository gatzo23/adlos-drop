package doc

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

const (
	pdfMarginLeft   = 18.0
	pdfMarginTop    = 18.0
	pdfMarginRight  = 18.0
	pdfMarginBottom = 20.0
	pdfFontFamily   = "GoSans"
	pdfMonoFamily   = "GoMono"
)

var (
	reOrderedList = regexp.MustCompile(`^(\s*)(\d+)\.\s+(.*)$`)
	reBulletList  = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	reHRule       = regexp.MustCompile(`^\s*([-*_]\s*){3,}$`)
	reMDLink      = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
)

// RenderMarkdownToPDF converts Markdown content into a cleanly formatted A4 PDF byte slice
// using pure Go and embedded UTF-8 TrueType fonts (full support for German umlauts äöüÄÖÜß,
// Euro €, headings, tables, lists, blockquotes, code blocks, bold/italic text, and page numbers).
func RenderMarkdownToPDF(markdown string) ([]byte, error) {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(pdfMarginLeft, pdfMarginTop, pdfMarginRight)
	pdf.SetAutoPageBreak(true, pdfMarginBottom)
	pdf.AliasNbPages("{nb}")

	// Embed Go TrueType fonts directly from compiled bytes (zero OS font dependency, full UTF-8).
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "", goregular.TTF)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "B", gobold.TTF)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "I", goitalic.TTF)
	pdf.AddUTF8FontFromBytes(pdfMonoFamily, "", gomono.TTF)

	pdf.SetFooterFunc(func() {
		pdf.SetY(-13)
		pdf.SetFont(pdfFontFamily, "", 8.5)
		pdf.SetTextColor(120, 125, 135)
		pdf.CellFormat(0, 6, fmt.Sprintf("Seite %d / {nb}", pdf.PageNo()), "", 0, "C", false, 0, "")
	})

	pdf.AddPage()
	pdf.SetTextColor(25, 28, 35)

	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(markdown, "\r\n", "\n"), "\r", "\n"), "\n")
	renderMarkdownLines(pdf, lines)

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, fmt.Errorf("render pdf: %w", err)
	}
	return buf.Bytes(), nil
}

func renderMarkdownLines(pdf *fpdf.Fpdf, lines []string) {
	pageW, _ := pdf.GetPageSize()
	usableW := pageW - pdfMarginLeft - pdfMarginRight

	for i := 0; i < len(lines); {
		raw := lines[i]
		trimmed := strings.TrimSpace(raw)

		// Blank line
		if trimmed == "" {
			i++
			continue
		}

		// Fenced code block
		if strings.HasPrefix(trimmed, "```") {
			i++
			var codeLines []string
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
				codeLines = append(codeLines, lines[i])
				i++
			}
			if i < len(lines) {
				i++ // skip closing fence
			}
			renderCodeBlock(pdf, strings.Join(codeLines, "\n"), usableW)
			continue
		}

		// Headings (# .. ####)
		if level, title, ok := parseHeading(trimmed); ok {
			renderHeading(pdf, level, title, usableW)
			i++
			continue
		}

		// Horizontal rule
		if reHRule.MatchString(trimmed) {
			pdf.Ln(2)
			y := pdf.GetY()
			pdf.SetDrawColor(200, 205, 215)
			pdf.SetLineWidth(0.35)
			pdf.Line(pdfMarginLeft, y, pdfMarginLeft+usableW, y)
			pdf.Ln(4)
			i++
			continue
		}

		// Markdown table (header line with | followed by separator line)
		if isTableStart(lines, i) {
			header := splitTableRow(lines[i])
			i += 2 // skip header + separator
			var rows [][]string
			for i < len(lines) {
				rowLine := strings.TrimSpace(lines[i])
				if rowLine == "" || !strings.Contains(rowLine, "|") {
					break
				}
				rows = append(rows, splitTableRow(lines[i]))
				i++
			}
			renderTable(pdf, header, rows, usableW)
			continue
		}

		// Blockquote
		if strings.HasPrefix(trimmed, ">") {
			var quoteLines []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">"))
				quoteLines = append(quoteLines, q)
				i++
			}
			renderBlockquote(pdf, strings.Join(quoteLines, " "), usableW)
			continue
		}

		// Bullet list
		if m := reBulletList.FindStringSubmatch(raw); m != nil {
			for i < len(lines) {
				bm := reBulletList.FindStringSubmatch(lines[i])
				if bm == nil {
					break
				}
				indent := float64(len(bm[1])/2) * 4.0
				renderListItem(pdf, "•", bm[2], indent)
				i++
			}
			pdf.Ln(2)
			continue
		}

		// Ordered list
		if m := reOrderedList.FindStringSubmatch(raw); m != nil {
			for i < len(lines) {
				om := reOrderedList.FindStringSubmatch(lines[i])
				if om == nil {
					break
				}
				indent := float64(len(om[1])/2) * 4.0
				renderListItem(pdf, om[2]+".", om[3], indent)
				i++
			}
			pdf.Ln(2)
			continue
		}

		// Regular paragraph (merge consecutive plain text lines)
		var para []string
		for i < len(lines) {
			t := strings.TrimSpace(lines[i])
			if t == "" ||
				strings.HasPrefix(t, "#") ||
				strings.HasPrefix(t, "```") ||
				strings.HasPrefix(t, ">") ||
				reHRule.MatchString(t) ||
				reBulletList.MatchString(lines[i]) ||
				reOrderedList.MatchString(lines[i]) ||
				isTableStart(lines, i) {
				break
			}
			para = append(para, t)
			i++
		}
		renderParagraph(pdf, strings.Join(para, " "))
	}
}

func parseHeading(line string) (int, string, bool) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	title := strings.TrimSpace(strings.TrimRight(line[level+1:], "# "))
	return level, title, true
}

func renderHeading(pdf *fpdf.Fpdf, level int, title string, usableW float64) {
	title = cleanInlineMarkdown(title)
	if pdf.GetY() > pdfMarginTop+2 {
		if level == 1 {
			pdf.Ln(4)
		} else {
			pdf.Ln(3)
		}
	}

	var fontSize, lineH float64
	switch level {
	case 1:
		fontSize, lineH = 18, 8.5
		pdf.SetTextColor(15, 23, 42)
	case 2:
		fontSize, lineH = 14, 7.0
		pdf.SetTextColor(30, 41, 59)
	case 3:
		fontSize, lineH = 12, 6.2
		pdf.SetTextColor(30, 41, 59)
	default:
		fontSize, lineH = 10.5, 5.6
		pdf.SetTextColor(51, 65, 85)
	}

	pdf.SetFont(pdfFontFamily, "B", fontSize)
	pdf.MultiCell(usableW, lineH, title, "", "L", false)
	if level == 1 {
		y := pdf.GetY() + 1
		pdf.SetDrawColor(37, 99, 235)
		pdf.SetLineWidth(0.5)
		pdf.Line(pdfMarginLeft, y, pdfMarginLeft+usableW, y)
		pdf.Ln(3.5)
	} else if level == 2 {
		y := pdf.GetY() + 0.5
		pdf.SetDrawColor(210, 215, 225)
		pdf.SetLineWidth(0.25)
		pdf.Line(pdfMarginLeft, y, pdfMarginLeft+usableW, y)
		pdf.Ln(2.5)
	} else {
		pdf.Ln(1.5)
	}
	pdf.SetTextColor(25, 28, 35)
}

func renderParagraph(pdf *fpdf.Fpdf, text string) {
	pdf.SetFont(pdfFontFamily, "", 10)
	pdf.SetTextColor(25, 28, 35)
	writeRichInline(pdf, text, 5.4, 10)
	pdf.Ln(7.2)
}

func renderListItem(pdf *fpdf.Fpdf, marker, text string, extraIndent float64) {
	baseLeft := pdfMarginLeft + 3 + extraIndent
	markerW := 7.0
	if len(marker) > 2 {
		markerW = 9.0
	}
	pdf.SetX(baseLeft)
	pdf.SetFont(pdfFontFamily, "B", 10)
	pdf.SetTextColor(37, 99, 235)
	pdf.CellFormat(markerW, 5.4, marker, "", 0, "L", false, 0, "")

	pdf.SetLeftMargin(baseLeft + markerW)
	pdf.SetX(baseLeft + markerW)
	pdf.SetTextColor(25, 28, 35)
	writeRichInline(pdf, text, 5.4, 10)
	pdf.SetLeftMargin(pdfMarginLeft)
	pdf.Ln(6.0)
}

func renderBlockquote(pdf *fpdf.Fpdf, text string, usableW float64) {
	pdf.Ln(1)
	startY := pdf.GetY()
	pdf.SetLeftMargin(pdfMarginLeft + 5)
	pdf.SetX(pdfMarginLeft + 5)
	pdf.SetFont(pdfFontFamily, "I", 9.8)
	pdf.SetTextColor(71, 85, 105)
	pdf.MultiCell(usableW-5, 5.2, cleanInlineMarkdown(text), "", "L", false)
	endY := pdf.GetY()
	pdf.SetLeftMargin(pdfMarginLeft)

	pdf.SetDrawColor(148, 163, 184)
	pdf.SetLineWidth(0.8)
	pdf.Line(pdfMarginLeft+1.5, startY, pdfMarginLeft+1.5, endY)
	pdf.SetTextColor(25, 28, 35)
	pdf.Ln(2.5)
}

func renderCodeBlock(pdf *fpdf.Fpdf, code string, usableW float64) {
	pdf.Ln(1.5)
	pdf.SetFillColor(243, 244, 246)
	pdf.SetDrawColor(220, 224, 230)
	pdf.SetLineWidth(0.2)
	pdf.SetFont(pdfMonoFamily, "", 8.5)
	pdf.SetTextColor(30, 41, 59)
	pdf.MultiCell(usableW, 4.6, code, "1", "L", true)
	pdf.SetTextColor(25, 28, 35)
	pdf.Ln(3)
}

func isTableStart(lines []string, idx int) bool {
	if idx+1 >= len(lines) {
		return false
	}
	hdr := strings.TrimSpace(lines[idx])
	sep := strings.TrimSpace(lines[idx+1])
	if !strings.Contains(hdr, "|") || !strings.Contains(sep, "|") {
		return false
	}
	cells := splitTableRow(sep)
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.TrimSpace(c)
		if c == "" {
			return false
		}
		trimmed := strings.Trim(c, ":- ")
		if trimmed != "" || !strings.Contains(c, "-") {
			return false
		}
	}
	return true
}

func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	parts := strings.Split(s, "|")
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.TrimSpace(p)
	}
	return out
}

func renderTable(pdf *fpdf.Fpdf, header []string, rows [][]string, usableW float64) {
	numCols := len(header)
	for _, r := range rows {
		if len(r) > numCols {
			numCols = len(r)
		}
	}
	if numCols == 0 {
		return
	}

	// Compute proportional column widths based on max text length per column (with min/max clamps).
	weights := make([]float64, numCols)
	totalW := 0.0
	for c := 0; c < numCols; c++ {
		maxLen := 6
		if c < len(header) {
			if l := len([]rune(cleanInlineMarkdown(header[c]))); l > maxLen {
				maxLen = l
			}
		}
		for _, r := range rows {
			if c < len(r) {
				if l := len([]rune(cleanInlineMarkdown(r[c]))); l > maxLen {
					maxLen = l
				}
			}
		}
		if maxLen > 45 {
			maxLen = 45
		}
		weights[c] = float64(maxLen)
		totalW += weights[c]
	}
	colWidths := make([]float64, numCols)
	for c := 0; c < numCols; c++ {
		colWidths[c] = usableW * (weights[c] / totalW)
	}

	const lineH = 5.0
	const padY = 1.8
	const padX = 2.0
	_, pageH := pdf.GetPageSize()
	maxY := pageH - pdfMarginBottom

	drawRow := func(cells []string, isHeader bool, shaded bool) {
		if isHeader {
			pdf.SetFont(pdfFontFamily, "B", 9.2)
		} else {
			pdf.SetFont(pdfFontFamily, "", 9.0)
		}

		// Pre-split lines per cell to compute uniform row height.
		wrapped := make([][]string, numCols)
		maxLines := 1
		for c := 0; c < numCols; c++ {
			txt := ""
			if c < len(cells) {
				txt = cleanInlineMarkdown(cells[c])
			}
			innerW := colWidths[c] - 2*padX
			if innerW < 6 {
				innerW = 6
			}
			wLines := pdf.SplitText(txt, innerW)
			if len(wLines) == 0 {
				wLines = []string{""}
			}
			if len(wLines) > maxLines {
				maxLines = len(wLines)
			}
			wrapped[c] = wLines
		}
		rowH := float64(maxLines)*lineH + 2*padY

		// Check page break before drawing row.
		if pdf.GetY()+rowH > maxY {
			pdf.AddPage()
			if !isHeader {
				// Re-draw header row on the new page.
				drawHeader := func() {
					pdf.SetFont(pdfFontFamily, "B", 9.2)
					hWrapped := make([][]string, numCols)
					hLines := 1
					for c := 0; c < numCols; c++ {
						txt := ""
						if c < len(header) {
							txt = cleanInlineMarkdown(header[c])
						}
						innerW := colWidths[c] - 2*padX
						if innerW < 6 {
							innerW = 6
						}
						wl := pdf.SplitText(txt, innerW)
						if len(wl) == 0 {
							wl = []string{""}
						}
						if len(wl) > hLines {
							hLines = len(wl)
						}
						hWrapped[c] = wl
					}
					hRowH := float64(hLines)*lineH + 2*padY
					y0 := pdf.GetY()
					x0 := pdfMarginLeft
					pdf.SetFillColor(30, 41, 59)
					pdf.SetTextColor(255, 255, 255)
					pdf.SetDrawColor(203, 213, 225)
					pdf.SetLineWidth(0.2)
					for c := 0; c < numCols; c++ {
						pdf.Rect(x0, y0, colWidths[c], hRowH, "FD")
						for li, ln := range hWrapped[c] {
							pdf.SetXY(x0+padX, y0+padY+float64(li)*lineH)
							pdf.CellFormat(colWidths[c]-2*padX, lineH, ln, "", 0, "L", false, 0, "")
						}
						x0 += colWidths[c]
					}
					pdf.SetY(y0 + hRowH)
				}
				drawHeader()
				pdf.SetFont(pdfFontFamily, "", 9.0)
			}
		}

		y0 := pdf.GetY()
		x0 := pdfMarginLeft
		pdf.SetDrawColor(203, 213, 225)
		pdf.SetLineWidth(0.2)
		if isHeader {
			pdf.SetFillColor(30, 41, 59)
			pdf.SetTextColor(255, 255, 255)
		} else if shaded {
			pdf.SetFillColor(248, 250, 252)
			pdf.SetTextColor(25, 28, 35)
		} else {
			pdf.SetFillColor(255, 255, 255)
			pdf.SetTextColor(25, 28, 35)
		}

		for c := 0; c < numCols; c++ {
			pdf.Rect(x0, y0, colWidths[c], rowH, "FD")
			for li, ln := range wrapped[c] {
				pdf.SetXY(x0+padX, y0+padY+float64(li)*lineH)
				pdf.CellFormat(colWidths[c]-2*padX, lineH, ln, "", 0, "L", false, 0, "")
			}
			x0 += colWidths[c]
		}
		pdf.SetY(y0 + rowH)
	}

	pdf.Ln(1.5)
	drawRow(header, true, false)
	for ri, r := range rows {
		drawRow(r, false, ri%2 == 1)
	}
	pdf.SetTextColor(25, 28, 35)
	pdf.Ln(3.5)
}

type inlineSpan struct {
	text  string
	style string // "", "B", "I", "M" (mono)
}

// writeRichInline parses **bold**, *italic*, `code`, and [text](url) inline tokens
// and writes them seamlessly across wrapped lines.
func writeRichInline(pdf *fpdf.Fpdf, raw string, lineH, fontSize float64) {
	s := reMDLink.ReplaceAllString(raw, "$1 ($2)")
	spans := parseInlineSpans(s)
	for _, sp := range spans {
		if sp.text == "" {
			continue
		}
		switch sp.style {
		case "B":
			pdf.SetFont(pdfFontFamily, "B", fontSize)
		case "I":
			pdf.SetFont(pdfFontFamily, "I", fontSize)
		case "M":
			pdf.SetFont(pdfMonoFamily, "", fontSize-0.8)
		default:
			pdf.SetFont(pdfFontFamily, "", fontSize)
		}
		pdf.Write(lineH, sp.text)
	}
	pdf.SetFont(pdfFontFamily, "", fontSize)
}

func parseInlineSpans(s string) []inlineSpan {
	var spans []inlineSpan
	var buf strings.Builder
	flush := func() {
		if buf.Len() > 0 {
			spans = append(spans, inlineSpan{text: buf.String()})
			buf.Reset()
		}
	}

	for i := 0; i < len(s); {
		// Inline code `...`
		if s[i] == '`' {
			if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
				flush()
				spans = append(spans, inlineSpan{text: s[i+1 : i+1+end], style: "M"})
				i = i + 1 + end + 1
				continue
			}
		}
		// Bold **...** or __...__
		if i+1 < len(s) && ((s[i] == '*' && s[i+1] == '*') || (s[i] == '_' && s[i+1] == '_')) {
			delim := s[i : i+2]
			if end := strings.Index(s[i+2:], delim); end > 0 {
				flush()
				spans = append(spans, inlineSpan{text: s[i+2 : i+2+end], style: "B"})
				i = i + 2 + end + 2
				continue
			}
		}
		// Italic *...*
		if s[i] == '*' {
			if end := strings.IndexByte(s[i+1:], '*'); end > 0 {
				flush()
				spans = append(spans, inlineSpan{text: s[i+1 : i+1+end], style: "I"})
				i = i + 1 + end + 1
				continue
			}
		}
		buf.WriteByte(s[i])
		i++
	}
	flush()
	return spans
}

func cleanInlineMarkdown(s string) string {
	s = reMDLink.ReplaceAllString(s, "$1")
	spans := parseInlineSpans(s)
	var sb strings.Builder
	for _, sp := range spans {
		sb.WriteString(sp.text)
	}
	return sb.String()
}
