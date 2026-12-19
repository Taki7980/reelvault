package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// Vault palette — forged titanium, brushed gold/amber, emerald seal, cyber cyan, crimson alert.
var (
	colorGold     = lipgloss.Color("#F5C451")
	colorAmber    = lipgloss.Color("#D99B26")
	colorCyan     = lipgloss.Color("#38BDF8")
	colorEmerald  = lipgloss.Color("#34D399")
	colorCrimson  = lipgloss.Color("#F87171")
	colorSteel    = lipgloss.Color("#94A3B8")
	colorDim      = lipgloss.Color("#64748B")
	colorBright   = lipgloss.Color("#F1F5F9")
	colorBorder   = lipgloss.Color("#334155")
	colorBorderHi = lipgloss.Color("#F5C451")
	colorBgPanel  = lipgloss.Color("#0F172A")
	colorBgActive = lipgloss.Color("#1E293B")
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
			Panel:        plain.Border(lipgloss.NormalBorder()).Padding(0, 1),
			PanelActive:  plain.Border(lipgloss.DoubleBorder()).Padding(0, 1),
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
		VaultDoor:    lipgloss.NewStyle().Foreground(colorGold).Bold(true),
		Logo:         lipgloss.NewStyle().Foreground(colorBright).Bold(true),
		Subtitle:     lipgloss.NewStyle().Foreground(colorCyan),
		BadgeAuth:    lipgloss.NewStyle().Foreground(lipgloss.Color("#052E16")).Background(colorEmerald).Bold(true).Padding(0, 1),
		BadgePublic:  lipgloss.NewStyle().Foreground(lipgloss.Color("#082F49")).Background(colorCyan).Bold(true).Padding(0, 1),
		BadgeWarn:    lipgloss.NewStyle().Foreground(lipgloss.Color("#451A03")).Background(colorGold).Bold(true).Padding(0, 1),
		BadgeOK:      lipgloss.NewStyle().Foreground(colorEmerald).Bold(true),
		BadgeErr:     lipgloss.NewStyle().Foreground(colorCrimson).Bold(true),
		Panel:        lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorBorder).Background(colorBgPanel).Padding(0, 2),
		PanelActive:  lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorBorderHi).Background(colorBgPanel).Padding(0, 2),
		Title:        lipgloss.NewStyle().Foreground(colorGold).Bold(true),
		Label:        lipgloss.NewStyle().Foreground(colorSteel),
		Value:        lipgloss.NewStyle().Foreground(colorBright).Bold(true),
		Muted:        lipgloss.NewStyle().Foreground(colorDim),
		MenuItem:     lipgloss.NewStyle().Foreground(colorSteel).Padding(0, 2),
		MenuSelected: lipgloss.NewStyle().Foreground(colorBright).Background(colorBgActive).Bold(true).Padding(0, 2),
		MenuKey:      lipgloss.NewStyle().Foreground(colorGold).Bold(true),
		HelpBar:      lipgloss.NewStyle().Foreground(colorDim),
		HelpKey:      lipgloss.NewStyle().Foreground(colorAmber).Bold(true),
		StatusOK:     lipgloss.NewStyle().Foreground(colorEmerald).Bold(true),
		StatusWarn:   lipgloss.NewStyle().Foreground(colorGold).Bold(true),
		StatusErr:    lipgloss.NewStyle().Foreground(colorCrimson).Bold(true),
		StatusInfo:   lipgloss.NewStyle().Foreground(colorCyan),
		RemainText:   lipgloss.NewStyle().Foreground(colorCyan).Bold(true),
	}
}

// VaultDoorArt is our mechanical bank-vault centerpiece (compact enough for 80-col terminals).
const VaultDoorArt = `
   ╔══════════════════════╗
   ║  ┌────────────────┐  ║
   ║  │   ░▒▓█▀▀█▓▒░   │  ║
   ║  │  ▒▓  ╱│╲   ▓▒  │  ║
   ║  │  █ ──(◈)──  █  │  ║
   ║  │  ▒▓  ╲│╱   ▓▒  │  ║
   ║  │   ░▒▓█▄▄█▓▒░   │  ║
   ║  └────────────────┘  ║
   ║  ◈ ══[ SEALED ]══ ◈  ║
   ╚══════════════════════╝`

