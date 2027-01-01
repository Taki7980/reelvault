package tui

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/browserlogin"
	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
)

func (m *Model) returnFromAuth() {
	dest := m.authReturnScreen
	m.authReturnScreen = screenHome
	if dest == screenChoose {
		// Refresh checklist for new auth state and enable the section the user tried to unlock.
		m.selectedSec = loadSectionSelection(m.cfg.Sections, m.jar.IsAuthenticated())
		if m.jar.IsAuthenticated() && m.pendingUnlockSec != "" {
			m.selectedSec[m.pendingUnlockSec] = true
			m.persistSections()
		}
		m.pendingUnlockSec = ""
		m.chooseHint = ""
		m.scr = screenChoose
		return
	}
	m.scr = screenHome
	m.focusHomeInput()
}

func (m Model) handleAuthKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc":
		m.returnFromAuth()
		return m, nil
	case "up", "k":
		if m.authCursor > 0 {
			m.authCursor--
		}
	case "down", "j":
		if m.authCursor < 4 {
			m.authCursor++
		}
	case "1":
		return m.startBrowserLogin()
	case "2":
		if m.importFirefox() && m.authReturnScreen == screenChoose {
			m.returnFromAuth()
		}
		return m, nil
	case "3":
		m.browser = m.openCookieBrowser()
		m.scr = screenCookieBrowser
		return m, nil
	case "4":
		m.toggleRememberCookie()
		return m, nil
	case "5":
		m.signOut()
		return m, nil
	case "enter", "space", " ":
		switch m.authCursor {
		case 0:
			return m.startBrowserLogin()
		case 1:
			if m.importFirefox() && m.authReturnScreen == screenChoose {
				m.returnFromAuth()
			}
		case 2:
			m.browser = m.openCookieBrowser()
			m.scr = screenCookieBrowser
		case 3:
			m.toggleRememberCookie()
		case 4:
			m.signOut()
		}
	}
	return m, nil
}

func (m *Model) signOut() {
	m.jar = &cookies.Jar{SourceKind: cookies.SourceNone}
	m.client.SetCookies(m.jar)
	m.cfg.CookiesFile = ""
	m.cfg.SignedOut = true
	if err := m.saveConfig(); err != nil {
		m.cookieErr = "Signed out in memory, but could not update config: " + err.Error()
		m.cookieStatus = ""
	} else {
		m.cookieStatus = "Signed out. Switched to public access."
		m.cookieErr = ""
	}
	m.selectedSec = loadSectionSelection(m.cfg.Sections, false)
}

func (m Model) startBrowserLogin() (tea.Model, tea.Cmd) {
	if m.loginBusy {
		return m, nil
	}
	m.loginBusy = true
	m.cookieErr = ""
	m.cookieStatus = "Opening browser window. Sign in to Instagram there."
	outPath, err := config.LoginPath()
	if err != nil {
		m.loginBusy = false
		m.cookieErr = err.Error()
		m.cookieStatus = ""
		return m, nil
	}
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
		return browserLoginDoneMsg{outPath: res.OutPath, jar: jar, err: lErr}
	}
}

func (m *Model) applyJar(jar *cookies.Jar, path string) bool {
	m.jar = jar
	m.client.SetCookies(jar)
	sum := jar.Summary(m.now())
	if sum.HasSessionID && !sum.Expired {
		m.selectedSec = loadSectionSelection(m.cfg.Sections, true)
		m.cookieStatus = fmt.Sprintf("Signed in (%d cookies loaded).", sum.CookieCount)
		m.cookieErr = ""
		if !m.rememberCookie || path == "" {
			m.cookieStatus = fmt.Sprintf("Signed in until you close ReelVault (%d cookies loaded).", sum.CookieCount)
		} else {
			m.cfg.RememberLogin(path)
			if err := m.saveConfig(); err != nil {
				m.cookieErr = "Signed in, but could not save cookie file path: " + err.Error()
			}
		}
		return true
	}
	m.cookieStatus = ""
	m.cookieErr = "No active Instagram session found in those cookies (or session expired)."
	return false
}

