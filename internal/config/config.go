package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gatzo23/adlos-drop/internal/protocol"
	"gopkg.in/yaml.v3"
)

// Config holds the full adlos-drop configuration.
type Config struct {
	Server    ServerConfig          `yaml:"server"`
	StatePath string                `yaml:"state_path,omitempty"`
	WebUI     WebUIConfig           `yaml:"web_ui"`
	Security  SecurityConfig        `yaml:"security"`
	Routing   RoutingConfig         `yaml:"routing"`
	Targets   TargetsConfig         `yaml:"targets"`
	Users     map[string]UserConfig `yaml:"users,omitempty"`
}

// ServerConfig configures the Adlos PocketBase relay connection.
type ServerConfig struct {
	URL          string `yaml:"url,omitempty"`
	BotName      string `yaml:"bot_name"`
	PollInterval string `yaml:"poll_interval"`
}

// EffectiveRelayURL returns the custom relay URL if configured, otherwise the built-in default relay.
func (c *Config) EffectiveRelayURL() string {
	if protocol.IsDefaultRelay(c.Server.URL) {
		return strings.TrimRight(strings.TrimSpace(protocol.DefaultRelayURL), "/")
	}
	return strings.TrimRight(strings.TrimSpace(c.Server.URL), "/")
}

// WebUIConfig configures the optional local HTTP status and QR pairing page.
type WebUIConfig struct {
	Enabled bool   `yaml:"enabled"`
	Listen  string `yaml:"listen"`
}

// SecurityConfig controls pairing and sender access.
type SecurityConfig struct {
	// AllowInitialPairing allows automatic pairing during `run` only if no peer is paired yet.
	// Once at least one peer is paired, new pairings require `adlos-drop pair`.
	AllowInitialPairing bool     `yaml:"allow_initial_pairing"`
	AllowedSenders      []string `yaml:"allowed_senders,omitempty"`
}

// UserConfig allows optional per-user overrides for multi-user/family setups.
type UserConfig struct {
	Folder        string   `yaml:"folder,omitempty"`
	DefaultTarget string   `yaml:"default_target,omitempty"`
	DefaultTags   []string `yaml:"default_tags,omitempty"`
}

// RoutingConfig defines automatic smart-routing and custom rules.
type RoutingConfig struct {
	DocumentsTarget string        `yaml:"documents_target"`
	TextTarget      string        `yaml:"text_target"`
	MediaTarget     string        `yaml:"media_target"`
	DefaultTarget   string        `yaml:"default_target"`
	Rules           []RoutingRule `yaml:"rules,omitempty"`
}

// RoutingRule maps matching extensions or tags to a specific target.
type RoutingRule struct {
	Extensions []string `yaml:"extensions,omitempty"`
	Tag        string   `yaml:"tag,omitempty"`
	Target     string   `yaml:"target"`
}

// TargetsConfig holds configuration for all pluggable target backends.
type TargetsConfig struct {
	Paperless PaperlessConfig `yaml:"paperless"`
	Nextcloud NextcloudConfig `yaml:"nextcloud"`
	Folder    FolderConfig    `yaml:"folder"`
	Obsidian  ObsidianConfig  `yaml:"obsidian"`
}

// NextcloudConfig configures the Nextcloud WebDAV backend.
type NextcloudConfig struct {
	Enabled          bool   `yaml:"enabled"`
	URL              string `yaml:"url"`
	Username         string `yaml:"username"`
	AppPassword      string `yaml:"app_password"`
	Folder           string `yaml:"folder"`
	OrganizeByMonth  bool   `yaml:"organize_by_month"`
	SaveTextAsFile   bool   `yaml:"save_text_as_file"`
	TextExtension    string `yaml:"text_extension"`
	PerUserSubfolder bool   `yaml:"per_user_subfolder"`
	Timeout          string `yaml:"timeout,omitempty"`
}

// PaperlessConfig configures the Paperless-ngx backend.
type PaperlessConfig struct {
	Enabled         bool           `yaml:"enabled"`
	URL             string         `yaml:"url"`
	APIToken        string         `yaml:"api_token"`
	DefaultTags     []string       `yaml:"default_tags,omitempty"`
	TagMap          map[string]int `yaml:"tag_map,omitempty"`
	ResolveTags     bool           `yaml:"resolve_tags"`
	CorrespondentID int            `yaml:"correspondent_id,omitempty"`
	DocumentTypeID  int            `yaml:"document_type_id,omitempty"`
	Timeout         string         `yaml:"timeout,omitempty"`
}

// FolderConfig configures the local folder / NAS-Drop backend.
type FolderConfig struct {
	Enabled          bool   `yaml:"enabled"`
	Path             string `yaml:"path"`
	OrganizeByMonth  bool   `yaml:"organize_by_month"`
	SaveTextAsFile   bool   `yaml:"save_text_as_file"`
	TextExtension    string `yaml:"text_extension"`
	PerUserSubfolder bool   `yaml:"per_user_subfolder"`
}

