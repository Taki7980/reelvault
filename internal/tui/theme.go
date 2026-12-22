package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// Apple-inspired dark palette: quiet graphite neutrals, alabaster text,
// single signature SF Blue accent, and restrained semantic indicators.
var (
	colorAccent   = lipgloss.Color("#0A84FF") // SF Blue — active focus & progress
	colorAccent2  = lipgloss.Color("#5AC8FA") // Soft sky tint — gradient tail
	colorSuccess  = lipgloss.Color("#30D158") // Semantic green — active / OK
	colorCaution  = lipgloss.Color("#FF9F0A") // Semantic amber — warnings
	colorDanger   = lipgloss.Color("#FF453A") // Semantic coral — errors
	colorPrimary  = lipgloss.Color("#F5F5F7") // Alabaster — primary text
	colorSecond   = lipgloss.Color("#A1A1A6") // Cool silver — secondary labels
	colorTertiary = lipgloss.Color("#6E6E73") // Muted graphite — hints & chrome
	colorHairline = lipgloss.Color("#2C2C2E") // Quiet 1px-equivalent hairline
	colorBorderHi = lipgloss.Color("#3A3A3F") // Elevated focus panel border
	colorSurface  = lipgloss.Color("#1C1C1E") // Elevated dark card surface
	colorSelected = lipgloss.Color("#2A2A2E") // Soft selection pill surface
)

type Theme struct {
	VaultDoor    lipgloss.Style
	Logo         lipgloss.Style
	Subtitle     lipgloss.Style
	BadgeAuth    lipgloss.Style
	BadgePublic  lipgloss.Style
	BadgeWarn    lipgloss.Style
	BadgeOK      lipgloss.Style
	BadgeErr     lipgloss.Style
	Panel        lipgloss.Style
	PanelActive  lipgloss.Style
	Title        lipgloss.Style
	Label        lipgloss.Style
	Value        lipgloss.Style
	Muted        lipgloss.Style
	MenuItem     lipgloss.Style
	MenuSelected lipgloss.Style
	MenuKey      lipgloss.Style
	HelpBar      lipgloss.Style
	HelpKey      lipgloss.Style
	StatusOK     lipgloss.Style
	StatusWarn   lipgloss.Style
	StatusErr    lipgloss.Style
	StatusInfo   lipgloss.Style
	RemainText   lipgloss.Style
	NoColor      bool
}

func NewTheme(noColor bool) Theme {
	if noColor {
		plain := lipgloss.NewStyle()
		bold := lipgloss.NewStyle().Bold(true)
		return Theme{
			VaultDoor:    plain,
			Logo:         bold,
			Subtitle:     plain,
			BadgeAuth:    bold,
			BadgePublic:  plain,
			BadgeWarn:    bold,
			BadgeOK:      bold,
			BadgeErr:     bold,
			Panel:        plain.Border(lipgloss.NormalBorder()).Padding(1, 2),
			PanelActive:  plain.Border(lipgloss.RoundedBorder()).Padding(1, 2),
			Title:        bold,
			Label:        plain,
			Value:        bold,
			Muted:        plain,
			MenuItem:     plain.Padding(0, 1),
			MenuSelected: bold.Padding(0, 1),
			MenuKey:      bold,
			HelpBar:      plain,
			HelpKey:      bold,
			StatusOK:     bold,
			StatusWarn:   bold,
			StatusErr:    bold,
			StatusInfo:   plain,
			RemainText:   bold,
			NoColor:      true,
		}
	}

	return Theme{
		VaultDoor:    lipgloss.NewStyle().Foreground(colorSecond),
		Logo:         lipgloss.NewStyle().Foreground(colorPrimary).Bold(true),
		Subtitle:     lipgloss.NewStyle().Foreground(colorSecond),
		BadgeAuth:    lipgloss.NewStyle().Foreground(colorSuccess).Bold(true),
		BadgePublic:  lipgloss.NewStyle().Foreground(colorAccent2).Bold(true),
		BadgeWarn:    lipgloss.NewStyle().Foreground(colorCaution).Bold(true),
		BadgeOK:      lipgloss.NewStyle().Foreground(colorSuccess).Bold(true),
		BadgeErr:     lipgloss.NewStyle().Foreground(colorDanger).Bold(true),
		Panel:        lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorHairline).Background(colorSurface).Padding(1, 3),
		PanelActive:  lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorBorderHi).Background(colorSurface).Padding(1, 3),
		Title:        lipgloss.NewStyle().Foreground(colorPrimary).Bold(true),
		Label:        lipgloss.NewStyle().Foreground(colorSecond),
		Value:        lipgloss.NewStyle().Foreground(colorPrimary).Bold(true),
		Muted:        lipgloss.NewStyle().Foreground(colorTertiary),
		MenuItem:     lipgloss.NewStyle().Foreground(colorSecond).Padding(0, 2),
		MenuSelected: lipgloss.NewStyle().Foreground(colorPrimary).Background(colorSelected).Bold(true).Padding(0, 2),
		MenuKey:      lipgloss.NewStyle().Foreground(colorAccent).Bold(true),
		HelpBar:      lipgloss.NewStyle().Foreground(colorTertiary),
		HelpKey:      lipgloss.NewStyle().Foreground(colorPrimary).Background(colorSelected).Bold(true).Padding(0, 1),
		StatusOK:     lipgloss.NewStyle().Foreground(colorSuccess).Bold(true),
		StatusWarn:   lipgloss.NewStyle().Foreground(colorCaution).Bold(true),
		StatusErr:    lipgloss.NewStyle().Foreground(colorDanger).Bold(true),
		StatusInfo:   lipgloss.NewStyle().Foreground(colorAccent2),
		RemainText:   lipgloss.NewStyle().Foreground(colorAccent).Bold(true),
	}
}

