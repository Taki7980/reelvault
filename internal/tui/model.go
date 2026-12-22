package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Taki7980/reelvault/internal/browserlogin"
	"github.com/Taki7980/reelvault/internal/companions"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/dedupe"
	"github.com/Taki7980/reelvault/internal/doctor"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/gallery"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

type screen int

const (
	screenMenu screen = iota
	screenTargetInput
	screenLookup
	screenPreview
	screenSections
	screenDriveBrowser
	screenCookieBrowser
	screenCookies
	screenSyncing
	screenSummary
	screenArchives
	screenSearch
	screenDoctor
	screenSettings
)

type autoRedirectMsg struct {
	seq int
}

type browserLoginDoneMsg struct {
	res browserlogin.Result
	jar *cookies.Jar
	err error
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
	ev instagram.ProgressEvent
}

type syncDoneMsg struct {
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

// Model is the persistent ReelVault Bubble Tea v2 root model.
// Only Ctrl+C exits the interactive Vault session; all other views return to the main menu.
type Model struct {
	version string
	cfg     config.Config
	jar     *cookies.Jar
	client  *instagram.Client
	theme   Theme
	tools   companions.Info
	ffmpeg  string
	width   int
	height  int

	scr            screen
	menuCursor     int
	cookiesCursor  int
	rememberCookie bool
	secCursor      int
	settingsCursor int
	archiveCursor  int

	targetInput textinput.Model
	targetErr   string
	recentIdx   int
	searchInput textinput.Model
	searchQuery string
	searchHits  []store.SearchResult
	searchErr   string
	searching   bool
	activeTgt   target.Target
	preview     instagram.PreviewSummary
	selectedSec map[string]bool
	destDir     string

	browser        BrowserModel
	browserPurpose string // "sync", "default_output", "manage_root"

	spin       spinner.Model
	overallBar progress.Model
	fileBar    progress.Model

	syncEv       instagram.ProgressEvent
	syncRes      instagram.SyncResult
	syncErr      error
	syncCancel   context.CancelFunc
	progCh       chan instagram.ProgressEvent
	quitting     bool
	lookupCancel context.CancelFunc
	lookupSeq    int

	cookieStatus string
	cookieErr    string
	loginBusy    bool
	toastMsg     string
	toastErr     string

	popupTitle      string
	popupDetail     string
	popupIsErr      bool
	autoRedirectSeq int

	auditReports   []layout.AuditReport
	doctorChecks   []doctor.Check
	manageRoot     string
	saveConfigFunc func(config.Config) error
}

func NewModel(version string, cfg config.Config, jar *cookies.Jar, noColor bool) Model {
	ti := textinput.New()
	ti.CharLimit = 512
	ti.Placeholder = "@username, https://instagram.com/username/, or reel URL"
	ti.SetWidth(58)

	si := textinput.New()
	si.CharLimit = 256
	si.Placeholder = "Search captions, #hashtags, locations, usernames, transcripts…"
	si.SetWidth(58)

	sp := spinner.New(spinner.WithSpinner(spinner.Dot))
	ob := progress.New(
		progress.WithColors(colorAccent, colorAccent2),
		progress.WithFillCharacters('━', '─'),
	)
	fb := progress.New(
		progress.WithColors(colorAccent2, colorSuccess),
		progress.WithFillCharacters('━', '─'),
	)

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

	dest := cfg.DefaultOutput
	if dest == "" {
		dest = "reelvault-archives"
	} else if filepath.IsAbs(dest) {
		dest = filepath.Clean(dest)
	}

	return Model{
		version:        version,
		cfg:            cfg,
		jar:            jar,
		client:         client,
		theme:          NewTheme(noColor),
		tools:          tools,
		ffmpeg:         tools.FFmpeg,
		width:          100,
		height:         32,
		scr:            screenMenu,
		rememberCookie: cfg.CookiesFile != "",
		targetInput:    ti,
		searchInput:    si,
		selectedSec:    defaultSelectedSections(jar.IsAuthenticated()),
		destDir:        dest,
		manageRoot:     dest,
		spin:           sp,
		overallBar:     ob,
		fileBar:        fb,
		saveConfigFunc: config.Save,
	}
}

func defaultSelectedSections(auth bool) map[string]bool {
	m := make(map[string]bool, len(target.AllSections))
	defs := target.PublicDefaultSections
	if auth {
		defs = target.AuthDefaultSections
	}
	for _, s := range defs {
		m[s] = true
	}
	return m
}

func (m Model) Init() tea.Cmd {
	return m.spin.Tick
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case tea.KeyPressMsg:
		// ONLY Ctrl+C exits the interactive Vault CLI!
		if msg.String() == "ctrl+c" {
			if m.lookupCancel != nil {
				m.lookupCancel()
				m.lookupCancel = nil
			}
			// Wait gracefully for active sync cleanup (SQLite close, .part flush) on first Ctrl+C;
			// a second Ctrl+C force-exits immediately.
			if m.scr == screenSyncing && m.syncCancel != nil && !m.quitting {
				m.quitting = true
				m.syncCancel()
				m.syncEv.Message = "Sealing vault — flushing SQLite & preserving .part files before exit (press Ctrl+C again to force)..."
				return m, nil
			}
			if m.syncCancel != nil {
				m.syncCancel()
				m.syncCancel = nil
			}
			return m, tea.Quit
		}
		return m.handleKey(msg)

	case lookupDoneMsg:
		if m.scr != screenLookup || msg.seq != m.lookupSeq {
			return m, nil
		}
		m.lookupCancel = nil
		if msg.err != nil {
			m.scr = screenTargetInput
			m.targetErr = msg.err.Error()
			return m, m.targetInput.Focus()
		}
		m.preview = msg.summary
		m.cfg.AddRecentTarget(msg.target.Raw)
		_ = m.saveConfig()
		m.scr = screenPreview
		return m, nil

	case syncProgressMsg:
		m.syncEv = msg.ev
		if m.progCh != nil {
			return m, waitProgressCmd(m.progCh)
		}
		return m, nil

	case syncDoneMsg:
		m.syncCancel = nil
		m.progCh = nil
		m.syncRes = msg.res
		m.syncErr = msg.err
		if m.quitting {
			return m, tea.Quit
		}
		m.setCompletionPopup(msg.res, msg.err)
		m.autoRedirectSeq++
		seq := m.autoRedirectSeq
		m.scr = screenSummary
		return m, tea.Tick(3*time.Second, func(time.Time) tea.Msg {
			return autoRedirectMsg{seq: seq}
		})

	case autoRedirectMsg:
		if msg.seq == m.autoRedirectSeq && m.scr == screenSummary {
			m.scr = screenMenu
		}
		return m, nil

	case browserLoginDoneMsg:
		m.loginBusy = false
		if msg.err != nil {
			m.cookieErr = msg.err.Error()
			m.cookieStatus = ""
		} else if msg.jar != nil {
			m.applyJar(msg.jar, msg.res.OutPath)
		}
		return m, nil

	case searchDoneMsg:
		m.searching = false
		m.searchQuery = msg.query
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
			m.toastErr = msg.err.Error()
		} else {
			m.toastMsg = fmt.Sprintf("Dedupe scanned %d image(s): %d duplicate(s) (%s reclaimable, %d applied)",
				msg.report.ScannedFiles, msg.report.TotalDupes, fsutil.FormatBytes(msg.report.SavedBytes), msg.report.Applied)
		}
		return m, nil

	case galleryDoneMsg:
		if msg.err != nil {
			m.toastErr = msg.err.Error()
		} else {
			m.toastMsg = fmt.Sprintf("Generated offline gallery.html for %d archive(s)", msg.count)
		}
		return m, nil

	case auditDoneMsg:
		if msg.err != nil {
			m.toastErr = msg.err.Error()
		} else {
			m.auditReports = msg.reports
			m.toastMsg = fmt.Sprintf("Audited %d archive folder(s)", len(msg.reports))
		}
		return m, nil

	case organizeDoneMsg:
		if msg.err != nil {
			m.toastErr = msg.err.Error()
		} else {
			m.toastMsg = fmt.Sprintf("Organized %d file(s) across %d archive(s)", msg.moved, msg.folders)
		}
		return m, nil
	}

	// Forward non-key messages (cursor blink, paste) to focused inputs
	switch m.scr {
	case screenTargetInput:
		var cmd tea.Cmd
		m.targetInput, cmd = m.targetInput.Update(msg)
		return m, cmd
	case screenSearch:
		var cmd tea.Cmd
		m.searchInput, cmd = m.searchInput.Update(msg)
		return m, cmd
	case screenDriveBrowser, screenCookieBrowser:
		return m, m.browser.Update(msg)
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	switch m.scr {
	case screenMenu:
		if m.popupTitle != "" {
			if key == "enter" || key == "esc" || key == " " || key == "q" {
				m.popupTitle, m.popupDetail = "", ""
				m.popupIsErr = false
				return m, nil
			}
			// Clear popup cleanly when user jumps directly with a hotkey.
			m.popupTitle, m.popupDetail = "", ""
			m.popupIsErr = false
		}
		menuLen := 7
		switch key {
		case "up", "k":
			if m.menuCursor > 0 {
				m.menuCursor--
			}
		case "down", "j":
			if m.menuCursor < menuLen-1 {
				m.menuCursor++
			}
		case "1":
			return m.openTargetInput()
		case "2":
			m.scr = screenArchives
			m.toastMsg, m.toastErr = "", ""
			return m, nil
		case "3":
			return m.openSearch()
		case "4":
			m.scr = screenCookies
			m.cookieStatus, m.cookieErr = "", ""
			return m, nil
		case "5":
			m.toastMsg, m.toastErr = "", ""
			m.browserPurpose = "default_output"
			m.browser = m.openFolderBrowser("Choose Default Archive Drive / Folder", m.destDir)
			m.scr = screenDriveBrowser
			return m, nil
		case "6":
			m.doctorChecks = m.runDoctorChecks()
			m.scr = screenDoctor
			return m, nil
		case "7":
			m.toastMsg, m.toastErr = "", ""
			m.scr = screenSettings
			return m, nil
		case "z":
			m.cfg.NoZip = !m.cfg.NoZip
			if err := m.saveConfig(); err != nil {
				m.toastErr = "Format updated for session, but could not save config: " + err.Error()
				m.toastMsg = ""
			} else {
				m.toastErr = ""
				m.toastMsg = "Output format: " + m.formatLabel()
			}
			return m, nil
		case "l":
			m.cycleLayout()
			if err := m.saveConfig(); err != nil {
				m.toastErr = "Layout updated for session, but could not save config: " + err.Error()
				m.toastMsg = ""
			} else {
				m.toastErr = ""
				m.toastMsg = "Folder layout: " + m.layoutLabel()
			}
			return m, nil
		case "enter":
			switch m.menuCursor {
			case 0:
				return m.openTargetInput()
			case 1:
				m.scr = screenArchives
				m.toastMsg, m.toastErr = "", ""
			case 2:
				return m.openSearch()
			case 3:
				m.scr = screenCookies
				m.cookieStatus, m.cookieErr = "", ""
			case 4:
				m.toastMsg, m.toastErr = "", ""
				m.browserPurpose = "default_output"
				m.browser = m.openFolderBrowser("Choose Default Archive Drive / Folder", m.destDir)
				m.scr = screenDriveBrowser
			case 5:
				m.doctorChecks = m.runDoctorChecks()
				m.scr = screenDoctor
			case 6:
				m.toastMsg, m.toastErr = "", ""
				m.scr = screenSettings
			}
		}
		return m, nil

	case screenTargetInput:
		switch key {
		case "esc":
			m.targetInput.Blur()
			m.scr = screenMenu
			return m, nil
		case "enter":
			raw := strings.TrimSpace(m.targetInput.Value())
			t, err := target.ParseTarget(raw)
			if err != nil {
				m.targetErr = err.Error()
				return m, nil
			}
			if t.Kind == target.KindUserID && !m.jar.IsAuthenticated() {
				m.targetErr = "Numeric user ID lookup requires cookies.txt (open Cookies Vault from main menu)"
				return m, nil
			}
			m.targetErr = ""
			m.activeTgt = t
			m.targetInput.Blur()
			m.scr = screenLookup
			cmd := m.beginLookupCmd(t, false)
			return m, cmd
		}
		// Cycle through recent targets on Tab.
		if key == "tab" && len(m.cfg.RecentTargets) > 0 {
			m.targetInput.SetValue(m.cfg.RecentTargets[m.recentIdx%len(m.cfg.RecentTargets)])
			m.targetInput.CursorEnd()
			m.recentIdx++
			return m, nil
		}
		var cmd tea.Cmd
		m.targetInput, cmd = m.targetInput.Update(msg)
		return m, cmd

	case screenLookup:
		if key == "esc" {
			if m.lookupCancel != nil {
				m.lookupCancel()
				m.lookupCancel = nil
			}
			m.lookupSeq++
			m.scr = screenTargetInput
			return m, m.targetInput.Focus()
		}
		return m, nil

	case screenPreview:
		switch key {
		case "esc", "q":
			m.scr = screenMenu
			return m, nil
		case "f":
			m.scr = screenLookup
			cmd := m.beginLookupCmd(m.activeTgt, true)
			return m, cmd
		case "z":
			m.cfg.NoZip = !m.cfg.NoZip
		case "l":
			m.cycleLayout()
		case "s":
			m.scr = screenSections
			return m, nil
		case "c":
			m.scr = screenCookies
			return m, nil
		case "enter":
			m.browserPurpose = "sync"
			m.browser = m.openFolderBrowser("Choose Drive & Folder to Save Archive", m.destDir)
			m.scr = screenDriveBrowser
			return m, nil
		}
		return m, nil

	case screenSections:
		secs := target.AllSections
		switch key {
		case "esc", "q":
			m.scr = screenPreview
			return m, nil
		case "up", "k":
			if m.secCursor > 0 {
				m.secCursor--
			}
		case "down", "j":
			if m.secCursor < len(secs)-1 {
				m.secCursor++
			}
		case " ":
			s := secs[m.secCursor]
			m.selectedSec[s] = !m.selectedSec[s]
		case "a":
			for _, s := range secs {
				m.selectedSec[s] = true
			}
		case "p":
			m.selectedSec = defaultSelectedSections(false)
		case "enter":
			m.scr = screenPreview
		}
		return m, nil

	case screenDriveBrowser:
		cmd := m.browser.Update(msg)
		if m.browser.Cancelled {
			if m.browserPurpose == "sync" {
				m.scr = screenPreview
			} else if m.browserPurpose == "manage_root" {
				m.scr = screenArchives
			} else {
				m.scr = screenMenu
			}
			return m, nil
		}
		if m.browser.Done {
			chosen := normalizeAbsPath(m.browser.Selected)
			switch m.browserPurpose {
			case "default_output":
				prev := m.cfg.DefaultOutput
				m.destDir = chosen
				m.manageRoot = chosen
				m.cfg.DefaultOutput = chosen
				if err := m.saveConfig(); err != nil {
					m.cfg.DefaultOutput = prev
					m.toastMsg = ""
					m.toastErr = "Folder selected for this session, but could not save config: " + err.Error()
				} else {
					m.toastErr = ""
					m.toastMsg = "Saved default destination: " + chosen
				}
				m.scr = screenMenu
				return m, nil
			case "manage_root":
				m.manageRoot = chosen
				m.toastErr = ""
				m.toastMsg = "Library root set to: " + chosen
				m.scr = screenArchives
				return m, nil
			case "sync":
				m.destDir = chosen
				m.manageRoot = chosen
				m.cfg.DefaultOutput = chosen
				if err := m.saveConfig(); err != nil {
					m.toastErr = "Syncing to folder, but could not persist default destination: " + err.Error()
				} else {
					m.toastErr = ""
				}
				return m.startSync(chosen)
			}
		}
		return m, cmd

	case screenCookieBrowser:
		cmd := m.browser.Update(msg)
		if m.browser.Cancelled {
			m.scr = screenCookies
			return m, nil
		}
		if m.browser.Done {
			chosen := m.browser.Selected
			jar, err := cookies.LoadFile(chosen)
			if err != nil {
				m.cookieErr = err.Error()
				m.cookieStatus = ""
			} else {
				m.applyJar(jar, chosen)
			}
			m.scr = screenCookies
			return m, nil
		}
		return m, cmd

	case screenCookies:
		switch key {
		case "esc", "q":
			m.scr = screenMenu
			return m, nil
		case "up", "k":
			if m.cookiesCursor > 0 {
				m.cookiesCursor--
			}
		case "down", "j":
			if m.cookiesCursor < 4 {
				m.cookiesCursor++
			}
		case "1":
			m.browser = m.openCookieBrowser()
			m.scr = screenCookieBrowser
			return m, nil
		case "2":
			m.importFirefox()
			return m, nil
		case "3":
			return m.startBrowserLogin()
		case "4":
			m.jar = &cookies.Jar{SourceKind: cookies.SourceNone}
			m.client.SetCookies(m.jar)
			m.cfg.CookiesFile = ""
			if err := m.saveConfig(); err != nil {
				m.cookieErr = "Cleared in memory, but failed to update config: " + err.Error()
				m.cookieStatus = ""
			} else {
				m.cookieStatus = "Switched to Public Mode (cookies cleared from memory)."
				m.cookieErr = ""
			}
			m.selectedSec = defaultSelectedSections(false)
			return m, nil
		case "5":
			m.toggleRememberCookie()
			return m, nil
		case "enter":
			switch m.cookiesCursor {
			case 0:
				m.browser = m.openCookieBrowser()
				m.scr = screenCookieBrowser
			case 1:
				m.importFirefox()
			case 2:
				return m.startBrowserLogin()
			case 3:
				m.jar = &cookies.Jar{SourceKind: cookies.SourceNone}
				m.client.SetCookies(m.jar)
				m.cfg.CookiesFile = ""
				if err := m.saveConfig(); err != nil {
					m.cookieErr = "Cleared in memory, but failed to update config: " + err.Error()
					m.cookieStatus = ""
				} else {
					m.cookieStatus = "Switched to Public Mode."
					m.cookieErr = ""
				}
				m.selectedSec = defaultSelectedSections(false)
			case 4:
				m.toggleRememberCookie()
			}
		}
		return m, nil

	case screenSyncing:
		if key == "esc" {
			if m.syncCancel != nil {
				m.syncCancel()
				m.syncEv.Message = "Stopping gracefully — preserving .part files & resume cursor..."
			}
		}
		return m, nil

	case screenSummary:
		if key == "enter" || key == "esc" || key == "q" || key == " " {
			m.autoRedirectSeq++
			m.scr = screenMenu
		}
		return m, nil

	case screenSearch:
		switch key {
		case "esc":
			m.searchInput.Blur()
			m.scr = screenMenu
			return m, nil
		case "enter":
			q := strings.TrimSpace(m.searchInput.Value())
			if q == "" {
				return m, nil
			}
			m.searching = true
			m.searchErr = ""
			return m, m.runSearchCmd(q)
		}
		var cmd tea.Cmd
		m.searchInput, cmd = m.searchInput.Update(msg)
		return m, cmd

	case screenArchives:
		switch key {
		case "esc", "q":
			m.scr = screenMenu
			return m, nil
		case "up", "k":
			if m.archiveCursor > 0 {
				m.archiveCursor--
			}
		case "down", "j":
			if m.archiveCursor < 5 {
				m.archiveCursor++
			}
		case "1":
			return m, m.runAuditCmd(false)
		case "2":
			return m, m.runAuditCmd(true)
		case "3":
			return m, m.runOrganizeCmd()
		case "4":
			return m, m.runDedupeCmd(false)
		case "5":
			return m, m.runGalleryCmd()
		case "6":
			m.browserPurpose = "manage_root"
			m.browser = m.openFolderBrowser("Select Archives Root Folder", m.manageRoot)
			m.scr = screenDriveBrowser
		case "enter":
			switch m.archiveCursor {
			case 0:
				return m, m.runAuditCmd(false)
			case 1:
				return m, m.runAuditCmd(true)
			case 2:
				return m, m.runOrganizeCmd()
			case 3:
				return m, m.runDedupeCmd(false)
			case 4:
				return m, m.runGalleryCmd()
			case 5:
				m.browserPurpose = "manage_root"
				m.browser = m.openFolderBrowser("Select Archives Root Folder", m.manageRoot)
				m.scr = screenDriveBrowser
			}
		}
		return m, nil

	case screenDoctor:
		if key == "esc" || key == "q" || key == "enter" {
			m.scr = screenMenu
		} else if key == "r" {
			m.doctorChecks = m.runDoctorChecks()
		}
		return m, nil

	case screenSettings:
		switch key {
		case "esc", "q":
			if err := m.saveConfig(); err != nil {
				m.toastErr = "Could not save preferences: " + err.Error()
			}
			m.scr = screenMenu
			return m, nil
		case "up", "k":
			if m.settingsCursor > 0 {
				m.settingsCursor--
			}
		case "down", "j":
			if m.settingsCursor < 12 {
				m.settingsCursor++
			}
		case "enter", " ":
			switch m.settingsCursor {
			case 0:
				switch config.NormalizeMode(m.cfg.Mode) {
				case "safe":
					m.cfg.Mode = "balanced"
				case "balanced":
					m.cfg.Mode = "fast"
				default:
					m.cfg.Mode = "safe"
				}
				w, d, _ := config.ModePreset(m.cfg.Mode)
				m.cfg.MaxWorkers = w
				m.cfg.DelaySeconds = d
				m.rebuildClient()
			case 1:
				m.cfg.NoZip = !m.cfg.NoZip
			case 2:
				m.cycleLayout()
			case 3:
				m.cfg.WriteManifest = !m.cfg.WriteManifest
			case 4:
				m.cfg.DedupeReels = !m.cfg.DedupeReels
			case 5:
				m.cfg.HardlinkDedupe = !m.cfg.HardlinkDedupe
			case 6:
				m.cfg.TLSFingerprint = !m.cfg.TLSFingerprint
				m.rebuildClient()
			case 7:
				m.cfg.ExtractAudio = !m.cfg.ExtractAudio
			case 8:
				m.cfg.EmbedMetadata = !m.cfg.EmbedMetadata
			case 9:
				m.cfg.Transcribe = !m.cfg.Transcribe
			case 10:
				m.cfg.UseYTDLPFallback = !m.cfg.UseYTDLPFallback
			case 11:
				m.cfg.MaxWorkers++
				if m.cfg.MaxWorkers > 8 {
					m.cfg.MaxWorkers = 1
				}
			case 12:
				m.cfg.DelaySeconds += 0.5
				if m.cfg.DelaySeconds > 5.0 {
					m.cfg.DelaySeconds = 0.0
				}
				m.rebuildClient()
			}
			if err := m.saveConfig(); err != nil {
				m.toastMsg = ""
				m.toastErr = "Could not save preferences: " + err.Error()
			} else {
				m.toastErr = ""
				m.toastMsg = "Saved"
			}
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) saveConfig() error {
	fn := m.saveConfigFunc
	if fn == nil {
		fn = config.Save
	}
	return fn(m.cfg)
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
	if m.cfg.CookiesFile != "" {
		dir := filepath.Dir(m.cfg.CookiesFile)
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			start = dir
		}
	}
	return NewBrowserModel(BrowserSelectCookieFile, "Select Netscape cookies.txt File", start)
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

func (m Model) openTargetInput() (tea.Model, tea.Cmd) {
	m.scr = screenTargetInput
	m.targetErr = ""
	m.recentIdx = 0
	m.targetInput.SetValue("")
	return m, m.targetInput.Focus()
}

func (m Model) openSearch() (tea.Model, tea.Cmd) {
	m.scr = screenSearch
	m.searchErr = ""
	m.searchInput.SetValue("")
	return m, m.searchInput.Focus()
}

func (m *Model) setCompletionPopup(res instagram.SyncResult, err error) {
	handle := m.activeTgt.Raw
	if res.Username != "" {
		handle = "@" + res.Username
	}
	if err != nil {
		m.popupTitle = "Download Paused"
		m.popupDetail = fmt.Sprintf("%s\n\n%s\n\nPress Enter or Esc to dismiss.", handle, err.Error())
		m.popupIsErr = true
		return
	}
	var lines []string
	if res.Complete {
		m.popupTitle = "Archive complete"
		m.popupIsErr = false
		lines = append(lines, fmt.Sprintf("%s archived and ready in your Vault.", handle))
	} else {
		m.popupTitle = "Incomplete archive"
		m.popupIsErr = true
		lines = append(lines, handle)
		for _, sec := range sortedKeys(res.SectionErrors) {
			lines = append(lines, sec+": "+res.SectionErrors[sec])
		}
		if res.StoppedReason != "" {
			lines = append(lines, res.StoppedReason)
		}
	}
	lines = append(lines, fmt.Sprintf("Saved: %d  ·  Skipped: %d  ·  Failed: %d  ·  Size: %s",
		res.Downloaded, res.Skipped, res.Failed, fsutil.FormatBytes(res.BytesDownloaded)))
	if res.OutputPath() != "" {
		lines = append(lines, res.OutputPath())
	}
	if res.GalleryPath != "" {
		lines = append(lines, "Gallery: "+filepath.Base(res.GalleryPath))
	}
	lines = append(lines, "\nPress Enter or Esc to continue.")
	m.popupDetail = strings.Join(lines, "\n")
}

func (m Model) startBrowserLogin() (tea.Model, tea.Cmd) {
	if m.loginBusy {
		return m, nil
	}
	m.loginBusy = true
	m.cookieErr = ""
	m.cookieStatus = "Opening browser window — please sign in to Instagram (complete 2FA if prompted)…"
	cfgDir, err := config.Dir()
	if err != nil {
		m.loginBusy = false
		m.cookieErr = err.Error()
		m.cookieStatus = ""
		return m, nil
	}
	outPath := filepath.Join(cfgDir, "cookies.txt")
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		res, err := browserlogin.InteractiveLogin(ctx, browserlogin.Options{
			OutPath: outPath,
			Timeout: 5 * time.Minute,
		})
		if err != nil {
			return browserLoginDoneMsg{err: err}
		}
		jar, lErr := cookies.LoadFile(res.OutPath)
		return browserLoginDoneMsg{res: res, jar: jar, err: lErr}
	}
}

func (m *Model) applyJar(jar *cookies.Jar, path string) {
	m.jar = jar
	m.client.SetCookies(jar)
	sum := jar.Summary(time.Now())
	if sum.HasSessionID && !sum.Expired {
		m.selectedSec = defaultSelectedSections(true)
		m.cookieStatus = fmt.Sprintf("Loaded %d cookie(s) — sessionid=present! Full sections unlocked.", sum.CookieCount)
		m.cookieErr = ""
		if m.rememberCookie && path != "" {
			m.cfg.CookiesFile = path
			if err := m.saveConfig(); err != nil {
				m.cookieErr = "Loaded cookies, but could not persist path: " + err.Error()
			}
		}
	} else {
		m.cookieStatus = ""
		m.cookieErr = "File loaded, but no active Instagram sessionid cookie found (or expired)."
	}
}

func (m *Model) importFirefox() {
	jar, err := cookies.LoadFromFirefox()
	if err != nil {
		m.cookieErr = err.Error()
		m.cookieStatus = ""
		return
	}
	m.applyJar(jar, "")
}

func (m *Model) toggleRememberCookie() {
	m.rememberCookie = !m.rememberCookie
	if !m.rememberCookie {
		m.cfg.CookiesFile = ""
	} else if m.jar != nil && m.jar.SourceKind == cookies.SourceFile && m.jar.Source != "" {
		m.cfg.CookiesFile = m.jar.Source
	}
	if err := m.saveConfig(); err != nil {
		m.cookieErr = "Could not save cookie preference: " + err.Error()
	}
}

func (m *Model) beginLookupCmd(t target.Target, full bool) tea.Cmd {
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
		sum, err := client.LookupProfile(ctx, t, full, nil)
		return lookupDoneMsg{seq: seq, target: t, summary: sum, err: err}
	}
}