// ObsidianConfig configures the Obsidian / Markdown-Vault backend.
type ObsidianConfig struct {
	Enabled           bool   `yaml:"enabled"`
	VaultPath         string `yaml:"vault_path"`
	Mode              string `yaml:"mode"` // "daily" or "inbox"
	DailyFolder       string `yaml:"daily_folder"`
	InboxFile         string `yaml:"inbox_file"`
	AttachmentsFolder string `yaml:"attachments_folder"`
	DateFormat        string `yaml:"date_format"`
	TimeFormat        string `yaml:"time_format"`
	PerUserSubfolder  bool   `yaml:"per_user_subfolder"`
}

// DefaultConfigDir returns the OS-specific configuration directory for adlos-drop.
//   - Linux:   $XDG_CONFIG_HOME/adlos-drop or ~/.config/adlos-drop
//   - macOS:   ~/Library/Application Support/adlos-drop
//   - Windows: %AppData%\adlos-drop
func DefaultConfigDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "adlos-drop")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "adlos-drop")
	}
	return "."
}

// DefaultConfigPath returns the default path for config.yaml.
func DefaultConfigPath() string {
	return filepath.Join(DefaultConfigDir(), "config.yaml")
}

// DefaultStatePath returns the default path for state.json.
func DefaultStatePath() string {
	return filepath.Join(DefaultConfigDir(), "state.json")
}

// Default returns a Config populated with safe defaults.
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			URL:          "",
			BotName:      protocol.DefaultBotName,
			PollInterval: "3s",
		},
		WebUI: WebUIConfig{
			Enabled: true,
			Listen:  "127.0.0.1:8787",
		},
		Security: SecurityConfig{
			AllowInitialPairing: true,
		},
		Routing: RoutingConfig{
			DocumentsTarget: "paperless",
			TextTarget:      "obsidian",
			MediaTarget:     "folder",
			DefaultTarget:   "folder",
		},
		Targets: TargetsConfig{
			Paperless: PaperlessConfig{
				Enabled:     false,
				ResolveTags: true,
				Timeout:     "60s",
			},
			Nextcloud: NextcloudConfig{
				Enabled:         false,
				Folder:          "Adlos-Drop",
				OrganizeByMonth: true,
				SaveTextAsFile:  true,
				TextExtension:   ".txt",
				Timeout:         "60s",
			},
			Folder: FolderConfig{
				Enabled:         true,
				Path:            "./drops",
				OrganizeByMonth: true,
				SaveTextAsFile:  true,
				TextExtension:   ".txt",
			},
			Obsidian: ObsidianConfig{
				Enabled:           false,
				Mode:              "daily",
				DailyFolder:       "Daily",
				InboxFile:         "Inbox.md",
				AttachmentsFolder: "attachments",
				DateFormat:        "2006-01-02",
				TimeFormat:        "15:04",
			},
		},
	}
}

