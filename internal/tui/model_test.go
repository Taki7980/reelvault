package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/instagram"
)

func keyMsg(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code, Text: string(code)}
}

func TestPersistentVaultOnlyExitsOnCtrlC(t *testing.T) {
	m := NewModel("1.0.0-go", config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone}, true)

	// Pressing q and esc on menu MUST NOT quit!
	for _, k := range []tea.KeyPressMsg{
		keyMsg('q'),
		{Code: tea.KeyEscape},
	} {
		next, cmd := m.Update(k)
		m = next.(Model)
		if cmd != nil {
			t.Fatalf("expected nil cmd on menu key %v (must NOT exit except Ctrl+C)", k)
		}
	}

	// Navigating into Cookies Vault (menu key 4) and pressing Esc returns to menu, NOT quit
	next, _ := m.Update(keyMsg('4'))
	m = next.(Model)
	if m.scr != screenCookies {
		t.Fatalf("expected screenCookies, got %v", m.scr)
	}
	viewStr := m.View().Content
	if !strings.Contains(viewStr, "COOKIES VAULT") || !strings.Contains(viewStr, "PUBLIC MODE") {
		t.Fatalf("unexpected cookies vault view:\n%s", viewStr)
	}

	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.scr != screenMenu || cmd != nil {
		t.Fatalf("expected Esc from cookies to return to menu without exiting")
	}

	// Ctrl+C MUST emit tea.Quit
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("expected Ctrl+C to return tea.Quit cmd")
	}
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected tea.QuitMsg from Ctrl+C")
	}
}

func TestBrowserSubfolderNavigationAndCreation(t *testing.T) {
	root := t.TempDir()
	b := NewBrowserModel(BrowserSelectFolder, "Save Location", root)
	if b.Stage != stageEntries || b.Current != root {
		t.Fatalf("expected entries stage at %s, got stage=%v cur=%s", root, b.Stage, b.Current)
	}

	// Press 'n' to create subfolder
	_ = b.Update(keyMsg('n'))
	if b.Stage != stageNewFolder {
		t.Fatalf("expected stageNewFolder, got %v", b.Stage)
	}
	for _, r := range "MyVault" {
		_ = b.Update(keyMsg(r))
	}
	_ = b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if b.Stage != stageEntries || !strings.HasSuffix(b.Current, "MyVault") {
		t.Fatalf("expected created & entered MyVault, got stage=%v cur=%s err=%s", b.Stage, b.Current, b.ErrMsg)
	}

	// Pressing Enter on row 0 ("✓ Save here") confirms the newly created folder directly.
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

	// Empty path keeps stage in stagePastePath with error (does not silently close or blur).
	b.input.SetValue("   ")
	_ = b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if b.Stage != stagePastePath || b.ErrMsg == "" || b.Done {
		t.Fatalf("expected inline error on empty path, got stage=%v err=%q done=%v", b.Stage, b.ErrMsg, b.Done)
	}

	// Quoted valid folder path strips quotes and confirms.
	targetDir := filepath.Join(dir, "QuotedDest")
	b.input.SetValue(`"` + targetDir + `"`)
	_ = b.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !b.Done || !isSamePath(b.Selected, targetDir) {
		t.Fatalf("expected Done with %s, got done=%v sel=%s err=%s", targetDir, b.Done, b.Selected, b.ErrMsg)
	}

	// Cookie mode rejects missing file and accepts existing file.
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
	// Row 0 is "✓ Save here", Row 1 is Alpha, Row 2 is Beta.
	if b.Cursor != 2 {
		t.Fatalf("expected cursor restored onto Beta (2), got %d", b.Cursor)
	}

	b.RefreshDrives()
	_ = b.Update(keyMsg('n'))
	if b.ErrMsg == "" {
		t.Fatal("expected friendly hint when pressing n on drives stage")
	}
	view := b.View(NewTheme(true), 92)
	if !strings.Contains(view, "Choose a drive") {
		t.Fatalf("unexpected drives view:\n%s", view)
	}
}

func TestDestinationPersistenceRoundTripAndSaveError(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	chosen := filepath.Join(t.TempDir(), "VaultDest")

	m := NewModel("1.1.1", config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone}, true)
	m.saveConfigFunc = func(c config.Config) error {
		return config.SaveTo(cfgPath, c)
	}

	// Select destination via drive browser flow.
	m.scr = screenDriveBrowser
	m.browserPurpose = "default_output"
	m.browser = m.openFolderBrowser("Default Folder", t.TempDir())
	m.browser.Done = true
	m.browser.Selected = chosen

	next, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = next.(Model)
	if m.scr != screenMenu || !isSamePath(m.destDir, chosen) || !isSamePath(m.cfg.DefaultOutput, chosen) {
		t.Fatalf("expected saved destination %s on menu, got scr=%v dest=%s cfg=%s", chosen, m.scr, m.destDir, m.cfg.DefaultOutput)
	}
	if !strings.Contains(m.toastMsg, "Saved default destination") || m.toastErr != "" {
		t.Fatalf("unexpected toasts: msg=%q err=%q", m.toastMsg, m.toastErr)
	}

	loaded, err := config.LoadFrom(cfgPath)
	if err != nil {
		t.Fatalf("LoadFrom error: %v", err)
	}
	if !isSamePath(loaded.DefaultOutput, chosen) {
		t.Fatalf("persisted DefaultOutput = %q, want %q", loaded.DefaultOutput, chosen)
	}

	// Reopening Model starts at the persisted folder and shows ● saved badge.
	m2 := NewModel("1.1.1", loaded, &cookies.Jar{SourceKind: cookies.SourceNone}, true)
	if !strings.Contains(m2.View().Content, "saved") {
		t.Fatalf("expected saved badge on menu view:\n%s", m2.View().Content)
	}

	// When save fails, UI surfaces error and does NOT mark DefaultOutput as saved.
	prevDefault := m2.cfg.DefaultOutput
	m2.saveConfigFunc = func(config.Config) error { return errors.New("disk full") }
	m2.scr = screenDriveBrowser
	m2.browserPurpose = "default_output"
	other := filepath.Join(t.TempDir(), "Other")
	m2.browser = m2.openFolderBrowser("Default Folder", t.TempDir())
	m2.browser.Done = true
	m2.browser.Selected = other
	next, _ = m2.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m2 = next.(Model)
	if !strings.Contains(m2.toastErr, "disk full") || m2.toastMsg != "" {
		t.Fatalf("expected disk full error toast, got msg=%q err=%q", m2.toastMsg, m2.toastErr)
	}
	if !isSamePath(m2.cfg.DefaultOutput, prevDefault) {
		t.Fatalf("expected cfg.DefaultOutput rolled back to %s on save failure, got %s", prevDefault, m2.cfg.DefaultOutput)
	}
}

