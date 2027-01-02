package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/companions"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/dedupe"
	"github.com/Taki7980/reelvault/internal/doctor"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/login"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

type screen int

const (
	screenHome screen = iota
	screenLookup
	screenChoose
	screenSyncing
	screenResult
	screenAuth
	screenDownloads
	screenSearch
	screenWatch
	screenSettings
	screenSetup
	screenDriveBrowser
	screenCookieBrowser
)

// Async messages
type browserLoginDoneMsg struct {
	jar    *cookies.Jar
	status instagram.SessionStatus
	err    error
}

type loginCheckedMsg struct {
	jar    *cookies.Jar
	status instagram.SessionStatus
	leave  bool
}

type searchDoneMsg struct {
	query   string
	results []store.SearchResult
	err     error
}

type dedupeDoneMsg struct {
	report dedupe.Report
	err    error
}

type galleryDoneMsg struct {
	count int
	err   error
}

type lookupDoneMsg struct {
	seq     int
	target  target.Target
	summary instagram.PreviewSummary
	err     error
}

type syncProgressMsg struct {
	seq int
	ev  instagram.ProgressEvent
}

type syncTickMsg struct {
	seq int
}

type syncDoneMsg struct {
	seq int
	res instagram.SyncResult
	err error
}

type auditDoneMsg struct {
	reports []layout.AuditReport
	err     error
}

type organizeDoneMsg struct {
	moved   int
	folders int
	err     error
}

// Model is the ReelVault Bubble Tea v2 root model.
// Only Ctrl+C exits the interactive app; q and Esc on Home do not quit.
type Model struct {
	version string
	cfg     config.Config
	jar     *cookies.Jar
	client  *instagram.Client
	theme   Theme
	tools   companions.Info
	width   int
	height  int

	scr screen

	// Home screen state
	homeCursor  int
	homeScroll  int
	targetInput textinput.Model
	targetErr   string
	homeToast   string

	// Lookup & Choose screen state
	lookupCancel     context.CancelFunc
	lookupSeq        int
	activeTgt        target.Target
	preview          instagram.PreviewSummary
	selectedSec      map[string]bool
	chooseCursor     int
	chooseHint       string
	pendingUnlockSec string

	// Destination & browser state
	destDir        string
	manageRoot     string
	browser        BrowserModel
	browserPurpose string // "choose_dest", "sync_first_time", "settings_dest", "manage_root"

	// Download progress state
	overallBar          progress.Model
	syncSeq             int
	syncTargetLabel     string
	syncSections        []string
	secStates           map[string]sectionProgress
	activeSyncSec       string
	syncEv              instagram.ProgressEvent
	syncRes             instagram.SyncResult
	syncErr             error
	syncCancel          context.CancelFunc
	syncSink            *throttledSink
	confirmStop         bool
	stopping            bool
	quitting            bool
	lastRunWasWatchlist bool

	// Result screen state
	resultScroll int
	resultStatus string

	// Sign in (Auth) screen state
	authCursor       int
	authReturnScreen screen
	rememberCookie   bool
	cookieStatus     string
	cookieErr        string
	loginBusy        bool
	loginCancel      context.CancelFunc // closes the sign-in window
	checkingLogin    bool
	session          instagram.SessionStatus // what Instagram last said about m.jar

	// My downloads screen state
	downloadsCursor int
	downloadsScroll int
	auditReports    []layout.AuditReport
	downloadsMsg    string
	downloadsErr    string

	// Search screen state
	searchInput  textinput.Model
	searchQuery  string
	searchHits   []store.SearchResult
	searchScroll int
	searchErr    string
	searching    bool

	// Watched accounts screen state
	watchCursor int
	watchScroll int
	watchAdding bool
	watchInput  textinput.Model
	watchMsg    string
	watchErr    string

	// Settings screen state
	settingsCursor    int
	settingsAdvanced  bool
	settingsEditProxy bool
	proxyInput        textinput.Model
	settingsMsg       string
	settingsErr       string

	// Check setup screen state
	doctorChecks []doctor.Check
	setupScroll  int

	// Injectable dependencies for testing
	saveConfigFunc  func(config.Config) error
	openPathFunc    func(string) error
	saveLoginFunc   func(*cookies.Jar) (string, error)
	deleteLoginFunc func() error
	checkLoginFunc  func(context.Context, *cookies.Jar) instagram.SessionStatus // nil asks Instagram
	nowFunc         func() time.Time
}