func (m Model) startSync(destDir string) (tea.Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	m.syncCancel = cancel
	ch := make(chan instagram.ProgressEvent, 64)
	m.progCh = ch
	m.syncEv = instagram.ProgressEvent{
		Phase:   instagram.PhaseLookup,
		Message: "Preparing vault archive into " + destDir,
	}
	m.scr = screenSyncing

	var secs []string
	for _, s := range target.AllSections {
		if m.selectedSec[s] {
			secs = append(secs, s)
		}
	}
	if len(secs) == 0 {
		secs = target.PublicDefaultSections
	}

	_, _, retries := config.ModePreset(m.cfg.Mode)
	layoutMode := m.normalizedLayout()
	opts := instagram.SyncOptions{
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

	client := m.client
	tgt := m.activeTgt
	runCmd := func() tea.Msg {
		sink := chanSink{ch: ch}
		res, err := client.SyncTarget(ctx, tgt, opts, sink)
		close(ch)
		return syncDoneMsg{res: res, err: err}
	}
	return m, tea.Batch(runCmd, waitProgressCmd(ch))
}

type chanSink struct {
	ch chan instagram.ProgressEvent
}

func (s chanSink) OnProgress(ev instagram.ProgressEvent) {
	select {
	case s.ch <- ev:
	default:
		// Drop intermediate frame if UI channel is full; never block download workers.
	}
}

func waitProgressCmd(ch <-chan instagram.ProgressEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return syncProgressMsg{ev: ev}
	}
}

