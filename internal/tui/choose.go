package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/target"
)

type sectionMeta struct {
	id         string
	label      string
	desc       string
	lockedDesc string
}

// checklistSections defines the display order and plain copy for the Choose checklist.
var checklistSections = []sectionMeta{
	{
		id:         "posts",
		label:      "Posts",
		desc:       "photos, videos and carousels",
		lockedDesc: "photos, videos and carousels",
	},
	{
		id:         "reels",
		label:      "Reels",
		desc:       "every reel, trial reels included when Instagram shows them",
		lockedDesc: "every reel, trial reels included when Instagram shows them",
	},
	{
		id:         "reposts",
		label:      "Reposts",
		desc:       "posts and reels they reposted",
		lockedDesc: "needs sign in",
	},
	{
		id:         "stories",
		label:      "Stories",
		desc:       "current 24-hour stories",
		lockedDesc: "needs sign in",
	},
	{
		id:         "highlights",
		label:      "Highlights",
		desc:       "saved story highlights",
		lockedDesc: "needs sign in",
	},
	{
		id:         "tagged",
		label:      "Tagged",
		desc:       "posts they are tagged in",
		lockedDesc: "needs sign in",
	},
	{
		id:         "saved",
		label:      "Saved",
		desc:       "your own account only",
		lockedDesc: "your own account only, needs sign in",
	},
	{
		id:         "profile",
		label:      "Profile info",
		desc:       "picture and bio",
		lockedDesc: "picture and bio",
	},
}

func sectionDisplayName(id string) string {
	low := strings.ToLower(strings.TrimSpace(id))
	for _, s := range checklistSections {
		if s.id == low {
			return s.label
		}
	}
	if low == "" {
		return ""
	}
	return strings.ToUpper(low[:1]) + low[1:]
}

func knownSectionSet() map[string]struct{} {
	set := make(map[string]struct{}, len(target.AllSections))
	for _, s := range target.AllSections {
		set[strings.ToLower(s)] = struct{}{}
	}
	return set
}

// loadSectionSelection restores the user's saved section choices from config.
// Unknown section names are ignored. If saved is empty (or contains only unknown names),
// defaults for the current auth state are returned. Locked sections stay unchecked when signed out.
func loadSectionSelection(saved []string, auth bool) map[string]bool {
	known := knownSectionSet()
	valid := make([]string, 0, len(saved))
	for _, raw := range saved {
		name := strings.ToLower(strings.TrimSpace(raw))
		if _, ok := known[name]; ok {
			valid = append(valid, name)
		}
	}

	sel := make(map[string]bool, len(target.AllSections))
	if len(valid) == 0 {
		defs := target.PublicDefaultSections
		if auth {
			defs = target.AuthDefaultSections
		}
		for _, s := range defs {
			sel[s] = true
		}
		return sel
	}

	for _, s := range valid {
		if !auth && target.IsAuthOnly(s) {
			continue
		}
		sel[s] = true
	}
	return sel
}

func (m Model) selectedSectionsOrdered() []string {
	auth := m.jar.IsAuthenticated()
	out := make([]string, 0, len(checklistSections))
	for _, item := range checklistSections {
		if !auth && target.IsAuthOnly(item.id) {
			continue
		}
		if m.selectedSec[item.id] {
			out = append(out, item.id)
		}
	}
	return out
}

func (m *Model) persistSections() {
	m.cfg.Sections = m.selectedSectionsOrdered()
	_ = m.saveConfig()
}

func (m *Model) openChooseScreen() {
	m.selectedSec = loadSectionSelection(m.cfg.Sections, m.jar.IsAuthenticated())
	m.chooseCursor = 0
	m.chooseHint = ""
	m.pendingUnlockSec = ""
	m.scr = screenChoose
}

func (m Model) isDirectSingleTarget() bool {
	if m.preview.SingleMedia != nil {
		return true
	}
	if m.activeTgt.Kind == target.KindMedia {
		return true
	}
	if m.activeTgt.Kind == target.KindHighlight && m.preview.Profile == nil {
		return true
	}
	return false
}