func NewModel(version string, cfg config.Config, jar *cookies.Jar, noColor bool) Model {
	useNoColor := noColor || cfg.NoColor || os.Getenv("NO_COLOR") != ""
	th := NewTheme(useNoColor)

	ti := textinput.New()
	ti.CharLimit = 512
	ti.Prompt = "> "
	ti.Placeholder = "@username or Instagram link"
	ti.SetWidth(54)
	th.applyTextInputStyles(&ti)
	ti.Focus()

	si := textinput.New()
	si.CharLimit = 256
	si.Prompt = "> "
	si.Placeholder = "Search captions, #hashtags, locations, usernames"
	si.SetWidth(54)
	th.applyTextInputStyles(&si)

	wi := textinput.New()
	wi.CharLimit = 256
	wi.Prompt = "> "
	wi.Placeholder = "@username or profile link"
	wi.SetWidth(48)
	th.applyTextInputStyles(&wi)

	pi := textinput.New()
	pi.CharLimit = 256
	pi.Prompt = "> "
	pi.Placeholder = "http://127.0.0.1:8080 (leave empty for none)"
	pi.SetWidth(48)
	th.applyTextInputStyles(&pi)

	barOpts := []progress.Option{
		progress.WithFillCharacters('━', '─'),
		progress.WithoutPercentage(),
	}
	if !useNoColor {
		barOpts = append(barOpts, progress.WithColors(colorAccent))
	}
	ob := progress.New(barOpts...)

	if jar == nil {
		jar = &cookies.Jar{SourceKind: cookies.SourceNone}
	}
	tools := companions.Detect()
	_, _, retries := config.ModePreset(cfg.Mode)
	client := instagram.NewClient(instagram.ClientOptions{
		Cookies:           jar,
		DelaySeconds:      cfg.DelaySeconds,
		MaxRetries:        retries,
		RetryWait:         20 * time.Second,
		ProxyURL:          cfg.ProxyURL,
		UseTLSFingerprint: cfg.TLSFingerprint,
	})

	dest := strings.TrimSpace(cfg.DefaultOutput)
	if dest != "" && filepath.IsAbs(dest) {
		dest = filepath.Clean(dest)
	}

	return Model{
		version:          version,
		cfg:              cfg,
		jar:              jar,
		client:           client,
		theme:            th,
		tools:            tools,
		width:            80,
		height:           24,
		scr:              screenHome,
		authReturnScreen: screenHome,
		rememberCookie:   !cfg.ForgetLogin,
		targetInput:      ti,
		searchInput:      si,
		watchInput:       wi,
		proxyInput:       pi,
		selectedSec:      loadSectionSelection(cfg.Sections, jar.IsAuthenticated()),
		destDir:          dest,
		manageRoot:       dest,
		overallBar:       ob,
		secStates:        make(map[string]sectionProgress),
		saveConfigFunc:   config.Save,
		openPathFunc:     openInOS,
		saveLoginFunc:    login.Save,
		deleteLoginFunc:  login.Delete,
		nowFunc:          time.Now,
	}
}

func (m Model) Init() tea.Cmd {
	// Zero background ticks when idle.
	return nil
}