func (m Model) runAuditCmd(cleanTemp bool) tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		folders, err := layout.FindArchiveFolders(root)
		if err != nil {
			return auditDoneMsg{err: err}
		}
		var reports []layout.AuditReport
		for _, f := range folders {
			rep, err := layout.AuditFolder(f, cleanTemp)
			if err != nil {
				return auditDoneMsg{err: err}
			}
			reports = append(reports, rep)
		}
		return auditDoneMsg{reports: reports}
	}
}

func (m Model) runOrganizeCmd() tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		folders, err := layout.FindArchiveFolders(root)
		if err != nil {
			return organizeDoneMsg{err: err}
		}
		totalMoved := 0
		for _, f := range folders {
			n, err := layout.OrganizeFlatFiles(f, "posts")
			if err != nil {
				return organizeDoneMsg{err: err}
			}
			totalMoved += n
		}
		return organizeDoneMsg{moved: totalMoved, folders: len(folders)}
	}
}

func (m Model) runSearchCmd(query string) tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		paths, err := store.IndexPaths(root)
		if err != nil {
			return searchDoneMsg{query: query, err: err}
		}
		var all []store.SearchResult
		for _, dbPath := range paths {
			st, oErr := store.Open(dbPath)
			if oErr != nil {
				continue
			}
			hits, sErr := st.Search(ctx, query, 25)
			if sErr == nil && len(hits) == 0 {
				// Auto-index archive folder once if FTS table hasn't been populated yet.
				archName := strings.TrimSuffix(filepath.Base(dbPath), ".reelvault.sqlite3")
				archDir := filepath.Join(root, archName)
				if fi, dErr := os.Stat(archDir); dErr == nil && fi.IsDir() {
					_, _ = st.RebuildFTSFromArchive(ctx, archDir, archName)
					hits, _ = st.Search(ctx, query, 25)
				}
			}
			_ = st.Close()
			all = append(all, hits...)
		}
		return searchDoneMsg{query: query, results: all}
	}
}

