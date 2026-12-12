package room

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/ai"
	"github.com/gatzo23/adlos-drop/internal/doc"
	"github.com/gatzo23/adlos-drop/internal/state"
	"github.com/gatzo23/adlos-drop/internal/target"
)

const (
	dataJSONFilename       = "data.json"
	maxScanExtractChars    = 12000
	maxRoomContextChars    = 60000
	maxPerDocContextChars  = 8000
	maxRoomContextFileSize = 25 << 20 // 25 MiB per file when reading room context
)

// FileSaveResult describes a file saved into a room folder.
type FileSaveResult struct {
	Filename         string
	FullPath         string
	ConfirmationText string
	DocumentName     string
	DocumentDate     string
	UsedFallback     bool
}

// AddResult describes the result of a /add command.
type AddResult struct {
	DataPath         string
	ConfirmationText string
	UsedFallback     bool
}

// AIResult describes the outcome of a /ai command.
type AIResult struct {
	Mode         string // "document" or "answer"
	Answer       string
	MarkdownPath string
	PDFPath      string
	PDFFilename  string
	PDFBytes     []byte
}

// RemoteSync optionally mirrors room folders and files (uploads, data.json, /ai exports)
// to a remote target such as Nextcloud WebDAV whenever enabled.
type RemoteSync interface {
	EnsureSubfolder(ctx context.Context, subfolder string) error
	UploadExact(ctx context.Context, subfolder, filename string, data []byte) (string, error)
}

// Processor handles AI-assisted file storage, /add JSON management, and /ai document/Q&A
// execution inside a room's dedicated subfolder.
type Processor struct {
	provider ai.Provider
	remote   RemoteSync
	logger   *log.Logger
}

// NewProcessor creates a room Processor. provider may be nil (graceful fallbacks apply).
func NewProcessor(provider ai.Provider, logger *log.Logger) *Processor {
	if logger == nil {
		logger = log.Default()
	}
	return &Processor{
		provider: provider,
		logger:   logger,
	}
}

// SetRemoteSync configures an optional remote sync target (e.g., Nextcloud WebDAV).
func (p *Processor) SetRemoteSync(remote RemoteSync) {
	p.remote = remote
}

// EnsureRemoteFolder creates the room subfolder on the remote target if configured.
func (p *Processor) EnsureRemoteFolder(ctx context.Context, folderName string) error {
	if p.remote == nil {
		return nil
	}
	return p.remote.EnsureSubfolder(ctx, folderName)
}

// HandleFileUpload analyzes an incoming file attachment (multimodal for images/scanned PDFs,
// extracted text for office/text/PDF docs), names it according to the naming rules with
// collision protection, and atomically writes it to <basePath>/<room.FolderName>/<filename>.
func (p *Processor) HandleFileUpload(
	ctx context.Context,
	room state.Room,
	basePath string,
	origFilename string,
	fileData []byte,
	caption string,
	now time.Time,
) (FileSaveResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	roomDir, err := state.EnsureRoomDir(basePath, room.FolderName)
	if err != nil {
		return FileSaveResult{}, err
	}

	extracted := doc.Extract(origFilename, fileData, maxScanExtractChars)

	var docName, docDate string
	usedFallback := false

	if p.provider != nil {
		name, date, scanErr := p.scanDocumentMetadata(ctx, room.RoomName, origFilename, caption, extracted, fileData)
		if scanErr != nil {
			p.logger.Printf("KI-Dokument-Scan fehlgeschlagen (Fallback auf Datum) in Raum %q: %v", room.RoomName, scanErr)
			usedFallback = true
		} else {
			docName = name
			docDate = date
		}
	} else {
		usedFallback = true
	}

	targetFilename := doc.FormatDocumentFilename(docName, docDate, extracted.Extension, now)
	fullPath, finalName, err := doc.EnsureUniquePath(roomDir, targetFilename)
	if err != nil {
		return FileSaveResult{}, fmt.Errorf("allocate unique room file path: %w", err)
	}

	if err := doc.WriteFileAtomic(fullPath, fileData, 0o644); err != nil {
		return FileSaveResult{}, fmt.Errorf("write room file %s: %w", finalName, err)
	}

	roomLabel := strings.TrimSpace(room.RoomName)
	if roomLabel == "" {
		roomLabel = room.FolderName
	}
	confirm := fmt.Sprintf("✅ Gespeichert: %s (Ordner: %s)", finalName, roomLabel)

	if p.remote != nil {
		if remotePath, syncErr := p.remote.UploadExact(ctx, room.FolderName, finalName, fileData); syncErr != nil {
			p.logger.Printf("Nextcloud-Sync fehlgeschlagen für %s in Raum %q: %v", finalName, room.RoomName, syncErr)
			confirm += fmt.Sprintf("\n⚠️ Nextcloud-Sync fehlgeschlagen: %v", syncErr)
		} else {
			p.logger.Printf("Nextcloud-Sync erfolgreich: %s", remotePath)
			confirm = fmt.Sprintf("✅ Gespeichert: %s (Ordner: %s, Nextcloud: %s)", finalName, roomLabel, remotePath)
		}
	}

	return FileSaveResult{
		Filename:         finalName,
		FullPath:         fullPath,
		ConfirmationText: confirm,
		DocumentName:     docName,
		DocumentDate:     docDate,
		UsedFallback:     usedFallback,
	}, nil
}