func (m Model) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m.handleCtrlC()
		}
		return m.handleKey(msg)

	case lookupDoneMsg:
		if m.scr != screenLookup || msg.seq != m.lookupSeq {
			return m, nil
		}
		m.lookupCancel = nil
		if msg.err != nil {
			m.scr = screenHome
			m.homeCursor = 0
			m.targetErr = friendlyLookupError(msg.err)
			m.targetInput.Focus()
			return m, nil
		}
		m.preview = msg.summary
		m.cfg.AddRecentTarget(msg.target.Raw)
		_ = m.saveConfig()
		m.openChooseScreen()
		return m, nil

	case syncProgressMsg:
		if m.scr != screenSyncing || msg.seq != m.syncSeq {
			return m, nil
		}
		m.applyProgressEvent(msg.ev)
		if m.syncSink != nil {
			return m, waitProgressCmd(m.syncSeq, m.syncSink.Events())
		}
		return m, nil

	case syncTickMsg:
		// Tick runs ONLY while a download is actively running.
		if m.scr != screenSyncing || msg.seq != m.syncSeq || m.syncCancel == nil {
			return m, nil
		}
		return m, scheduleSyncTick(m.syncSeq)

	case syncDoneMsg:
		if msg.seq != 0 && msg.seq != m.syncSeq {
			return m, nil
		}
		m.syncCancel = nil
		m.syncSink = nil
		m.confirmStop = false
		m.stopping = false
		m.syncRes = msg.res
		m.syncErr = msg.err
		if m.quitting {
			return m, tea.Quit
		}
		m.resultScroll = 0
		m.resultStatus = ""
		m.keepRenewedLogin()
		m.scr = screenResult
		return m, nil

	case browserLoginDoneMsg:
		if m.quitting {
			return m, tea.Quit
		}
		return m.handleBrowserLoginDone(msg), nil

	case loginCheckedMsg:
		return m.handleLoginChecked(msg), nil

	case searchDoneMsg:
		m.searching = false
		m.searchQuery = msg.query
		m.searchScroll = 0
		if msg.err != nil {
			m.searchErr = msg.err.Error()
			m.searchHits = nil
		} else {
			m.searchErr = ""
			m.searchHits = msg.results
		}
		return m, nil

	case dedupeDoneMsg:
		if msg.err != nil {
			m.downloadsErr = msg.err.Error()
			m.downloadsMsg = ""
		} else {
			m.downloadsErr = ""
			m.downloadsMsg = fmt.Sprintf("Scanned %d images: %d duplicates (%s)",
				msg.report.ScannedFiles, msg.report.TotalDupes, fsutil.FormatBytes(msg.report.SavedBytes))
		}
		return m, nil

	case galleryDoneMsg:
		if msg.err != nil {
			m.downloadsErr = msg.err.Error()
			m.downloadsMsg = ""
		} else {
			m.downloadsErr = ""
			m.downloadsMsg = fmt.Sprintf("Built gallery.html for %d folder(s).", msg.count)
		}
		return m, nil

	case auditDoneMsg:
		if msg.err != nil {
			m.downloadsErr = msg.err.Error()
			m.downloadsMsg = ""
		} else {
			m.downloadsErr = ""
			m.auditReports = msg.reports
			m.downloadsScroll = 0
			m.downloadsMsg = fmt.Sprintf("Checked %d saved folder(s).", len(msg.reports))
		}
		return m, nil

	case organizeDoneMsg:
		if msg.err != nil {
			m.downloadsErr = msg.err.Error()
			m.downloadsMsg = ""
		} else {
			m.downloadsErr = ""
			m.downloadsMsg = fmt.Sprintf("Organized %d file(s) across %d folder(s).", msg.moved, msg.folders)
		}
		return m, nil
	}

	// Forward non-key messages (e.g. paste) to active text inputs.
	switch m.scr {
	case screenHome:
		if m.homeCursor == 0 {
			var cmd tea.Cmd
			m.targetInput, cmd = m.targetInput.Update(msg)
			return m, cmd
		}
	case screenSearch:
		var cmd tea.Cmd
		m.searchInput, cmd = m.searchInput.Update(msg)
		return m, cmd
	case screenWatch:
		if m.watchAdding {
			var cmd tea.Cmd
			m.watchInput, cmd = m.watchInput.Update(msg)
			return m, cmd
		}
	case screenSettings:
		if m.settingsEditProxy {
			var cmd tea.Cmd
			m.proxyInput, cmd = m.proxyInput.Update(msg)
			return m, cmd
		}
	case screenDriveBrowser, screenCookieBrowser:
		return m, m.browser.Update(msg)
	}
	return m, nil
}

