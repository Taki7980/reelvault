package tui

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/doctor"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

func keyMsg(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Text: string(code)}
}

func makeAuthJar() *cookies.Jar {
	return &cookies.Jar{
		SourceKind: cookies.SourceFile,
		Source:     "cookies.txt",
		Cookies: []cookies.Cookie{
			{Domain: ".instagram.com", Name: "sessionid", Value: "redacted-test-session", Expires: time.Now().Add(24 * time.Hour).Unix()},
			{Domain: ".instagram.com", Name: "csrftoken", Value: "redacted-csrf", Expires: time.Now().Add(24 * time.Hour).Unix()},
		},
	}
}

func newTestModel(cfg config.Config, jar *cookies.Jar) Model {
	m := NewModel("1.2.0", cfg, jar, true)
	m.saveConfigFunc = func(config.Config) error { return nil }
	m.openPathFunc = func(string) error { return nil }
	m.saveLoginFunc = func(*cookies.Jar) (string, error) { return "login.dat", nil }
	m.deleteLoginFunc = func() error { return nil }
	m.checkLoginFunc = answering(instagram.SessionUnknown)
	return m
}

func TestHomeInputReceivesTypingAndOnlyCtrlCQuits(t *testing.T) {
	m := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})

	// Typing printable keys (including q, j, k) goes directly to the Home input.
	for _, r := range "qjk_natgeo" {
		next, cmd := m.Update(keyMsg(r))
		m = next.(Model)
		if cmd != nil {
			t.Fatalf("typing %q on Home must not quit or run a command", r)
		}
	}
	if got := m.targetInput.Value(); got != "qjk_natgeo" {
		t.Fatalf("input value = %q, want %q", got, "qjk_natgeo")
	}

	// Esc on Home must NOT quit.
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if cmd != nil || m.scr != screenHome {
		t.Fatalf("Esc on Home must not quit: scr=%v cmd=%v", m.scr, cmd)
	}

	// Move down to menu and press q and Esc: still must NOT quit.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = next.(Model)
	if m.homeCursor == 0 {
		t.Fatal("expected Down to move focus off input to menu")
	}
	next, cmd = m.Update(keyMsg('q'))
	m = next.(Model)
	if cmd != nil || m.scr != screenHome {
		t.Fatalf("q on Home menu must not quit: scr=%v cmd=%v", m.scr, cmd)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if cmd != nil || m.scr != screenHome || m.homeCursor != 0 {
		t.Fatalf("Esc on Home menu should return focus to input without quitting: scr=%v cursor=%d cmd=%v", m.scr, m.homeCursor, cmd)
	}

	// Ctrl+C MUST emit tea.Quit.
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("expected Ctrl+C to return tea.Quit cmd")
	}
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected tea.QuitMsg from Ctrl+C")
	}
}

func TestHomeShowsSignInBenefitWhenSignedOut(t *testing.T) {
	m := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})
	view := m.View().Content
	if !strings.Contains(view, "Signed out") {
		t.Fatalf("expected Signed out indicator on Home:\n%s", view)
	}
	for _, want := range []string{"stories", "highlights", "reposts", "tagged", "saved"} {
		if !strings.Contains(strings.ToLower(view), want) {
			t.Fatalf("expected Home signed-out line to mention %q:\n%s", want, view)
		}
	}
}

func TestLookupFailureKeepsTypedText(t *testing.T) {
	m := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})
	m.targetInput.SetValue("@missinguser")
	m.scr = screenLookup
	m.lookupSeq = 3

	next, _ := m.Update(lookupDoneMsg{seq: 3, err: errors.New("404 not found")})
	m = next.(Model)
	if m.scr != screenHome {
		t.Fatalf("expected return to screenHome on lookup failure, got %v", m.scr)
	}
	if got := m.targetInput.Value(); got != "@missinguser" {
		t.Fatalf("typed text lost on lookup failure: got %q", got)
	}
	if !strings.Contains(m.View().Content, "Check the spelling") {
		t.Fatalf("expected helpful next-step hint on lookup error:\n%s", m.View().Content)
	}
}