func (p *Processor) scanDocumentMetadata(
	ctx context.Context,
	roomName, origFilename, caption string,
	extracted doc.Extracted,
	rawBytes []byte,
) (docName string, docDate string, err error) {
	sysPrompt := `Du bist ein präziser Dokumenten-Scanner für die automatische Dateiablage.
Analysiere das gegebene Dokument oder Foto und extrahiere genau zwei Felder als striktes JSON-Objekt:
{
  "document_name": "Kurzer, präziser, dateinamentauglicher Name/Aussteller/Betreff (z. B. Telekom_Rechnung, Finanzamt_Bescheid, Quittung_Baumarkt) oder leerer String \"\" wenn nicht erkennbar",
  "document_date": "Datum auf dem Dokument im Format YYYY-MM-DD (z. B. 2026-12-11) oder leerer String \"\" wenn kein Datum erkennbar"
}
Regeln:
- Keine Dateiendung im document_name.
- Keine Erklärungen, nur das JSON-Objekt zurückgeben.
- Wenn du ein Feld nicht sicher erkennen kannst, gib dafür "" zurück.`

	var promptParts []string
	promptParts = append(promptParts, fmt.Sprintf("Raum / Kontext: %s", roomName))
	if strings.TrimSpace(origFilename) != "" {
		promptParts = append(promptParts, fmt.Sprintf("Originaldateiname: %s", origFilename))
	}
	if strings.TrimSpace(caption) != "" {
		promptParts = append(promptParts, fmt.Sprintf("Begleittext des Nutzers: %s", strings.TrimSpace(caption)))
	}
	if extracted.Text != "" {
		promptParts = append(promptParts, "Extrahierter Dokumenttext:\n---\n"+extracted.Text+"\n---")
	} else if extracted.NeedsMultimodal {
		promptParts = append(promptParts, "Analysiere den angehängten Bild-/PDF-Inhalt und extrahiere document_name und document_date als JSON.")
	} else {
		// Unreadable binary file with no extractable text and not image/PDF: skip AI call cleanly.
		return "", "", nil
	}

	temp := 0.1
	req := ai.Request{
		SystemPrompt: sysPrompt,
		UserPrompt:   strings.Join(promptParts, "\n\n"),
		JSONMode:     true,
		MaxTokens:    300,
		Temperature:  &temp,
	}
	if extracted.NeedsMultimodal && len(rawBytes) > 0 {
		req.Attachments = []ai.Attachment{
			{
				Filename: origFilename,
				MIMEType: extracted.MIMEType,
				Data:     rawBytes,
			},
		}
	}

	resp, err := p.provider.Complete(ctx, req)
	if err != nil {
		return "", "", err
	}

	jsonStr := ai.ExtractJSON(resp.Text)
	var parsed struct {
		DocumentName string `json:"document_name"`
		DocumentDate string `json:"document_date"`
	}
	if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
		return "", "", fmt.Errorf("parse document scan json: %w", err)
	}
	return strings.TrimSpace(parsed.DocumentName), strings.TrimSpace(parsed.DocumentDate), nil
}