// VaultDoorArt is a refined, minimalist precision-machined vault dial emblem.
const VaultDoorArt = `╭──────────────────╮
│   ╭──────────╮   │
│   │  ╲ │ ╱   │   │
│   │ ── ◈ ──  │   │
│   │  ╱ │ ╲   │   │
│   ╰──────────╯   │
│    REELVAULT     │
╰──────────────────╯`

// RenderVaultBanner renders a calm, balanced header with generous breathing room
// and a subtle hairline rule separating chrome from workspace content.
func (t Theme) RenderVaultBanner(width int, version string, authBadge string, ffmpegLabel string) string {
	ruleWidth := minInt(maxInt(width-4, 48), 92)
	divider := t.Muted.Render(strings.Repeat("─", ruleWidth))

	if width < 76 {
		var b strings.Builder
		b.WriteString(t.Logo.Render("◈ ReelVault") + "  " + t.Muted.Render("v"+version) + "  " + authBadge + "\n")
		b.WriteString(t.Muted.Render(ffmpegLabel+" · Ctrl+C to quit") + "\n")
		b.WriteString(divider)
		return b.String()
	}

	door := t.VaultDoor.Render(VaultDoorArt)

	if width < 102 {
		meta := strings.Join([]string{
			t.Logo.Render("ReelVault") + "  " + t.Muted.Render("v"+version),
			t.Subtitle.Render("Private Instagram Archiver"),
			"",
			authBadge + t.Muted.Render("  ·  "+ffmpegLabel),
			t.Muted.Render("Press ") + t.HelpKey.Render("Ctrl+C") + t.Muted.Render(" anytime to seal & exit"),
		}, "\n")
		return lipgloss.JoinHorizontal(lipgloss.Center, door, "   ", meta) + "\n" + divider
	}

	titleBlock := strings.Join([]string{
		t.Logo.Render("  ╦═╗┌─┐┌─┐┬ ┬  ┬┌─┐┬ ┬┬ ┌┬┐"),
		t.Logo.Render("  ╠╦╝├┤ ├┤ │ └┐┌┘├─┤│ ││  │ "),
		t.Subtitle.Render("  ╩╚═└─┘└─┘┴─┘└┘ ┴ ┴└─┘┴─┘┴ "),
		"",
		"  " + authBadge + t.Muted.Render("  ·  v"+version+"  ·  Go Static Binary  ·  "+ffmpegLabel),
		"  " + t.Muted.Render("Quiet, durable archiving. Press ") + t.HelpKey.Render("Ctrl+C") + t.Muted.Render(" anytime to seal & exit."),
	}, "\n")

	return lipgloss.JoinHorizontal(lipgloss.Center, door, "   ", titleBlock) + "\n" + divider
}

// RenderBreadcrumb renders subtle wayfinding chrome (e.g. "Vault › Archive › Target").
func (t Theme) RenderBreadcrumb(parts ...string) string {
	if len(parts) == 0 {
		return ""
	}
	var out []string
	for i, p := range parts {
		if i == len(parts)-1 {
			out = append(out, t.Value.Render(p))
		} else {
			out = append(out, t.Muted.Render(p))
		}
	}
	return strings.Join(out, t.Muted.Render("  ›  "))
}

// RenderDivider returns a soft hairline rule matching the panel interior width.
func (t Theme) RenderDivider(width int) string {
	if width < 16 {
		width = 16
	}
	return t.Muted.Render(strings.Repeat("─", width))
}

// RenderToggle renders a refined semantic on/off pill instead of raw booleans.
func (t Theme) RenderToggle(on bool, labelOn, labelOff string) string {
	if on {
		return t.StatusOK.Render("● " + labelOn)
	}
	return t.Muted.Render("○ " + labelOff)
}

// RenderChoice renders an active mode selection pill (neither option is "off").
func (t Theme) RenderChoice(label string) string {
	return t.StatusInfo.Render("● " + label)
}

// RenderHelpBar renders a calm, low-noise shortcut footer.
func (t Theme) RenderHelpBar(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, t.HelpKey.Render(pairs[i])+" "+t.HelpBar.Render(pairs[i+1]))
	}
	return strings.Join(parts, t.Muted.Render("   ·   "))
}