func TestChecklistToggleAllNoneAndPersistence(t *testing.T) {
	var savedCfg config.Config
	saveCalls := 0

	cfg := config.Defaults()
	cfg.DefaultOutput = t.TempDir()
	m := newTestModel(cfg, makeAuthJar())
	m.saveConfigFunc = func(c config.Config) error {
		saveCalls++
		savedCfg = c
		return nil
	}
	m.activeTgt = target.Target{Kind: target.KindProfile, Raw: "@natgeo", Username: "natgeo"}
	m.preview = instagram.PreviewSummary{
		Profile:    &instagram.ProfileInfo{Username: "natgeo", FullName: "National Geographic", FollowerCount: 12000, MediaCount: 412},
		PostsCount: instagram.CountEstimate{Known: true, Exact: true, Count: 412},
	}
	m.openChooseScreen()

	// Press 'n' -> none selected
	next, _ := m.Update(keyMsg('n'))
	m = next.(Model)
	if len(m.selectedSectionsOrdered()) != 0 {
		t.Fatalf("expected 0 sections after n, got %v", m.selectedSectionsOrdered())
	}

	// Pressing Enter with nothing selected MUST NOT start and shows a hint
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.scr != screenChoose || cmd != nil {
		t.Fatalf("Enter with nothing selected should stay on Choose: scr=%v cmd=%v", m.scr, cmd)
	}
	if !strings.Contains(m.View().Content, "Pick at least one") {
		t.Fatalf("expected hint when pressing Enter with nothing selected:\n%s", m.View().Content)
	}

	// Space toggles cursor 0 (posts) ON and saves via saveConfigFunc
	next, _ = m.Update(keyMsg(' '))
	m = next.(Model)
	if !slices.Equal(savedCfg.Sections, []string{"posts"}) {
		t.Fatalf("expected saved sections [posts], got %v", savedCfg.Sections)
	}
	if saveCalls == 0 {
		t.Fatal("expected saveConfigFunc to be called")
	}

	// Press 'a' -> selects all 8 sections and saves
	next, _ = m.Update(keyMsg('a'))
	m = next.(Model)
	if len(m.selectedSectionsOrdered()) != len(target.AllSections) {
		t.Fatalf("expected all %d sections selected after a, got %v", len(target.AllSections), m.selectedSectionsOrdered())
	}
	if len(savedCfg.Sections) != len(target.AllSections) {
		t.Fatalf("expected all sections saved to config, got %v", savedCfg.Sections)
	}

	// Restore selection from saved config in a brand-new Model, with an unknown section ignored.
	cfg2 := config.Defaults()
	cfg2.Sections = []string{"posts", "igtv", "made_up_section", "reposts"}
	m2 := newTestModel(cfg2, makeAuthJar())
	m2.openChooseScreen()
	got := m2.selectedSectionsOrdered()
	if !slices.Equal(got, []string{"posts", "reposts"}) {
		t.Fatalf("restored sections = %v, want [posts reposts] (unknown names ignored)", got)
	}

	// Config containing ONLY unknown section names falls back to defaults.
	cfg3 := config.Defaults()
	cfg3.Sections = []string{"igtv", "unknown"}
	m3 := newTestModel(cfg3, &cookies.Jar{SourceKind: cookies.SourceNone})
	m3.openChooseScreen()
	if !m3.selectedSec["posts"] || !m3.selectedSec["reels"] || !m3.selectedSec["profile"] {
		t.Fatalf("expected public defaults when saved sections are all unknown, got %v", m3.selectedSec)
	}
}

