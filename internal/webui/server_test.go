package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gatzo23/adlos-drop/internal/config"
	"github.com/gatzo23/adlos-drop/internal/protocol"
	"github.com/gatzo23/adlos-drop/internal/target"
)

type fakeController struct {
	cfg             *config.Config
	savedCfg        *config.Config
	testedTarget    string
	deliveredTarget []string
	deliveredItem   target.DropItem
}

func (f *fakeController) QRPayload() protocol.QRPayload {
	return protocol.NewQRPayload("drop_test", "Adlos Drop", f.cfg.EffectiveRelayURL(), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
}

func (f *fakeController) StatusSnapshot() StatusSnapshot {
	return StatusSnapshot{
		BotName:       "Adlos Drop",
		BotID:         "drop_test",
		RelayURL:      protocol.DisplayRelayURL(f.cfg.EffectiveRelayURL()),
		PairingActive: true,
		ActiveTargets: []string{"folder", "nextcloud"},
	}
}

func (f *fakeController) Config() *config.Config {
	cp := *f.cfg
	return &cp
}

func (f *fakeController) SaveConfig(cfg *config.Config) error {
	f.savedCfg = cfg
	f.cfg = cfg
	return nil
}

func (f *fakeController) TestTarget(_ context.Context, name string, _ config.TargetsConfig) error {
	f.testedTarget = name
	return nil
}

func (f *fakeController) DeliverDirect(_ context.Context, targetNames []string, item target.DropItem) ([]target.Result, error) {
	f.deliveredTarget = targetNames
	f.deliveredItem = item
	out := make([]target.Result, 0, len(targetNames))
	for _, n := range targetNames {
		out = append(out, target.Result{Target: n, Message: "✅ " + n})
	}
	return out, nil
}

func (f *fakeController) EnablePairing(_ time.Duration) {}

func TestWebUIConfigSecretMaskingAndUpload(t *testing.T) {
	cfg := config.Default()
	cfg.AI.Provider = "openai"
	cfg.AI.APIKey = "sk-super-secret-ai-key"
	cfg.Targets.Nextcloud.Enabled = true
	cfg.Targets.Nextcloud.URL = "https://cloud.example.com"
	cfg.Targets.Nextcloud.Username = "alice"
	cfg.Targets.Nextcloud.AppPassword = "super-secret-password"

	ctrl := &fakeController{cfg: cfg}
	srv := New("127.0.0.1:0", ctrl)

	// 1. GET / serves Setup Wizard HTML
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Plattformen einrichten") {
		t.Fatalf("GET / unexpected: code=%d", rec.Code)
	}

	// 2. GET /api/config must NOT leak secrets or the default relay URL
	req = httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "super-secret-password") {
		t.Fatalf("GET /api/config leaked app_password!")
	}
	if strings.Contains(rec.Body.String(), "sk-super-secret-ai-key") {
		t.Fatalf("GET /api/config leaked ai.api_key!")
	}
	if !strings.Contains(rec.Body.String(), `"has_api_key":true`) {
		t.Fatalf("GET /api/config missing has_api_key flag: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "pb.adlos.de") {
		t.Fatalf("GET /api/config leaked default relay URL!")
	}
	if !strings.Contains(rec.Body.String(), `"has_app_password":true`) || !strings.Contains(rec.Body.String(), `"using_default":true`) {
		t.Fatalf("GET /api/config missing expected flags: %s", rec.Body.String())
	}

	// 2b. GET /api/status must show "Standard-Relay" and never leak default relay URL
	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "pb.adlos.de") || !strings.Contains(rec.Body.String(), `"Standard-Relay"`) {
		t.Fatalf("GET /api/status leaked relay URL or missing label: %s", rec.Body.String())
	}

	// 3. POST /api/config with blank password preserves existing secret
	body := `{"routing":{"documents_target":"paperless","text_target":"obsidian","media_target":"folder","default_target":"folder"},"targets":{"folder":{"enabled":true,"path":"./drops","organize_by_month":true,"save_text_as_file":true},"nextcloud":{"enabled":true,"url":"https://cloud.example.com","username":"alice","app_password":"","folder":"Inbox","organize_by_month":true},"paperless":{"enabled":false},"obsidian":{"enabled":false}}}`
	req = httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(body))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/config failed: %d %s", rec.Code, rec.Body.String())
	}
	if ctrl.savedCfg == nil || ctrl.savedCfg.Targets.Nextcloud.AppPassword != "super-secret-password" {
		t.Fatalf("POST /api/config should preserve existing app_password when left blank")
	}
	if ctrl.savedCfg.Targets.Nextcloud.Folder != "Inbox" {
		t.Fatalf("expected updated folder Inbox, got %q", ctrl.savedCfg.Targets.Nextcloud.Folder)
	}

	// 4. POST /api/test-target
	req = httptest.NewRequest(http.MethodPost, "/api/test-target", strings.NewReader(`{"target":"nextcloud","targets":{"nextcloud":{"url":"https://cloud.example.com","username":"alice"}}}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || ctrl.testedTarget != "nextcloud" {
		t.Fatalf("POST /api/test-target unexpected: code=%d target=%q", rec.Code, ctrl.testedTarget)
	}

	// 5. POST /api/upload to multiple targets
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("targets", "folder")
	_ = mw.WriteField("targets", "nextcloud")
	_ = mw.WriteField("title", "Vertrag")
	_ = mw.WriteField("tags", "steuer, wichtig")
	fw, _ := mw.CreateFormFile("file", "vertrag.pdf")
	_, _ = fw.Write([]byte("PDFDATA"))
	_ = mw.Close()

	req = httptest.NewRequest(http.MethodPost, "/api/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/upload failed: %d %s", rec.Code, rec.Body.String())
	}
	var uploadResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &uploadResp)
	if uploadResp["ok"] != true || len(ctrl.deliveredTarget) != 2 || ctrl.deliveredItem.Filename != "vertrag.pdf" {
		t.Fatalf("unexpected upload outcome: resp=%v targets=%v file=%q", uploadResp, ctrl.deliveredTarget, ctrl.deliveredItem.Filename)
	}
}