func (m Model) runDedupeCmd(apply bool) tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		rep, err := dedupe.Scan(ctx, root, dedupe.Options{MaxDistance: 2, Apply: apply})
		return dedupeDoneMsg{report: rep, err: err}
	}
}

func (m Model) runGalleryCmd() tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		folders, err := layout.FindArchiveFolders(root)
		if err != nil {
			return galleryDoneMsg{err: err}
		}
		generated := 0
		for _, f := range folders {
			if _, gErr := gallery.GenerateStatic(f); gErr == nil {
				generated++
			}
		}
		return galleryDoneMsg{count: generated}
	}
}

func (m Model) runDoctorChecks() []doctor.Check {
	sum := m.jar.Summary(time.Now())
	drives := fsutil.ListDrives()
	dLabels := make([]string, 0, len(drives))
	for _, d := range drives {
		if d.TotalBytes > 0 {
			dLabels = append(dLabels, fmt.Sprintf("%s (%s free)", d.Root, fsutil.FormatBytesUint(d.FreeBytes)))
		} else {
			dLabels = append(dLabels, d.Root)
		}
	}
	tlsProf := "stdlib HTTP/2"
	if m.cfg.TLSFingerprint {
		tlsProf = "Chrome uTLS/HTTP2"
	}
	return doctor.Run(doctor.Options{
		Version:        m.version,
		OutputDir:      m.destDir,
		CookiesSummary: m.jar.String(),
		HasSessionID:   sum.HasSessionID && !sum.Expired,
		AuthSource:     sum.SourceKind,
		FFmpegPath:     m.tools.FFmpeg,
		YTDLPPath:      m.tools.YTDLP,
		ExifToolPath:   m.tools.ExifTool,
		WhisperPath:    m.tools.Whisper,
		TLSProfile:     tlsProf,
		IsTTY:          true,
		ColorEnabled:   !m.theme.NoColor,
		Drives:         dLabels,
	})
}

