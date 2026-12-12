package doc

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFormatDocumentFilenameAndCollisions(t *testing.T) {
	now := time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC)

	tests := []struct {
		label string
		name  string
		date  string
		ext   string
		want  string
	}{
		{
			label: "name and date recognized",
			name:  "Telekom Rechnung",
			date:  "2026-11-05",
			ext:   ".pdf",
			want:  "2026-11-05_Telekom_Rechnung.pdf",
		},
		{
			label: "name with umlauts and accidental extension",
			name:  "Büro Möbel GmbH.pdf",
			date:  "2026-12-01",
			ext:   ".pdf",
			want:  "2026-12-01_Büro_Möbel_GmbH.pdf",
		},
		{
			label: "only name recognized (fallback to today)",
			name:  "Stromrechnung Stadtwerke",
			date:  "",
			ext:   ".jpg",
			want:  "2026-12-11_Stromrechnung_Stadtwerke.jpg",
		},
		{
			label: "only name with invalid date (fallback to today)",
			name:  "Handwerker Quittung",
			date:  "11.12.2026",
			ext:   ".png",
			want:  "2026-12-11_Handwerker_Quittung.png",
		},
		{
			label: "only valid date recognized",
			name:  "",
			date:  "2026-08-19",
			ext:   ".pdf",
			want:  "2026-08-19.pdf",
		},
		{
			label: "neither recognized (fallback to today)",
			name:  "",
			date:  "",
			ext:   ".pdf",
			want:  "2026-12-11.pdf",
		},
		{
			label: "placeholder name ignored",
			name:  "unbekannt",
			date:  "",
			ext:   ".webp",
			want:  "2026-12-11.webp",
		},
	}

	for _, tc := range tests {
		got := FormatDocumentFilename(tc.name, tc.date, tc.ext, now)
		if got != tc.want {
			t.Errorf("[%s] FormatDocumentFilename(%q, %q, %q) = %q, want %q",
				tc.label, tc.name, tc.date, tc.ext, got, tc.want)
		}
	}

	// Test _2, _3 collision protection for single files.
	dir := t.TempDir()
	p1, n1, err := EnsureUniquePath(dir, "2026-12-11_Telekom_Rechnung.pdf")
	if err != nil || n1 != "2026-12-11_Telekom_Rechnung.pdf" {
		t.Fatalf("first path unexpected: name=%q err=%v", n1, err)
	}
	if err := os.WriteFile(p1, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	p2, n2, err := EnsureUniquePath(dir, "2026-12-11_Telekom_Rechnung.pdf")
	if err != nil || n2 != "2026-12-11_Telekom_Rechnung_2.pdf" {
		t.Fatalf("second path unexpected: name=%q err=%v", n2, err)
	}
	if err := os.WriteFile(p2, []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, n3, err := EnsureUniquePath(dir, "2026-12-11_Telekom_Rechnung.pdf")
	if err != nil || n3 != "2026-12-11_Telekom_Rechnung_3.pdf" {
		t.Fatalf("third path unexpected: name=%q err=%v", n3, err)
	}

	// Test base name collision protection for .md + .pdf pairs.
	base1, err := EnsureUniqueBaseName(dir, "2026-12-11_Rechnung_Projekt", ".md", ".pdf")
	if err != nil || base1 != "2026-12-11_Rechnung_Projekt" {
		t.Fatalf("base1 unexpected: %q err=%v", base1, err)
	}
	_ = os.WriteFile(filepath.Join(dir, base1+".pdf"), []byte("pdf"), 0o644)
	base2, err := EnsureUniqueBaseName(dir, "2026-12-11_Rechnung_Projekt", ".md", ".pdf")
	if err != nil || base2 != "2026-12-11_Rechnung_Projekt_2" {
		t.Fatalf("base2 unexpected: %q err=%v", base2, err)
	}
}

func TestRenderMarkdownToPDFAndExtractRoundTrip(t *testing.T) {
	md := `# Rechnung Nr. 2026-042 – Büro & Beratung

Sehr geehrte Damen und Herren,

vielen Dank für die **angenehme Zusammenarbeit**. Nachfolgend finden Sie die Aufstellung unserer Leistungen in *Übersicht*:

## Leistungsübersicht

| Datum | Tätigkeit | Stunden | Betrag |
| --- | --- | --- | --- |
| 2026-12-01 | Beratung & Architektur für Ölheizung | 3,5 h | 420,00 € |
| 2026-12-05 | Prüfung & Übergabe (Straße 12) | 2,0 h | 240,00 € |

### Hinweise
- Zahlbar innerhalb von 14 Tagen ohne Abzug.
- Bei Rückfragen wenden Sie sich an ` + "`buchhaltung@beispiel.de`" + `.

1. Erster Punkt mit Umlauten: äöüÄÖÜß
2. Zweiter Punkt mit Eurozeichen: 660,00 €

> Vielen Dank für Ihr Vertrauen!

---

` + "```" + `
IBAN: DE89 3704 0044 0532 0130 00
` + "```" + `
`

	pdfBytes, err := RenderMarkdownToPDF(md)
	if err != nil {
		t.Fatalf("RenderMarkdownToPDF failed: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("output does not start with %%PDF- header")
	}
	if len(pdfBytes) < 1000 {
		t.Fatalf("rendered PDF suspiciously small: %d bytes", len(pdfBytes))
	}

	// Verify PDF text extraction works cleanly on the rendered PDF.
	ext := Extract("rechnung.pdf", pdfBytes, 10000)
	if !ext.IsPDF {
		t.Fatalf("expected IsPDF=true")
	}
	if ext.MIMEType != "application/pdf" {
		t.Fatalf("unexpected MIME: %q", ext.MIMEType)
	}
	if !strings.Contains(ext.Text, "Rechnung") {
		t.Fatalf("expected extracted PDF text to contain 'Rechnung', got: %q", ext.Text)
	}
}

func TestExtractDOCXAndXLSX(t *testing.T) {
	// Build minimal valid DOCX ZIP in memory.
	var docxBuf bytes.Buffer
	zw := zip.NewWriter(&docxBuf)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>Rechnung Stadtwerke München</w:t></w:r></w:p>
    <w:p><w:r><w:t>Datum: 2026-10-15</w:t></w:r></w:p>
  </w:body>
</w:document>`))
	_ = zw.Close()

	docxExt := Extract("stadtwerke.docx", docxBuf.Bytes(), 5000)
	if !strings.Contains(docxExt.Text, "Stadtwerke München") || !strings.Contains(docxExt.Text, "2026-10-15") {
		t.Fatalf("unexpected DOCX extraction: %q", docxExt.Text)
	}

	// Build minimal valid XLSX ZIP in memory.
	var xlsxBuf bytes.Buffer
	xw := zip.NewWriter(&xlsxBuf)
	ss, _ := xw.Create("xl/sharedStrings.xml")
	_, _ = ss.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<sst><si><t>Projekt</t></si><si><t>Stunden</t></si><si><t>Sanierung</t></si></sst>`))
	sh, _ := xw.Create("xl/worksheets/sheet1.xml")
	_, _ = sh.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<worksheet><sheetData>
  <row><c t="s"><v>0</v></c><c t="s"><v>1</v></c></row>
  <row><c t="s"><v>2</v></c><c><v>12.5</v></c></row>
</sheetData></worksheet>`))
	_ = xw.Close()

	xlsxExt := Extract("zeiten.xlsx", xlsxBuf.Bytes(), 5000)
	if !strings.Contains(xlsxExt.Text, "Sanierung") || !strings.Contains(xlsxExt.Text, "12.5") {
		t.Fatalf("unexpected XLSX extraction: %q", xlsxExt.Text)
	}

	// Verify image detection flags multimodal vision.
	fakePNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13}
	imgExt := Extract("beleg.png", fakePNG, 5000)
	if !imgExt.IsImage || !imgExt.NeedsMultimodal || imgExt.MIMEType != "image/png" {
		t.Fatalf("unexpected image extraction metadata: %+v", imgExt)
	}
}