// HandleAddCommand merges a /add message into <basePath>/<room.FolderName>/data.json using AI
// (or a clean lossless fallback entry if AI is unavailable/fails), validates JSON, and writes atomically.
func (p *Processor) HandleAddCommand(
	ctx context.Context,
	room state.Room,
	basePath string,
	content string,
	sender string,
	now time.Time,
) (AddResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return AddResult{}, errors.New("leerer /add Inhalt")
	}

	roomDir, err := state.EnsureRoomDir(basePath, room.FolderName)
	if err != nil {
		return AddResult{}, err
	}
	dataPath, err := target.SafeJoin(roomDir, dataJSONFilename)
	if err != nil {
		return AddResult{}, err
	}

	existingRaw := "{}"
	if rawBytes, readErr := os.ReadFile(dataPath); readErr == nil && len(strings.TrimSpace(string(rawBytes))) > 0 {
		if json.Valid(rawBytes) {
			existingRaw = strings.TrimSpace(string(rawBytes))
		}
	}

	var updatedJSON []byte
	var summary string
	usedFallback := false

	if p.provider != nil {
		aiJSON, aiSummary, aiErr := p.mergeAddWithAI(ctx, room.RoomName, existingRaw, content, sender, now)
		if aiErr != nil {
			p.logger.Printf("KI-Fehler bei /add in Raum %q (nutze verlustfreien Fallback): %v", room.RoomName, aiErr)
			usedFallback = true
		} else {
			updatedJSON = aiJSON
			summary = aiSummary
		}
	} else {
		usedFallback = true
	}

	if usedFallback || len(updatedJSON) == 0 {
		fbJSON, fbErr := appendFallbackEntry(existingRaw, content, sender, now)
		if fbErr != nil {
			return AddResult{}, fmt.Errorf("fallback data.json update: %w", fbErr)
		}
		updatedJSON = fbJSON
		if summary == "" {
			summary = fmt.Sprintf("Eintrag gespeichert: %s", truncateRunes(content, 100))
		}
	}

	if !json.Valid(updatedJSON) {
		return AddResult{}, errors.New("erzeugtes data.json ist kein gültiges JSON")
	}

	finalBytes := append(updatedJSON, '\n')
	if err := doc.WriteFileAtomic(dataPath, finalBytes, 0o644); err != nil {
		return AddResult{}, fmt.Errorf("write data.json: %w", err)
	}
	if p.remote != nil {
		if _, syncErr := p.remote.UploadExact(ctx, room.FolderName, dataJSONFilename, finalBytes); syncErr != nil {
			p.logger.Printf("Nextcloud-Sync für data.json in Raum %q fehlgeschlagen: %v", room.RoomName, syncErr)
		}
	}

	confirm := "✅ Erfasst in data.json: " + summary
	if usedFallback && p.provider == nil {
		confirm += " (ohne KI-Strukturierung)"
	}

	return AddResult{
		DataPath:         dataPath,
		ConfirmationText: confirm,
		UsedFallback:     usedFallback,
	}, nil
}

