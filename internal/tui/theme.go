package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
)

// Minimalist palette: leaves the terminal's own background intact.
// White primary text, one accent color, dim secondary text.
var (
	colorPrimary = lipgloss.Color("#F5F5F7")
	colorAccent  = lipgloss.Color("#3B82F6")
	colorDim     = lipgloss.Color("#8E8E93")
	colorFaint   = lipgloss.Color("#636366")
)

// Theme holds all text styles for the TUI. No background fills or box cards.
type Theme struct {
	Title   lipgloss.Style
	Primary lipgloss.Style
	Bold    lipgloss.Style
	Accent  lipgloss.Style
	Dim     lipgloss.Style
	Faint   lipgloss.Style
	Key     lipgloss.Style
	NoColor bool
}

func NewTheme(noColor bool) Theme {
	if noColor {
		plain := lipgloss.NewStyle()
		bold := lipgloss.NewStyle().Bold(true)
		return Theme{
			Title:   bold,
			Primary: plain,
			Bold:    bold,
			Accent:  bold,
			Dim:     plain,
			Faint:   plain,
			Key:     bold,
			NoColor: true,
		}
	}
	return Theme{
		Title:   lipgloss.NewStyle().Foreground(colorPrimary).Bold(true),
		Primary: lipgloss.NewStyle().Foreground(colorPrimary),
		Bold:    lipgloss.NewStyle().Foreground(colorPrimary).Bold(true),
		Accent:  lipgloss.NewStyle().Foreground(colorAccent).Bold(true),
		Dim:     lipgloss.NewStyle().Foreground(colorDim),
		Faint:   lipgloss.NewStyle().Foreground(colorFaint),
		Key:     lipgloss.NewStyle().Foreground(colorAccent).Bold(true),
		NoColor: false,
	}
}

func (t Theme) applyTextInputStyles(ti *textinput.Model) {
	st := textinput.DefaultDarkStyles()
	st.Cursor.Blink = false
	if t.NoColor {
		plain := lipgloss.NewStyle()
		st.Focused.Prompt = plain.Bold(true)
		st.Focused.Text = plain
		st.Focused.Placeholder = plain
		st.Blurred.Prompt = plain
		st.Blurred.Text = plain
		st.Blurred.Placeholder = plain
	} else {
		st.Focused.Prompt = t.Accent
		st.Focused.Text = t.Primary
		st.Focused.Placeholder = t.Dim
		st.Blurred.Prompt = t.Dim
		st.Blurred.Text = t.Primary
		st.Blurred.Placeholder = t.Faint
		st.Cursor.Color = colorAccent
	}
	ti.SetStyles(st)
}

// RenderHeader renders a compact single-line title and optional right-aligned status.
func (t Theme) RenderHeader(left, right string, width int) string {
	if width < 20 {
		width = 20
	}
	if right == "" {
		return t.Title.Render(truncateWidth(left, width))
	}
	rightW := lipgloss.Width(right)
	maxLeft := width - rightW - 2
	if maxLeft < 10 {
		return t.Title.Render(truncateWidth(left, width))
	}
	leftText := truncateWidth(left, maxLeft)
	gap := width - lipgloss.Width(leftText) - rightW
	if gap < 1 {
		gap = 1
	}
	return t.Title.Render(leftText) + strings.Repeat(" ", gap) + t.Dim.Render(right)
}

// RenderDivider renders a hairline horizontal rule matching width.
func (t Theme) RenderDivider(width int) string {
	if width < 10 {
		width = 10
	}
	return t.Faint.Render(strings.Repeat("-", width))
}

// RenderKeyHints renders a single bottom line of active key hints that fits width.
func (t Theme) RenderKeyHints(width int, pairs ...string) string {
	if width < 10 {
		width = 10
	}
	var out strings.Builder
	used := 0
	sep := "   "
	sepW := 3
	for i := 0; i+1 < len(pairs); i += 2 {
		k := pairs[i]
		desc := pairs[i+1]
		partPlain := k + " " + desc
		partW := lipgloss.Width(partPlain)
		need := partW
		if used > 0 {
			need += sepW
		}
		if used+need > width {
			if used == 0 {
				return t.Dim.Render(truncateWidth(partPlain, width))
			}
			break
		}
		if used > 0 {
			out.WriteString(sep)
			used += sepW
		}
		out.WriteString(t.Key.Render(k))
		out.WriteString(" ")
		out.WriteString(t.Dim.Render(desc))
		used += partW
	}
	return out.String()
}

