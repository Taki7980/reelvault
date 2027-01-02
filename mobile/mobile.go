// Package mobile exposes a flat gomobile-compatible API over ReelVault's pure-Go engine.
// All complex payloads cross the JNI/ObjC boundary as JSON strings to keep bindings thin
// and avoid gomobile type-conversion overhead.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

// ProgressListener receives progress JSON snapshots from Lookup and Sync calls.
type ProgressListener interface {
	OnProgress(eventJSON string)
}

// Engine holds reusable session state and active job cancellation for the mobile host.
// dataDir must be app-private persistent storage (e.g. Android filesDir, not cacheDir).
// Cookie contents are held only in memory or in the app-supplied encrypted store.
type Engine struct {
	mu       sync.Mutex
	cancelFn context.CancelFunc
	runSeq   uint64
	dataDir  string
}

// NewEngine creates a mobile engine backed by dataDir for internal state and FTS5 indexes.
func NewEngine(dataDir string) *Engine {
	cleanDir := strings.TrimSpace(dataDir)
	if cleanDir != "" && runtime.GOOS == "android" {
		applyMobileEnv(cleanDir)
	}
	return &Engine{dataDir: cleanDir}
}

// applyMobileEnv points Go's cache/config/temp lookups at app-private persistent storage.
// Android app sandboxes do not define $HOME, $XDG_*_HOME, or a writable $TMPDIR.
func applyMobileEnv(cleanDir string) {
	cacheDir := filepath.Join(cleanDir, "cache")
	configDir := filepath.Join(cleanDir, "config")
	tmpDir := filepath.Join(cleanDir, "tmp")
	for _, d := range []string{cleanDir, cacheDir, configDir, tmpDir} {
		_ = os.MkdirAll(d, 0o700)
	}
	setEnvIfEmpty("HOME", cleanDir)
	setEnvIfEmpty("XDG_CACHE_HOME", cacheDir)
	setEnvIfEmpty("XDG_CONFIG_HOME", configDir)
	setEnvIfEmpty("TMPDIR", tmpDir)
}

func setEnvIfEmpty(key, val string) {
	if strings.TrimSpace(os.Getenv(key)) == "" {
		_ = os.Setenv(key, val)
	}
}

// Cancel stops any running lookup or sync operation cleanly.
func (e *Engine) Cancel() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancelFn != nil {
		e.cancelFn()
		e.cancelFn = nil
	}
}

func (e *Engine) beginContext() (context.Context, func()) {
	e.mu.Lock()
	if e.cancelFn != nil {
		e.cancelFn()
	}
	e.runSeq++
	seq := e.runSeq
	ctx, cancel := context.WithCancel(context.Background())
	e.cancelFn = cancel
	e.mu.Unlock()
	return ctx, func() {
		e.mu.Lock()
		if e.runSeq == seq {
			e.cancelFn = nil
		}
		e.mu.Unlock()
		cancel()
	}
}

type sinkAdapter struct {
	listener  ProgressListener
	mu        sync.Mutex
	lastEmit  time.Time
	lastPhase instagram.ProgressPhase
}