func (p *Processor) mergeAddWithAI(
	ctx context.Context,
	roomName, existingJSON, content, sender string,
	now time.Time,
) ([]byte, string, error) {
	sysPrompt := `Du verwaltest eine strukturierte JSON-Datei (data.json) für einen Projekt-/Dokumenten-Raum.
Aufgabe:
1. Analysiere die bestehende data.json und den neuen /add-Eintrag.
2. Erweitere die JSON-Struktur konsistent, verlustfrei und sinnvoll (z. B. Einträge für Zeiten/Stunden, Ausgaben, Tätigkeiten, Aufgaben, Kontakte, Notizen – immer inkl. Datum/Zeitstempel und Absender).
3. Lösche oder verändere NIEMALS bestehende Daten, außer wenn der neue Eintrag explizit eine Korrektur verlangt.
4. Antworte ausschließlich mit einem gültigen JSON-Objekt im Format:
{
  "updated_data": { ...vollständiger neuer Inhalt von data.json... },
  "summary": "Kurze deutsche Bestätigung (1 Satz), was strukturiert erfasst wurde"
}`

	userPrompt := fmt.Sprintf(
		"Raum: %s\nAbsender: %s\nZeitstempel: %s\n\nBestehende data.json:\n%s\n\nNeuer /add-Eintrag:\n%s",
		roomName,
		sender,
		now.Format(time.RFC3339),
		existingJSON,
		content,
	)

	temp := 0.1
	resp, err := p.provider.Complete(ctx, ai.Request{
		SystemPrompt: sysPrompt,
		UserPrompt:   userPrompt,
		JSONMode:     true,
		MaxTokens:    4096,
		Temperature:  &temp,
	})
	if err != nil {
		return nil, "", err
	}

	extracted := ai.ExtractJSON(resp.Text)
	if !json.Valid([]byte(extracted)) {
		return nil, "", errors.New("KI lieferte kein gültiges JSON")
	}

	var wrapper struct {
		UpdatedData json.RawMessage `json:"updated_data"`
		Summary     string          `json:"summary"`
	}
	if err := json.Unmarshal([]byte(extracted), &wrapper); err == nil && len(strings.TrimSpace(string(wrapper.UpdatedData))) > 0 && string(wrapper.UpdatedData) != "null" {
		if !json.Valid(wrapper.UpdatedData) {
			return nil, "", errors.New("updated_data ist kein gültiges JSON")
		}
		pretty, err := prettyPrintJSON(wrapper.UpdatedData)
		if err != nil {
			return nil, "", err
		}
		summary := strings.TrimSpace(wrapper.Summary)
		if summary == "" {
			summary = truncateRunes(content, 100)
		}
		return pretty, summary, nil
	}

	// If the model returned the updated JSON data directly without the wrapper, still accept it.
	pretty, err := prettyPrintJSON([]byte(extracted))
	if err != nil {
		return nil, "", err
	}
	return pretty, truncateRunes(content, 100), nil
}

func appendFallbackEntry(existingRaw, content, sender string, now time.Time) ([]byte, error) {
	var root map[string]any
	if err := json.Unmarshal([]byte(existingRaw), &root); err != nil || root == nil {
		root = make(map[string]any)
		var prev any
		if json.Unmarshal([]byte(existingRaw), &prev) == nil && prev != nil {
			root["previous_data"] = prev
		}
	}

	var entries []any
	if existing, ok := root["entries"]; ok {
		if arr, isArr := existing.([]any); isArr {
			entries = arr
		}
	}
	entries = append(entries, map[string]any{
		"timestamp": now.Format(time.RFC3339),
		"sender":    sender,
		"content":   content,
	})
	root["entries"] = entries

	return marshalPrettyNoEscape(root)
}

func prettyPrintJSON(raw []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return marshalPrettyNoEscape(v)
}

func marshalPrettyNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// HandleAICommand gathers room context (data.json + room files & extracted contents),
// invokes the configured AI provider, and either creates both <name>.md and <name>.pdf
// (mode == "document") or returns a direct chat answer (mode == "answer").
func (p *Processor) HandleAICommand(
	ctx context.Context,
	room state.Room,
	basePath string,
	prompt string,
	sender string,
	now time.Time,
) (AIResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return AIResult{
			Mode:   "answer",
			Answer: "ℹ️ Verwendung: /ai <Auftrag oder Frage>",
		}, nil
	}

	if p.provider == nil {
		return AIResult{
			Mode:   "answer",
			Answer: "⚠️ Keine KI konfiguriert. Bitte AI_PROVIDER und AI_API_KEY in der Konfiguration oder als Umgebungsvariable setzen.",
		}, nil
	}

	roomDir, err := state.EnsureRoomDir(basePath, room.FolderName)
	if err != nil {
		return AIResult{}, err
	}

	roomCtx := BuildRoomContext(roomDir, maxRoomContextChars)

	sysPrompt := `Du bist ein intelligenter Projekt- und Dokumentenassistent für einen Adlos-Drop-Raum.
Dir stehen die strukturierte data.json des Raums sowie die Dateiliste und extrahierten Inhalte der gespeicherten Dokumente zur Verfügung.

Entscheide anhand des Nutzerauftrags zwischen zwei Modi:
1. "document": Wenn der Nutzer ein Dokument erstellen lassen möchte (z. B. Rechnung, Zusammenfassung, Bericht, Protokoll, Steuerübersicht, Aufstellung, Brief, Angebot).
   - Liefere einen sauberen, dateinamentauglichen Dateinamen OHNE Dateiendung (z. B. "2026-12-11_Rechnung_Projektname").
   - Liefere vollständigen, professionell formatierten Markdown-Inhalt (Überschriften, Tabellen, Summen, Listen, klare Gliederung).
2. "answer": Wenn der Nutzer eine direkte Frage stellt oder eine kurze Auskunft im Chat möchte (z. B. "wie viele Stunden sind angefallen?", "was war die letzte Rechnung?").
   - Liefere eine präzise, hilfreiche Antwort auf Deutsch.

Antworte ausschließlich mit einem gültigen JSON-Objekt in genau diesem Schema:
{
  "mode": "document" | "answer",
  "filename": "Dateiname ohne Endung (nur bei mode=document)",
  "markdown": "Vollständiger Markdown-Inhalt (nur bei mode=document)",
  "answer": "Direkte Textantwort für den Chat (nur bei mode=answer)"
}`

	userPrompt := fmt.Sprintf(
		"Raum: %s\nAktuelles Datum: %s\nAbsender: %s\n\n%s\n\nAuftrag des Nutzers:\n%s",
		room.RoomName,
		now.Format("2006-01-02"),
		sender,
		roomCtx,
		prompt,
	)

	resp, err := p.provider.Complete(ctx, ai.Request{
		SystemPrompt: sysPrompt,
		UserPrompt:   userPrompt,
		JSONMode:     true,
		MaxTokens:    8192,
	})
	if err != nil {
		return AIResult{}, fmt.Errorf("ai command failed: %w", err)
	}

	extracted := ai.ExtractJSON(resp.Text)
	var parsed struct {
		Mode     string `json:"mode"`
		Filename string `json:"filename"`
		Markdown string `json:"markdown"`
		Answer   string `json:"answer"`
	}
	if err := json.Unmarshal([]byte(extracted), &parsed); err != nil {
		// Graceful fallback: if the provider returned plain text instead of JSON, answer directly.
		return AIResult{
			Mode:   "answer",
			Answer: strings.TrimSpace(resp.Text),
		}, nil
	}

	mode := strings.ToLower(strings.TrimSpace(parsed.Mode))
	if mode == "document" && strings.TrimSpace(parsed.Markdown) != "" {
		rawBase := strings.TrimSpace(parsed.Filename)
		if rawBase == "" {
			rawBase = fmt.Sprintf("%s_Dokument_%s", now.Format("2006-01-02"), room.FolderName)
		}
		uniqueBase, err := doc.EnsureUniqueBaseName(roomDir, rawBase, ".md", ".pdf")
		if err != nil {
			return AIResult{}, fmt.Errorf("allocate document filename: %w", err)
		}

		mdFilename := uniqueBase + ".md"
		pdfFilename := uniqueBase + ".pdf"

		mdPath, err := target.SafeJoin(roomDir, mdFilename)
		if err != nil {
			return AIResult{}, err
		}
		pdfPath, err := target.SafeJoin(roomDir, pdfFilename)
		if err != nil {
			return AIResult{}, err
		}

		mdContent := strings.TrimSpace(parsed.Markdown) + "\n"
		if err := doc.WriteFileAtomic(mdPath, []byte(mdContent), 0o644); err != nil {
			return AIResult{}, fmt.Errorf("write markdown %s: %w", mdFilename, err)
		}

		pdfBytes, err := doc.RenderMarkdownToPDF(mdContent)
		if err != nil {
			return AIResult{}, fmt.Errorf("render pdf %s: %w", pdfFilename, err)
		}
		if err := doc.WriteFileAtomic(pdfPath, pdfBytes, 0o644); err != nil {
			return AIResult{}, fmt.Errorf("write pdf %s: %w", pdfFilename, err)
		}

		if p.remote != nil {
			if _, syncErr := p.remote.UploadExact(ctx, room.FolderName, mdFilename, []byte(mdContent)); syncErr != nil {
				p.logger.Printf("Nextcloud-Sync für %s in Raum %q fehlgeschlagen: %v", mdFilename, room.RoomName, syncErr)
			}
			if _, syncErr := p.remote.UploadExact(ctx, room.FolderName, pdfFilename, pdfBytes); syncErr != nil {
				p.logger.Printf("Nextcloud-Sync für %s in Raum %q fehlgeschlagen: %v", pdfFilename, room.RoomName, syncErr)
			}
		}

		return AIResult{
			Mode:         "document",
			MarkdownPath: mdPath,
			PDFPath:      pdfPath,
			PDFFilename:  pdfFilename,
			PDFBytes:     pdfBytes,
		}, nil
	}

	answer := strings.TrimSpace(parsed.Answer)
	if answer == "" {
		answer = strings.TrimSpace(parsed.Markdown)
	}
	if answer == "" {
		answer = "Keine Antwort von der KI erhalten."
	}
	return AIResult{
		Mode:   "answer",
		Answer: answer,
	}, nil
}

