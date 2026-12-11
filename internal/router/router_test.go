package router

import (
	"reflect"
	"testing"

	"github.com/gatzo23/adlos-drop/internal/config"
)

func TestSmartRouting(t *testing.T) {
	cfg := config.RoutingConfig{
		DocumentsTarget: "paperless",
		TextTarget:      "obsidian",
		MediaTarget:     "folder",
		DefaultTarget:   "folder",
	}
	r := New(cfg, map[string]bool{
		"paperless": true,
		"obsidian":  true,
		"folder":    true,
	})

	// PDF -> paperless
	dec, err := r.Route("#steuer Rechnung Handwerker", "rechnung.pdf", "")
	if err != nil {
		t.Fatalf("route pdf: %v", err)
	}
	if !reflect.DeepEqual(dec.Targets, []string{"paperless"}) {
		t.Errorf("pdf targets = %v, want [paperless]", dec.Targets)
	}
	if dec.CleanText != "Rechnung Handwerker" {
		t.Errorf("clean text = %q, want %q", dec.CleanText, "Rechnung Handwerker")
	}
	if !reflect.DeepEqual(dec.Tags, []string{"steuer"}) {
		t.Errorf("tags = %v, want [steuer]", dec.Tags)
	}

	// Text-only -> obsidian
	dec, err = r.Route("Einkaufsliste: Milch, Brot #privat", "", "")
	if err != nil {
		t.Fatalf("route text: %v", err)
	}
	if !reflect.DeepEqual(dec.Targets, []string{"obsidian"}) {
		t.Errorf("text targets = %v, want [obsidian]", dec.Targets)
	}

	// Voice note -> folder
	dec, err = r.Route("", "sprachnotiz.ogg", "")
	if err != nil {
		t.Fatalf("route audio: %v", err)
	}
	if !reflect.DeepEqual(dec.Targets, []string{"folder"}) {
		t.Errorf("audio targets = %v, want [folder]", dec.Targets)
	}
}

func TestExplicitAndMultiTargetRouting(t *testing.T) {
	cfg := config.RoutingConfig{
		DocumentsTarget: "paperless",
		TextTarget:      "obsidian",
		MediaTarget:     "folder",
		DefaultTarget:   "folder",
	}
	r := New(cfg, map[string]bool{
		"paperless": true,
		"obsidian":  false,
		"folder":    true,
	})

	// Explicit multi-target
	dec, err := r.Route("#paperless #folder #beleg Quittung", "beleg.jpg", "")
	if err != nil {
		t.Fatalf("route multi: %v", err)
	}
	if !dec.Explicit || !reflect.DeepEqual(dec.Targets, []string{"paperless", "folder"}) {
		t.Errorf("multi targets = %v (explicit=%v), want [paperless folder]", dec.Targets, dec.Explicit)
	}
	if dec.CleanText != "Quittung" || !reflect.DeepEqual(dec.Tags, []string{"beleg"}) {
		t.Errorf("got text=%q tags=%v", dec.CleanText, dec.Tags)
	}

	// Disabled explicit target must return an error
	if _, err := r.Route("#obsidian Hallo", "", ""); err == nil {
		t.Fatalf("expected error when explicit target is disabled")
	}

	// Smart-route text falls back to folder when obsidian is disabled
	dec, err = r.Route("Nur Text", "", "")
	if err != nil {
		t.Fatalf("route fallback: %v", err)
	}
	if !reflect.DeepEqual(dec.Targets, []string{"folder"}) {
		t.Errorf("fallback targets = %v, want [folder]", dec.Targets)
	}
}

func TestCustomRulesAndCommands(t *testing.T) {
	cfg := config.RoutingConfig{
		DocumentsTarget: "paperless",
		TextTarget:      "obsidian",
		MediaTarget:     "folder",
		DefaultTarget:   "folder",
		Rules: []config.RoutingRule{
			{Tag: "notiz", Target: "obsidian"},
			{Extensions: []string{".zip"}, Target: "folder"},
		},
	}
	r := New(cfg, map[string]bool{
		"paperless": true,
		"obsidian":  true,
		"folder":    true,
	})

	// Custom tag rule overrides photo -> paperless
	dec, err := r.Route("#notiz Whiteboard Foto", "board.jpg", "")
	if err != nil {
		t.Fatalf("route custom tag: %v", err)
	}
	if !reflect.DeepEqual(dec.Targets, []string{"obsidian"}) {
		t.Errorf("custom rule targets = %v, want [obsidian]", dec.Targets)
	}

	// Slash command
	dec, err = r.Route("/status", "", "")
	if err != nil {
		t.Fatalf("route command: %v", err)
	}
	if dec.Command != "/status" {
		t.Errorf("command = %q, want /status", dec.Command)
	}
}

func TestNextcloudAndLokalAliases(t *testing.T) {
	cfg := config.RoutingConfig{
		DocumentsTarget: "paperless",
		TextTarget:      "obsidian",
		MediaTarget:     "folder",
		DefaultTarget:   "folder",
	}
	r := New(cfg, map[string]bool{
		"paperless": true,
		"nextcloud": true,
		"folder":    true,
	})

	dec, err := r.Route("#nextcloud #lokal Vertrag", "vertrag.pdf", "")
	if err != nil {
		t.Fatalf("route nextcloud+lokal: %v", err)
	}
	if !reflect.DeepEqual(dec.Targets, []string{"nextcloud", "folder"}) {
		t.Errorf("targets = %v, want [nextcloud folder]", dec.Targets)
	}
}