func TestLockedSectionsWhenSignedOutAndSignInReturn(t *testing.T) {
	cfg := config.Defaults()
	cfg.DefaultOutput = t.TempDir()
	m := newTestModel(cfg, &cookies.Jar{SourceKind: cookies.SourceNone})
	m.activeTgt = target.Target{Kind: target.KindProfile, Raw: "@natgeo", Username: "natgeo"}
	m.preview = instagram.PreviewSummary{
		Profile: &instagram.ProfileInfo{Username: "natgeo", MediaCount: 100},
	}
	m.openChooseScreen()

	view := m.View().Content
	if !strings.Contains(view, "needs sign in") || !strings.Contains(view, "locked") {
		t.Fatalf("expected locked indicator for auth-only sections:\n%s", view)
	}

	// Move cursor to Reposts (index 2) and press Space
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = next.(Model)
	next, _ = m.Update(keyMsg(' '))
	m = next.(Model)

	if m.selectedSec["reposts"] {
		t.Fatal("locked section must not become checked when signed out")
	}
	if !strings.Contains(m.View().Content, "Press i to sign in") {
		t.Fatalf("expected sign-in prompt after Space on locked section:\n%s", m.View().Content)
	}

	// Pressing 'i' opens Sign in, and Esc (or sign-in completion) returns to Choose
	next, _ = m.Update(keyMsg('i'))
	m = next.(Model)
	if m.scr != screenAuth {
		t.Fatalf("expected screenAuth after i, got %v", m.scr)
	}
	// Simulate successful browser login completion returning to Choose and unlocking Reposts
	next, _ = m.Update(browserLoginDoneMsg{jar: makeAuthJar()})
	m = next.(Model)
	if m.scr != screenChoose {
		t.Fatalf("expected automatic return to screenChoose after sign in, got %v", m.scr)
	}
	if !m.selectedSec["reposts"] {
		t.Fatal("expected previously requested Reposts section to unlock and be checked after sign in")
	}
}

func TestFolderBrowserNotOpenedWhenFolderConfigured(t *testing.T) {
	dest := t.TempDir()
	cfg := config.Defaults()
	cfg.DefaultOutput = dest
	m := newTestModel(cfg, &cookies.Jar{SourceKind: cookies.SourceNone})
	m.activeTgt = target.Target{Kind: target.KindProfile, Raw: "@natgeo", Username: "natgeo"}
	m.preview = instagram.PreviewSummary{
		Profile: &instagram.ProfileInfo{Username: "natgeo"},
	}
	m.openChooseScreen()

	// Destination is shown on Choose screen
	if !strings.Contains(m.View().Content, "Save to") {
		t.Fatalf("expected Save to folder line on Choose:\n%s", m.View().Content)
	}

	// Enter starts download directly WITHOUT opening folder browser
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.scr != screenSyncing {
		t.Fatalf("expected Enter to start download directly when folder is configured, got scr=%v", m.scr)
	}
	if m.syncCancel != nil {
		m.syncCancel()
	}

	// When no usable folder is configured, Enter opens folder browser
	cfgEmpty := config.Defaults()
	cfgEmpty.DefaultOutput = ""
	mEmpty := newTestModel(cfgEmpty, &cookies.Jar{SourceKind: cookies.SourceNone})
	mEmpty.activeTgt = target.Target{Kind: target.KindProfile, Raw: "@natgeo", Username: "natgeo"}
	mEmpty.preview = instagram.PreviewSummary{Profile: &instagram.ProfileInfo{Username: "natgeo"}}
	mEmpty.openChooseScreen()
	next, _ = mEmpty.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mEmpty = next.(Model)
	if mEmpty.scr != screenDriveBrowser {
		t.Fatalf("expected folder browser when no folder is configured, got scr=%v", mEmpty.scr)
	}
}

func TestDirectPostLinkSkipsChecklist(t *testing.T) {
	cfg := config.Defaults()
	cfg.DefaultOutput = t.TempDir()
	m := newTestModel(cfg, &cookies.Jar{SourceKind: cookies.SourceNone})
	m.activeTgt = target.Target{Kind: target.KindMedia, MediaKind: target.MediaReel, Shortcode: "ABC1234", Raw: "https://instagram.com/reel/ABC1234/"}
	m.preview = instagram.PreviewSummary{
		SingleMedia: &instagram.MediaItem{OwnerUser: "natgeo", Shortcode: "ABC1234", IsVideo: true, Slides: []instagram.Slide{{Index: 1}}},
	}
	m.openChooseScreen()

	view := m.View().Content
	if strings.Contains(view, "What to save") {
		t.Fatalf("direct post/reel link must skip checklist:\n%s", view)
	}
	if !strings.Contains(view, "Reel by @natgeo") || !strings.Contains(view, "Save to") {
		t.Fatalf("direct link Choose screen missing item details or folder:\n%s", view)
	}
}