// BuildRoomContext collects data.json, the room's file inventory, and extracted text snippets
// from documents in roomDir within a bounded character budget.
func BuildRoomContext(roomDir string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = maxRoomContextChars
	}
	var sb strings.Builder

	// 1. data.json
	dataPath := filepath.Join(roomDir, dataJSONFilename)
	if raw, err := os.ReadFile(dataPath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		sb.WriteString("=== data.json ===\n")
		sb.WriteString(truncateRunes(strings.TrimSpace(string(raw)), maxChars/3))
		sb.WriteString("\n\n")
	} else {
		sb.WriteString("=== data.json ===\n(noch nicht vorhanden)\n\n")
	}

	// 2. Directory listing
	entries, err := os.ReadDir(roomDir)
	if err != nil {
		return sb.String()
	}

	type fileMeta struct {
		name    string
		path    string
		size    int64
		modTime time.Time
	}
	var files []fileMeta
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == dataJSONFilename || strings.HasPrefix(name, ".") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		files = append(files, fileMeta{
			name:    name,
			path:    filepath.Join(roomDir, name),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].name < files[j].name
	})

	sb.WriteString("=== Dokumente im Raum-Ordner ===\n")
	if len(files) == 0 {
		sb.WriteString("(keine Dokumente vorhanden)\n")
		return sb.String()
	}
	for _, f := range files {
		fmt.Fprintf(&sb, "- %s (%d Bytes, %s)\n", f.name, f.size, f.modTime.Format("2006-01-02"))
	}
	sb.WriteString("\n=== Extrahierte Dokumentinhalte ===\n")

	for _, f := range files {
		remaining := maxChars - sb.Len()
		if remaining <= 300 {
			sb.WriteString("\n[Weitere Dokumente wegen Kontextlimit ausgelassen]\n")
			break
		}
		if f.size <= 0 || f.size > maxRoomContextFileSize {
			continue
		}
		data, readErr := os.ReadFile(f.path)
		if readErr != nil {
			continue
		}
		perDocCap := maxPerDocContextChars
		if remaining-200 < perDocCap {
			perDocCap = remaining - 200
		}
		extracted := doc.Extract(f.name, data, perDocCap)
		if strings.TrimSpace(extracted.Text) == "" {
			continue
		}
		fmt.Fprintf(&sb, "\n--- Datei: %s ---\n%s\n", f.name, extracted.Text)
	}

	return sb.String()
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
