package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const (
	appDirName         = "reelvault"
	configFileName     = "config.json"
	loginFileName      = "login.dat"
	maxRecentTargets   = 12
	defaultOutputDir   = "reelvault-archives"
	defaultMaxWorkers  = 4
	defaultDelaySecond = 1.5
	defaultMode        = "balanced"

	// currentConfigVersion is raised when a saved default turns out to be wrong for existing users
	// and has to be corrected once. See migrate.
	currentConfigVersion = 2
)

// OldLoginFileName is where releases up to 1.2 kept the login, as readable text.
const OldLoginFileName = "cookies.txt"

// Config stores persistent user preferences for ReelVault.
// Never store raw cookie values or session tokens here — only CookiesFile path.
type Config struct {
	Version       int    `json:"version,omitempty"`
	DefaultOutput string `json:"default_output"`
	CookiesFile   string `json:"cookies_file,omitempty"`
	// SignedOut means the user signed out on purpose, so a login file left in the config directory
	// must not be picked up again.
	SignedOut bool `json:"signed_out,omitempty"`
	// ForgetLogin means the user turned "remember" off: a login lasts for one session only.
	ForgetLogin   bool     `json:"forget_login,omitempty"`
	RecentTargets []string `json:"recent_targets,omitempty"`
	// Sections is what the user last chose to download. Empty means "use the defaults".
	Sections         []string `json:"sections,omitempty"`
	Watchlist        []string `json:"watchlist,omitempty"`
	Mode             string   `json:"mode,omitempty"`
	Layout           string   `json:"layout,omitempty"`
	ProxyURL         string   `json:"proxy_url,omitempty"`
	MaxWorkers       int      `json:"max_workers"`
	DelaySeconds     float64  `json:"delay_seconds"`
	NoZip            bool     `json:"no_zip"`
	WriteManifest    bool     `json:"write_manifest"`
	DedupeReels      bool     `json:"dedupe_reels"`
	HardlinkDedupe   bool     `json:"hardlink_dedupe,omitempty"`
	TLSFingerprint   bool     `json:"tls_fingerprint,omitempty"`
	ExtractAudio     bool     `json:"extract_audio,omitempty"`
	EmbedMetadata    bool     `json:"embed_metadata,omitempty"`
	Transcribe       bool     `json:"transcribe,omitempty"`
	UseYTDLPFallback bool     `json:"use_ytdlp_fallback,omitempty"`
	NoColor          bool     `json:"no_color"`
}

// Defaults returns a Config populated with sane default values.
func Defaults() Config {
	return Config{
		Version:        currentConfigVersion,
		DefaultOutput:  defaultOutputDir,
		NoZip:          true,
		Mode:           defaultMode,
		Layout:         "clean",
		MaxWorkers:     defaultMaxWorkers,
		DelaySeconds:   defaultDelaySecond,
		TLSFingerprint: true,
	}
}

// NormalizeMode validates a preset name and falls back to "balanced".
func NormalizeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "safe", "balanced", "fast":
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return defaultMode
	}
}

// ModePreset returns (workers, delaySeconds, maxRetries) for a named preset.
func ModePreset(mode string) (workers int, delay float64, retries int) {
	switch NormalizeMode(mode) {
	case "safe":
		return 2, 2.5, 3
	case "fast":
		return 8, 0.8, 2
	default:
		return 4, 1.5, 2
	}
}

// Dir returns the platform-specific ReelVault configuration directory.
func Dir() (string, error) {
	if runtime.GOOS == "windows" {
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			return filepath.Join(base, appDirName), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		return filepath.Join(home, "AppData", "Local", appDirName), nil
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, appDirName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", appDirName), nil
}

// CacheDir returns the platform-specific ReelVault cache directory.
func CacheDir() (string, error) {
	if runtime.GOOS == "windows" {
		dir, err := Dir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "cache"), nil
	}
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, appDirName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".cache", appDirName), nil
}

// Path returns the full path to the default platform configuration file.
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, configFileName), nil
}

// LoginPath is where every sign-in flow stores the login, next to config.json.
func LoginPath() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, loginFileName), nil
}

// Load reads the config from the default platform path, returning defaults if missing.
func Load() (Config, error) {
	p, err := Path()
	if err != nil {
		return Defaults(), err
	}
	return LoadFrom(p)
}