func TestDownloadStopConfirmationAndGracefulCtrlC(t *testing.T) {
	m := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})
	cancelled := false
	m.scr = screenSyncing
	m.syncSeq = 1
	m.syncCancel = func() { cancelled = true }

	// First Esc asks confirmation without stopping yet
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if cancelled || !m.confirmStop {
		t.Fatalf("first Esc should ask confirmation, not cancel immediately: cancelled=%v confirm=%v", cancelled, m.confirmStop)
	}
	if !strings.Contains(m.View().Content, "Stop? Files already saved are kept") {
		t.Fatalf("expected stop confirmation text:\n%s", m.View().Content)
	}

	// Second Esc keeps going
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if cancelled || m.confirmStop {
		t.Fatalf("Esc on confirmation should resume: cancelled=%v confirm=%v", cancelled, m.confirmStop)
	}

	// Esc then Enter stops the download
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if !cancelled || !m.stopping {
		t.Fatalf("Enter on confirmation should stop download: cancelled=%v stopping=%v", cancelled, m.stopping)
	}

	// Graceful Ctrl+C during active sync waits for syncDoneMsg before quitting
	m2 := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})
	cancelled2 := false
	m2.scr = screenSyncing
	m2.syncSeq = 2
	m2.syncCancel = func() { cancelled2 = true }
	next, cmd := m2.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m2 = next.(Model)
	if !cancelled2 || !m2.quitting || cmd != nil {
		t.Fatalf("expected graceful Ctrl+C wait: cancelled=%v quitting=%v cmd=%v", cancelled2, m2.quitting, cmd)
	}
	_, cmd = m2.Update(syncDoneMsg{seq: 2})
	if cmd == nil {
		t.Fatal("expected syncDoneMsg while quitting to emit tea.Quit")
	}
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Fatal("expected tea.QuitMsg after clean stop")
	}
}

func TestResultScreenStaysUntilKeyAndShowsDetails(t *testing.T) {
	opened := ""
	m := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})
	m.openPathFunc = func(p string) error {
		opened = p
		return nil
	}
	m.scr = screenSyncing
	m.syncSeq = 1
	res := instagram.SyncResult{
		ArchiveDir:      `D:\Instagram\natgeo`,
		GalleryPath:     `D:\Instagram\natgeo\gallery.html`,
		Complete:        true,
		Downloaded:      214,
		Skipped:         1032,
		BytesDownloaded: 45 * 1024 * 1024,
		Elapsed:         75 * time.Second,
		SectionItems:    map[string]int64{"posts": 412, "reels": 180},
		Notes:           []string{"Instagram reported 3 fewer posts than profile count."},
		SectionErrors:   map[string]string{"stories": "429 rate limited"},
		Unavailable:     []instagram.UnavailableItem{{Section: "posts", ID: "998877", Reason: "deleted by owner"}},
	}

	next, cmd := m.Update(syncDoneMsg{seq: 1, res: res})
	m = next.(Model)
	if m.scr != screenResult {
		t.Fatalf("expected screenResult, got %v", m.scr)
	}
	// Result screen MUST NOT schedule any automatic redirect timer!
	if cmd != nil {
		t.Fatalf("Result screen must stay until user presses a key (no auto-redirect cmd), got cmd=%v", cmd)
	}

	// Render with enough height to inspect all sections
	m.width = 90
	m.height = 40
	view := m.View().Content
	for _, want := range []string{
		"Done. 214 new files saved, 1,032 were already there.",
		"Posts",
		"412 files",
		"Notes",
		"Problems",
		"Next step:",
		"Deleted on Instagram (1)",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("Result view missing %q:\n%s", want, view)
		}
	}

	// 'o' opens folder, 'g' opens gallery, Enter returns Home
	next, _ = m.Update(keyMsg('o'))
	m = next.(Model)
	if opened != res.ArchiveDir {
		t.Fatalf("o opened %q, want %q", opened, res.ArchiveDir)
	}
	next, _ = m.Update(keyMsg('g'))
	m = next.(Model)
	if opened != res.GalleryPath {
		t.Fatalf("g opened %q, want %q", opened, res.GalleryPath)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.scr != screenHome {
		t.Fatalf("Enter on Result should return to Home, got %v", m.scr)
	}
}