func (m Model) handleCtrlC() (tea.Model, tea.Cmd) {
	if m.lookupCancel != nil {
		m.lookupCancel()
		m.lookupCancel = nil
	}
	// First Ctrl+C during active download stops cleanly and waits for syncDoneMsg.
	// Second Ctrl+C forces immediate exit.
	if m.scr == screenSyncing && m.syncCancel != nil && !m.quitting {
		m.quitting = true
		m.stopping = true
		m.confirmStop = false
		m.syncCancel()
		return m, nil
	}
	if m.syncCancel != nil {
		m.syncCancel()
		m.syncCancel = nil
	}
	// The sign-in window has to close first, because its temporary profile can hold a login.
	if m.loginBusy && m.loginCancel != nil && !m.quitting {
		m.quitting = true
		m.cookieStatus = "Closing the sign-in window..."
		m.loginCancel()
		return m, nil
	}
	return m, tea.Quit
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.scr {
	case screenHome:
		return m.handleHomeKey(msg)
	case screenLookup:
		return m.handleLookupKey(msg)
	case screenChoose:
		return m.handleChooseKey(msg)
	case screenSyncing:
		return m.handleSyncingKey(msg)
	case screenResult:
		return m.handleResultKey(msg)
	case screenAuth:
		return m.handleAuthKey(msg)
	case screenDownloads:
		return m.handleDownloadsKey(msg)
	case screenSearch:
		return m.handleSearchKey(msg)
	case screenWatch:
		return m.handleWatchKey(msg)
	case screenSettings:
		return m.handleSettingsKey(msg)
	case screenSetup:
		return m.handleSetupKey(msg)
	case screenDriveBrowser:
		return m.handleDriveBrowserKey(msg)
	case screenCookieBrowser:
		return m.handleCookieBrowserKey(msg)
	}
	return m, nil
}

func (m Model) handleSyncingKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.stopping {
		return m, nil
	}
	if m.confirmStop {
		switch key {
		case "enter":
			m.confirmStop = false
			m.stopping = true
			if m.syncCancel != nil {
				m.syncCancel()
			}
		case "esc":
			m.confirmStop = false
		}
		return m, nil
	}
	if key == "esc" {
		m.confirmStop = true
	}
	return m, nil
}

func (m Model) handleDriveBrowserKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	cmd := m.browser.Update(msg)
	if m.browser.Cancelled {
		switch m.browserPurpose {
		case "choose_dest", "sync_first_time":
			m.scr = screenChoose
		case "settings_dest":
			m.scr = screenSettings
		case "manage_root":
			m.scr = screenDownloads
		default:
			m.scr = screenHome
			m.focusHomeInput()
		}
		return m, nil
	}
	if m.browser.Done {
		chosen := normalizeAbsPath(m.browser.Selected)
		switch m.browserPurpose {
		case "manage_root":
			m.manageRoot = chosen
			m.downloadsErr = ""
			m.downloadsMsg = "Folder set to " + chosen
			m.scr = screenDownloads
			return m, nil
		case "settings_dest":
			prev := m.cfg.DefaultOutput
			m.destDir = chosen
			m.manageRoot = chosen
			m.cfg.DefaultOutput = chosen
			if err := m.saveConfig(); err != nil {
				m.cfg.DefaultOutput = prev
				m.settingsMsg = ""
				m.settingsErr = "Folder set for this run, but could not save: " + err.Error()
			} else {
				m.settingsErr = ""
				m.settingsMsg = "Saved folder updated."
			}
			m.scr = screenSettings
			return m, nil
		case "choose_dest":
			prev := m.cfg.DefaultOutput
			m.destDir = chosen
			m.manageRoot = chosen
			m.cfg.DefaultOutput = chosen
			if err := m.saveConfig(); err != nil {
				m.cfg.DefaultOutput = prev
				m.chooseHint = "Using folder for this run, but could not save: " + err.Error()
			} else {
				m.chooseHint = ""
			}
			m.scr = screenChoose
			return m, nil
		case "sync_first_time":
			m.destDir = chosen
			m.manageRoot = chosen
			m.cfg.DefaultOutput = chosen
			_ = m.saveConfig()
			return m.startSync(chosen)
		default:
			prev := m.cfg.DefaultOutput
			m.destDir = chosen
			m.manageRoot = chosen
			m.cfg.DefaultOutput = chosen
			if err := m.saveConfig(); err != nil {
				m.cfg.DefaultOutput = prev
				m.homeToast = "Could not save folder: " + err.Error()
			} else {
				m.homeToast = "Save folder updated."
			}
			m.scr = screenHome
			m.focusHomeInput()
			return m, nil
		}
	}
	return m, cmd
}