const VaultLogoArt = `
 ____            ___     __          ____  __
|  _ \ ___  ___ | \ \   / /_ _ _   _| |_ \| |_
| |_) / _ \/ _ \| |\ \ / / _' | | | | |_) | __|
|  _ <  __/  __/| | \ V / (_| | |_| |  __/| |_
|_| \_\___|\___||_|  \_/ \__,_|\__,_|_|    \__|
`

// RenderVaultBanner renders the wide side-by-side vault door + logo or compact stacked banner.
func (t Theme) RenderVaultBanner(width int, version string, authBadge string, ffmpegLabel string) string {
	door := strings.TrimPrefix(VaultDoorArt, "\n")
	if width < 76 {
		var b strings.Builder
		b.WriteString(t.VaultDoor.Render("╔══ ◈ REELVAULT ◈ ══╗") + "\n")
		b.WriteString(t.Subtitle.Render("  Instagram Archiver  v"+version) + "  " + authBadge + "\n")
		b.WriteString(t.Muted.Render("  Pure-Go Engine • " + ffmpegLabel + " • Ctrl+C to exit"))
		return b.String()
	}

	titleBlock := strings.Join([]string{
		t.Title.Render("  ██████╗ ███████╗███████╗██╗     ██╗   ██╗ █████╗ ██╗   ██╗██╗  ████████╗"),
		t.Title.Render("  ██╔══██╗██╔════╝██╔════╝██║     ██║   ██║██╔══██╗██║   ██║██║  ╚══██╔══╝"),
		t.Logo.Render("  ██████╔╝█████╗  █████╗  ██║     ██║   ██║███████║██║   ██║██║     ██║   "),
		t.Logo.Render("  ██╔══██╗██╔══╝  ██╔══╝  ██║     ╚██╗ ██╔╝██╔══██║██║   ██║██║     ██║   "),
		t.Subtitle.Render("  ██║  ██║███████╗███████╗███████╗ ╚████╔╝ ██║  ██║╚██████╔╝███████╗██║   "),
		t.Subtitle.Render("  ╚═╝  ╚═╝╚══════╝╚══════╝╚══════╝  ╚═══╝  ╚═╝  ╚═╝ ╚═════╝ ╚══════╝╚═╝   "),
		"",
		"  " + authBadge + "  " + t.Muted.Render("v"+version+" • Single-Binary Go Engine • "+ffmpegLabel),
		"  " + t.Muted.Render("Persistent Vault Session — Press ") + t.HelpKey.Render("Ctrl+C") + t.Muted.Render(" anytime to seal & exit"),
	}, "\n")

	if width < 106 {
		// Medium width: vault door above compact header
		compactTitle := strings.Join([]string{
			t.Title.Render("◈  R E E L V A U L T  ◈"),
			t.Subtitle.Render("Instagram Archiver  v" + version),
			authBadge,
			t.Muted.Render("Single-Binary Go • " + ffmpegLabel),
			t.Muted.Render("Press Ctrl+C anytime to exit"),
		}, "\n")
		return lipgloss.JoinHorizontal(lipgloss.Center, t.VaultDoor.Render(door), "   ", compactTitle)
	}

	return lipgloss.JoinHorizontal(lipgloss.Center, t.VaultDoor.Render(door), "  ", titleBlock)
}

// RenderHelpBar renders a crisp bottom keybinding bar.
func (t Theme) RenderHelpBar(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, t.HelpKey.Render(pairs[i])+" "+t.HelpBar.Render(pairs[i+1]))
	}
	return strings.Join(parts, t.Muted.Render("  •  "))
}