func TestStaleLookupIgnoredAndGracefulCtrlCDuringSync(t *testing.T) {
	m := NewModel("1.0.0-go", config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone}, true)
	m.scr = screenLookup
	m.lookupSeq = 2
	// Stale lookup result with seq=1 must be ignored
	next, _ := m.Update(lookupDoneMsg{seq: 1})
	m = next.(Model)
	if m.scr != screenLookup {
		t.Fatalf("stale lookup hijacked screen to %v", m.scr)
	}

	// Graceful Ctrl+C during active sync waits for syncDoneMsg before quitting
	cancelled := false
	m.scr = screenSyncing
	m.syncCancel = func() { cancelled = true }
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = next.(Model)
	if !cancelled || !m.quitting || cmd != nil {
		t.Fatalf("expected graceful cancel waiting for syncDoneMsg: cancelled=%v quitting=%v cmd=%v", cancelled, m.quitting, cmd)
	}
	_, cmd = m.Update(syncDoneMsg{})
	if cmd == nil {
		t.Fatal("expected syncDoneMsg while quitting to emit tea.Quit")
	}
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Fatal("expected tea.QuitMsg after graceful sync shutdown")
	}
}

func TestSyncDoneAutoRedirectsToMenuWithPopup(t *testing.T) {
	m := NewModel("1.1.0", config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone}, true)
	m.scr = screenSyncing
	res := instagram.SyncResult{
		Username:        "heymemo_",
		Complete:        true,
		Downloaded:      12,
		Skipped:         3,
		BytesDownloaded: 1024 * 1024,
		ZipPath:         `D:\heymemo_.zip`,
		GalleryPath:     `D:\heymemo_\gallery.html`,
	}
	next, cmd := m.Update(syncDoneMsg{res: res})
	m = next.(Model)
	if m.scr != screenSummary || cmd == nil {
		t.Fatalf("expected screenSummary + auto-redirect tick cmd, got scr=%v cmd=%v", m.scr, cmd)
	}
	if !strings.Contains(m.popupTitle, "Archive complete") {
		t.Fatalf("expected success popup title, got %q", m.popupTitle)
	}

	// Simulate auto-redirect message matching current sequence.
	next, _ = m.Update(autoRedirectMsg{seq: m.autoRedirectSeq})
	m = next.(Model)
	if m.scr != screenMenu {
		t.Fatalf("expected auto-redirect to screenMenu, got %v", m.scr)
	}
	view := m.View().Content
	if !strings.Contains(view, "Archive complete") || !strings.Contains(view, "@heymemo_") {
		t.Fatalf("expected popup overlay visible on menu:\n%s", view)
	}

	// Pressing Enter dismisses popup cleanly while staying on menu.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.scr != screenMenu || m.popupTitle != "" {
		t.Fatalf("expected popup dismissed on menu, got scr=%v title=%q", m.scr, m.popupTitle)
	}
}

func TestPreviewFormatSwitch(t *testing.T) {
	m := NewModel("test", config.Defaults(), &cookies.Jar{SourceKind: cookies.SourceNone}, true)
	m.scr = screenPreview
	for _, folder := range []bool{false, true} {
		next, _ := m.Update(keyMsg('z'))
		m = next.(Model)
		if m.cfg.NoZip != folder || m.scr != screenPreview {
			t.Fatalf("folder=%v screen=%v", m.cfg.NoZip, m.scr)
		}
	}
	for _, wantLayout := range []string{"organized", "flat", "clean"} {
		next, _ := m.Update(keyMsg('l'))
		m = next.(Model)
		if m.cfg.Layout != wantLayout || m.scr != screenPreview {
			t.Fatalf("layout=%q want=%q screen=%v", m.cfg.Layout, wantLayout, m.scr)
		}
	}
}

func TestTargetInputTabCyclesRecentTargets(t *testing.T) {
	cfg := config.Defaults()
	cfg.RecentTargets = []string{"@first", "@second", "@third"}
	m := NewModel("test", cfg, &cookies.Jar{SourceKind: cookies.SourceNone}, true)
	next, _ := m.openTargetInput()
	m = next.(Model)

	for _, want := range []string{"@first", "@second", "@third", "@first"} {
		next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		m = next.(Model)
		if got := m.targetInput.Value(); got != want {
			t.Fatalf("Tab recent target = %q, want %q", got, want)
		}
	}
}
