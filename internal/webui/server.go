package webui

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/qr"
	"github.com/gatzo23/adlos-drop/internal/state"
	"github.com/gatzo23/adlos-drop/internal/target"
)

//go:embed ui.html
var uiHTML []byte

const maxUploadMemory = 64 << 20 // 64 MiB

// RoomSummary is the secret-free summary of a registered Drop room exposed by /api/status.
type RoomSummary struct {
	RoomID     string    `json:"room_id"`
	RoomName   string    `json:"room_name"`
	FolderName string    `json:"folder_name"`
	InvitedBy  string    `json:"invited_by,omitempty"`
	JoinedAt   time.Time `json:"joined_at"`
}

// StatusSnapshot is the read-only data displayed on the local status/QR page.
type StatusSnapshot struct {
	BotName       string             `json:"bot_name"`
	BotID         string             `json:"bot_id"`
	RelayURL      string             `json:"relay_url"`
	PairingActive bool               `json:"pairing_active"`
	PeerCount     int                `json:"peer_count"`
	RoomCount     int                `json:"room_count"`
	Rooms         []RoomSummary      `json:"rooms,omitempty"`
	AIActive      bool               `json:"ai_active"`
	AIProvider    string             `json:"ai_provider,omitempty"`
	ActiveTargets []string           `json:"active_targets"`
	RecentDrops   []state.DropRecord `json:"recent_drops"`
	Uptime        string             `json:"uptime"`
}

// Controller connects the Web UI to the running daemon and config persistence.
type Controller interface {
	QRPayload() protocol.QRPayload
	StatusSnapshot() StatusSnapshot
	Config() *config.Config
	SaveConfig(cfg *config.Config) error
	TestTarget(ctx context.Context, name string, candidate config.TargetsConfig) error
	DeliverDirect(ctx context.Context, targetNames []string, item target.DropItem) ([]target.Result, error)
	EnablePairing(dur time.Duration)
}

// Server serves the interactive local Setup Wizard, direct uploader, and QR pairing page.
type Server struct {
	listenAddr string
	ctrl       Controller
	httpServer *http.Server
	handler    http.Handler
}

// New creates a new local WebUI server.
func New(listenAddr string, ctrl Controller) *Server {
	s := &Server{
		listenAddr: listenAddr,
		ctrl:       ctrl,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/qr.png", s.handleQR)
	mux.HandleFunc("/api/status", s.handleStatusJSON)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/test-target", s.handleTestTarget)
	mux.HandleFunc("/api/upload", s.handleUpload)
	mux.HandleFunc("/api/pairing/enable", s.handleEnablePairing)

	s.handler = mux
	s.httpServer = &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

// Handler exposes the HTTP handler (useful for httptest in unit tests).
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Start launches the HTTP server in the background and shuts it down when ctx is canceled.
func (s *Server) Start(ctx context.Context) (string, error) {
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		return "", err
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.httpServer.Shutdown(shutCtx)
	}()
	go func() {
		if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			// Server closed unexpectedly.
		}
	}()
	return "http://" + ln.Addr().String(), nil
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(uiHTML)
}

func (s *Server) handleQR(w http.ResponseWriter, _ *http.Request) {
	png, err := qr.RenderPNG(s.ctrl.QRPayload(), 280)
	if err != nil {
		http.Error(w, "failed to render qr", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func (s *Server) handleStatusJSON(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.ctrl.StatusSnapshot())
}

func (s *Server) handleEnablePairing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.ctrl.EnablePairing(5 * time.Minute)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "Pairing-Modus für 5 Minuten aktiviert. Du kannst den QR-Code jetzt im Adlos Messenger scannen.",
	})
}

// configDTO is the JSON shape exchanged with the Setup Wizard UI.
// Secrets and the built-in default relay URL are never returned to the browser.
type configDTO struct {
	Server  serverDTO  `json:"server"`
	AI      aiDTO      `json:"ai"`
	Routing routingDTO `json:"routing"`
	Targets targetsDTO `json:"targets"`
}

