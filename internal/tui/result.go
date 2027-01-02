package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	rverrors "github.com/Taki7980/reelvault/internal/errors"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/instagram"
)

func (m Model) handleResultKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "enter", "esc":
		m.scr = screenHome
		m.focusHomeInput()
		return m, nil
	case "up", "k":
		if m.resultScroll > 0 {
			m.resultScroll--
		}
		return m, nil
	case "down", "j":
		m.resultScroll++
		return m, nil
	case "o":
		targetDir := m.resultFolderPath()
		if targetDir == "" {
			m.resultStatus = "No folder path available to open."
			return m, nil
		}
		if err := m.openPath(targetDir); err != nil {
			m.resultStatus = "Could not open folder: " + err.Error()
		} else {
			m.resultStatus = "Opened folder."
		}
		return m, nil
	case "g":
		galleryPath := m.resultGalleryPath()
		if galleryPath == "" {
			m.resultStatus = "No gallery file was created for this run."
			return m, nil
		}
		if err := m.openPath(galleryPath); err != nil {
			m.resultStatus = "Could not open gallery: " + err.Error()
		} else {
			m.resultStatus = "Opened gallery."
		}
		return m, nil
	case "s":
		if !m.loginProblem() {
			return m, nil
		}
		m.resultStatus = ""
		cmd := m.openAuth(screenResult)
		return m, cmd
	case "r":
		if m.lastRunWasWatchlist {
			return m.startWatchAllSync()
		}
		if m.activeTgt.Raw != "" {
			return m.startSync(m.destDir)
		}
		return m, nil
	}
	return m, nil
}

func (m Model) openPath(p string) error {
	fn := m.openPathFunc
	if fn == nil {
		fn = openInOS
	}
	return fn(p)
}

func (m Model) resultFolderPath() string {
	if m.syncRes.ArchiveDir != "" {
		return m.syncRes.ArchiveDir
	}
	if m.syncRes.ZipPath != "" {
		return filepath.Dir(m.syncRes.ZipPath)
	}
	return m.destDir
}