func (s *sinkAdapter) OnProgress(ev instagram.ProgressEvent) {
	if s.listener == nil {
		return
	}
	isTerminal := ev.Phase == instagram.PhaseDone ||
		ev.Phase == instagram.PhaseError ||
		ev.Phase == instagram.PhaseCancelled ||
		ev.Phase == instagram.PhaseIdle
	now := time.Now()
	s.mu.Lock()
	phaseChanged := s.lastEmit.IsZero() || ev.Phase != s.lastPhase
	// Throttle high-frequency byte/file updates to ~5 Hz, never dropping phase transitions.
	if !isTerminal && !phaseChanged && now.Sub(s.lastEmit) < 200*time.Millisecond {
		s.mu.Unlock()
		return
	}
	s.lastEmit = now
	s.lastPhase = ev.Phase
	s.mu.Unlock()

	donePct, remPct := ev.RemainingPercent()
	var waitUntilUnix int64
	if ev.Phase == instagram.PhaseWaiting && !ev.WaitUntil.IsZero() {
		waitUntilUnix = ev.WaitUntil.Unix()
	}
	payload := struct {
		Phase          string  `json:"phase"`
		Section        string  `json:"section"`
		SectionIndex   int     `json:"section_index"`
		SectionTotal   int     `json:"section_total"`
		DoneItems      int64   `json:"done_items"`
		TotalItems     int64   `json:"total_items"`
		Downloaded     int64   `json:"downloaded"`
		Skipped        int64   `json:"skipped"`
		Failed         int64   `json:"failed"`
		Pending        int64   `json:"pending"`
		CurrentFile    string  `json:"current_file"`
		FileDoneBytes  int64   `json:"file_done_bytes"`
		FileTotalBytes int64   `json:"file_total_bytes"`
		TotalBytes     int64   `json:"total_bytes"`
		SpeedBPS       float64 `json:"speed_bps"`
		ETASeconds     float64 `json:"eta_seconds"`
		ElapsedSeconds float64 `json:"elapsed_seconds"`
		DonePercent    float64 `json:"done_percent"`
		RemainPercent  float64 `json:"remain_percent"`
		WaitUntilUnix  int64   `json:"wait_until_unix"`
		Message        string  `json:"message"`
	}{
		Phase:          string(ev.Phase),
		Section:        ev.Section,
		SectionIndex:   ev.SectionIndex,
		SectionTotal:   ev.SectionTotal,
		DoneItems:      ev.DoneItems,
		TotalItems:     ev.TotalItems,
		Downloaded:     ev.Downloaded,
		Skipped:        ev.Skipped,
		Failed:         ev.Failed,
		Pending:        ev.Pending,
		CurrentFile:    ev.CurrentFile,
		FileDoneBytes:  ev.FileDoneBytes,
		FileTotalBytes: ev.FileTotalBytes,
		TotalBytes:     ev.TotalBytes,
		SpeedBPS:       ev.SpeedBPS,
		ETASeconds:     ev.ETA.Seconds(),
		ElapsedSeconds: ev.Elapsed.Seconds(),
		DonePercent:    donePct,
		RemainPercent:  remPct,
		WaitUntilUnix:  waitUntilUnix,
		Message:        ev.Message,
	}
	if b, err := json.Marshal(payload); err == nil {
		s.listener.OnProgress(string(b))
	}
}

const defaultRetryWait = 20 * time.Second

func newClient(cookiesNetscape, mode, proxyURL string) (*instagram.Client, bool, error) {
	workers, delay, retries := config.ModePreset(mode)
	_ = workers
	cleanProxy := strings.TrimSpace(proxyURL)
	if cleanProxy != "" {
		parsedProxy, err := url.Parse(cleanProxy)
		if err != nil || parsedProxy.Host == "" {
			return nil, false, fmt.Errorf("invalid proxy URL")
		}
		switch strings.ToLower(parsedProxy.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, false, fmt.Errorf("unsupported proxy scheme %q", parsedProxy.Scheme)
		}
	}
	var jar *cookies.Jar
	if strings.TrimSpace(cookiesNetscape) != "" {
		parsed, err := cookies.ParseNetscape(strings.NewReader(cookiesNetscape), "webview")
		if err != nil {
			return nil, false, fmt.Errorf("parse session cookies: %w", err)
		}
		if parsed.IsAuthenticated() {
			jar = parsed
		}
	}
	client := instagram.NewClient(instagram.ClientOptions{
		Cookies:           jar,
		DelaySeconds:      delay,
		MaxRetries:        retries,
		RetryWait:         defaultRetryWait,
		ProxyURL:          cleanProxy,
		UseTLSFingerprint: true,
	})
	return client, jar != nil, nil
}

