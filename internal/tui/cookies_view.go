package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
)

// RenderCookiesVault renders the interactive Cookies & Auth setup screen.
// It NEVER prints raw cookie values, only redacted presence flags.
func RenderCookiesVault(th Theme, jar *cookies.Jar, cursor int, rememberPath bool, statusMsg, errMsg string, width int) string {
	var b strings.Builder
	b.WriteString(th.RenderBreadcrumb("Vault", "COOKIES VAULT") + "\n\n")

	sum := jar.Summary(time.Now())
	if sum.HasSessionID && !sum.Expired {
		b.WriteString(th.BadgeAuth.Render("● AUTHENTICATED") + "  ")
		b.WriteString(th.Value.Render(sum.SourceKind))
		if sum.Source != "" {
			b.WriteString(th.Muted.Render("  ·  " + sum.Source))
		}
		b.WriteString("\n")
		b.WriteString(th.Muted.Render(fmt.Sprintf("%d cookies  ·  sessionid present  ·  csrftoken %s  ·  ds_user_id %s",
			sum.CookieCount, boolPresence(sum.HasCSRF), boolPresence(sum.HasUserID))) + "\n")
		b.WriteString(th.StatusOK.Render("Stories, Highlights, Reposts, Tagged, Saved & full pagination unlocked.") + "\n")
	} else {
		if sum.Expired {
			b.WriteString(th.BadgeWarn.Render("● EXPIRED COOKIES") + "  ")
			b.WriteString(th.Muted.Render("Session expired — please export a fresh cookies.txt file.") + "\n")
		} else {
			b.WriteString(th.BadgePublic.Render("○ PUBLIC MODE") + "  ")
			b.WriteString(th.Muted.Render("No active session cookies loaded.") + "\n")
		}
		b.WriteString(th.Muted.Render("Attach a Netscape cookies.txt or import from Firefox for authorized sections.") + "\n")
	}

	b.WriteString("\n" + th.RenderDivider(minInt(width-12, 82)) + "\n")
	remToggle := th.RenderToggle(rememberPath, "On ", "Off")

	options := []struct {
		key  string
		name string
		desc string
	}{
		{"1", "Browse cookies.txt", "Pick a Netscape file from any drive"},
		{"2", "Import from Firefox", "Safe 1-click read from a temp copy"},
		{"3", "Interactive Browser Login", "Open browser window & auto-save cookies"},
		{"4", "Clear Active Session", "Return to public mode (keeps file)"},
		{"5", "Remember Path  " + remToggle, "Stores file path only, never secrets"},
	}
	for i, opt := range options {
		line := fmt.Sprintf("%s   %-30s  %s", th.MenuKey.Render(opt.key), opt.name, th.Muted.Render(opt.desc))
		if i == cursor {
			b.WriteString(th.MenuSelected.Render("▎ "+line) + "\n")
		} else {
			b.WriteString(th.MenuItem.Render("  "+line) + "\n")
		}
	}

	if statusMsg != "" {
		b.WriteString("\n" + th.StatusOK.Render("● "+statusMsg))
	}
	if errMsg != "" {
		b.WriteString("\n" + th.StatusErr.Render("● "+errMsg))
	}

	b.WriteString("\n\n" + th.Muted.Render("Privacy: Cookie values are never logged, printed, or written to config."))
	b.WriteString("\n" + th.RenderHelpBar("↑↓", "move", "Enter", "select", "Esc", "back"))
	return th.PanelActive.Width(minInt(width-4, 92)).Render(b.String())
}

func boolPresence(ok bool) string {
	if ok {
		return "present"
	}
	return "missing"
}