// Load reads and validates a YAML config file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	// Expand environment variables like ${PAPERLESS_TOKEN} for container/secret safety.
	expanded := os.ExpandEnv(string(raw))

	cfg := Default()
	if err := yaml.Unmarshal([]byte(expanded), cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.applyDefaults(filepath.Dir(path))
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults(configDir string) {
	if protocol.IsDefaultRelay(c.Server.URL) {
		c.Server.URL = ""
	} else {
		c.Server.URL = strings.TrimRight(strings.TrimSpace(c.Server.URL), "/")
	}
	if strings.TrimSpace(c.Server.BotName) == "" {
		c.Server.BotName = protocol.DefaultBotName
	}
	if strings.TrimSpace(c.Server.PollInterval) == "" {
		c.Server.PollInterval = "3s"
	}
	if strings.TrimSpace(c.StatePath) == "" {
		if configDir != "" && configDir != "." {
			c.StatePath = filepath.Join(configDir, "state.json")
		} else {
			c.StatePath = DefaultStatePath()
		}
	}
	if strings.TrimSpace(c.WebUI.Listen) == "" {
		c.WebUI.Listen = "127.0.0.1:8787"
	}
	if strings.TrimSpace(c.Routing.DocumentsTarget) == "" {
		c.Routing.DocumentsTarget = "paperless"
	}
	if strings.TrimSpace(c.Routing.TextTarget) == "" {
		c.Routing.TextTarget = "obsidian"
	}
	if strings.TrimSpace(c.Routing.MediaTarget) == "" {
		c.Routing.MediaTarget = "folder"
	}
	if strings.TrimSpace(c.Routing.DefaultTarget) == "" {
		c.Routing.DefaultTarget = "folder"
	}
	if strings.TrimSpace(c.Targets.Paperless.Timeout) == "" {
		c.Targets.Paperless.Timeout = "60s"
	}
	if strings.TrimSpace(c.Targets.Nextcloud.Folder) == "" {
		c.Targets.Nextcloud.Folder = "Adlos-Drop"
	}
	if strings.TrimSpace(c.Targets.Nextcloud.TextExtension) == "" {
		c.Targets.Nextcloud.TextExtension = ".txt"
	}
	if strings.TrimSpace(c.Targets.Nextcloud.Timeout) == "" {
		c.Targets.Nextcloud.Timeout = "60s"
	}
	if strings.TrimSpace(c.Targets.Folder.TextExtension) == "" {
		c.Targets.Folder.TextExtension = ".txt"
	}
	if strings.TrimSpace(c.Targets.Obsidian.Mode) == "" {
		c.Targets.Obsidian.Mode = "daily"
	}
	if strings.TrimSpace(c.Targets.Obsidian.InboxFile) == "" {
		c.Targets.Obsidian.InboxFile = "Inbox.md"
	}
	if strings.TrimSpace(c.Targets.Obsidian.AttachmentsFolder) == "" {
		c.Targets.Obsidian.AttachmentsFolder = "attachments"
	}
	if strings.TrimSpace(c.Targets.Obsidian.DateFormat) == "" {
		c.Targets.Obsidian.DateFormat = "2006-01-02"
	}
	if strings.TrimSpace(c.Targets.Obsidian.TimeFormat) == "" {
		c.Targets.Obsidian.TimeFormat = "15:04"
	}
}

// PollDuration returns the parsed poll interval.
func (c *Config) PollDuration() time.Duration {
	d, err := time.ParseDuration(c.Server.PollInterval)
	if err != nil || d < 500*time.Millisecond {
		return 3 * time.Second
	}
	return d
}

// Validate checks for invalid configuration values.
func (c *Config) Validate() error {
	if _, err := time.ParseDuration(c.Server.PollInterval); err != nil {
		return fmt.Errorf("invalid server.poll_interval %q: %w", c.Server.PollInterval, err)
	}
	if !c.Targets.Paperless.Enabled && !c.Targets.Nextcloud.Enabled && !c.Targets.Folder.Enabled && !c.Targets.Obsidian.Enabled {
		return errors.New("mindestens ein Ziel-Backend (paperless, nextcloud, folder oder obsidian) muss aktiviert sein")
	}
	if c.Targets.Paperless.Enabled {
		if strings.TrimSpace(c.Targets.Paperless.URL) == "" {
			return errors.New("targets.paperless.url ist erforderlich, wenn Paperless-ngx aktiviert ist")
		}
		if strings.TrimSpace(c.Targets.Paperless.APIToken) == "" {
			return errors.New("targets.paperless.api_token ist erforderlich, wenn Paperless-ngx aktiviert ist")
		}
	}
	if c.Targets.Nextcloud.Enabled {
		if strings.TrimSpace(c.Targets.Nextcloud.URL) == "" {
			return errors.New("targets.nextcloud.url ist erforderlich, wenn Nextcloud aktiviert ist")
		}
		if strings.TrimSpace(c.Targets.Nextcloud.Username) == "" {
			return errors.New("targets.nextcloud.username ist erforderlich, wenn Nextcloud aktiviert ist")
		}
		if strings.TrimSpace(c.Targets.Nextcloud.AppPassword) == "" {
			return errors.New("targets.nextcloud.app_password ist erforderlich, wenn Nextcloud aktiviert ist")
		}
	}
	if c.Targets.Folder.Enabled && strings.TrimSpace(c.Targets.Folder.Path) == "" {
		return errors.New("targets.folder.path ist erforderlich, wenn der lokale Ordner aktiviert ist")
	}
	if c.Targets.Obsidian.Enabled {
		if strings.TrimSpace(c.Targets.Obsidian.VaultPath) == "" {
			return errors.New("targets.obsidian.vault_path ist erforderlich, wenn Obsidian aktiviert ist")
		}
		mode := strings.ToLower(strings.TrimSpace(c.Targets.Obsidian.Mode))
		if mode != "daily" && mode != "inbox" {
			return fmt.Errorf("targets.obsidian.mode must be 'daily' or 'inbox', got %q", c.Targets.Obsidian.Mode)
		}
	}
	return nil
}

// Save validates and atomically writes cfg to path in YAML format (0600 permissions).
func Save(path string, cfg *Config) error {
	cfg.applyDefaults(filepath.Dir(path))
	if err := cfg.Validate(); err != nil {
		return err
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("commit config: %w", err)
	}
	return nil
}

// IsSenderAllowed checks whether senderID or senderName is permitted by the allowlist.
// An empty allowlist permits all paired senders (pairing itself is still gated by pairing mode).
func (c *Config) IsSenderAllowed(senderID, senderName string) bool {
	if len(c.Security.AllowedSenders) == 0 {
		return true
	}
	for _, allowed := range c.Security.AllowedSenders {
		a := strings.TrimSpace(allowed)
		if a == "" {
			continue
		}
		if strings.EqualFold(a, senderID) || (senderName != "" && strings.EqualFold(a, senderName)) {
			return true
		}
	}
	return false
}

// UserFor looks up optional per-user settings by senderID or senderName.
func (c *Config) UserFor(senderID, senderName string) (UserConfig, bool) {
	if len(c.Users) == 0 {
		return UserConfig{}, false
	}
	if u, ok := c.Users[senderID]; ok {
		return u, true
	}
	if senderName != "" {
		if u, ok := c.Users[senderName]; ok {
			return u, true
		}
	}
	return UserConfig{}, false
}

// WriteExample writes a documented example config.yaml to path.
func WriteExample(path string, overwrite bool) error {
	if !overwrite {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("config file already exists: %s (use --force to overwrite)", path)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	return os.WriteFile(path, []byte(ExampleYAML), 0o600)
}

// ExampleYAML is the default template written by `adlos-drop init`.
const ExampleYAML = `# adlos-drop Konfiguration
# Umgebungsvariablen wie ${PAPERLESS_API_TOKEN} werden automatisch aufgelöst.

server:
  # Leer lassen für das eingebaute Standard-Relay (optional eigene PocketBase-URL eintragen)
  url: ""
  bot_name: "Adlos Drop"
  poll_interval: "3s"

# Lokale Setup-, Upload- & QR-Pairing-Oberfläche (standardmäßig nur lokal gebunden)
web_ui:
  enabled: true
  listen: "127.0.0.1:8787"

security:
  # Erlaubt erstmaliges Koppeln im Daemon-Modus, solange noch kein Gerät gekoppelt ist.
  # Danach sind neue Kopplungen nur noch über 'adlos-drop pair' möglich.
  allow_initial_pairing: true
  # Optional: strikte Allowlist von Adlos Sender-IDs oder Benutzernamen
  # allowed_senders:
  #   - "alice"
  #   - "bob"

# Automatisches Smart-Routing (explizite Präfixe wie #paperless, #nextcloud, #obsidian, #folder/#lokal haben immer Vorrang)
routing:
  documents_target: "paperless" # PDFs & Dokument-Fotos (.pdf, .jpg, .png, .heic, ...)
  text_target: "obsidian"       # Reine Textnachrichten
  media_target: "folder"        # Sprachnotizen, Audio, sonstige Dateien
  default_target: "folder"      # Fallback, falls das Wunschziel deaktiviert ist
  # Optionale benutzerdefinierte Regeln:
  # rules:
  #   - extensions: [".mp3", ".m4a", ".ogg", ".opus", ".wav"]
  #     target: "folder"
  #   - tag: "beleg"
  #     target: "paperless"

targets:
  paperless:
    enabled: false
    url: "http://192.168.1.10:8000"
    api_token: "${PAPERLESS_API_TOKEN}"
    resolve_tags: true
    default_tags:
      - "adlos-drop"
    # Optional: direkte Zuordnung Tag-Name -> Paperless Tag-ID
    # tag_map:
    #   steuer: 4
    #   rechnung: 7
    timeout: "60s"

  nextcloud:
    enabled: false
    url: "https://cloud.beispiel.de"
    username: "benutzername"
    app_password: "${NEXTCLOUD_APP_PASSWORD}"
    folder: "Adlos-Drop"
    organize_by_month: true
    save_text_as_file: true
    text_extension: ".txt"
    per_user_subfolder: false
    timeout: "60s"

  folder:
    enabled: true
    path: "./drops"
    organize_by_month: true     # Speichert unter YYYY-MM/YYYY-MM-DD_HHMMSS_<dateiname>
    save_text_as_file: true
    text_extension: ".txt"
    per_user_subfolder: false   # Bei Familien-Setup: eigener Unterordner je Absender

  obsidian:
    enabled: false
    vault_path: "/pfad/zum/Obsidian-Vault"
    mode: "daily"               # "daily" (YYYY-MM-DD.md) oder "inbox" (Inbox.md)
    daily_folder: "Daily"
    inbox_file: "Inbox.md"
    attachments_folder: "attachments"
    date_format: "2006-01-02"
    time_format: "15:04"
    per_user_subfolder: false

# Optionale Mehrbenutzer-Regeln (Schlüssel = Adlos Sender-ID oder Sender-Name)
# users:
#   alice:
#     folder: "alice"
#     default_tags: ["alice"]
#   bob:
#     folder: "bob"
#     default_target: "folder"
`