// CheckSession parses Netscape-format cookies and returns safe session metadata JSON (no secret values).
func CheckSession(cookiesNetscape string) (string, error) {
	if strings.TrimSpace(cookiesNetscape) == "" {
		b, _ := json.Marshal(map[string]any{
			"authenticated": false,
			"has_session":   false,
			"cookie_count":  0,
		})
		return string(b), nil
	}
	jar, err := cookies.ParseNetscape(strings.NewReader(cookiesNetscape), "webview")
	if err != nil {
		return "", fmt.Errorf("invalid cookies: %w", err)
	}
	sum := jar.Summary(time.Now().UTC())
	out := map[string]any{
		"authenticated": jar.IsAuthenticated(),
		"has_session":   sum.HasSessionID,
		"cookie_count":  sum.CookieCount,
		"expired":       sum.Expired,
		"user_id":       jar.DSUserID(),
	}
	if !sum.ExpiresAt.IsZero() {
		out["expires_at"] = sum.ExpiresAt.Format(time.RFC3339)
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// VerifySession asks Instagram whether a login works. It returns JSON with "state" (ok, needs_action,
// signed_out, limited or unknown), "message" and "action_url", and never any cookie value.
func VerifySession(cookiesNetscape string) (string, error) {
	client, _, err := newClient(cookiesNetscape, "", "")
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := json.Marshal(client.CheckSession(ctx))
	return string(b), err
}

// SyncConfigJSON describes one mobile archive job.
type syncConfig struct {
	Target       string   `json:"target"`
	OutputDir    string   `json:"output_dir"`
	Sections     []string `json:"sections"`
	Format       string   `json:"format"` // "folder" or "zip"
	Layout       string   `json:"layout"` // "clean", "organized", or "flat"
	Mode         string   `json:"mode"`   // "safe", "balanced", or "fast"
	MaxCount     int      `json:"max_count"`
	Since        string   `json:"since"` // optional YYYY-MM-DD
	Until        string   `json:"until"` // optional YYYY-MM-DD
	ProxyURL     string   `json:"proxy_url"`
	OnlyVideos   bool     `json:"only_videos"`
	OnlyPhotos   bool     `json:"only_photos"`
	DedupeReels  bool     `json:"dedupe_reels"`
	AllowPrivate bool     `json:"allow_private"`
	FastUpdate   bool     `json:"fast_update"`
	NoGallery    bool     `json:"no_gallery"`
}

// Lookup fetches profile or media metadata for preview before downloading.
func (e *Engine) Lookup(rawTarget, cookiesNetscape, mode string, fullPreview bool, listener ProgressListener) (string, error) {
	t, err := target.ParseTarget(rawTarget)
	if err != nil {
		return "", err
	}
	client, _, err := newClient(cookiesNetscape, mode, "")
	if err != nil {
		return "", err
	}
	// Use an independent timeout context so previewing never cancels an active Sync job.
	ctx, cleanup := context.WithTimeout(context.Background(), 45*time.Second)
	defer cleanup()
	summary, err := client.LookupProfile(ctx, t, fullPreview, &sinkAdapter{listener: listener})
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(summary)
	return string(b), err
}

// Sync runs a full archive download using ReelVault's concurrent engine and returns SyncResult JSON.
func (e *Engine) Sync(configJSON, cookiesNetscape string, listener ProgressListener) (string, error) {
	var cfg syncConfig
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return "", fmt.Errorf("invalid sync config: %w", err)
	}
	t, err := target.ParseTarget(cfg.Target)
	if err != nil {
		return "", err
	}
	client, isAuth, err := newClient(cookiesNetscape, cfg.Mode, cfg.ProxyURL)
	if err != nil {
		return "", err
	}
	var sincePtr, untilPtr *time.Time
	if s := strings.TrimSpace(cfg.Since); s != "" {
		ts, pErr := time.Parse("2006-01-02", s)
		if pErr != nil {
			return "", fmt.Errorf("invalid since date %q (expected YYYY-MM-DD)", s)
		}
		sincePtr = &ts
	}
	if u := strings.TrimSpace(cfg.Until); u != "" {
		ts, pErr := time.Parse("2006-01-02", u)
		if pErr != nil {
			return "", fmt.Errorf("invalid until date %q (expected YYYY-MM-DD)", u)
		}
		end := ts.Add(24*time.Hour - time.Second)
		untilPtr = &end
	}
	if sincePtr != nil && untilPtr != nil && sincePtr.After(*untilPtr) {
		return "", fmt.Errorf("since date %s cannot be after until date %s", cfg.Since, cfg.Until)
	}
	workers, delay, retries := config.ModePreset(cfg.Mode)
	formatMode := strings.ToLower(strings.TrimSpace(cfg.Format))
	zipOnly := formatMode == "zip"
	layoutMode := strings.ToLower(strings.TrimSpace(cfg.Layout))
	if layoutMode == "" {
		layoutMode = "clean"
	}
	sections, err := parseSyncSections(cfg.Sections, isAuth)
	if err != nil {
		return "", err
	}

	opts := instagram.SyncOptions{
		OutputDir:       cfg.OutputDir,
		Sections:        sections,
		Since:           sincePtr,
		Until:           untilPtr,
		MaxCount:        cfg.MaxCount,
		OnlyVideos:      cfg.OnlyVideos,
		OnlyPhotos:      cfg.OnlyPhotos,
		DedupeReels:     cfg.DedupeReels,
		AllowPrivate:    cfg.AllowPrivate,
		FastUpdate:      cfg.FastUpdate,
		ZipOnly:         zipOnly,
		Flat:            layoutMode == "flat",
		Layout:          layoutMode,
		MaxWorkers:      workers,
		DelaySeconds:    delay,
		MaxRetries:      retries,
		RetryWait:       defaultRetryWait,
		NoGallery:       cfg.NoGallery,
		IsAuthenticated: isAuth,
	}

	ctx, cleanup := e.beginContext()
	defer cleanup()
	res, err := client.SyncTarget(ctx, t, opts, &sinkAdapter{listener: listener})
	if err != nil {
		if b, mErr := json.Marshal(res); mErr == nil && res.Username != "" {
			return string(b), err
		}
		return "", err
	}
	if e.dataDir != "" && res.ArchiveDir != "" && !zipOnly {
		_ = e.indexArchive(ctx, res.ArchiveDir, res.Username)
	}
	b, mErr := json.Marshal(res)
	if mErr != nil {
		return "", mErr
	}
	return string(b), nil
}

func (e *Engine) indexArchive(ctx context.Context, archiveDir, username string) error {
	if err := os.MkdirAll(e.dataDir, 0o700); err != nil {
		return err
	}
	dbPath := filepath.Join(e.dataDir, "vault.sqlite3")
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	_, err = st.RebuildFTSFromArchive(ctx, archiveDir, username)
	return err
}

// VaultProfile summarizes one archived folder on disk for the Vault browser.
type VaultProfile struct {
	Username   string `json:"username"`
	Path       string `json:"path"`
	MediaCount int    `json:"media_count"`
	SizeBytes  int64  `json:"size_bytes"`
	AvatarPath string `json:"avatar_path,omitempty"`
	IsZip      bool   `json:"is_zip"`
}

// ListVault scans outputDir for ReelVault archives (folders and .zip files) and returns JSON.
func ListVault(outputDir string) (string, error) {
	if strings.TrimSpace(outputDir) == "" {
		return "[]", nil
	}
	var profiles []VaultProfile
	folders, err := layout.FindArchiveFolders(outputDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, dir := range folders {
		name := filepath.Base(dir)
		count, size := scanArchiveStats(dir)
		profiles = append(profiles, VaultProfile{
			Username:   name,
			Path:       dir,
			MediaCount: count,
			SizeBytes:  size,
			AvatarPath: findAvatarPath(dir),
		})
	}
	entries, err := os.ReadDir(outputDir)
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".zip") {
				continue
			}
			full := filepath.Join(outputDir, entry.Name())
			info, statErr := entry.Info()
			if statErr != nil {
				continue
			}
			profiles = append(profiles, VaultProfile{
				Username:  strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())),
				Path:      full,
				SizeBytes: info.Size(),
				IsZip:     true,
			})
		}
	}
	if profiles == nil {
		profiles = []VaultProfile{}
	}
	b, err := json.Marshal(profiles)
	return string(b), err
}

