package tui

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/browserlogin"
	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/login"
)

const loginCheckTimeout = 30 * time.Second

// openAuth shows the sign-in screen. A saved login is checked with Instagram right away, because the
// file alone cannot tell whether it still works.
func (m *Model) openAuth(back screen) tea.Cmd {
	m.authReturnScreen = back
	m.authCursor = 0
	m.cookieStatus = ""
	m.cookieErr = ""
	m.scr = screenAuth
	return m.checkLoginCmd(back == screenResult)
}

// checkLoginCmd asks Instagram about the current login. With leave, a working login also closes the
// sign-in screen.
func (m *Model) checkLoginCmd(leave bool) tea.Cmd {
	if m.checkingLogin || !m.jar.IsAuthenticated() {
		return nil
	}
	m.checkingLogin = true
	jar, check := m.jar, m.checkLogin
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loginCheckTimeout)
		defer cancel()
		return loginCheckedMsg{jar: jar, status: check(ctx, jar), leave: leave}
	}
}

func (m *Model) returnFromAuth() {
	dest := m.authReturnScreen
	m.authReturnScreen = screenHome
	switch dest {
	case screenChoose:
		// Refresh checklist for new auth state and enable the section the user tried to unlock.
		m.selectedSec = loadSectionSelection(m.cfg.Sections, m.jar.IsAuthenticated())
		if m.jar.IsAuthenticated() && m.pendingUnlockSec != "" {
			m.selectedSec[m.pendingUnlockSec] = true
			m.persistSections()
		}
		m.pendingUnlockSec = ""
		m.chooseHint = ""
		m.scr = screenChoose
	case screenResult:
		m.scr = screenResult
	default:
		m.scr = screenHome
		m.focusHomeInput()
	}
}

// leaveAuthSignedIn goes back to what the user was doing before the login was needed.
func (m *Model) leaveAuthSignedIn() {
	switch m.authReturnScreen {
	case screenChoose:
		m.returnFromAuth()
	case screenResult:
		m.returnFromAuth()
		m.resultStatus = "Signed in. Press r to run again."
	}
}

type authOption struct{ id, label, desc string }

func (m Model) authOptions() []authOption {
	var opts []authOption
	if m.session.State == instagram.SessionNeedsAction {
		opts = append(opts, authOption{"finish", "Finish Instagram check", "Opens Instagram with your saved login"})
	}
	opts = append(opts, authOption{"browser", "Sign in with browser", "Use Instagram's own login page"})
	if m.jar.IsAuthenticated() {
		opts = append(opts, authOption{"check", "Check login", "Ask Instagram if your login still works"})
	}
	remember := "Off"
	desc := "Login is forgotten when you close ReelVault"
	if m.rememberCookie {
		remember = "On"
		desc = "Login file only you can read, on this computer"
		if cookies.EncryptsLogin {
			desc = "Encrypted for your Windows user, on this computer"
		}
	}
	return append(opts,
		authOption{"firefox", "Import from Firefox", "Use the Instagram login in Firefox"},
		authOption{"file", "Import cookies.txt", "Use a file exported from another browser"},
		authOption{"remember", "Remember login: " + remember, desc},
		authOption{"signout", "Sign out", "Delete the saved login from this computer"},
	)
}

func (m Model) handleAuthKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	opts := m.authOptions()
	m.authCursor = min(m.authCursor, len(opts)-1)
	key := msg.String()
	switch key {
	case "esc":
		m.returnFromAuth()
		return m, nil
	case "up", "k":
		m.authCursor = max(m.authCursor-1, 0)
	case "down", "j":
		m.authCursor = min(m.authCursor+1, len(opts)-1)
	case "enter", "space", " ":
		return m.runAuthOption(opts[m.authCursor].id)
	default:
		if len(key) == 1 && key[0] >= '1' && int(key[0]-'1') < len(opts) {
			m.authCursor = int(key[0] - '1')
			return m.runAuthOption(opts[m.authCursor].id)
		}
	}
	return m, nil
}

func (m Model) runAuthOption(id string) (tea.Model, tea.Cmd) {
	switch id {
	case "finish":
		return m.startBrowserLogin(true)
	case "browser":
		return m.startBrowserLogin(false)
	case "check":
		m.cookieStatus = ""
		m.cookieErr = ""
		cmd := m.checkLoginCmd(false)
		return m, cmd
	case "firefox":
		jar, err := cookies.LoadFromFirefox()
		return m.importLogin(jar, err)
	case "file":
		m.browser = m.openCookieBrowser()
		m.scr = screenCookieBrowser
	case "remember":
		m.toggleRememberCookie()
	case "signout":
		m.signOut()
	}
	return m, nil
}