// RenderFocusPrefix returns a clear visible focus marker ("> ") or two spaces.
func (t Theme) RenderFocusPrefix(focused bool) string {
	if focused {
		return t.Accent.Render("> ")
	}
	return "  "
}

// RenderCheckbox renders an unambiguous state symbol that never relies on color alone.
func (t Theme) RenderCheckbox(checked, locked bool) string {
	if locked {
		return t.Faint.Render("[ ]")
	}
	if checked {
		return t.Accent.Render("[x]")
	}
	return t.Dim.Render("[ ]")
}

// RenderOnOff renders a clear text + symbol toggle state.
func (t Theme) RenderOnOff(on bool) string {
	if on {
		return t.Accent.Render("[x] On")
	}
	return t.Dim.Render("[ ] Off")
}

// truncateWidth truncates s to fit maxW display columns using "..." if needed.
func truncateWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxW {
		return s
	}
	if maxW <= 3 {
		return strings.Repeat(".", maxW)
	}
	budget := maxW - 3
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > budget {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	b.WriteString("...")
	return b.String()
}

// middleTruncateWidth shortens long paths in the middle by display width.
func middleTruncateWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxW {
		return s
	}
	if maxW <= 5 {
		return truncateWidth(s, maxW)
	}
	runes := []rune(s)
	leftBudget := (maxW - 3) / 2
	rightBudget := maxW - 3 - leftBudget

	var left strings.Builder
	lw := 0
	for _, r := range runes {
		rw := lipgloss.Width(string(r))
		if lw+rw > leftBudget {
			break
		}
		left.WriteRune(r)
		lw += rw
	}

	var rightRunes []rune
	rwTotal := 0
	for i := len(runes) - 1; i >= 0; i-- {
		rw := lipgloss.Width(string(runes[i]))
		if rwTotal+rw > rightBudget {
			break
		}
		rightRunes = append(rightRunes, runes[i])
		rwTotal += rw
	}
	// Reverse rightRunes
	for i, j := 0, len(rightRunes)-1; i < j; i, j = i+1, j-1 {
		rightRunes[i], rightRunes[j] = rightRunes[j], rightRunes[i]
	}

	return left.String() + "..." + string(rightRunes)
}

// padRightWidth pads or truncates plain text s to exactly targetW display columns.
func padRightWidth(s string, targetW int) string {
	if targetW <= 0 {
		return ""
	}
	s = truncateWidth(s, targetW)
	w := lipgloss.Width(s)
	if w >= targetW {
		return s
	}
	return s + strings.Repeat(" ", targetW-w)
}

// formatComma formats an integer with thousands commas (e.g. 1032 -> "1,032").
func formatComma(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// formatCountdown formats a wait duration like "1m 20s" or "45s".
func formatCountdown(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	secs := int(math.Ceil(d.Seconds()))
	if secs < 0 {
		secs = 0
	}
	h := secs / 3600
	secs %= 3600
	m := secs / 60
	s := secs % 60
	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// composeScreen builds a full-height screen layout with header, body, and bottom key hints
// guaranteed to fit within width x height.
func composeScreen(header string, bodyLines []string, footer string, height int) string {
	if height < 8 {
		height = 8
	}
	// Reserve 1 line for header, 1 for blank/divider, 1 blank before footer, 1 for footer = 4 lines.
	maxBody := height - 3
	if maxBody < 1 {
		maxBody = 1
	}
	if len(bodyLines) > maxBody {
		bodyLines = bodyLines[:maxBody]
	}

	var lines []string
	lines = append(lines, header)
	lines = append(lines, bodyLines...)
	for len(lines) < height-1 {
		lines = append(lines, "")
	}
	lines = append(lines, footer)
	return strings.Join(lines, "\n")
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