var (
	mobileGuestDefaultSections = []string{"profile", "posts", "reels"}
	mobileAuthDefaultSections  = []string{"profile", "posts", "reels", "reposts", "stories", "highlights", "tagged"}
)

func parseSyncSections(raw []string, isAuth bool) ([]string, error) {
	if len(raw) > 0 {
		parsed, err := target.ParseSections(strings.Join(raw, ","))
		if err != nil {
			return nil, err
		}
		if len(parsed) > 0 {
			return parsed, nil
		}
	}
	if isAuth {
		out := make([]string, len(mobileAuthDefaultSections))
		copy(out, mobileAuthDefaultSections)
		return out, nil
	}
	out := make([]string, len(mobileGuestDefaultSections))
	copy(out, mobileGuestDefaultSections)
	return out, nil
}

func isMetaPath(p string) bool {
	norm := strings.ReplaceAll(p, `\`, `/`)
	return strings.HasPrefix(norm, ".meta/") || strings.Contains(norm, "/.meta/")
}

func scanArchiveStats(dir string) (count int, size int64) {
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(dir, path)
		if rErr != nil {
			return nil
		}
		if isMetaPath(rel) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		switch ext {
		case ".jpg", ".jpeg", ".png", ".webp", ".mp4", ".mov":
			count++
		}
		if info, iErr := d.Info(); iErr == nil {
			size += info.Size()
		}
		return nil
	})
	return count, size
}

func findAvatarPath(dir string) string {
	candidates := []string{
		filepath.Join(dir, "profile", "profile_pic.jpg"),
		filepath.Join(dir, "00_profile", "profile_pic.jpg"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, sub := range []string{
		filepath.Join(dir, "profile"),
		filepath.Join(dir, "00_profile"),
		dir,
	} {
		entries, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			lower := strings.ToLower(entry.Name())
			if strings.Contains(lower, "_profile_pic.") {
				ext := filepath.Ext(lower)
				if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" {
					return filepath.Join(sub, entry.Name())
				}
			}
		}
	}
	return ""
}

// VaultMedia describes one archived photo or video file for the mobile grid.
type VaultMedia struct {
	Path         string `json:"path"`
	Name         string `json:"name"`
	Section      string `json:"section"`
	IsVideo      bool   `json:"is_video"`
	SizeBytes    int64  `json:"size_bytes"`
	ModifiedUnix int64  `json:"modified_unix"`
}

// ListMedia walks one archive folder and returns media items JSON, skipping .meta/.
func ListMedia(archiveDir string) (string, error) {
	if strings.TrimSpace(archiveDir) == "" {
		return "[]", nil
	}
	var items []VaultMedia
	err := filepath.WalkDir(archiveDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(archiveDir, path)
		if rErr != nil {
			return nil
		}
		slash := strings.ReplaceAll(rel, `\`, `/`)
		if isMetaPath(slash) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		isVideo := ext == ".mp4" || ext == ".mov"
		if !isVideo && ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
			return nil
		}
		sec := "posts"
		if idx := strings.IndexByte(slash, '/'); idx > 0 {
			sec = slash[:idx]
		}
		var size, mod int64
		if info, iErr := d.Info(); iErr == nil {
			size = info.Size()
			mod = info.ModTime().Unix()
		}
		items = append(items, VaultMedia{
			Path:         path,
			Name:         d.Name(),
			Section:      sec,
			IsVideo:      isVideo,
			SizeBytes:    size,
			ModifiedUnix: mod,
		})
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if items == nil {
		items = []VaultMedia{}
	}
	b, err := json.Marshal(items)
	return string(b), err
}

// SetNoMedia creates or removes a .nomedia marker in outputDir to hide archives from system galleries.
func SetNoMedia(outputDir string, hide bool) error {
	if strings.TrimSpace(outputDir) == "" {
		return nil
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return err
	}
	marker := filepath.Join(outputDir, ".nomedia")
	if hide {
		return os.WriteFile(marker, nil, 0o644)
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DeleteArchive removes an archived profile folder or .zip file.
func DeleteArchive(targetPath string) error {
	clean := filepath.Clean(strings.TrimSpace(targetPath))
	if clean == "" || clean == "." || clean == string(os.PathSeparator) || !filepath.IsAbs(clean) {
		return fmt.Errorf("invalid archive path")
	}
	if clean == filepath.Dir(clean) {
		return fmt.Errorf("refusing to delete filesystem root")
	}
	return os.RemoveAll(clean)
}

// SearchVault runs an offline FTS5 query against the persistent app-private search index.
func (e *Engine) SearchVault(query string, limit int) (string, error) {
	if e.dataDir == "" || strings.TrimSpace(query) == "" {
		return "[]", nil
	}
	if limit <= 0 {
		limit = 30
	}
	dbPath := filepath.Join(e.dataDir, "vault.sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		return "[]", nil
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = st.Close() }()
	results, err := st.Search(context.Background(), query, limit)
	if err != nil {
		return "", err
	}
	if results == nil {
		results = []store.SearchResult{}
	}
	b, err := json.Marshal(results)
	return string(b), err
}