func (m Model) displayTargetName() string {
	if m.preview.Profile != nil && m.preview.Profile.Username != "" {
		return "@" + m.preview.Profile.Username
	}
	if m.preview.SingleMedia != nil && m.preview.SingleMedia.OwnerUser != "" {
		return "@" + m.preview.SingleMedia.OwnerUser
	}
	if m.activeTgt.Username != "" {
		return "@" + m.activeTgt.Username
	}
	if m.activeTgt.Kind == target.KindHighlight && m.activeTgt.HighlightID != "" {
		return "highlight " + m.activeTgt.HighlightID
	}
	return m.activeTgt.Raw
}

func (m Model) destinationPreviewPath() string {
	base := strings.TrimSpace(m.destDir)
	if base == "" {
		return "(no folder set yet)"
	}
	if m.preview.Profile != nil && m.preview.Profile.Username != "" {
		return filepath.Join(base, m.preview.Profile.Username)
	}
	if m.activeTgt.Username != "" {
		return filepath.Join(base, m.activeTgt.Username)
	}
	return base
}

func (m Model) handleLookupKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "esc" {
		if m.lookupCancel != nil {
			m.lookupCancel()
			m.lookupCancel = nil
		}
		m.lookupSeq++
		m.scr = screenHome
		m.focusHomeInput()
	}
	return m, nil
}

func (m Model) viewLookup(width, height int) string {
	header := m.theme.RenderHeader("ReelVault / Looking up", "", width)
	body := []string{
		m.theme.RenderDivider(width),
		"",
		m.theme.Primary.Render(truncateWidth("Checking "+m.activeTgt.Raw+"...", width)),
		m.theme.Dim.Render(truncateWidth("Getting account details and counts.", width)),
	}
	footer := m.theme.RenderKeyHints(width, "Esc", "cancel")
	return composeScreen(header, body, footer, height)
}

func (m Model) handleChooseKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	auth := m.jar.IsAuthenticated()

	switch key {
	case "esc":
		m.scr = screenHome
		m.focusHomeInput()
		return m, nil
	case "o":
		m.browserPurpose = "choose_dest"
		m.browser = m.openFolderBrowser("Choose Save Folder", m.destDir)
		m.scr = screenDriveBrowser
		return m, nil
	case "i":
		m.authReturnScreen = screenChoose
		m.cookieStatus = ""
		m.cookieErr = ""
		m.scr = screenAuth
		return m, nil
	case "enter":
		if !m.isDirectSingleTarget() && len(m.selectedSectionsOrdered()) == 0 {
			m.chooseHint = "Pick at least one item to save (press Space or a)."
			return m, nil
		}
		if !isUsableFolder(m.destDir) {
			m.browserPurpose = "sync_first_time"
			m.browser = m.openFolderBrowser("Choose Save Folder", m.destDir)
			m.scr = screenDriveBrowser
			return m, nil
		}
		return m.startSync(m.destDir)
	}

	// Direct single-media / highlight targets skip the checklist.
	if m.isDirectSingleTarget() {
		return m, nil
	}

	switch key {
	case "up", "k":
		if m.chooseCursor > 0 {
			m.chooseCursor--
			m.chooseHint = ""
		}
	case "down", "j":
		if m.chooseCursor < len(checklistSections)-1 {
			m.chooseCursor++
			m.chooseHint = ""
		}
	case "space", " ":
		sec := checklistSections[m.chooseCursor]
		if !auth && target.IsAuthOnly(sec.id) {
			m.pendingUnlockSec = sec.id
			m.chooseHint = fmt.Sprintf("%s needs sign in. Press i to sign in and return here.", sec.label)
			return m, nil
		}
		m.selectedSec[sec.id] = !m.selectedSec[sec.id]
		m.chooseHint = ""
		m.persistSections()
	case "a":
		for _, sec := range checklistSections {
			if !auth && target.IsAuthOnly(sec.id) {
				continue
			}
			m.selectedSec[sec.id] = true
		}
		m.chooseHint = ""
		m.persistSections()
	case "n":
		for _, sec := range checklistSections {
			m.selectedSec[sec.id] = false
		}
		m.chooseHint = ""
		m.persistSections()
	}
	return m, nil
}

