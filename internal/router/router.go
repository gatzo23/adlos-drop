package router

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gatzo23/adlos-drop/internal/config"
)

// Decision holds the parsed routing result for an incoming drop.
type Decision struct {
	Targets     []string // Target names to deliver to (e.g. ["paperless"])
	CleanText   string   // Text with routing hashtags removed
	Tags        []string // Non-routing hashtags (without leading '#')
	Explicit    bool     // True if targets were selected via #paperless/#obsidian/#folder
	Command     string   // Non-empty if message is a slash command (e.g. "/help")
	CommandArgs string
}

var targetAliases = map[string]string{
	"paperless": "paperless",
	"pl":        "paperless",
	"nextcloud": "nextcloud",
	"nc":        "nextcloud",
	"cloud":     "nextcloud",
	"obsidian":  "obsidian",
	"obs":       "obsidian",
	"vault":     "obsidian",
	"folder":    "folder",
	"lokal":     "folder",
	"nas":       "folder",
	"drop":      "folder",
	"local":     "folder",
}

var documentExtensions = map[string]struct{}{
	".pdf":  {},
	".jpg":  {},
	".jpeg": {},
	".png":  {},
	".webp": {},
	".heic": {},
	".heif": {},
	".tif":  {},
	".tiff": {},
}

// Router resolves chat commands, explicit #target prefixes, and smart auto-routing rules.
type Router struct {
	cfg     config.RoutingConfig
	enabled map[string]bool
}

// New creates a Router configured with routing rules and currently enabled target backends.
func New(cfg config.RoutingConfig, enabledTargets map[string]bool) *Router {
	en := make(map[string]bool, len(enabledTargets))
	for k, v := range enabledTargets {
		en[strings.ToLower(k)] = v
	}
	return &Router{
		cfg:     cfg,
		enabled: en,
	}
}

// Route inspects the decrypted text, optional filename, and optional user default target
// and determines either a chat command or one or more destination targets.
func (r *Router) Route(text, filename, userDefaultTarget string) (Decision, error) {
	trimmed := strings.TrimSpace(text)

	// Check for slash commands (only when no file attachment is present).
	if filename == "" && strings.HasPrefix(trimmed, "/") {
		fields := strings.Fields(trimmed)
		if len(fields) > 0 {
			cmd := strings.ToLower(fields[0])
			args := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
			return Decision{
				Command:     cmd,
				CommandArgs: args,
			}, nil
		}
	}

	explicitTargets, tags, cleanText := parseTokens(trimmed)
	dec := Decision{
		CleanText: cleanText,
		Tags:      tags,
	}

	// 1. Explicit target tags (#paperless, #obsidian, #folder) always take precedence.
	if len(explicitTargets) > 0 {
		dec.Explicit = true
		for _, t := range explicitTargets {
			if !r.enabled[t] {
				return dec, fmt.Errorf("Ziel %q ist in config.yaml nicht aktiviert", t)
			}
		}
		dec.Targets = explicitTargets
		return dec, nil
	}

	// 2. Custom routing rules from config.yaml.
	if ruleTarget := r.matchCustomRules(filename, tags); ruleTarget != "" && r.enabled[ruleTarget] {
		dec.Targets = []string{ruleTarget}
		return dec, nil
	}

	// 3. Per-user default target (if set and enabled).
	if ut := normalizeTarget(userDefaultTarget); ut != "" && r.enabled[ut] {
		dec.Targets = []string{ut}
		return dec, nil
	}

	// 4. Smart auto-routing by content type.
	preferred := r.smartPreferredTarget(filename)
	if chosen := r.pickFirstEnabled(preferred, normalizeTarget(r.cfg.DefaultTarget), "folder", "nextcloud", "obsidian", "paperless"); chosen != "" {
		dec.Targets = []string{chosen}
		return dec, nil
	}

	return dec, fmt.Errorf("kein aktives Ziel-Backend verfügbar")
}

func (r *Router) matchCustomRules(filename string, tags []string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	tagSet := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		tagSet[strings.ToLower(t)] = struct{}{}
	}
	for _, rule := range r.cfg.Rules {
		target := normalizeTarget(rule.Target)
		if target == "" {
			continue
		}
		if rule.Tag != "" {
			if _, ok := tagSet[strings.ToLower(strings.TrimPrefix(rule.Tag, "#"))]; ok {
				return target
			}
		}
		if ext != "" && len(rule.Extensions) > 0 {
			for _, rext := range rule.Extensions {
				rext = strings.ToLower(strings.TrimSpace(rext))
				if !strings.HasPrefix(rext, ".") {
					rext = "." + rext
				}
				if ext == rext {
					return target
				}
			}
		}
	}
	return ""
}

func (r *Router) smartPreferredTarget(filename string) string {
	if strings.TrimSpace(filename) == "" {
		return normalizeTarget(r.cfg.TextTarget)
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if _, isDoc := documentExtensions[ext]; isDoc {
		return normalizeTarget(r.cfg.DocumentsTarget)
	}
	return normalizeTarget(r.cfg.MediaTarget)
}

func (r *Router) pickFirstEnabled(candidates ...string) string {
	for _, c := range candidates {
		if c != "" && r.enabled[c] {
			return c
		}
	}
	return ""
}

func normalizeTarget(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if canon, ok := targetAliases[lower]; ok {
		return canon
	}
	return lower
}

// parseTokens separates explicit target hashtags (#paperless, #obsidian, #folder),
// normal content hashtags (#steuer), and clean remaining text.
func parseTokens(input string) (targets []string, tags []string, cleanText string) {
	if input == "" {
		return nil, nil, ""
	}
	targetSeen := make(map[string]struct{})
	tagSeen := make(map[string]struct{})
	var kept []string

	for _, tok := range strings.Fields(input) {
		if strings.HasPrefix(tok, "#") && len(tok) > 1 {
			rawTag := strings.TrimRight(tok[1:], ",.;:!?")
			lower := strings.ToLower(rawTag)
			if canon, isTarget := targetAliases[lower]; isTarget {
				if _, ok := targetSeen[canon]; !ok {
					targetSeen[canon] = struct{}{}
					targets = append(targets, canon)
				}
				continue
			}
			if rawTag != "" {
				if _, ok := tagSeen[lower]; !ok {
					tagSeen[lower] = struct{}{}
					tags = append(tags, rawTag)
				}
				continue
			}
		}
		kept = append(kept, tok)
	}
	return targets, tags, strings.Join(kept, " ")
}