func TestSettingsLayoutLabelsAndAdvancedGroup(t *testing.T) {
	cfg := config.Defaults()
	m := newTestModel(cfg, &cookies.Jar{SourceKind: cookies.SourceNone})
	m.scr = screenSettings

	// Open Advanced group (last row of main settings)
	m.settingsCursor = len(m.mainSettingsRows()) - 1
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if !m.settingsAdvanced {
		t.Fatal("expected Advanced settings group to open")
	}

	// Row 0 in Advanced is Folder layout: cycles clean -> organized -> flat -> clean
	wantLabels := []struct {
		layout string
		label  string
	}{
		{"clean", "Simple (one folder per type)"},
		{"organized", "By media type"},
		{"flat", "Everything in one folder"},
	}
	for _, wl := range wantLabels {
		if m.cfg.Layout != wl.layout {
			t.Fatalf("layout = %q, want %q", m.cfg.Layout, wl.layout)
		}
		if !strings.Contains(m.View().Content, wl.label) {
			t.Fatalf("expected layout label %q in Advanced settings:\n%s", wl.label, m.View().Content)
		}
		next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = next.(Model)
	}
}

func TestStaleLookupIgnored(t *testing.T) {
	m := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})
	m.scr = screenLookup
	m.lookupSeq = 2
	next, _ := m.Update(lookupDoneMsg{seq: 1})
	m = next.(Model)
	if m.scr != screenLookup {
		t.Fatalf("stale lookup hijacked screen to %v", m.scr)
	}
}

func TestDestinationPersistenceRoundTripAndSaveError(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	chosen := filepath.Join(t.TempDir(), "InstagramSaves")

	m := newTestModel(config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone})
	m.saveConfigFunc = func(c config.Config) error {
		return config.SaveTo(cfgPath, c)
	}

	m.scr = screenDriveBrowser
	m.browserPurpose = "choose_dest"
	m.browser = m.openFolderBrowser("Choose Save Folder", t.TempDir())
	m.browser.Done = true
	m.browser.Selected = chosen

	next, _ := m.Update(keyMsg('x'))
	m = next.(Model)
	if m.scr != screenChoose || !isSamePath(m.destDir, chosen) || !isSamePath(m.cfg.DefaultOutput, chosen) {
		t.Fatalf("expected saved destination %s on Choose, got scr=%v dest=%s cfg=%s", chosen, m.scr, m.destDir, m.cfg.DefaultOutput)
	}

	loaded, err := config.LoadFrom(cfgPath)
	if err != nil {
		t.Fatalf("LoadFrom error: %v", err)
	}
	if !isSamePath(loaded.DefaultOutput, chosen) {
		t.Fatalf("persisted DefaultOutput = %q, want %q", loaded.DefaultOutput, chosen)
	}

	// On save failure, DefaultOutput rolls back and shows hint
	prevDefault := m.cfg.DefaultOutput
	m.saveConfigFunc = func(config.Config) error { return errors.New("disk full") }
	m.scr = screenDriveBrowser
	m.browserPurpose = "choose_dest"
	m.browser = m.openFolderBrowser("Choose Save Folder", t.TempDir())
	m.browser.Done = true
	m.browser.Selected = filepath.Join(t.TempDir(), "Other")
	next, _ = m.Update(keyMsg('x'))
	m = next.(Model)
	if !strings.Contains(m.chooseHint, "disk full") {
		t.Fatalf("expected disk full error message, got %q", m.chooseHint)
	}
	if !isSamePath(m.cfg.DefaultOutput, prevDefault) {
		t.Fatalf("expected cfg.DefaultOutput rolled back to %s, got %s", prevDefault, m.cfg.DefaultOutput)
	}
}