func (m Model) viewChoose(width, height int) string {
	auth := m.jar.IsAuthenticated()
	rightStatus := "Signed out"
	if auth {
		rightStatus = "Signed in"
	}
	header := m.theme.RenderHeader("ReelVault / Choose", rightStatus, width)

	var body []string
	body = append(body, m.theme.RenderDivider(width))

	// Direct single post/reel/highlight view: skip checklist
	if m.isDirectSingleTarget() {
		body = append(body, m.renderDirectTargetLines(width)...)
		body = append(body, "")
		destPrefix := "Save to  "
		destVal := middleTruncateWidth(m.destinationPreviewPath(), maxInt(width-len(destPrefix), 14))
		body = append(body, m.theme.Dim.Render(destPrefix)+m.theme.Primary.Render(destVal))
		if m.chooseHint != "" {
			body = append(body, "")
			body = append(body, m.theme.Bold.Render(truncateWidth(m.chooseHint, width)))
		}
		var footer string
		if !auth {
			footer = m.theme.RenderKeyHints(width, "Enter", "download", "o", "change folder", "i", "sign in", "Esc", "back")
		} else {
			footer = m.theme.RenderKeyHints(width, "Enter", "download", "o", "change folder", "Esc", "back")
		}
		return composeScreen(header, body, footer, height)
	}

	// Account summary in 1-2 lines
	body = append(body, m.renderProfileHeaderLines(width)...)
	body = append(body, "")
	body = append(body, m.theme.Dim.Render("What to save"))

	// Checklist rows (scrollable if terminal height is very small)
	// Fixed bottom inside body: blank(1) + Save to(1) + optional hint(1)
	reservedBelow := 2
	if m.chooseHint != "" {
		reservedBelow = 3
	}
	maxRows := maxInt(height-3-len(body)-reservedBelow, 3)
	start := 0
	if len(checklistSections) > maxRows {
		if m.chooseCursor >= maxRows {
			start = m.chooseCursor - maxRows + 1
		}
		if start > len(checklistSections)-maxRows {
			start = len(checklistSections) - maxRows
		}
		if start < 0 {
			start = 0
		}
	}
	end := minInt(start+maxRows, len(checklistSections))

	// Column widths: "> [x] " (6) + label (12) + " " (1) + desc + optional count
	for i := start; i < end; i++ {
		sec := checklistSections[i]
		focused := i == m.chooseCursor
		locked := !auth && target.IsAuthOnly(sec.id)
		checked := !locked && m.selectedSec[sec.id]

		prefix := m.theme.RenderFocusPrefix(focused)
		box := m.theme.RenderCheckbox(checked, locked)
		labelText := padRightWidth(sec.label, 12)
		var labelStyled string
		if locked {
			labelStyled = m.theme.Faint.Render(labelText)
		} else if focused {
			labelStyled = m.theme.Bold.Render(labelText)
		} else {
			labelStyled = m.theme.Primary.Render(labelText)
		}

		desc := sec.desc
		if locked {
			desc = sec.lockedDesc + " (locked)"
		}
		countStr := m.sectionCountText(sec.id)

		// Used width so far: 2 (prefix) + 3 (box) + 1 (space) + 12 (label) + 1 (space) = 19
		remW := width - 19
		if remW < 4 {
			body = append(body, prefix+box+" "+labelStyled)
			continue
		}
		if countStr != "" && remW > len(countStr)+8 {
			descBudget := remW - len(countStr) - 2
			descPart := padRightWidth(desc, descBudget)
			body = append(body, prefix+box+" "+labelStyled+" "+m.theme.Dim.Render(descPart)+"  "+m.theme.Primary.Render(countStr))
		} else {
			descPart := truncateWidth(desc, remW)
			body = append(body, prefix+box+" "+labelStyled+" "+m.theme.Dim.Render(descPart))
		}
	}

	body = append(body, "")
	destPrefix := "Save to  "
	destVal := middleTruncateWidth(m.destinationPreviewPath(), maxInt(width-len(destPrefix), 14))
	body = append(body, m.theme.Dim.Render(destPrefix)+m.theme.Primary.Render(destVal))

	if m.chooseHint != "" {
		body = append(body, m.theme.Bold.Render(truncateWidth(m.chooseHint, width)))
	}

	var footer string
	if !auth {
		footer = m.theme.RenderKeyHints(width, "Space", "toggle", "a", "all", "n", "none", "Enter", "start", "o", "folder", "i", "sign in", "Esc", "back")
	} else {
		footer = m.theme.RenderKeyHints(width, "Space", "toggle", "a", "all", "n", "none", "Enter", "start", "o", "folder", "Esc", "back")
	}
	return composeScreen(header, body, footer, height)
}