type aiDTO struct {
	Provider  string `json:"provider"`
	APIKey    string `json:"api_key,omitempty"`
	HasAPIKey bool   `json:"has_api_key"`
	Model     string `json:"model"`
	BaseURL   string `json:"base_url"`
}

type serverDTO struct {
	CustomURL string `json:"custom_url"`
	UsingDef  bool   `json:"using_default"`
}

type routingDTO struct {
	DocumentsTarget string `json:"documents_target"`
	TextTarget      string `json:"text_target"`
	MediaTarget     string `json:"media_target"`
	DefaultTarget   string `json:"default_target"`
}

type targetsDTO struct {
	Folder    folderDTO    `json:"folder"`
	Nextcloud nextcloudDTO `json:"nextcloud"`
	Paperless paperlessDTO `json:"paperless"`
	Obsidian  obsidianDTO  `json:"obsidian"`
}

type folderDTO struct {
	Enabled         bool   `json:"enabled"`
	Path            string `json:"path"`
	OrganizeByMonth bool   `json:"organize_by_month"`
	SaveTextAsFile  bool   `json:"save_text_as_file"`
}

type nextcloudDTO struct {
	Enabled         bool   `json:"enabled"`
	URL             string `json:"url"`
	Username        string `json:"username"`
	AppPassword     string `json:"app_password,omitempty"`
	HasAppPassword  bool   `json:"has_app_password"`
	Folder          string `json:"folder"`
	OrganizeByMonth bool   `json:"organize_by_month"`
}

type paperlessDTO struct {
	Enabled     bool     `json:"enabled"`
	URL         string   `json:"url"`
	APIToken    string   `json:"api_token,omitempty"`
	HasAPIToken bool     `json:"has_api_token"`
	DefaultTags []string `json:"default_tags"`
	ResolveTags bool     `json:"resolve_tags"`
}

type obsidianDTO struct {
	Enabled           bool   `json:"enabled"`
	VaultPath         string `json:"vault_path"`
	Mode              string `json:"mode"`
	DailyFolder       string `json:"daily_folder"`
	InboxFile         string `json:"inbox_file"`
	AttachmentsFolder string `json:"attachments_folder"`
}

func toConfigDTO(cfg *config.Config) configDTO {
	customURL := ""
	usingDef := protocol.IsDefaultRelay(cfg.Server.URL)
	if !usingDef {
		customURL = strings.TrimRight(strings.TrimSpace(cfg.Server.URL), "/")
	}
	return configDTO{
		Server: serverDTO{
			CustomURL: customURL,
			UsingDef:  usingDef,
		},
		AI: aiDTO{
			Provider:  cfg.AI.Provider,
			HasAPIKey: strings.TrimSpace(cfg.AI.APIKey) != "",
			Model:     cfg.AI.Model,
			BaseURL:   cfg.AI.BaseURL,
		},
		Routing: routingDTO{
			DocumentsTarget: cfg.Routing.DocumentsTarget,
			TextTarget:      cfg.Routing.TextTarget,
			MediaTarget:     cfg.Routing.MediaTarget,
			DefaultTarget:   cfg.Routing.DefaultTarget,
		},
		Targets: targetsDTO{
			Folder: folderDTO{
				Enabled:         cfg.Targets.Folder.Enabled,
				Path:            cfg.Targets.Folder.Path,
				OrganizeByMonth: cfg.Targets.Folder.OrganizeByMonth,
				SaveTextAsFile:  cfg.Targets.Folder.SaveTextAsFile,
			},
			Nextcloud: nextcloudDTO{
				Enabled:         cfg.Targets.Nextcloud.Enabled,
				URL:             cfg.Targets.Nextcloud.URL,
				Username:        cfg.Targets.Nextcloud.Username,
				HasAppPassword:  strings.TrimSpace(cfg.Targets.Nextcloud.AppPassword) != "",
				Folder:          cfg.Targets.Nextcloud.Folder,
				OrganizeByMonth: cfg.Targets.Nextcloud.OrganizeByMonth,
			},
			Paperless: paperlessDTO{
				Enabled:     cfg.Targets.Paperless.Enabled,
				URL:         cfg.Targets.Paperless.URL,
				HasAPIToken: strings.TrimSpace(cfg.Targets.Paperless.APIToken) != "",
				DefaultTags: cfg.Targets.Paperless.DefaultTags,
				ResolveTags: cfg.Targets.Paperless.ResolveTags,
			},
			Obsidian: obsidianDTO{
				Enabled:           cfg.Targets.Obsidian.Enabled,
				VaultPath:         cfg.Targets.Obsidian.VaultPath,
				Mode:              cfg.Targets.Obsidian.Mode,
				DailyFolder:       cfg.Targets.Obsidian.DailyFolder,
				InboxFile:         cfg.Targets.Obsidian.InboxFile,
				AttachmentsFolder: cfg.Targets.Obsidian.AttachmentsFolder,
			},
		},
	}
}

