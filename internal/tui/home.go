package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/target"
)

type homeMenuItem struct {
	id    string
	label string
}

var homeMenuItems = []homeMenuItem{
	{id: "auth", label: "Sign in"},
	{id: "downloads", label: "My downloads"},
	{id: "search", label: "Search"},
	{id: "watch", label: "Check all watched accounts"},
	{id: "settings", label: "Settings"},
	{id: "setup", label: "Check setup"},
}

func (m Model) homeRecentCount() int {
	return len(m.cfg.RecentTargets)
}

func (m Model) homeTotalRows() int {
	// Row 0 = input; rows 1..recents = recent accounts; remaining = menu items.
	return 1 + m.homeRecentCount() + len(homeMenuItems)
}

func (m *Model) focusHomeInput() {
	m.homeCursor = 0
	m.homeScroll = 0
	m.targetInput.Focus()
}

func (m Model) handleHomeKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	total := m.homeTotalRows()

	// Row 0: username/link input is focused.
	// Any printable key (including q, j, k) goes directly to the input.
	if m.homeCursor == 0 {
		switch key {
		case "esc":
			// Esc on Home must never quit.
			m.targetErr = ""
			m.homeToast = ""
			return m, nil
		case "down", "tab":
			if total > 1 {
				m.homeCursor = 1
				m.targetInput.Blur()
			}
			return m, nil
		case "shift+tab":
			if total > 1 {
				m.homeCursor = total - 1
				m.targetInput.Blur()
			}
			return m, nil
		case "up":
			return m, nil
		case "enter":
			return m.submitHomeTarget(m.targetInput.Value())
		}
		var cmd tea.Cmd
		m.targetInput, cmd = m.targetInput.Update(msg)
		m.targetErr = ""
		m.homeToast = ""
		return m, cmd
	}

	// Rows >= 1: recent accounts or menu items.
	// q and Esc on Home must never quit!
	switch key {
	case "q":
		return m, nil
	case "esc":
		m.focusHomeInput()
		return m, nil
	case "up", "k":
		if m.homeCursor > 0 {
			m.homeCursor--
			if m.homeCursor == 0 {
				m.targetInput.Focus()
			}
		}
		return m, nil
	case "down", "j":
		if m.homeCursor < total-1 {
			m.homeCursor++
		}
		return m, nil
	case "tab":
		recents := m.homeRecentCount()
		menuStart := 1 + recents
		if recents > 0 && m.homeCursor < menuStart {
			m.homeCursor = menuStart
		} else {
			m.focusHomeInput()
		}
		return m, nil
	case "shift+tab":
		recents := m.homeRecentCount()
		menuStart := 1 + recents
		if m.homeCursor >= menuStart && recents > 0 {
			m.homeCursor = 1
		} else {
			m.focusHomeInput()
		}
		return m, nil
	case "enter":
		recents := m.homeRecentCount()
		if m.homeCursor >= 1 && m.homeCursor <= recents {
			recent := m.cfg.RecentTargets[m.homeCursor-1]
			m.targetInput.SetValue(recent)
			m.targetInput.CursorEnd()
			return m.submitHomeTarget(recent)
		}
		menuIdx := m.homeCursor - 1 - recents
		if menuIdx >= 0 && menuIdx < len(homeMenuItems) {
			return m.openHomeMenuItem(homeMenuItems[menuIdx].id)
		}
		return m, nil
	}
	return m, nil
}

func (m Model) submitHomeTarget(raw string) (tea.Model, tea.Cmd) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		m.targetErr = "Type a username or paste an Instagram link."
		m.focusHomeInput()
		return m, nil
	}
	t, err := target.ParseTarget(trimmed)
	if err != nil {
		m.targetErr = "Not a valid username or Instagram link. Try @username or a link."
		m.focusHomeInput()
		return m, nil
	}
	if t.Kind == target.KindUserID && !m.jar.IsAuthenticated() {
		m.targetErr = "Numeric user IDs need sign in. Press Down to open Sign in."
		m.focusHomeInput()
		return m, nil
	}
	m.targetErr = ""
	m.homeToast = ""
	m.activeTgt = t
	m.targetInput.Blur()
	m.scr = screenLookup
	cmd := m.beginLookupCmd(t)
	return m, cmd
}

func (m Model) openHomeMenuItem(id string) (tea.Model, tea.Cmd) {
	m.homeToast = ""
	switch id {
	case "auth":
		m.authReturnScreen = screenHome
		m.cookieStatus = ""
		m.cookieErr = ""
		m.scr = screenAuth
		return m, nil
	case "downloads":
		m.downloadsMsg = ""
		m.downloadsErr = ""
		m.scr = screenDownloads
		return m, nil
	case "search":
		m.searchErr = ""
		m.searchScroll = 0
		m.searchInput.SetValue("")
		m.searchInput.Focus()
		m.scr = screenSearch
		return m, nil
	case "watch":
		m.watchAdding = false
		m.watchMsg = ""
		m.watchErr = ""
		m.watchCursor = 0
		m.watchScroll = 0
		m.scr = screenWatch
		return m, nil
	case "settings":
		m.settingsAdvanced = false
		m.settingsEditProxy = false
		m.settingsCursor = 0
		m.settingsMsg = ""
		m.settingsErr = ""
		m.scr = screenSettings
		return m, nil
	case "setup":
		m.doctorChecks = m.runDoctorChecks()
		m.setupScroll = 0
		m.scr = screenSetup
		return m, nil
	}
	return m, nil
}