func (m Model) handleCookieBrowserKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	cmd := m.browser.Update(msg)
	if m.browser.Cancelled {
		m.scr = screenAuth
		return m, nil
	}
	if m.browser.Done {
		chosen := m.browser.Selected
		jar, err := cookies.LoadFile(chosen)
		return m.importLogin(jar, err)
	}
	return m, cmd
}

func (m Model) View() tea.View {
	w := m.width
	h := m.height
	if w < 40 {
		w = 40
	}
	if h < 12 {
		h = 12
	}

	var content string
	switch m.scr {
	case screenHome:
		content = m.viewHome(w, h)
	case screenLookup:
		content = m.viewLookup(w, h)
	case screenChoose:
		content = m.viewChoose(w, h)
	case screenSyncing:
		content = RenderDownloadView(
			m.theme,
			m.overallBar,
			m.syncTargetLabel,
			m.syncEv,
			m.syncSections,
			m.secStates,
			m.now(),
			m.confirmStop,
			m.stopping,
			w, h,
		)
	case screenResult:
		content = m.viewResult(w, h)
	case screenAuth:
		content = m.viewAuth(w, h)
	case screenDownloads:
		content = m.viewDownloads(w, h)
	case screenSearch:
		content = m.viewSearch(w, h)
	case screenWatch:
		content = m.viewWatch(w, h)
	case screenSettings:
		content = m.viewSettings(w, h)
	case screenSetup:
		content = m.viewSetup(w, h)
	case screenDriveBrowser, screenCookieBrowser:
		content = m.browser.View(m.theme, w, h)
	}

	v := tea.NewView(content)
	v.AltScreen = true
	v.WindowTitle = "ReelVault"
	if m.scr == screenSyncing {
		donePct, _ := m.syncEv.RemainingPercent()
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarDefault, int(donePct))
	}
	return v
}

func (m *Model) saveConfig() error {
	fn := m.saveConfigFunc
	if fn == nil {
		fn = config.Save
	}
	return fn(m.cfg)
}

func (m *Model) rebuildClient() {
	_, _, r := config.ModePreset(m.cfg.Mode)
	m.client = instagram.NewClient(instagram.ClientOptions{
		Cookies:           m.jar,
		DelaySeconds:      m.cfg.DelaySeconds,
		MaxRetries:        r,
		RetryWait:         20 * time.Second,
		ProxyURL:          m.cfg.ProxyURL,
		UseTLSFingerprint: m.cfg.TLSFingerprint,
	})
}

func (m *Model) rebuildTheme(noColor bool) {
	m.theme = NewTheme(noColor)
	m.theme.applyTextInputStyles(&m.targetInput)
	m.theme.applyTextInputStyles(&m.searchInput)
	m.theme.applyTextInputStyles(&m.watchInput)
	m.theme.applyTextInputStyles(&m.proxyInput)
	barOpts := []progress.Option{
		progress.WithFillCharacters('━', '─'),
		progress.WithoutPercentage(),
	}
	if !noColor {
		barOpts = append(barOpts, progress.WithColors(colorAccent))
	}
	m.overallBar = progress.New(barOpts...)
}

func (m Model) openFolderBrowser(title, initialDir string) BrowserModel {
	bm := NewBrowserModel(BrowserSelectFolder, title, initialDir)
	if m.cfg.DefaultOutput != "" {
		bm.SavedDefault = normalizeAbsPath(m.cfg.DefaultOutput)
	}
	return bm
}