func mergeConfigDTO(base *config.Config, in configDTO) *config.Config {
	cp := *base
	if protocol.IsDefaultRelay(in.Server.CustomURL) {
		cp.Server.URL = ""
	} else {
		cp.Server.URL = strings.TrimRight(strings.TrimSpace(in.Server.CustomURL), "/")
	}
	if in.AI.Provider != "" || in.AI.Model != "" || in.AI.BaseURL != "" || strings.TrimSpace(in.AI.APIKey) != "" {
		cp.AI.Provider = strings.ToLower(strings.TrimSpace(in.AI.Provider))
		cp.AI.Model = strings.TrimSpace(in.AI.Model)
		cp.AI.BaseURL = strings.TrimRight(strings.TrimSpace(in.AI.BaseURL), "/")
		if strings.TrimSpace(in.AI.APIKey) != "" {
			cp.AI.APIKey = strings.TrimSpace(in.AI.APIKey)
		}
	}
	cp.Routing.DocumentsTarget = strings.TrimSpace(in.Routing.DocumentsTarget)
	cp.Routing.TextTarget = strings.TrimSpace(in.Routing.TextTarget)
	cp.Routing.MediaTarget = strings.TrimSpace(in.Routing.MediaTarget)
	cp.Routing.DefaultTarget = strings.TrimSpace(in.Routing.DefaultTarget)

	cp.Targets.Folder.Enabled = in.Targets.Folder.Enabled
	cp.Targets.Folder.Path = strings.TrimSpace(in.Targets.Folder.Path)
	cp.Targets.Folder.OrganizeByMonth = in.Targets.Folder.OrganizeByMonth
	cp.Targets.Folder.SaveTextAsFile = in.Targets.Folder.SaveTextAsFile

	cp.Targets.Nextcloud.Enabled = in.Targets.Nextcloud.Enabled
	cp.Targets.Nextcloud.URL = strings.TrimSpace(in.Targets.Nextcloud.URL)
	cp.Targets.Nextcloud.Username = strings.TrimSpace(in.Targets.Nextcloud.Username)
	if strings.TrimSpace(in.Targets.Nextcloud.AppPassword) != "" {
		cp.Targets.Nextcloud.AppPassword = strings.TrimSpace(in.Targets.Nextcloud.AppPassword)
	}
	cp.Targets.Nextcloud.Folder = strings.TrimSpace(in.Targets.Nextcloud.Folder)
	cp.Targets.Nextcloud.OrganizeByMonth = in.Targets.Nextcloud.OrganizeByMonth

	cp.Targets.Paperless.Enabled = in.Targets.Paperless.Enabled
	cp.Targets.Paperless.URL = strings.TrimSpace(in.Targets.Paperless.URL)
	if strings.TrimSpace(in.Targets.Paperless.APIToken) != "" {
		cp.Targets.Paperless.APIToken = strings.TrimSpace(in.Targets.Paperless.APIToken)
	}
	cp.Targets.Paperless.DefaultTags = cleanTagSlice(in.Targets.Paperless.DefaultTags)
	cp.Targets.Paperless.ResolveTags = in.Targets.Paperless.ResolveTags

	cp.Targets.Obsidian.Enabled = in.Targets.Obsidian.Enabled
	cp.Targets.Obsidian.VaultPath = strings.TrimSpace(in.Targets.Obsidian.VaultPath)
	cp.Targets.Obsidian.Mode = strings.TrimSpace(in.Targets.Obsidian.Mode)
	cp.Targets.Obsidian.DailyFolder = strings.TrimSpace(in.Targets.Obsidian.DailyFolder)
	cp.Targets.Obsidian.InboxFile = strings.TrimSpace(in.Targets.Obsidian.InboxFile)
	cp.Targets.Obsidian.AttachmentsFolder = strings.TrimSpace(in.Targets.Obsidian.AttachmentsFolder)

	return &cp
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, toConfigDTO(s.ctrl.Config()))

	case http.MethodPost:
		var in configDTO
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Ungültiges JSON: " + err.Error()})
			return
		}
		merged := mergeConfigDTO(s.ctrl.Config(), in)
		if err := s.ctrl.SaveConfig(merged); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"message": "Einstellungen gespeichert und sofort aktiv.",
			"config":  toConfigDTO(s.ctrl.Config()),
		})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleTestTarget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Target  string     `json:"target"`
		Targets targetsDTO `json:"targets"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	merged := mergeConfigDTO(s.ctrl.Config(), configDTO{
		Routing: toConfigDTO(s.ctrl.Config()).Routing,
		Targets: req.Targets,
	})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	if err := s.ctrl.TestTarget(ctx, req.Target, merged.Targets); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Verbindung erfolgreich!"})
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseMultipartForm(maxUploadMemory); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Upload konnte nicht gelesen werden: " + err.Error()})
		return
	}

	selectedTargets := r.MultipartForm.Value["targets"]
	title := strings.TrimSpace(r.FormValue("title"))
	tagsRaw := strings.TrimSpace(r.FormValue("tags"))
	var tags []string
	if tagsRaw != "" {
		for _, tok := range strings.FieldsFunc(tagsRaw, func(r rune) bool { return r == ',' || r == ' ' }) {
			tok = strings.TrimSpace(strings.TrimPrefix(tok, "#"))
			if tok != "" {
				tags = append(tags, tok)
			}
		}
	}

	var filename string
	var fileData []byte
	file, hdr, err := r.FormFile("file")
	if err == nil {
		defer file.Close()
		filename = hdr.Filename
		fileData, err = io.ReadAll(io.LimitReader(file, 100<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Datei konnte nicht gelesen werden: " + err.Error()})
			return
		}
	}

	if len(fileData) == 0 && title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Bitte eine Datei auswählen oder einen Text eingeben."})
		return
	}

	item := target.DropItem{
		SenderID:   "webui",
		SenderName: "Web-UI",
		Timestamp:  time.Now(),
		Text:       title,
		RawText:    title,
		Tags:       tags,
		Filename:   filename,
		FileData:   fileData,
	}

	results, deliverErr := s.ctrl.DeliverDirect(r.Context(), selectedTargets, item)
	messages := make([]string, 0, len(results))
	for _, res := range results {
		messages = append(messages, res.Message)
	}
	if deliverErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":       false,
			"error":    deliverErr.Error(),
			"messages": messages,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"messages": messages,
	})
}

func cleanTagSlice(in []string) []string {
	var out []string
	for _, t := range in {
		c := strings.TrimSpace(strings.TrimPrefix(t, "#"))
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