// importLogin takes over a login from another browser and checks it, because those are often old.
func (m Model) importLogin(jar *cookies.Jar, err error) (tea.Model, tea.Cmd) {
	m.scr = screenAuth
	if err != nil {
		m.cookieErr = err.Error()
		m.cookieStatus = ""
		return m, nil
	}
	if !m.applyJar(jar) {
		return m, nil
	}
	cmd := m.checkLoginCmd(true)
	return m, cmd
}

func (m *Model) signOut() {
	ownFile := m.cfg.CookiesFile != "" && !login.Owns(m.cfg.CookiesFile)
	m.useJar(&cookies.Jar{SourceKind: cookies.SourceNone})
	m.authCursor = 0
	m.cfg.CookiesFile = ""
	m.cfg.SignedOut = true
	m.cookieStatus = ""
	m.cookieErr = ""
	if err := m.deleteLoginFunc(); err != nil {
		m.cookieErr = "Signed out, but the saved login could not be deleted: " + err.Error()
	} else if err := m.saveConfig(); err != nil {
		m.cookieErr = "Signed out, but this could not be saved: " + err.Error()
	} else if ownFile {
		m.cookieStatus = "Signed out. Your own cookies file was left alone."
	} else {
		m.cookieStatus = "Signed out. No login is saved on this computer."
	}
	m.selectedSec = loadSectionSelection(m.cfg.Sections, false)
}

