package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/instagram"
)

// disk is what a model wrote.
type disk struct {
	cfg   config.Config
	login *cookies.Jar
}

func modelSaving(cfg config.Config, jar *cookies.Jar) (Model, *disk) {
	d := &disk{cfg: cfg, login: jar}
	m := newTestModel(cfg, jar)
	m.saveConfigFunc = func(c config.Config) error { d.cfg = c; return nil }
	m.saveLoginFunc = func(j *cookies.Jar) (string, error) { d.login = j; return "login.dat", nil }
	m.deleteLoginFunc = func() error { d.login = nil; return nil }
	return m, d
}

func press(t *testing.T, m Model, msg tea.KeyPressMsg) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

// finish runs the command and hands its result to the model.
func finish(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		t.Fatal("nothing was started")
	}
	next, _ := m.Update(cmd())
	return next.(Model)
}

func answering(state instagram.SessionState) func(context.Context, *cookies.Jar) instagram.SessionStatus {
	return func(context.Context, *cookies.Jar) instagram.SessionStatus {
		return instagram.SessionStatus{State: state, Message: "Message from the check."}
	}
}

func TestFirstLoginInTheAppIsRemembered(t *testing.T) {
	m, d := modelSaving(config.Defaults(), nil)
	if !m.applyJar(makeAuthJar()) {
		t.Fatal("login was not accepted")
	}
	if d.cfg.CookiesFile != "login.dat" || d.login == nil {
		t.Fatalf("saved login = %q", d.cfg.CookiesFile)
	}
}

func TestSignOutLastsUntilTheNextLogin(t *testing.T) {
	cfg := config.Defaults()
	cfg.RememberLogin("login.dat")
	m, d := modelSaving(cfg, makeAuthJar())
	m.signOut()
	if d.cfg.CookiesFile != "" || !d.cfg.SignedOut || d.login != nil || m.client.IsAuthenticated() {
		t.Fatalf("after sign-out: login=%q signedOut=%t", d.cfg.CookiesFile, d.cfg.SignedOut)
	}
	m.applyJar(makeAuthJar())
	if d.cfg.CookiesFile != "login.dat" || d.cfg.SignedOut || d.login == nil {
		t.Fatalf("after signing in again: login=%q signedOut=%t", d.cfg.CookiesFile, d.cfg.SignedOut)
	}
}

func TestRememberOffKeepsTheLoginOffTheDisk(t *testing.T) {
	m, d := modelSaving(config.Defaults(), makeAuthJar())
	m.toggleRememberCookie()
	if d.login != nil || !m.jar.IsAuthenticated() {
		t.Fatal("turning remember off must delete the saved login and keep the user signed in")
	}
	m.applyJar(makeAuthJar())
	if d.login != nil || d.cfg.CookiesFile != "" || !d.cfg.ForgetLogin {
		t.Fatalf("login=%q forget=%t, want nothing remembered", d.cfg.CookiesFile, d.cfg.ForgetLogin)
	}
	if next, _ := modelSaving(d.cfg, nil); next.rememberCookie {
		t.Fatal("remember is on again after a restart")
	}
	m.toggleRememberCookie()
	if d.login == nil {
		t.Fatal("turning remember on must save the current login")
	}
}

func TestLoginThatCannotBeSavedIsReported(t *testing.T) {
	m, _ := modelSaving(config.Defaults(), nil)
	m.saveLoginFunc = func(*cookies.Jar) (string, error) { return "", errors.New("disk full") }
	m.scr = screenAuth
	m.applyJar(makeAuthJar())
	if !m.jar.IsAuthenticated() || !strings.Contains(m.View().Content, "disk full") {
		t.Fatalf("want a working login and the reason it was not saved:\n%s", m.View().Content)
	}
}

func TestPausedAccountLeadsFromTheResultToInstagramAndBack(t *testing.T) {
	m, _ := modelSaving(config.Defaults(), makeAuthJar())
	m.checkLoginFunc = answering(instagram.SessionNeedsAction)
	m.scr = screenResult
	m.syncRes = instagram.SyncResult{SectionErrors: map[string]string{
		"reels": "blocked: " + instagram.ActionNeededText + ". Open Instagram",
	}}
	view := m.View().Content
	if !strings.Contains(view, "Press s to open Instagram") || strings.Contains(view, "blocked:") {
		t.Fatalf("result screen:\n%s", view)
	}

	m, cmd := press(t, m, keyMsg('s'))
	if m.scr != screenAuth || !strings.Contains(m.View().Content, "Checking your login") {
		t.Fatalf("sign-in screen while checking:\n%s", m.View().Content)
	}
	m = finish(t, m, cmd)
	view = m.View().Content
	if !strings.Contains(view, "confirm something on your account") || m.authOptions()[m.authCursor].id != "finish" {
		t.Fatalf("sign-in screen after the check:\n%s", view)
	}

	next, _ := m.Update(browserLoginDoneMsg{jar: makeAuthJar(), status: instagram.SessionStatus{State: instagram.SessionOK}})
	m = next.(Model)
	if m.scr != screenResult || !strings.Contains(m.View().Content, "Press r to run again") {
		t.Fatalf("after finishing the step:\n%s", m.View().Content)
	}
}

func TestSignInScreenShowsWhatInstagramSays(t *testing.T) {
	for state, want := range map[instagram.SessionState]string{
		instagram.SessionOK:        "Instagram accepted this login",
		instagram.SessionSignedOut: "Instagram ended this login",
		instagram.SessionUnknown:   "Message from the check.",
		instagram.SessionLimited:   "Message from the check.",
	} {
		m, _ := modelSaving(config.Defaults(), makeAuthJar())
		m.checkLoginFunc = answering(state)
		cmd := m.openAuth(screenHome)
		m = finish(t, m, cmd)
		if view := m.View().Content; m.scr != screenAuth || !strings.Contains(view, want) {
			t.Errorf("%s: want %q in\n%s", state, want, view)
		}
	}
}

func TestCheckOfAnOlderLoginIsIgnored(t *testing.T) {
	m, _ := modelSaving(config.Defaults(), makeAuthJar())
	m.checkLoginFunc = answering(instagram.SessionSignedOut)
	cmd := m.openAuth(screenHome)
	m.applyJar(makeAuthJar())
	m = finish(t, m, cmd)
	if m.session.State != "" {
		t.Fatalf("the new login got the state %q of the old one", m.session.State)
	}
}

func TestFailedBrowserLoginKeepsTheOldLogin(t *testing.T) {
	m, d := modelSaving(config.Defaults(), makeAuthJar())
	m.scr = screenAuth
	m.loginBusy = true
	next, _ := m.Update(browserLoginDoneMsg{err: errors.New("the window was closed")})
	m = next.(Model)
	if !m.jar.IsAuthenticated() || d.login == nil || m.loginBusy || !strings.Contains(m.View().Content, "the window was closed") {
		t.Fatalf("after a failed login:\n%s", m.View().Content)
	}
}

func TestQuittingDuringALoginClosesTheWindowFirst(t *testing.T) {
	m, d := modelSaving(config.Defaults(), nil)
	m.scr = screenAuth
	started, _ := m.startBrowserLogin(false)
	m = started.(Model)
	closed := false
	m.loginCancel = func() { closed = true }

	m, cmd := press(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !closed || cmd != nil {
		t.Fatalf("window closed=%t, quit at once=%t", closed, cmd != nil)
	}
	_, cmd = m.Update(browserLoginDoneMsg{jar: makeAuthJar()})
	if cmd == nil || d.login != nil {
		t.Fatal("want the app to quit without keeping a login the user gave up on")
	}
}