func (m Model) View() tea.View {
	authBadge := m.theme.BadgePublic.Render("○ PUBLIC MODE")
	if m.jar.IsAuthenticated() {
		authBadge = m.theme.BadgeAuth.Render("● AUTHENTICATED")
	}
	ffLabel := "Zero-Dep MP4"
	if m.ffmpeg != "" {
		ffLabel = "FFmpeg Ready"
	}

	var b strings.Builder
	b.WriteString(m.theme.RenderVaultBanner(m.width, m.version, authBadge, ffLabel))
	b.WriteString("\n\n")

	switch m.scr {
	case screenMenu:
		b.WriteString(m.viewMenu())
	case screenTargetInput:
		b.WriteString(m.viewTargetInput())
	case screenLookup:
		b.WriteString(m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(
			m.theme.RenderBreadcrumb("Vault", "Archive", "Lookup") + "\n\n" +
				m.spin.View() + "  " + m.theme.Value.Render("Inspecting "+m.activeTgt.Raw) + "\n" +
				m.theme.Muted.Render("Fetching profile metadata and inventory…"),
		))
	case screenPreview:
		b.WriteString(m.viewPreview())
	case screenSections:
		b.WriteString(m.viewSections())
	case screenDriveBrowser, screenCookieBrowser:
		b.WriteString(m.browser.View(m.theme, m.width))
	case screenCookies:
		b.WriteString(RenderCookiesVault(m.theme, m.jar, m.cookiesCursor, m.rememberCookie, m.cookieStatus, m.cookieErr, m.width))
	case screenSyncing:
		b.WriteString(RenderContextualProgress(m.theme, m.overallBar, m.fileBar, m.syncEv, m.width))
		b.WriteString("\n\n" + m.theme.RenderHelpBar("Esc", "pause safely (keeps .part files)", "Ctrl+C", "cancel & exit"))
	case screenSummary:
		b.WriteString(m.viewSummary())
	case screenArchives:
		b.WriteString(m.viewArchives())
	case screenSearch:
		b.WriteString(m.viewSearch())
	case screenDoctor:
		b.WriteString(m.viewDoctor())
	case screenSettings:
		b.WriteString(m.viewSettings())
	}

	if m.scr == screenMenu && m.popupTitle != "" {
		b.WriteString("\n\n" + m.renderPopupOverlay())
	}

	v := tea.NewView(b.String())
	v.AltScreen = true
	v.WindowTitle = "ReelVault"
	if m.scr == screenSyncing {
		donePct, _ := m.syncEv.RemainingPercent()
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarDefault, int(donePct))
	}
	return v
}