func (m Model) startBrowserLogin(resume bool) (tea.Model, tea.Cmd) {
	if m.loginBusy {
		return m, nil
	}
	m.loginBusy = true
	m.cookieErr = ""
	m.cookieStatus = "Sign in to Instagram in the browser window. It closes by itself."
	if resume {
		m.cookieStatus = "Finish Instagram's step in the browser window. It closes by itself."
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.loginCancel = cancel
	saved, check := m.jar, m.checkLogin
	return m, func() tea.Msg {
		defer cancel()
		res, err := browserlogin.InteractiveLogin(ctx, browserlogin.Options{
			Saved: saved, Resume: resume, Check: check,
		})
		return browserLoginDoneMsg{jar: res.Jar, status: res.Status, err: err}
	}
}

// useJar switches to another login. What was known about the previous one no longer counts.
func (m *Model) useJar(jar *cookies.Jar) {
	m.jar = jar
	m.client.SetCookies(jar)
	m.session = instagram.SessionStatus{}
	m.checkingLogin = false
}

// applyJar starts using a login and stores it unless the user turned "remember" off.
func (m *Model) applyJar(jar *cookies.Jar) bool {
	m.cookieStatus = ""
	if !jar.IsAuthenticated() {
		m.cookieErr = "There is no active Instagram login in those cookies."
		return false
	}
	m.useJar(jar)
	m.selectedSec = loadSectionSelection(m.cfg.Sections, true)
	m.cookieErr = ""
	if !m.rememberCookie {
		m.cookieStatus = "Signed in until you close ReelVault."
		return true
	}
	m.cookieStatus = "Signed in."
	m.rememberLogin()
	return true
}

func (m *Model) rememberLogin() {
	path, err := m.saveLoginFunc(m.jar)
	if err == nil {
		m.cfg.RememberLogin(path)
		err = m.saveConfig()
	}
	if err != nil {
		m.cookieErr = "Signed in, but the login could not be saved: " + err.Error()
	}
}

// keepRenewedLogin takes over cookies Instagram renewed during a run.
func (m *Model) keepRenewedLogin() {
	now := m.client.Jar()
	if now == nil || now == m.jar {
		return
	}
	if err := login.Refresh(m.cfg.CookiesFile, m.jar, now); err != nil {
		m.resultStatus = "The renewed login could not be saved: " + err.Error()
	}
	m.jar = now
	m.checkingLogin = false
}

func (m *Model) toggleRememberCookie() {
	m.rememberCookie = !m.rememberCookie
	m.cfg.ForgetLogin = !m.rememberCookie
	m.cookieErr = ""
	m.cookieStatus = ""
	if m.rememberCookie && m.jar.IsAuthenticated() {
		m.rememberLogin()
		return
	}
	var err error
	if !m.rememberCookie {
		m.cfg.CookiesFile = ""
		err = m.deleteLoginFunc()
	}
	if sErr := m.saveConfig(); err == nil {
		err = sErr
	}
	if err != nil {
		m.cookieErr = "Could not save setting: " + err.Error()
	}
}

// authStatusLines says in words what is known about the login.
func (m Model) authStatusLines() (short, line, detail string) {
	sum := m.jar.Summary(m.now())
	switch {
	case sum.Expired:
		return "Expired", "Login expired", "Sign in again to get stories, highlights, reposts, tagged and saved."
	case !sum.HasSessionID:
		return "Signed out", "Signed out", "Sign in to get stories, highlights, reposts, tagged and saved."
	case m.checkingLogin:
		return "Checking", "Checking your login with Instagram...", ""
	}
	switch m.session.State {
	case instagram.SessionOK:
		return "Signed in", "Signed in. Instagram accepted this login.", "Stories, highlights, reposts, tagged and saved are unlocked."
	case instagram.SessionNeedsAction:
		return "Action needed", "Instagram wants you to confirm something on your account", "Often your email or phone number. Downloads work again after that."
	case instagram.SessionSignedOut:
		return "Login ended", "Instagram ended this login", "Sign in again."
	case instagram.SessionLimited, instagram.SessionUnknown:
		return "Not checked", "Login saved, but not checked", m.session.Message
	}
	return "Signed in", "Login saved", ""
}

// viewAuth renders the Sign in screen. Never prints raw cookie values.
func (m Model) viewAuth(width, height int) string {
	short, line, detail := m.authStatusLines()
	header := m.theme.RenderHeader("ReelVault / Sign in", short, width)

	body := []string{m.theme.RenderDivider(width)}
	body = append(body, m.theme.Bold.Render(truncateWidth("Status   "+line, width)))
	body = append(body, m.theme.Dim.Render(truncateWidth(detail, width)), "")

	rowBudget := maxInt(width-2, 10)
	opts := m.authOptions()
	cursor := min(m.authCursor, len(opts)-1)
	for i, opt := range opts {
		focused := i == cursor
		prefix := m.theme.RenderFocusPrefix(focused)
		label := m.theme.Primary
		if focused {
			label = m.theme.Bold
		}
		if rowBudget > 42 {
			body = append(body, prefix+label.Render(padRightWidth(opt.label, 24))+"  "+m.theme.Dim.Render(truncateWidth(opt.desc, rowBudget-26)))
		} else {
			body = append(body, prefix+label.Render(truncateWidth(opt.label, rowBudget)))
		}
	}

	if m.cookieStatus != "" {
		body = append(body, "", m.theme.Accent.Render(truncateWidth(m.cookieStatus, width)))
	}
	if m.cookieErr != "" {
		body = append(body, "", m.theme.Bold.Render(truncateWidth("Error: "+m.cookieErr, width)))
	}
	body = append(body, "", m.theme.Dim.Render(truncateWidth("ReelVault never sees or saves your password.", width)))

	footer := m.theme.RenderKeyHints(width, "Up/Down", "move", "Enter", "select", "Esc", "back")
	return composeScreen(header, body, footer, height)
}

// checkLogin asks Instagram about a login, using the connection settings of this app.
func (m Model) checkLogin(ctx context.Context, jar *cookies.Jar) instagram.SessionStatus {
	if m.checkLoginFunc != nil {
		return m.checkLoginFunc(ctx, jar)
	}
	return instagram.NewClient(instagram.ClientOptions{
		Cookies: jar, ProxyURL: m.cfg.ProxyURL, UseTLSFingerprint: m.cfg.TLSFingerprint,
	}).CheckSession(ctx)
}

func (m Model) handleLoginChecked(msg loginCheckedMsg) Model {
	if msg.jar != m.jar {
		return m // the user signed out or in again meanwhile
	}
	m.checkingLogin = false
	m.session = msg.status
	m.authCursor = 0
	if msg.leave && msg.status.State == instagram.SessionOK && m.scr == screenAuth {
		m.leaveAuthSignedIn()
	}
	return m
}

func (m Model) handleBrowserLoginDone(msg browserLoginDoneMsg) Model {
	m.loginBusy = false
	m.cookieStatus = ""
	if msg.err != nil {
		m.cookieErr = fmt.Sprintf("Not signed in: %v.", msg.err)
		return m
	}
	if m.applyJar(msg.jar) {
		m.session = msg.status
		m.authCursor = 0
		if m.scr == screenAuth {
			m.leaveAuthSignedIn()
		}
	}
	return m
}