func (m *Model) importFirefox() bool {
	jar, err := cookies.LoadFromFirefox()
	if err != nil {
		m.cookieErr = err.Error()
		m.cookieStatus = ""
		return false
	}
	return m.applyJar(jar, "")
}

func (m *Model) toggleRememberCookie() {
	m.rememberCookie = !m.rememberCookie
	m.cfg.ForgetLogin = !m.rememberCookie
	if !m.rememberCookie {
		m.cfg.CookiesFile = ""
	} else if m.jar != nil && m.jar.SourceKind == cookies.SourceFile && m.jar.Source != "" {
		m.cfg.RememberLogin(m.jar.Source)
	}
	if err := m.saveConfig(); err != nil {
		m.cookieErr = "Could not save setting: " + err.Error()
	} else {
		m.cookieErr = ""
	}
}

// viewAuth renders the Sign in screen. Never prints raw cookie values.
func (m Model) viewAuth(width, height int) string {
	sum := m.jar.Summary(m.now())
	rightStatus := "Signed out"
	if sum.HasSessionID && !sum.Expired {
		rightStatus = "Signed in"
	} else if sum.Expired {
		rightStatus = "Expired"
	}
	header := m.theme.RenderHeader("ReelVault / Sign in", rightStatus, width)

	var body []string
	body = append(body, m.theme.RenderDivider(width))

	if sum.HasSessionID && !sum.Expired {
		src := sum.SourceKind
		if sum.Source != "" {
			src += " (" + middleTruncateWidth(sum.Source, maxInt(width-26, 14)) + ")"
		}
		body = append(body, m.theme.Bold.Render(truncateWidth("Status   Signed in via "+src, width)))
		body = append(body, m.theme.Dim.Render(truncateWidth("Stories, highlights, reposts, tagged and saved are unlocked.", width)))
	} else if sum.Expired {
		body = append(body, m.theme.Bold.Render(truncateWidth("Status   Session expired", width)))
		body = append(body, m.theme.Dim.Render(truncateWidth("Sign in again to download stories, highlights, reposts, tagged and saved.", width)))
	} else {
		body = append(body, m.theme.Primary.Render(truncateWidth("Status   Signed out", width)))
		body = append(body, m.theme.Dim.Render(truncateWidth("Sign in to save stories, highlights, reposts, tagged and saved.", width)))
	}

	body = append(body, "")

	remVal := "Off"
	if m.rememberCookie {
		remVal = "On"
	}
	options := []struct {
		label string
		desc  string
	}{
		{"Sign in with browser", "Open a browser window and save your session"},
		{"Import from Firefox", "Use your existing Firefox Instagram session"},
		{"Choose cookies.txt", "Pick a Netscape cookies.txt file from disk"},
		{"Remember cookie file: " + remVal, "Saves file path only, never cookie values"},
		{"Sign out", "Clear active session from memory"},
	}

	rowBudget := maxInt(width-2, 10)
	for i, opt := range options {
		focused := i == m.authCursor
		prefix := m.theme.RenderFocusPrefix(focused)
		if rowBudget > 42 {
			left := padRightWidth(opt.label, 26)
			right := truncateWidth(opt.desc, rowBudget-28)
			if focused {
				body = append(body, prefix+m.theme.Bold.Render(left)+"  "+m.theme.Dim.Render(right))
			} else {
				body = append(body, prefix+m.theme.Primary.Render(left)+"  "+m.theme.Dim.Render(right))
			}
		} else {
			label := truncateWidth(opt.label, rowBudget)
			if focused {
				body = append(body, prefix+m.theme.Bold.Render(label))
			} else {
				body = append(body, prefix+m.theme.Primary.Render(label))
			}
		}
	}

	if m.cookieStatus != "" {
		body = append(body, "")
		body = append(body, m.theme.Accent.Render(truncateWidth(m.cookieStatus, width)))
	}
	if m.cookieErr != "" {
		body = append(body, "")
		body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.cookieErr, width)))
	}

	body = append(body, "")
	body = append(body, m.theme.Dim.Render(truncateWidth("Privacy: cookie values are never printed, logged, or saved to config.", width)))

	footer := m.theme.RenderKeyHints(width, "Up/Down", "move", "Enter", "select", "Esc", "back")
	return composeScreen(header, body, footer, height)
}