func (m Model) viewHome(width, height int) string {
	authBadge := "Signed out"
	if m.jar.IsAuthenticated() {
		authBadge = "Signed in"
	}
	leftTitle := "ReelVault"
	if m.version != "" {
		leftTitle += " " + m.version
	}
	header := m.theme.RenderHeader(leftTitle, authBadge, width)

	var body []string
	body = append(body, m.theme.RenderDivider(width))

	// Clear sign-in status line
	if m.jar.IsAuthenticated() {
		destText := m.destDir
		if destText == "" {
			destText = "(not set)"
		}
		saveLine := "Save to " + middleTruncateWidth(destText, maxInt(width-8, 12))
		body = append(body, m.theme.Dim.Render(truncateWidth(saveLine, width)))
	} else {
		body = append(body, m.theme.Dim.Render(truncateWidth("Sign in adds stories, highlights, reposts, tagged and saved.", width)))
	}

	body = append(body, "")

	// Row 0: Username / link input (always first interactive element on screen)
	m.targetInput.SetWidth(maxInt(width-5, 16))
	inputFocused := m.homeCursor == 0
	if inputFocused {
		m.targetInput.Prompt = "> "
	} else {
		m.targetInput.Prompt = "  "
	}
	body = append(body, truncateWidth(m.targetInput.View(), width))

	if m.targetErr != "" {
		body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.targetErr, width)))
	} else if m.homeToast != "" {
		body = append(body, m.theme.Accent.Render(truncateWidth(m.homeToast, width)))
	}

	body = append(body, "")

	// Build scrollable list below the input (recent accounts + menu)
	type listEntry struct {
		rowIdx   int // -1 for non-selectable header/spacer
		rendered string
	}
	var entries []listEntry
	recents := m.cfg.RecentTargets
	rowBudget := maxInt(width-2, 10)

	if len(recents) > 0 {
		entries = append(entries, listEntry{
			rowIdx:   -1,
			rendered: m.theme.Dim.Render("Recent"),
		})
		for i, r := range recents {
			rIdx := 1 + i
			focused := m.homeCursor == rIdx
			label := truncateWidth(r, rowBudget)
			var line string
			if focused {
				line = m.theme.RenderFocusPrefix(true) + m.theme.Bold.Render(label)
			} else {
				line = m.theme.RenderFocusPrefix(false) + m.theme.Primary.Render(label)
			}
			entries = append(entries, listEntry{rowIdx: rIdx, rendered: line})
		}
		entries = append(entries, listEntry{rowIdx: -1, rendered: ""})
	}

	entries = append(entries, listEntry{
		rowIdx:   -1,
		rendered: m.theme.Dim.Render("Menu"),
	})
	menuStart := 1 + len(recents)
	for i, item := range homeMenuItems {
		rIdx := menuStart + i
		focused := m.homeCursor == rIdx
		rightHint := m.homeMenuRightHint(item.id)
		var line string
		if rightHint != "" && rowBudget > 34 {
			leftW := minInt(28, rowBudget-len(rightHint)-2)
			leftPart := padRightWidth(item.label, leftW)
			rightPart := truncateWidth(rightHint, maxInt(rowBudget-leftW-2, 6))
			if focused {
				line = m.theme.RenderFocusPrefix(true) + m.theme.Bold.Render(leftPart) + "  " + m.theme.Dim.Render(rightPart)
			} else {
				line = m.theme.RenderFocusPrefix(false) + m.theme.Primary.Render(leftPart) + "  " + m.theme.Dim.Render(rightPart)
			}
		} else {
			label := truncateWidth(item.label, rowBudget)
			if focused {
				line = m.theme.RenderFocusPrefix(true) + m.theme.Bold.Render(label)
			} else {
				line = m.theme.RenderFocusPrefix(false) + m.theme.Primary.Render(label)
			}
		}
		entries = append(entries, listEntry{rowIdx: rIdx, rendered: line})
	}

	// Calculate visible window for entries so everything fits height cleanly
	// composeScreen reserves 1 header + 1 blank + 1 footer = 3 lines, so maxBody = height - 3
	avail := maxInt(height-3-len(body), 1)
	focusEntryIdx := 0
	for i, e := range entries {
		if e.rowIdx == m.homeCursor {
			focusEntryIdx = i
			break
		}
	}
	start := 0
	if len(entries) > avail {
		if focusEntryIdx >= avail {
			start = focusEntryIdx - avail + 1
		}
		if start > len(entries)-avail {
			start = len(entries) - avail
		}
		if start < 0 {
			start = 0
		}
	}
	end := minInt(start+avail, len(entries))
	for i := start; i < end; i++ {
		body = append(body, entries[i].rendered)
	}

	var footer string
	if inputFocused {
		footer = m.theme.RenderKeyHints(width, "Enter", "open", "Down/Tab", "menu", "Ctrl+C", "quit")
	} else {
		footer = m.theme.RenderKeyHints(width, "Up/Down", "move", "Enter", "open", "Esc", "input", "Ctrl+C", "quit")
	}
	return composeScreen(header, body, footer, height)
}

func (m Model) homeMenuRightHint(id string) string {
	switch id {
	case "auth":
		if m.jar.IsAuthenticated() {
			return "signed in"
		}
		return "signed out"
	case "watch":
		if n := len(m.cfg.Watchlist); n > 0 {
			return fmt.Sprintf("%d watched", n)
		}
		return "none yet"
	default:
		return ""
	}
}