// LoadFrom reads a JSON Config from path, returning defaults if the file does not exist.
func LoadFrom(path string) (Config, error) {
	cfg := Defaults()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg.findLogin(path)
			return cfg, nil
		}
		return cfg, fmt.Errorf("read config %q: %w", path, err)
	}
	cfg.Version = 0 // files written before versions existed have no field to overwrite this
	if err := json.Unmarshal(data, &cfg); err != nil {
		cfg.Version = currentConfigVersion
		return cfg, fmt.Errorf("parse config %q: %w", path, err)
	}
	if cfg.Version < 2 && cfg.CookiesFile == "" && loginOlderThan(path) {
		// Older releases did not record a sign-out. A config saved after the login was stored, and
		// without its path, is the only trace of one.
		cfg.SignedOut = true
	}
	cfg.migrate()
	cfg.findLogin(path)
	if cfg.DefaultOutput == "" {
		cfg.DefaultOutput = defaultOutputDir
	}
	cfg.Mode = NormalizeMode(cfg.Mode)
	if cfg.MaxWorkers <= 0 {
		cfg.MaxWorkers = defaultMaxWorkers
	}
	if cfg.DelaySeconds < 0 {
		cfg.DelaySeconds = defaultDelaySecond
	}
	return cfg, nil
}

// findLogin points CookiesFile at the login stored next to the config file. Older releases could
// store a login without remembering where, and every later run was then silently signed out.
func (c *Config) findLogin(configPath string) {
	if c.CookiesFile != "" || c.SignedOut || c.ForgetLogin {
		return
	}
	for _, name := range []string{loginFileName, OldLoginFileName} {
		login := filepath.Join(filepath.Dir(configPath), name)
		if info, err := os.Stat(login); err == nil && info.Mode().IsRegular() {
			c.CookiesFile = login
			return
		}
	}
}

func loginOlderThan(configPath string) bool {
	login, err := os.Stat(filepath.Join(filepath.Dir(configPath), OldLoginFileName))
	if err != nil {
		return false
	}
	saved, err := os.Stat(configPath)
	return err == nil && login.ModTime().Before(saved.ModTime())
}

// RememberLogin records a login so that every later run uses it.
func (c *Config) RememberLogin(cookiesFile string) {
	c.CookiesFile = cookiesFile
	c.SignedOut = false
	c.ForgetLogin = false
}

// migrate corrects defaults that older releases wrote into config.json as if the user had chosen
// them. It runs once per file: the corrected version number is stored with the next save.
func (c *Config) migrate() {
	if c.Version < 2 {
		// The first release saved "no_zip": false for everyone, which still forces a full ZIP
		// rebuild on every run although folders have been the default since.
		c.NoZip = true
		// It also saved its short default list, which hides reposts, stories, highlights and tagged.
		if slices.Equal(c.Sections, []string{"posts", "reels", "profile"}) {
			c.Sections = nil
		}
	}
	if c.Version < currentConfigVersion {
		c.Version = currentConfigVersion
	}
}

// Save writes cfg to the default platform config path atomically.
func Save(cfg Config) error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	return SaveTo(filepath.Join(dir, configFileName), cfg)
}

// SaveTo writes cfg as JSON to path using an atomic temp-file rename with 0600 permissions.
func SaveTo(path string, cfg Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory %q: %w", dir, err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp config file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp config file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync temp config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp config file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("rename config file: %w", err)
	}
	return nil
}

// AddRecentTarget deduplicates target, moves it to the front of RecentTargets,
// and caps the list at 12 entries.
func (c *Config) AddRecentTarget(target string) {
	t := strings.TrimSpace(target)
	if t == "" {
		return
	}
	next := make([]string, 0, len(c.RecentTargets)+1)
	next = append(next, t)
	for _, existing := range c.RecentTargets {
		if strings.EqualFold(existing, t) {
			continue
		}
		next = append(next, existing)
		if len(next) >= maxRecentTargets {
			break
		}
	}
	c.RecentTargets = next
}

func normalizeWatchKey(s string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "@"))
}

// AddWatchTarget adds a profile handle/URL to Watchlist (case-insensitive, @-normalized dedupe).
func (c *Config) AddWatchTarget(target string) bool {
	t := strings.TrimSpace(target)
	key := normalizeWatchKey(t)
	if key == "" {
		return false
	}
	for _, existing := range c.Watchlist {
		if normalizeWatchKey(existing) == key {
			return false
		}
	}
	c.Watchlist = append(c.Watchlist, t)
	return true
}

// RemoveWatchTarget removes a profile handle/URL from Watchlist. Returns true if removed.
func (c *Config) RemoveWatchTarget(target string) bool {
	key := normalizeWatchKey(target)
	out := make([]string, 0, len(c.Watchlist))
	removed := false
	for _, existing := range c.Watchlist {
		if normalizeWatchKey(existing) == key {
			removed = true
			continue
		}
		out = append(out, existing)
	}
	c.Watchlist = out
	return removed
}
