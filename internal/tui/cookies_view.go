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
	b.WriteString(th.Title.Render("◈ COOKIES VAULT  —  Authorized Session Setup") + "\n\n")

	sum := jar.Summary(time.Now())
	if sum.HasSessionID && !sum.Expired {
		b.WriteString(th.BadgeAuth.Render(" AUTHENTICATED ") + "  ")
		b.WriteString(th.Value.Render(fmt.Sprintf("Source: %s", sum.SourceKind)))
		if sum.Source != "" {
			b.WriteString(th.Muted.Render(" (" + sum.Source + ")"))
		}
		b.WriteString("\n")
		b.WriteString(th.Muted.Render(fmt.Sprintf("Cookies: %d  •  sessionid=present  •  csrftoken=%s  •  ds_user_id=%s",
			sum.CookieCount, boolPresence(sum.HasCSRF), boolPresence(sum.HasUserID))) + "\n")
		b.WriteString(th.StatusOK.Render("✓ Stories, Highlights, Reposts, Tagged, Saved & full pagination unlocked.") + "\n")
	} else {
		if sum.Expired {
			b.WriteString(th.BadgeWarn.Render(" EXPIRED COOKIES ") + "  ")
			b.WriteString(th.Muted.Render("Session expired — please export a fresh cookies.txt file.") + "\n")
		} else {
			b.WriteString(th.BadgePublic.Render(" PUBLIC MODE ") + "  ")
			b.WriteString(th.Muted.Render("No session cookies loaded (sessionid=missing).") + "\n")
		}
		b.WriteString(th.Muted.Render("Attach a Netscape cookies.txt or import from Firefox for full authorized access.") + "\n")
	}

	b.WriteString("\n")
	remLabel := "[ ] Remember cookie file path across restarts"
	if rememberPath {
		remLabel = "[x] Remember cookie file path across restarts"
	}

	options := []struct {
		key  string
		name string
		desc string
	}{
		{"1", "Browse Drives & Pick cookies.txt", "Interactive file picker (supports C:\\, D:\\, ...)"},
		{"2", "Import from Firefox (1-Click)", "Reads local Firefox profile cookies.sqlite safely in temp dir"},
		{"3", "Clear Cookies / Switch to Public Mode", "Removes active session from memory (never deletes your file)"},
		{"4", remLabel, "Stores only the file PATH, never raw cookie secrets"},
	}
	for i, opt := range options {
		line := fmt.Sprintf("%s  %s — %s", th.MenuKey.Render("["+opt.key+"]"), opt.name, th.Muted.Render(opt.desc))
		if i == cursor {
			b.WriteString(th.MenuSelected.Render("▸ "+line) + "\n")
		} else {
			b.WriteString(th.MenuItem.Render("  "+line) + "\n")
		}
	}

	if statusMsg != "" {
		b.WriteString("\n" + th.StatusOK.Render("✓ "+statusMsg))
	}
	if errMsg != "" {
		b.WriteString("\n" + th.StatusErr.Render("✕ "+errMsg))
	}

	b.WriteString("\n\n" + th.Muted.Render("Privacy: Cookie values are NEVER logged, printed, or modified. Export Netscape format from your browser if needed."))
	b.WriteString("\n" + th.RenderHelpBar("↑/↓", "move", "Enter", "select", "Esc", "back to Vault"))
	return th.PanelActive.Width(minInt(width-4, 92)).Render(b.String())
}

func boolPresence(ok bool) string {
	if ok {
		return "present"
	}
	return "missing"
}