func (m Model) renderProfileHeaderLines(width int) []string {
	p := m.preview.Profile
	if p == nil {
		return []string{m.theme.Bold.Render(truncateWidth(m.displayTargetName(), width))}
	}
	var headParts []string
	headParts = append(headParts, "@"+p.Username)
	if p.FullName != "" {
		headParts = append(headParts, p.FullName)
	}
	if p.IsVerified {
		headParts = append(headParts, "[verified]")
	}
	if p.IsPrivate {
		headParts = append(headParts, "[private]")
	}
	line1 := m.theme.Bold.Render(truncateWidth(strings.Join(headParts, "  "), width))

	var stats []string
	if p.FollowerCount > 0 {
		stats = append(stats, formatComma(p.FollowerCount)+" followers")
	}
	if p.MediaCount > 0 {
		stats = append(stats, formatComma(p.MediaCount)+" posts")
	}
	if len(stats) == 0 {
		return []string{line1}
	}
	line2 := m.theme.Dim.Render(truncateWidth(strings.Join(stats, "   "), width))
	return []string{line1, line2}
}

func (m Model) renderDirectTargetLines(width int) []string {
	if sm := m.preview.SingleMedia; sm != nil {
		kind := "Post"
		switch m.activeTgt.MediaKind {
		case target.MediaReel:
			kind = "Reel"
		case target.MediaTV:
			kind = "Video"
		default:
			if sm.IsVideo {
				kind = "Video post"
			}
		}
		who := kind
		if sm.OwnerUser != "" {
			who += " by @" + sm.OwnerUser
		}
		lines := []string{m.theme.Bold.Render(truncateWidth(who, width))}
		var meta []string
		if len(sm.Slides) > 1 {
			meta = append(meta, fmt.Sprintf("%d slides", len(sm.Slides)))
		} else if len(sm.Slides) == 1 {
			if sm.IsVideo {
				meta = append(meta, "1 video")
			} else {
				meta = append(meta, "1 photo")
			}
		}
		if sm.Shortcode != "" {
			meta = append(meta, sm.Shortcode)
		}
		if len(meta) > 0 {
			lines = append(lines, m.theme.Dim.Render(truncateWidth(strings.Join(meta, "   "), width)))
		}
		if capText := strings.Join(strings.Fields(sm.Caption), " "); capText != "" {
			lines = append(lines, m.theme.Primary.Render(truncateWidth(capText, width)))
		}
		return lines
	}

	if m.activeTgt.Kind == target.KindHighlight {
		return []string{
			m.theme.Bold.Render(truncateWidth("Highlight album #"+m.activeTgt.HighlightID, width)),
			m.theme.Dim.Render(truncateWidth("Direct highlight link", width)),
		}
	}
	return []string{
		m.theme.Bold.Render(truncateWidth("Direct link: "+m.activeTgt.Raw, width)),
	}
}

func (m Model) sectionCountText(secID string) string {
	switch secID {
	case "posts":
		if m.preview.PostsCount.Known && m.preview.PostsCount.Count > 0 {
			return formatCountEstimateShort(m.preview.PostsCount)
		}
		if m.preview.Profile != nil && m.preview.Profile.MediaCount > 0 {
			return formatComma(m.preview.Profile.MediaCount)
		}
	case "reels":
		if m.preview.ReelsCount.Known && m.preview.ReelsCount.Count > 0 {
			return formatCountEstimateShort(m.preview.ReelsCount)
		}
		if m.preview.Profile != nil && m.preview.Profile.ClipsCount > 0 {
			return formatComma(m.preview.Profile.ClipsCount)
		}
	}
	return ""
}

func formatCountEstimateShort(c instagram.CountEstimate) string {
	if !c.Known {
		return ""
	}
	if c.Partial {
		return formatComma(c.Count) + "+"
	}
	return formatComma(c.Count)
}