func TestBrowserSubfolderNavigationAndCreation(t *testing.T) {
	root := t.TempDir()
	b := NewBrowserModel(BrowserSelectFolder, "Save Location", root)
	if b.Stage != stageEntries || b.Current != root {
		t.Fatalf("expected entries stage at %s, got stage=%v cur=%s", root, b.Stage, b.Current)
	}

	_ = b.Update(keyMsg('n'))
	if b.Stage != stageNewFolder {
		t.Fatalf("expected stageNewFolder, got %v", b.Stage)
	}
	for _, r := range "MyDownloads" {
		_ = b.Update(keyMsg(r))
	}
	_ = b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if b.Stage != stageEntries || !strings.HasSuffix(b.Current, "MyDownloads") {
		t.Fatalf("expected created & entered MyDownloads, got stage=%v cur=%s err=%s", b.Stage, b.Current, b.ErrMsg)
	}

	_ = b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !b.Done || !isSamePath(b.Selected, b.Current) {
		t.Fatalf("expected browser Done via Enter on Save here row, got done=%v sel=%s cur=%s err=%s", b.Done, b.Selected, b.Current, b.ErrMsg)
	}
}

func TestBrowserPastePathValidationAndCookieCheck(t *testing.T) {
	dir := t.TempDir()
	b := NewBrowserModel(BrowserSelectFolder, "Save Location", dir)
	_ = b.Update(keyMsg('p'))
	if b.Stage != stagePastePath {
		t.Fatalf("expected stagePastePath, got %v", b.Stage)
	}

	b.input.SetValue("   ")
	_ = b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if b.Stage != stagePastePath || b.ErrMsg == "" || b.Done {
		t.Fatalf("expected inline error on empty path, got stage=%v err=%q done=%v", b.Stage, b.ErrMsg, b.Done)
	}

	targetDir := filepath.Join(dir, "QuotedDest")
	b.input.SetValue(`"` + targetDir + `"`)
	_ = b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !b.Done || !isSamePath(b.Selected, targetDir) {
		t.Fatalf("expected Done with %s, got done=%v sel=%s err=%s", targetDir, b.Done, b.Selected, b.ErrMsg)
	}

	cb := NewBrowserModel(BrowserSelectCookieFile, "Pick Cookies", dir)
	_ = cb.Update(keyMsg('p'))
	cb.input.SetValue(filepath.Join(dir, "missing.txt"))
	_ = cb.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cb.Done || cb.ErrMsg == "" {
		t.Fatalf("expected missing cookie error, got done=%v err=%q", cb.Done, cb.ErrMsg)
	}
	cookieFile := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(cookieFile, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatalf("write cookie temp: %v", err)
	}
	cb.input.SetValue(`"` + cookieFile + `"`)
	_ = cb.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !cb.Done || !isSamePath(cb.Selected, cookieFile) {
		t.Fatalf("expected cookie Done with %s, got done=%v sel=%s err=%s", cookieFile, cb.Done, cb.Selected, cb.ErrMsg)
	}
}