func (m Model) resultGalleryPath() string {
	if m.syncRes.GalleryPath != "" {
		return m.syncRes.GalleryPath
	}
	if m.syncRes.ArchiveDir != "" {
		cand := filepath.Join(m.syncRes.ArchiveDir, "gallery.html")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

func (m Model) viewResult(width, height int) string {
	r := m.syncRes
	header := m.theme.RenderHeader("ReelVault / Result", "", width)

	// Build full list of body lines, then scroll if longer than viewport
	var content []string

	// First line: plain words summary
	content = append(content, m.theme.Bold.Render(truncateWidth(formatResultHeadline(r, m.syncErr), width)))

	// Destination + size + elapsed line
	var meta []string
	if dir := m.resultFolderPath(); dir != "" {
		meta = append(meta, middleTruncateWidth(dir, maxInt(width-26, 16)))
	}
	if r.BytesDownloaded > 0 {
		meta = append(meta, fsutil.FormatBytes(r.BytesDownloaded))
	}
	if r.Elapsed > 0 {
		meta = append(meta, formatDur(r.Elapsed))
	}
	if len(meta) > 0 {
		content = append(content, m.theme.Dim.Render(truncateWidth(strings.Join(meta, "   "), width)))
	}

	if m.syncErr != nil {
		content = append(content, "")
		content = append(content, m.theme.Bold.Render(truncateWidth("Error: "+plainReason(m.syncErr.Error()), width)))
	}
	if r.StoppedReason != "" {
		content = append(content, m.theme.Dim.Render(truncateWidth("Reason: "+plainReason(r.StoppedReason), width)))
	}

	// Counts per section
	secKeys := orderedResultSections(r.SectionItems)
	if len(secKeys) > 0 {
		content = append(content, "")
		content = append(content, m.theme.Dim.Render("Saved by section"))
		for _, k := range secKeys {
			label := padRightWidth(sectionDisplayName(k), 14)
			cnt := r.SectionItems[k]
			unit := "files"
			if cnt == 1 {
				unit = "file"
			}
			line := fmt.Sprintf("  %s  %s %s", label, formatComma(cnt), unit)
			content = append(content, m.theme.Primary.Render(truncateWidth(line, width)))
		}
	}

	// Notes (only if present)
	if len(r.Notes) > 0 {
		content = append(content, "")
		content = append(content, m.theme.Dim.Render("Notes"))
		for _, note := range r.Notes {
			n := strings.Join(strings.Fields(note), " ")
			if n == "" {
				continue
			}
			content = append(content, m.theme.Primary.Render(truncateWidth("  - "+n, width)))
		}
	}

	// Section errors (only if present), with one plain next step each
	if len(r.SectionErrors) > 0 {
		content = append(content, "")
		content = append(content, m.theme.Bold.Render("Problems"))
		for _, sec := range sortedKeys(r.SectionErrors) {
			errText := plainReason(r.SectionErrors[sec])
			content = append(content, m.theme.Primary.Render(truncateWidth("  "+sectionDisplayName(sec)+": "+errText, width)))
			step := plainNextStepForError(sec, errText)
			content = append(content, m.theme.Dim.Render(truncateWidth("    Next step: "+step, width)))
		}
	}

	// Posts Instagram says are deleted (only if present; never counted as failures)
	if len(r.Unavailable) > 0 {
		content = append(content, "")
		content = append(content, m.theme.Dim.Render(fmt.Sprintf("Deleted on Instagram (%d)", len(r.Unavailable))))
		for _, item := range r.Unavailable {
			parts := []string{}
			if item.Section != "" {
				parts = append(parts, sectionDisplayName(item.Section))
			}
			if item.ID != "" {
				parts = append(parts, item.ID)
			}
			if item.Reason != "" {
				parts = append(parts, item.Reason)
			}
			content = append(content, m.theme.Dim.Render(truncateWidth("  - "+strings.Join(parts, ": "), width)))
		}
	}

	// Reserve divider (1) + optional status line (1)
	extraTop := 1 // divider
	extraBottom := 0
	if m.resultStatus != "" {
		extraBottom = 2
	}
	avail := maxInt(height-3-extraTop-extraBottom, 3)

	scroll := m.resultScroll
	maxScroll := maxInt(len(content)-avail, 0)
	if scroll > maxScroll {
		scroll = maxScroll
	}
	if scroll < 0 {
		scroll = 0
	}
	end := minInt(scroll+avail, len(content))

	body := []string{m.theme.RenderDivider(width)}
	body = append(body, content[scroll:end]...)
	if m.resultStatus != "" {
		body = append(body, "")
		body = append(body, m.theme.Accent.Render(truncateWidth(m.resultStatus, width)))
	}

	var hints []string
	if m.loginProblem() {
		hints = append(hints, "s", "sign in")
	}
	hints = append(hints, "r", "run again", "o", "folder", "g", "gallery")
	if maxScroll > 0 {
		hints = append(hints, "Up/Down", "scroll")
	}
	footer := m.theme.RenderKeyHints(width, append(hints, "Enter", "home")...)
	return composeScreen(header, body, footer, height)
}

func formatResultHeadline(r instagram.SyncResult, runErr error) string {
	newFiles := fileCountPhrase(r.Downloaded, "new file", "new files")
	already := alreadyTherePhrase(r.Skipped)

	if runErr != nil {
		if r.Downloaded > 0 || r.Skipped > 0 {
			return fmt.Sprintf("Stopped with an error. %s saved, %s.", newFiles, already)
		}
		return "Stopped with an error. No files were saved."
	}
	if r.StoppedReason != "" && !r.Complete {
		if r.Downloaded > 0 && r.Skipped > 0 {
			return fmt.Sprintf("Stopped. %s saved, %s.", newFiles, already)
		}
		if r.Downloaded > 0 {
			return fmt.Sprintf("Stopped. %s saved.", newFiles)
		}
		if r.Skipped > 0 {
			return fmt.Sprintf("Stopped. %s.", already)
		}
		return "Stopped. No new files saved."
	}

	if r.Downloaded > 0 && r.Skipped > 0 {
		return fmt.Sprintf("Done. %s saved, %s.", newFiles, already)
	}
	if r.Downloaded > 0 {
		return fmt.Sprintf("Done. %s saved.", newFiles)
	}
	if r.Skipped > 0 {
		return fmt.Sprintf("Done. Everything is up to date, %s.", already)
	}
	return "Done. No new files found."
}

func fileCountPhrase(n int64, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return formatComma(n) + " " + plural
}

func alreadyTherePhrase(n int64) string {
	if n == 1 {
		return "1 was already there"
	}
	return formatComma(n) + " were already there"
}

func orderedResultSections(items map[string]int64) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	var out []string
	for _, s := range checklistSections {
		if _, ok := items[s.id]; ok {
			out = append(out, s.id)
			seen[s.id] = true
		}
	}
	var extras []string
	for k := range items {
		if !seen[k] {
			extras = append(extras, k)
		}
	}
	sort.Strings(extras)
	return append(out, extras...)
}

// loginProblem reports whether signing in, or finishing a step on Instagram, is what the run needs.
func (m Model) loginProblem() bool {
	texts := []string{m.syncRes.StoppedReason}
	if m.syncErr != nil {
		texts = append(texts, m.syncErr.Error())
	}
	for _, t := range m.syncRes.SectionErrors {
		texts = append(texts, t)
	}
	return slices.ContainsFunc(texts, func(t string) bool {
		return instagram.NeedsAccountAction(t) || strings.Contains(t, string(rverrors.CatAuthRequired))
	})
}

// plainReason drops the category code that errors start with in logs, such as "auth_required: ".
func plainReason(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	return strings.TrimSpace(errorCode.ReplaceAllString(text, ""))
}

var errorCode = regexp.MustCompile(`^[a-z]+(_[a-z]+)+( \(HTTP \d+\))?: |^(blocked|private|transient|validation)( \(HTTP \d+\))?: `)

func plainNextStepForError(sec, errMsg string) string {
	low := strings.ToLower(errMsg)
	switch {
	case instagram.NeedsAccountAction(errMsg):
		return "Press s to open Instagram and finish it, then r to run again."
	case strings.Contains(low, "login") || strings.Contains(low, "sign in") || strings.Contains(low, "auth") || strings.Contains(low, "cookie") || strings.Contains(low, "session") || strings.Contains(low, "401") || strings.Contains(low, "403"):
		return "Press s to sign in, then r to run again."
	case strings.Contains(low, "rate") || strings.Contains(low, "429") || strings.Contains(low, "slow down") || strings.Contains(low, "too many"):
		return "Wait a few minutes, then press r to run again."
	case strings.Contains(low, "private"):
		return "Make sure your signed-in account follows this profile."
	case strings.Contains(low, "own account") || sec == "saved":
		return "Saved items only work on your own signed-in account."
	case strings.Contains(low, "timeout") || strings.Contains(low, "network") || strings.Contains(low, "connection") || strings.Contains(low, "eof"):
		return "Check your internet connection and press r to try again."
	default:
		return "Press r to try again. Files already saved are kept."
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
