package tui

import (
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

	// Press 's' to select current folder
	_ = b.Update(keyMsg('s'))
	if !b.Done || b.Selected != b.Current {
		t.Fatalf("expected browser Done with selected=%s, got done=%v sel=%s", b.Current, b.Done, b.Selected)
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
	if !strings.Contains(m.popupTitle, "Successfully Loaded") {
		t.Fatalf("expected success popup title, got %q", m.popupTitle)
	}

	// Simulate auto-redirect message matching current sequence.
	next, _ = m.Update(autoRedirectMsg{seq: m.autoRedirectSeq})
	m = next.(Model)
	if m.scr != screenMenu {
		t.Fatalf("expected auto-redirect to screenMenu, got %v", m.scr)
	}
	view := m.View().Content
	if !strings.Contains(view, "Successfully Loaded") || !strings.Contains(view, "@heymemo_") {
		t.Fatalf("expected popup overlay visible on menu:\n%s", view)
	}

	// Pressing Enter dismisses popup cleanly while staying on menu.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if m.scr != screenMenu || m.popupTitle != "" {
		t.Fatalf("expected popup dismissed on menu, got scr=%v title=%q", m.scr, m.popupTitle)
	}
}