func (m Model) openCookieBrowser() BrowserModel {
	start := m.destDir
	if m.cfg.CookiesFile != "" && !login.Owns(m.cfg.CookiesFile) {
		dir := filepath.Dir(m.cfg.CookiesFile)
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			start = dir
		}
	}
	return NewBrowserModel(BrowserSelectCookieFile, "Choose cookies.txt", start)
}

func (m *Model) beginLookupCmd(t target.Target) tea.Cmd {
	if m.lookupCancel != nil {
		m.lookupCancel()
	}
	m.lookupSeq++
	seq := m.lookupSeq
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	m.lookupCancel = cancel
	client := m.client
	return func() tea.Msg {
		defer cancel()
		sum, err := client.LookupProfile(ctx, t, false, nil)
		return lookupDoneMsg{seq: seq, target: t, summary: sum, err: err}
	}
}

func (m *Model) applyProgressEvent(ev instagram.ProgressEvent) {
	prevSec := m.activeSyncSec
	m.syncEv = ev

	sec := strings.ToLower(strings.TrimSpace(ev.Section))
	if ev.Phase == instagram.PhaseZip || ev.Phase == instagram.PhaseOrganize || ev.Phase == instagram.PhaseDone {
		for _, s := range m.syncSections {
			st := m.secStates[s]
			st.Status = "done"
			m.secStates[s] = st
		}
		return
	}
	if sec != "" {
		if prevSec != "" && prevSec != sec {
			if prevSt, ok := m.secStates[prevSec]; ok && prevSt.Status != "done" {
				prevSt.Status = "done"
				m.secStates[prevSec] = prevSt
			}
		}
		if _, exists := m.secStates[sec]; exists {
			m.activeSyncSec = sec
			st := m.secStates[sec]
			st.Status = "active"
			if ev.DoneItems > 0 {
				st.Done = ev.DoneItems
			}
			if ev.TotalItems > 0 {
				st.Total = ev.TotalItems
			}
			m.secStates[sec] = st
		}
	}
}

func (m Model) startSync(destDir string) (tea.Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	m.syncSeq++
	seq := m.syncSeq
	m.syncCancel = cancel
	sink := newThrottledSink(200 * time.Millisecond)
	m.syncSink = sink
	m.confirmStop = false
	m.stopping = false
	m.lastRunWasWatchlist = false

	var secs []string
	if !m.isDirectSingleTarget() {
		secs = m.selectedSectionsOrdered()
		m.cfg.Sections = secs
		_ = m.saveConfig()
	}

	m.syncTargetLabel = m.displayTargetName()
	m.syncSections = append([]string(nil), secs...)
	m.secStates = make(map[string]sectionProgress, len(secs))
	for _, s := range secs {
		m.secStates[s] = sectionProgress{Status: "pending"}
	}
	m.activeSyncSec = ""
	m.syncEv = instagram.ProgressEvent{
		Phase:   instagram.PhaseLookup,
		Message: "Saving to " + destDir,
	}
	m.scr = screenSyncing

	opts := m.buildSyncOptions(destDir, secs)
	if m.jar.IsAuthenticated() && m.preview.Profile != nil && m.client.OwnUserID() > 0 && m.client.OwnUserID() == m.preview.Profile.ID {
		opts.IsOwnAccount = true
	}

	client := m.client
	tgt := m.activeTgt
	runCmd := func() tea.Msg {
		defer sink.Close()
		res, err := client.SyncTarget(ctx, tgt, opts, sink)
		return syncDoneMsg{seq: seq, res: res, err: err}
	}
	return m, tea.Batch(runCmd, waitProgressCmd(seq, sink.Events()), scheduleSyncTick(seq))
}