func (m Model) viewMenu() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault") + "\n")
	destLabel := m.destDir
	if m.cfg.DefaultOutput != "" && isSamePath(m.destDir, m.cfg.DefaultOutput) && filepath.IsAbs(m.cfg.DefaultOutput) {
		destLabel += "  " + m.theme.StatusOK.Render("● saved")
	}
	b.WriteString(m.theme.Muted.Render("Destination  ") + m.theme.Value.Render(destLabel) + "\n")
	b.WriteString(m.theme.Muted.Render("Output       ") + m.theme.RenderChoice(m.formatLabel()) +
		m.theme.Muted.Render("  ·  Layout ") + m.theme.RenderChoice(m.layoutLabel()) +
		m.theme.Muted.Render("  ·  Speed ") + m.theme.Value.Render(config.NormalizeMode(m.cfg.Mode)) + "\n\n")

	items := []struct {
		key, title, desc string
	}{
		{"1", "Archive Profile or Post", "Preview counts, choose sections & save"},
		{"2", "Library & Cleanup", "Audit, dedupe (pHash), gallery & organize"},
		{"3", "Search Archive (FTS5)", "Full-text captions, tags & transcripts"},
		{"4", "Cookies Vault", "cookies.txt, Firefox or browser login"},
		{"5", "Destination Folder", "Browse drives and create subfolders"},
		{"6", "System Diagnostics", "Health, TLS & companion tool check"},
		{"7", "Preferences", "Mode, TLS, ZIP, hardlinks & companions"},
	}

	for i, it := range items {
		row := fmt.Sprintf("%s   %-26s  %s", m.theme.MenuKey.Render(it.key), it.title, m.theme.Muted.Render(it.desc))
		if i == m.menuCursor {
			b.WriteString(m.theme.MenuSelected.Render("▎ "+row) + "\n")
		} else {
			b.WriteString(m.theme.MenuItem.Render("  "+row) + "\n")
		}
	}

	if m.toastMsg != "" {
		b.WriteString("\n" + m.theme.StatusOK.Render("● "+m.toastMsg))
	}
	if m.toastErr != "" {
		b.WriteString("\n" + m.theme.StatusErr.Render("● "+m.toastErr))
	}
	b.WriteString("\n\n" + m.theme.RenderHelpBar("↑↓", "move", "Enter / 1–7", "open", "z", "format", "l", "layout", "Ctrl+C", "quit"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) renderPopupOverlay() string {
	borderColor := colorSuccess
	titleStyle := m.theme.StatusOK
	if m.popupIsErr {
		borderColor = colorCaution
		titleStyle = m.theme.StatusWarn
	}
	card := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(1, 3).
		Width(minInt(m.width-8, 76)).
		Render(titleStyle.Bold(true).Render(m.popupTitle) + "\n\n" + m.theme.Value.Render(m.popupDetail))
	return lipgloss.PlaceHorizontal(minInt(m.width-4, 92), lipgloss.Center, card)
}

func (m Model) viewTargetInput() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Archive", "Target") + "\n\n")
	b.WriteString(m.theme.Label.Render("Enter an Instagram handle, profile URL, post, Reel, story, or numeric ID.") + "\n\n")
	b.WriteString(m.targetInput.View() + "\n")
	if m.targetErr != "" {
		msg := strings.Join(strings.Fields(m.targetErr), " ")
		if len(msg) > 140 {
			msg = msg[:137] + "..."
		}
		b.WriteString("\n" + m.theme.StatusErr.Render("● "+msg))
	}
	if len(m.cfg.RecentTargets) > 0 {
		b.WriteString("\n\n" + m.theme.Muted.Render("Recent  "+strings.Join(m.cfg.RecentTargets[:minInt(len(m.cfg.RecentTargets), 5)], " · ")+"  (Tab fills latest)"))
	}
	b.WriteString("\n\n" + m.theme.RenderHelpBar("Enter", "preview", "Tab", "fill recent", "Esc", "back"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) viewPreview() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Archive", "Preview") + "\n\n")
	if m.preview.SingleMedia != nil {
		sm := m.preview.SingleMedia
		b.WriteString(m.theme.Value.Render(fmt.Sprintf("%s  @%s", strings.ToUpper(string(m.activeTgt.MediaKind)), sm.OwnerUser)) + "\n")
		b.WriteString(m.theme.Muted.Render(fmt.Sprintf("ID %s  ·  %d slide(s)", sm.PostID, len(sm.Slides))) + "\n")
		if sm.Caption != "" {
			b.WriteString("\n" + m.theme.Label.Render(fsutil.MiddleEllipsis(strings.ReplaceAll(sm.Caption, "\n", " "), 72)) + "\n")
		}
	} else if p := m.preview.Profile; p != nil {
		badge := "Public"
		if p.IsPrivate {
			badge = "Private"
		}
		ver := ""
		if p.IsVerified {
			ver = " " + m.theme.StatusInfo.Render("✓")
		}
		b.WriteString(m.theme.Title.Render("@"+p.Username) + ver + m.theme.Label.Render("  "+p.FullName) + "\n")
		b.WriteString(m.theme.Muted.Render(fmt.Sprintf("ID %d  ·  %s  ·  %d followers  ·  %d following  ·  %d media",
			p.ID, badge, p.FollowerCount, p.FollowingCount, p.MediaCount)) + "\n\n")

		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-14s", "Posts scanned")), m.theme.Value.Render(formatEstimate(m.preview.PostsCount))))
		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-14s", "Reels count")), m.theme.Value.Render(formatEstimate(m.preview.ReelsCount))))
		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-14s", "Videos seen")), m.theme.Value.Render(fmt.Sprintf("%s  (%d carousels)", formatEstimate(m.preview.VideosCount), m.preview.CarouselCount))))
	}

	var chosen []string
	for _, s := range target.AllSections {
		if m.selectedSec[s] {
			chosen = append(chosen, s)
		}
	}
	b.WriteString("\n" + m.theme.RenderDivider(minInt(m.width-12, 82)) + "\n")
	b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-14s", "Sections")), m.theme.Value.Render(strings.Join(chosen, " · "))))
	b.WriteString(fmt.Sprintf("%s  %s  %s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-14s", "Output")), m.theme.RenderChoice(m.formatLabel()), m.theme.Muted.Render("·  Layout"), m.theme.RenderChoice(m.layoutLabel())))
	b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-14s", "Destination")), m.theme.Value.Render(m.destDir)))

	for _, w := range m.preview.Warnings {
		b.WriteString("\n" + m.theme.StatusWarn.Render("● "+w))
	}
	b.WriteString("\n\n" + m.theme.RenderHelpBar("Enter", "destination", "z", "format", "l", "layout", "s", "sections", "f", "full scan", "c", "cookies", "Esc", "back"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func formatEstimate(e instagram.CountEstimate) string {
	if !e.Known {
		if e.Note != "" {
			return "unknown (" + e.Note + ")"
		}
		return "unknown"
	}
	if e.Partial {
		return fmt.Sprintf("%d+ (quick preview)", e.Count)
	}
	return fmt.Sprintf("%d (exact)", e.Count)
}

func (m Model) viewSections() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Archive", "Sections") + "\n\n")
	for i, s := range target.AllSections {
		pill := m.theme.RenderToggle(m.selectedSec[s], "On ", "Off")
		note := ""
		if target.IsAuthOnly(s) && !m.jar.IsAuthenticated() {
			note = "  ·  requires cookies.txt"
		}
		line := fmt.Sprintf("%s   %-12s%s", pill, s, m.theme.Muted.Render(note))
		if i == m.secCursor {
			b.WriteString(m.theme.MenuSelected.Render("▎ "+line) + "\n")
		} else {
			b.WriteString(m.theme.MenuItem.Render("  "+line) + "\n")
		}
	}
	b.WriteString("\n" + m.theme.RenderHelpBar("↑↓", "move", "Space", "toggle", "a", "all", "p", "public", "Enter", "done"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) viewSummary() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Archive", "Summary") + "\n\n")
	if m.syncErr != nil {
		b.WriteString(m.theme.StatusErr.Render("● Stopped — "+m.syncErr.Error()) + "\n\n")
	} else if m.syncRes.Complete {
		b.WriteString(m.theme.StatusOK.Render("● Archive complete") + "\n\n")
	} else {
		b.WriteString(m.theme.StatusWarn.Render("● Partial / Paused") + "\n\n")
	}
	r := m.syncRes
	if r.ArchiveDir != "" {
		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-13s", "Folder")), m.theme.Value.Render(r.ArchiveDir)))
	}
	if r.ZipPath != "" {
		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-13s", "ZIP Archive")), m.theme.Value.Render(r.ZipPath)))
	}
	if r.GalleryPath != "" {
		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-13s", "Gallery")), m.theme.Value.Render(r.GalleryPath)))
	}
	if r.CatalogPath != "" {
		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-13s", "Catalog")), m.theme.Value.Render(r.CatalogPath)))
	}
	if r.ManifestPath != "" {
		b.WriteString(fmt.Sprintf("%s  %s\n", m.theme.Label.Render(fmt.Sprintf("%-13s", "Manifest")), m.theme.Value.Render(r.ManifestPath)))
	}
	b.WriteString("\n" + fmt.Sprintf("%s %s    %s %s    %s %s    %s %s    %s %s\n",
		m.theme.Muted.Render("Saved"), m.theme.StatusOK.Render(fmt.Sprintf("%d", r.Downloaded)),
		m.theme.Muted.Render("Skipped"), m.theme.Value.Render(fmt.Sprintf("%d", r.Skipped)),
		m.theme.Muted.Render("Failed"), failedStyle(m.theme, r.Failed),
		m.theme.Muted.Render("Data"), m.theme.Value.Render(fsutil.FormatBytes(r.BytesDownloaded)),
		m.theme.Muted.Render("Elapsed"), m.theme.Value.Render(fsutil.FormatDuration(r.Elapsed)),
	))
	if r.StoppedReason != "" {
		b.WriteString("\n" + m.theme.StatusWarn.Render("● "+r.StoppedReason))
	}
	for _, sec := range sortedKeys(r.SectionErrors) {
		b.WriteString("\n" + m.theme.StatusWarn.Render(fmt.Sprintf("  ·  %s: %s", sec, r.SectionErrors[sec])))
	}
	b.WriteString("\n\n" + m.theme.Muted.Render("Auto-returning to Vault menu in 3s with confirmation popup…"))
	b.WriteString("\n" + m.theme.RenderHelpBar("Enter / Esc", "return to Vault now", "Ctrl+C", "quit"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) viewSearch() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Search (FTS5)") + "\n\n")
	b.WriteString(m.theme.Muted.Render("Root  ") + m.theme.Value.Render(m.manageRoot) + "\n\n")
	b.WriteString(m.searchInput.View() + "\n")
	if m.searching {
		b.WriteString("\n" + m.spin.View() + "  " + m.theme.Value.Render("Searching SQLite FTS5 indexes…"))
	} else if m.searchErr != "" {
		b.WriteString("\n" + m.theme.StatusErr.Render("● "+m.searchErr))
	} else if m.searchQuery != "" {
		b.WriteString("\n" + m.theme.Muted.Render(fmt.Sprintf("%d match(es) for %q", len(m.searchHits), m.searchQuery)) + "\n")
		limit := minInt(len(m.searchHits), 12)
		for i := 0; i < limit; i++ {
			h := m.searchHits[i]
			snip := fsutil.MiddleEllipsis(h.Snippet, 52)
			sec := h.Section
			if sec == "" {
				sec = "posts"
			}
			b.WriteString(fmt.Sprintf("  %s  %-14s  %-7s  %-10s  %s\n",
				m.theme.StatusInfo.Render("·"), "@"+h.Username, m.theme.Muted.Render(sec), h.TakenAt, m.theme.Value.Render(snip)))
		}
	}
	b.WriteString("\n\n" + m.theme.RenderHelpBar("Enter", "search", "Esc", "back"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) viewArchives() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Library") + "\n")
	b.WriteString(m.theme.Muted.Render("Root  ") + m.theme.Value.Render(m.manageRoot) + "\n\n")
	opts := []string{
		"Audit All Archives (check 0-byte, temp & JSON)",
		"Clean Leftover .part / .temp / .ytdl Files",
		"Organize Flat Files into Numbered Folders",
		"Scan Duplicates (SHA-256 + pHash preview)",
		"Generate Offline gallery.html for All Archives",
		"Change Library Root Folder",
	}
	for i, o := range opts {
		keyBadge := m.theme.MenuKey.Render(fmt.Sprintf("%d", i+1))
		row := keyBadge + "   " + o
		if i == m.archiveCursor {
			b.WriteString(m.theme.MenuSelected.Render("▎ "+row) + "\n")
		} else {
			b.WriteString(m.theme.MenuItem.Render("  "+row) + "\n")
		}
	}
	if m.toastMsg != "" {
		b.WriteString("\n" + m.theme.StatusOK.Render("● "+m.toastMsg))
	}
	if m.toastErr != "" {
		b.WriteString("\n" + m.theme.StatusErr.Render("● "+m.toastErr))
	}
	if len(m.auditReports) > 0 {
		b.WriteString("\n\n" + m.theme.RenderDivider(minInt(m.width-12, 82)) + "\n")
		for _, rep := range m.auditReports {
			status := m.theme.StatusOK.Render("● OK  ")
			if !rep.Healthy() {
				status = m.theme.StatusWarn.Render("● WARN")
			}
			b.WriteString(fmt.Sprintf("  %s  %-22s  %4d media   %9s   %s\n",
				status, filepath.Base(rep.Folder), rep.MediaFiles, fsutil.FormatBytes(rep.TotalBytes),
				m.theme.Muted.Render(fmt.Sprintf("0b:%d temp:%d bad:%d cleaned:%d",
					len(rep.ZeroByteFiles), len(rep.TempFiles), len(rep.CorruptJSON), rep.CleanedFiles))))
		}
	}
	b.WriteString("\n" + m.theme.RenderHelpBar("↑↓", "move", "Enter", "run", "Esc", "back"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) viewDoctor() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Diagnostics") + "\n\n")
	for _, c := range m.doctorChecks {
		var badge string
		switch c.Status {
		case doctor.StatusOK:
			badge = m.theme.StatusOK.Render("● OK  ")
		case doctor.StatusWarn:
			badge = m.theme.StatusWarn.Render("● WARN")
		case doctor.StatusFail:
			badge = m.theme.StatusErr.Render("● FAIL")
		default:
			badge = m.theme.StatusInfo.Render("● INFO")
		}
		b.WriteString(fmt.Sprintf("  %s   %-18s  %s\n", badge, m.theme.Label.Render(c.Name), m.theme.Value.Render(c.Detail)))
	}
	b.WriteString("\n" + m.theme.RenderHelpBar("r", "re-run", "Esc / Enter", "back"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) viewSettings() string {
	var b strings.Builder
	b.WriteString(m.theme.RenderBreadcrumb("Vault", "Preferences") + "\n\n")
	rows := []struct {
		label, val string
	}{
		{"Speed Mode", m.theme.Value.Render(fmt.Sprintf("%s  (safe / balanced / fast)", config.NormalizeMode(m.cfg.Mode)))},
		{"Output format", m.theme.RenderChoice(m.formatLabel())},
		{"Folder layout", m.theme.RenderChoice(m.layoutLabel()) + m.theme.Muted.Render("  (clean / organized / flat)")},
		{"Write Manifest JSON", m.theme.RenderToggle(m.cfg.WriteManifest, "On", "Off")},
		{"Deduplicate Reels", m.theme.RenderToggle(m.cfg.DedupeReels, "On", "Off")},
		{"Hardlink Dedupe", m.theme.RenderToggle(m.cfg.HardlinkDedupe, "On", "Off")},
		{"Chrome TLS Fingerprint", m.theme.RenderToggle(m.cfg.TLSFingerprint, "On", "Off")},
		{"Extract Audio (FFmpeg)", m.theme.RenderToggle(m.cfg.ExtractAudio, "On", "Off")},
		{"Embed Metadata (Exif)", m.theme.RenderToggle(m.cfg.EmbedMetadata, "On", "Off")},
		{"Transcribe (Whisper)", m.theme.RenderToggle(m.cfg.Transcribe, "On", "Off")},
		{"yt-dlp Fallback", m.theme.RenderToggle(m.cfg.UseYTDLPFallback, "On", "Off")},
		{"Download Workers", m.theme.Value.Render(fmt.Sprintf("%d concurrent", m.cfg.MaxWorkers))},
		{"API Polite Delay", m.theme.Value.Render(fmt.Sprintf("%.1fs", m.cfg.DelaySeconds))},
	}
	for i, r := range rows {
		line := fmt.Sprintf("%-22s  %s", r.label, r.val)
		if i == m.settingsCursor {
			b.WriteString(m.theme.MenuSelected.Render("▎ "+line) + "\n")
		} else {
			b.WriteString(m.theme.MenuItem.Render("  "+line) + "\n")
		}
	}
	if m.toastMsg != "" {
		b.WriteString("\n" + m.theme.StatusOK.Render("● "+m.toastMsg))
	}
	if m.toastErr != "" {
		b.WriteString("\n" + m.theme.StatusErr.Render("● "+m.toastErr))
	}
	b.WriteString("\n" + m.theme.RenderHelpBar("↑↓", "move", "Enter / Space", "change", "Esc", "save & back"))
	return m.theme.PanelActive.Width(minInt(m.width-4, 92)).Render(b.String())
}

func (m Model) formatLabel() string {
	if m.cfg.NoZip {
		return "Folder"
	}
	return "ZIP file"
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
		return "Organized"
	case layout.LayoutFlat:
		return "Flat"
	default:
		return "Clean"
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

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
