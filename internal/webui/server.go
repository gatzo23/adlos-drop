package webui

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"time"

	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/qr"
	"github.com/gatzo23/adlos-drop/internal/state"
)

// StatusSnapshot is the read-only data displayed on the local status/QR page.
type StatusSnapshot struct {
	BotName       string             `json:"bot_name"`
	BotID         string             `json:"bot_id"`
	RelayURL      string             `json:"relay_url"`
	PairingActive bool               `json:"pairing_active"`
	PeerCount     int                `json:"peer_count"`
	ActiveTargets []string           `json:"active_targets"`
	RecentDrops   []state.DropRecord `json:"recent_drops"`
	Uptime        string             `json:"uptime"`
}

// Server serves an optional local-only HTTP status and QR pairing page.
type Server struct {
	listenAddr string
	payloadFn  func() protocol.QRPayload
	statusFn   func() StatusSnapshot
	httpServer *http.Server
}

// New creates a new local WebUI server.
func New(listenAddr string, payloadFn func() protocol.QRPayload, statusFn func() StatusSnapshot) *Server {
	s := &Server{
		listenAddr: listenAddr,
		payloadFn:  payloadFn,
		statusFn:   statusFn,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/qr.png", s.handleQR)
	mux.HandleFunc("/api/status", s.handleStatusJSON)

	s.httpServer = &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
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
			// Server closed unexpectedly; caller logs lifecycle separately.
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
	snap := s.statusFn()
	_ = indexTmpl.Execute(w, snap)
}

func (s *Server) handleQR(w http.ResponseWriter, _ *http.Request) {
	png, err := qr.RenderPNG(s.payloadFn(), 280)
	if err != nil {
		http.Error(w, "failed to render qr", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func (s *Server) handleStatusJSON(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(s.statusFn())
}

var indexTmpl = template.Must(template.New("index").Parse(`<!doctype html>
<html lang="de">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.BotName}} – Status</title>
  <style>
    body { font-family: system-ui, -apple-system, sans-serif; max-width: 720px; margin: 2rem auto; padding: 0 1rem; color: #1f2937; background: #f9fafb; }
    .card { background: #fff; border: 1px solid #e5e7eb; border-radius: 12px; padding: 1.5rem; margin-bottom: 1rem; box-shadow: 0 1px 2px rgba(0,0,0,0.04); }
    h1 { margin-top: 0; font-size: 1.5rem; }
    .badge { display: inline-block; padding: 0.2rem 0.6rem; border-radius: 999px; font-size: 0.85rem; background: #e0f2fe; color: #0369a1; margin-right: 0.4rem; }
    .badge.ok { background: #dcfce7; color: #166534; }
    .qr { text-align: center; }
    .qr img { border: 1px solid #e5e7eb; border-radius: 8px; padding: 8px; background: #fff; }
    table { width: 100%; border-collapse: collapse; font-size: 0.9rem; }
    th, td { text-align: left; padding: 0.5rem; border-bottom: 1px solid #f3f4f6; }
    code { background: #f3f4f6; padding: 0.15rem 0.35rem; border-radius: 4px; }
  </style>
</head>
<body>
  <div class="card">
    <h1>{{.BotName}}</h1>
    <p>Relay: <code>{{.RelayURL}}</code> &middot; Gekoppelte Kontakte: <strong>{{.PeerCount}}</strong> &middot; Uptime: {{.Uptime}}</p>
    <p>Aktive Ziele:
      {{range .ActiveTargets}}<span class="badge ok">{{.}}</span>{{end}}
    </p>
  </div>
  {{if .PairingActive}}
  <div class="card qr">
    <h2>Mit Adlos Messenger koppeln</h2>
    <p>QR-Code in der Adlos-App scannen:</p>
    <img src="/qr.png" alt="Adlos Pairing QR Code" width="280" height="280">
    <p><small>Bot-ID: <code>{{.BotID}}</code></small></p>
  </div>
  {{end}}
  <div class="card">
    <h2>Letzte Drops</h2>
    {{if .RecentDrops}}
    <table>
      <thead><tr><th>Zeit</th><th>Ziel</th><th>Inhalt</th><th>Status</th></tr></thead>
      <tbody>
        {{range .RecentDrops}}
        <tr><td>{{.Timestamp.Format "02.01. 15:04"}}</td><td><code>{{.Target}}</code></td><td>{{.Summary}}</td><td>{{.Status}}</td></tr>
        {{end}}
      </tbody>
    </table>
    {{else}}
    <p>Noch keine Drops verarbeitet.</p>
    {{end}}
  </div>
</body>
</html>
`))