func (m Model) buildSyncOptions(destDir string, secs []string) instagram.SyncOptions {
	_, _, retries := config.ModePreset(m.cfg.Mode)
	layoutMode := m.normalizedLayout()
	return instagram.SyncOptions{
		OutputDir:        destDir,
		Sections:         secs,
		AllowPrivate:     m.jar.IsAuthenticated(),
		DedupeReels:      m.cfg.DedupeReels,
		HardlinkDedupe:   m.cfg.HardlinkDedupe,
		ZipOnly:          !m.cfg.NoZip,
		Flat:             layoutMode == layout.LayoutFlat,
		Layout:           layoutMode,
		WriteManifest:    m.cfg.WriteManifest,
		ExtractAudio:     m.cfg.ExtractAudio,
		EmbedMetadata:    m.cfg.EmbedMetadata,
		Transcribe:       m.cfg.Transcribe,
		UseYTDLPFallback: m.cfg.UseYTDLPFallback,
		MaxWorkers:       m.cfg.MaxWorkers,
		DelaySeconds:     m.cfg.DelaySeconds,
		MaxRetries:       retries,
		RetryWait:        20 * time.Second,
		FFmpegPath:       m.tools.FFmpeg,
		YTDLPPath:        m.tools.YTDLP,
		ExifToolPath:     m.tools.ExifTool,
		WhisperPath:      m.tools.Whisper,
		CookiesFile:      m.cfg.CookiesFile,
		IsAuthenticated:  m.jar.IsAuthenticated(),
	}
}

func waitProgressCmd(seq int, ch <-chan instagram.ProgressEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return syncProgressMsg{seq: seq, ev: ev}
	}
}

func scheduleSyncTick(seq int) tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return syncTickMsg{seq: seq}
	})
}

func (m Model) normalizedLayout() string {
	if strings.TrimSpace(m.cfg.Layout) == "" {
		return layout.LayoutClean
	}
	return layout.NormalizeLayout(m.cfg.Layout, false)
}

func (m Model) layoutLabel() string {
	switch m.normalizedLayout() {
	case layout.LayoutOrganized:
		return "By media type"
	case layout.LayoutFlat:
		return "Everything in one folder"
	default:
		return "Simple (one folder per type)"
	}
}

func (m *Model) cycleLayout() {
	switch m.normalizedLayout() {
	case layout.LayoutClean:
		m.cfg.Layout = layout.LayoutOrganized
	case layout.LayoutOrganized:
		m.cfg.Layout = layout.LayoutFlat
	default:
		m.cfg.Layout = layout.LayoutClean
	}
}

func (m Model) formatLabel() string {
	if m.cfg.NoZip {
		return "Folder"
	}
	return "ZIP file"
}

// isUsableFolder checks whether dir is configured and points to an existing folder
// or a path whose parent folder exists and can be written.
func isUsableFolder(dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	if err := fsutil.ValidateDestination(dir); err != nil {
		return false
	}
	abs := normalizeAbsPath(dir)
	if fi, err := os.Stat(abs); err == nil {
		return fi.IsDir()
	}
	parent := filepath.Dir(abs)
	if fi, err := os.Stat(parent); err == nil && fi.IsDir() {
		return true
	}
	return false
}

func openInOS(targetPath string) error {
	if strings.TrimSpace(targetPath) == "" {
		return fmt.Errorf("path is empty")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "", targetPath)
	case "darwin":
		cmd = exec.Command("open", targetPath)
	default:
		cmd = exec.Command("xdg-open", targetPath)
	}
	return cmd.Start()
}

func friendlyLookupError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.Join(strings.Fields(err.Error()), " ")
	lower := strings.ToLower(msg)
	switch {
	case instagram.NeedsAccountAction(msg):
		return "Instagram wants you to confirm something on your account. Open Sign in below."
	case strings.Contains(lower, "not found") || strings.Contains(lower, "404"):
		return "Account or link not found. Check the spelling and try again."
	case strings.Contains(lower, "private"):
		return "This account is private. Sign in with an account that follows it."
	case strings.Contains(lower, "login") || strings.Contains(lower, "auth") || strings.Contains(lower, "cookie") || strings.Contains(lower, "401") || strings.Contains(lower, "403"):
		return "Instagram asked for sign in. Open Sign in below, then try again."
	case strings.Contains(lower, "rate") || strings.Contains(lower, "429"):
		return "Instagram asked us to slow down. Wait a moment and try again."
	default:
		return "Could not look that up: " + msg
	}
}