func TestBrowserUpDirRestoresCursorAndDrivesView(t *testing.T) {
	parent := t.TempDir()
	for _, name := range []string{"Alpha", "Beta", "Gamma"} {
		if err := os.Mkdir(filepath.Join(parent, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b := NewBrowserModel(BrowserSelectFolder, "Pick", filepath.Join(parent, "Beta"))
	b.UpDir()
	if !isSamePath(b.Current, parent) {
		t.Fatalf("expected parent %s, got %s", parent, b.Current)
	}
	if b.Cursor != 2 {
		t.Fatalf("expected cursor restored onto Beta (2), got %d", b.Cursor)
	}

	b.RefreshDrives()
	_ = b.Update(keyMsg('n'))
	if b.ErrMsg == "" {
		t.Fatal("expected friendly hint when pressing n on drives stage")
	}
	view := b.View(NewTheme(true), 80, 24)
	if !strings.Contains(view, "Choose a drive") {
		t.Fatalf("unexpected drives view:\n%s", view)
	}
}

func TestAllScreensFitIn80x24And60x20AndHaveCleanCopy(t *testing.T) {
	tmpDir := t.TempDir()
	longDest := filepath.Join(tmpDir, "very_long_folder_name_for_instagram_downloads_testing_wrapping")
	cfg := config.Defaults()
	cfg.DefaultOutput = longDest
	cfg.RecentTargets = []string{"@natgeo", "@nasa", "@bbcnews", "@this_is_a_very_long_recent_account_name"}
	cfg.Watchlist = []string{"@natgeo", "@nasa"}

	fixedNow := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	buildScreenModel := func(name string) Model {
		m := newTestModel(cfg, &cookies.Jar{SourceKind: cookies.SourceNone})
		m.nowFunc = func() time.Time { return fixedNow }
		m.activeTgt = target.Target{Kind: target.KindProfile, Raw: "@natgeo", Username: "natgeo"}
		m.preview = instagram.PreviewSummary{
			Profile: &instagram.ProfileInfo{
				Username:      "natgeo",
				FullName:      "National Geographic Society Official Account",
				FollowerCount: 280000000,
				MediaCount:    29412,
				IsVerified:    true,
			},
			PostsCount: instagram.CountEstimate{Known: true, Exact: true, Count: 29412},
		}
		switch name {
		case "home":
			m.scr = screenHome
		case "lookup":
			m.scr = screenLookup
		case "choose_profile":
			m.openChooseScreen()
		case "choose_direct":
			m.activeTgt = target.Target{Kind: target.KindMedia, MediaKind: target.MediaReel, Shortcode: "ABC1234", Raw: "https://instagram.com/reel/ABC1234/"}
			m.preview = instagram.PreviewSummary{
				SingleMedia: &instagram.MediaItem{
					OwnerUser: "natgeo",
					Shortcode: "ABC1234",
					IsVideo:   true,
					Caption:   "A very long caption that should be cleanly truncated without breaking any narrow terminal layout width.",
					Slides:    []instagram.Slide{{Index: 1}},
				},
			}
			m.openChooseScreen()
		case "syncing_active":
			m.scr = screenSyncing
			m.syncTargetLabel = "@natgeo"
			m.syncSections = []string{"posts", "reels", "profile"}
			m.secStates = map[string]sectionProgress{
				"posts":   {Status: "done", Total: 412},
				"reels":   {Status: "active", Done: 42, Total: 180},
				"profile": {Status: "pending"},
			}
			m.syncEv = instagram.ProgressEvent{
				Phase:          instagram.PhaseDownload,
				Section:        "reels",
				DoneItems:      42,
				TotalItems:     180,
				Downloaded:     30,
				Skipped:        12,
				Pending:        3,
				CurrentFile:    "2026-12-19_very_long_video_filename_from_instagram_reel_hd.mp4",
				FileDoneBytes:  4 * 1024 * 1024,
				FileTotalBytes: 8 * 1024 * 1024,
				TotalBytes:     40 * 1024 * 1024,
				SpeedBPS:       2 * 1024 * 1024,
				Elapsed:        65 * time.Second,
			}
		case "syncing_waiting":
			m.scr = screenSyncing
			m.syncTargetLabel = "@natgeo"
			m.syncSections = []string{"posts", "reels"}
			m.syncEv = instagram.ProgressEvent{
				Phase:     instagram.PhaseWaiting,
				WaitUntil: fixedNow.Add(80 * time.Second),
			}
		case "syncing_confirm":
			m.scr = screenSyncing
			m.syncTargetLabel = "@natgeo"
			m.confirmStop = true
		case "result":
			m.scr = screenResult
			m.syncRes = instagram.SyncResult{
				ArchiveDir:      longDest,
				Complete:        true,
				Downloaded:      214,
				Skipped:         1032,
				BytesDownloaded: 120 * 1024 * 1024,
				Elapsed:         90 * time.Second,
				SectionItems:    map[string]int64{"posts": 412, "reels": 180},
				Notes:           []string{"Instagram count differed slightly from visible posts."},
				SectionErrors:   map[string]string{"stories": "429 rate limited by Instagram"},
				Unavailable:     []instagram.UnavailableItem{{Section: "posts", ID: "123456", Reason: "deleted"}},
			}
		case "auth":
			m.scr = screenAuth
		case "downloads":
			m.scr = screenDownloads
		case "search":
			m.scr = screenSearch
			m.searchQuery = "mountains"
			m.searchHits = []store.SearchResult{
				{Username: "natgeo", Section: "posts", Snippet: "Sunrise over snow-covered peaks in Patagonia with dramatic clouds"},
			}
		case "watch":
			m.scr = screenWatch
		case "watch_empty":
			m.cfg.Watchlist = nil
			m.scr = screenWatch
		case "settings_main":
			m.scr = screenSettings
		case "settings_advanced":
			m.scr = screenSettings
			m.settingsAdvanced = true
		case "settings_proxy":
			m.scr = screenSettings
			m.settingsAdvanced = true
			m.settingsEditProxy = true
		case "setup":
			m.scr = screenSetup
			m.doctorChecks = []doctor.Check{
				{Name: "ReelVault", Status: doctor.StatusOK, Detail: "1.2.0"},
				{Name: "FFmpeg", Status: doctor.StatusInfo, Detail: "not found (optional)"},
				{Name: "Save folder", Status: doctor.StatusOK, Detail: longDest},
			}
		case "browser_entries":
			m.scr = screenDriveBrowser
			m.browser = NewBrowserModel(BrowserSelectFolder, "Choose Save Folder", tmpDir)
		case "browser_drives":
			m.scr = screenDriveBrowser
			m.browser = NewBrowserModel(BrowserSelectFolder, "Choose Save Folder", tmpDir)
			m.browser.RefreshDrives()
		case "browser_newfolder":
			m.scr = screenDriveBrowser
			m.browser = NewBrowserModel(BrowserSelectFolder, "Choose Save Folder", tmpDir)
			_ = m.browser.Update(keyMsg('n'))
		case "browser_paste":
			m.scr = screenDriveBrowser
			m.browser = NewBrowserModel(BrowserSelectFolder, "Choose Save Folder", tmpDir)
			_ = m.browser.Update(keyMsg('p'))
		}
		return m
	}

	screens := []string{
		"home", "lookup", "choose_profile", "choose_direct",
		"syncing_active", "syncing_waiting", "syncing_confirm",
		"result", "auth", "downloads", "search",
		"watch", "watch_empty", "settings_main", "settings_advanced", "settings_proxy",
		"setup", "browser_entries", "browser_drives", "browser_newfolder", "browser_paste",
	}
	sizes := []struct{ w, h int }{
		{80, 24},
		{60, 20},
	}

	for _, name := range screens {
		for _, sz := range sizes {
			m := buildScreenModel(name)
			m.width = sz.w
			m.height = sz.h
			out := m.View().Content

			// Check dimensions: no line wider than terminal, height fits
			lines := strings.Split(out, "\n")
			if len(lines) > sz.h {
				t.Errorf("screen %s at %dx%d: %d lines exceeds height %d", name, sz.w, sz.h, len(lines), sz.h)
			}
			for i, line := range lines {
				if lw := lipgloss.Width(line); lw > sz.w {
					t.Errorf("screen %s at %dx%d: line %d width %d > %d: %q", name, sz.w, sz.h, i+1, lw, sz.w, line)
				}
			}

			// Check copy rules: no em dashes, no "vault" jargon (outside ReelVault), no "seal"/"ritual"
			if strings.Contains(out, "—") {
				t.Errorf("screen %s at %dx%d contains em dash", name, sz.w, sz.h)
			}
			cleanLower := strings.ReplaceAll(strings.ToLower(out), "reelvault", "")
			for _, banned := range []string{"vault", "seal", "ritual"} {
				if strings.Contains(cleanLower, banned) {
					t.Errorf("screen %s at %dx%d contains banned jargon %q", name, sz.w, sz.h, banned)
				}
			}
		}
	}
}
