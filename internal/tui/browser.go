package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/fsutil"
)

type BrowserMode int

const (
	BrowserSelectFolder BrowserMode = iota
	BrowserSelectCookieFile
)

type browserStage int

const (
	stageDrives browserStage = iota
	stageEntries
	stageNewFolder
	stagePastePath
)

// BrowserModel is a self-contained interactive drive & folder browser.
// On Windows it enumerates logical drives (C:\, D:\, V:\, ...) with visual storage bars.
// In folder mode, row 0 is always a selectable "✓ Save here" action so users can
// confirm any folder (including empty or newly created ones) using only ↑↓ and Enter.
type BrowserModel struct {
	Mode         BrowserMode
	Title        string
	SavedDefault string
	Stage        browserStage
	Drives       []fsutil.DriveInfo
	Current      string
	Entries      []fsutil.Entry
	Cursor       int
	Scroll       int
	Height       int
	ErrMsg       string
	InfoMsg      string
	Done         bool
	Cancelled    bool
	Selected     string

	input textinput.Model
}

func NewBrowserModel(mode BrowserMode, title, initialDir string) BrowserModel {
	ti := textinput.New()
	ti.CharLimit = 512
	ti.SetWidth(54)

	m := BrowserModel{
		Mode:   mode,
		Title:  title,
		Height: 12,
		Drives: fsutil.ListDrives(),
		input:  ti,
	}
	if mode == BrowserSelectFolder && initialDir != "" {
		m.SavedDefault = normalizeAbsPath(initialDir)
	}
	if initialDir != "" {
		clean := normalizeAbsPath(initialDir)
		if entries, err := fsutil.ListDir(clean, mode == BrowserSelectCookieFile, cookieFilter(mode)); err == nil {
			m.Stage = stageEntries
			m.Current = clean
			m.Entries = entries
			return m
		}
	}
	m.Stage = stageDrives
	return m
}

func normalizeAbsPath(p string) string {
	clean := filepath.Clean(fsutil.StripSurroundingQuotes(p))
	if abs, err := filepath.Abs(clean); err == nil {
		return abs
	}
	return clean
}

func isSamePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return strings.EqualFold(normalizeAbsPath(a), normalizeAbsPath(b))
}

func pathHasPrefix(path, prefix string) bool {
	if path == "" || prefix == "" {
		return false
	}
	p := strings.ToLower(normalizeAbsPath(path))
	pref := strings.ToLower(normalizeAbsPath(prefix))
	if p == pref {
		return true
	}
	if !strings.HasSuffix(pref, string(filepath.Separator)) {
		pref += string(filepath.Separator)
	}
	return strings.HasPrefix(p, pref)
}

func cookieFilter(mode BrowserMode) string {
	if mode == BrowserSelectCookieFile {
		return ".txt"
	}
	return ""
}

func (m *BrowserModel) hasSelectRow() bool {
	return m.Stage == stageEntries && m.Mode == BrowserSelectFolder
}

func (m *BrowserModel) totalRows() int {
	if m.Stage == stageDrives {
		return len(m.Drives)
	}
	n := len(m.Entries)
	if m.hasSelectRow() {
		n++
	}
	return n
}

func (m *BrowserModel) clampCursor() {
	total := m.totalRows()
	if total <= 0 {
		m.Cursor = 0
		m.Scroll = 0
		return
	}
	if m.Cursor >= total {
		m.Cursor = total - 1
	}
	if m.Cursor < 0 {
		m.Cursor = 0
	}
	rows := m.visibleRows()
	if m.Cursor < m.Scroll {
		m.Scroll = m.Cursor
	}
	if m.Cursor >= m.Scroll+rows {
		m.Scroll = m.Cursor - rows + 1
	}
	if m.Scroll < 0 {
		m.Scroll = 0
	}
}

func (m *BrowserModel) RefreshDrives() {
	m.Drives = fsutil.ListDrives()
	m.Stage = stageDrives
	m.Current = ""
	m.Cursor = 0
	m.Scroll = 0
	m.ErrMsg = ""
	m.InfoMsg = ""
	// Pre-highlight the drive containing SavedDefault so reopening feels effortless.
	if m.SavedDefault != "" {
		for i, d := range m.Drives {
			if pathHasPrefix(m.SavedDefault, d.Root) {
				m.Cursor = i
				break
			}
		}
	}
	m.clampCursor()
}

func (m *BrowserModel) EnterDir(dir string) {
	clean := normalizeAbsPath(dir)
	entries, err := fsutil.ListDir(clean, m.Mode == BrowserSelectCookieFile, cookieFilter(m.Mode))
	if err != nil {
		m.ErrMsg = fmt.Sprintf("Cannot open %s: %v", clean, err)
		return
	}
	m.Stage = stageEntries
	m.Current = clean
	m.Entries = entries
	m.Cursor = 0
	m.Scroll = 0
	m.ErrMsg = ""
	m.InfoMsg = ""
	m.clampCursor()
}

func (m *BrowserModel) UpDir() {
	if m.Stage != stageEntries || m.Current == "" {
		m.RefreshDrives()
		return
	}
	parent := filepath.Dir(m.Current)
	if isSamePath(parent, m.Current) {
		m.RefreshDrives()
		return
	}
	prev := m.Current
	m.EnterDir(parent)
	// Restore cursor onto the folder we just stepped out of.
	if m.Stage == stageEntries {
		offset := 0
		if m.hasSelectRow() {
			offset = 1
		}
		for i, e := range m.Entries {
			if isSamePath(e.Path, prev) {
				m.Cursor = i + offset
				m.clampCursor()
				break
			}
		}
	}
}

func (m *BrowserModel) confirmFolder(dir string) bool {
	raw := fsutil.StripSurroundingQuotes(dir)
	if err := fsutil.ValidateDestination(raw); err != nil {
		m.ErrMsg = err.Error()
		return false
	}
	clean := normalizeAbsPath(raw)
	if err := fsutil.EnsureWritable(clean); err != nil {
		m.ErrMsg = err.Error()
		return false
	}
	m.Selected = clean
	m.Done = true
	m.ErrMsg = ""
	return true
}

func (m *BrowserModel) confirmCookieFile(path string) bool {
	raw := fsutil.StripSurroundingQuotes(path)
	if raw == "" {
		m.ErrMsg = "Path cannot be empty"
		return false
	}
	clean := normalizeAbsPath(raw)
	info, err := os.Stat(clean)
	if err != nil {
		m.ErrMsg = fmt.Sprintf("File not found: %s", clean)
		return false
	}
	if info.IsDir() {
		// If user pasted a folder path in cookie mode, open it instead of failing.
		m.input.Blur()
		m.EnterDir(clean)
		return false
	}
	m.Selected = clean
	m.Done = true
	m.ErrMsg = ""
	return true
}

func (m *BrowserModel) Update(msg tea.Msg) tea.Cmd {
	kp, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.Stage == stageNewFolder || m.Stage == stagePastePath {
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return cmd
		}
		return nil
	}
	key := kp.String()

	// Modal text input: Create Subfolder
	if m.Stage == stageNewFolder {
		switch key {
		case "esc":
			m.Stage = stageEntries
			m.input.Blur()
			m.ErrMsg = ""
			return nil
		case "enter":
			name := strings.TrimSpace(m.input.Value())
			created, err := fsutil.CreateFolder(m.Current, name)
			if err != nil {
				m.ErrMsg = err.Error()
				return nil // Keep input focused so user can fix the name immediately.
			}
			m.input.Blur()
			m.input.SetValue("")
			m.EnterDir(created)
			m.InfoMsg = "Created folder — press Enter to save here"
			return nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.ErrMsg = ""
		return cmd
	}

	// Modal text input: Paste / Type Path
	if m.Stage == stagePastePath {
		switch key {
		case "esc":
			if m.Current != "" {
				m.Stage = stageEntries
			} else {
				m.Stage = stageDrives
			}
			m.input.Blur()
			m.ErrMsg = ""
			return nil
		case "enter":
			raw := fsutil.StripSurroundingQuotes(m.input.Value())
			if raw == "" {
				m.ErrMsg = "Path cannot be empty"
				return nil // Keep input focused.
			}
			if m.Mode == BrowserSelectCookieFile {
				if m.confirmCookieFile(raw) {
					m.input.Blur()
				}
				return nil
			}
			if m.confirmFolder(raw) {
				m.input.Blur()
			}
			return nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.ErrMsg = ""
		return cmd
	}

	// Drive list stage
	if m.Stage == stageDrives {
		switch key {
		case "esc", "q":
			m.Cancelled = true
			return nil
		case "up", "k":
			if m.Cursor > 0 {
				m.Cursor--
				m.ErrMsg = ""
			}
		case "down", "j":
			if m.Cursor < len(m.Drives)-1 {
				m.Cursor++
				m.ErrMsg = ""
			}
		case "enter", "right", "l":
			if m.Cursor >= 0 && m.Cursor < len(m.Drives) {
				m.EnterDir(m.Drives[m.Cursor].Root)
			}
		case "s", " ":
			if m.Mode == BrowserSelectFolder && m.Cursor >= 0 && m.Cursor < len(m.Drives) {
				m.confirmFolder(m.Drives[m.Cursor].Root)
			}
		case "n", "c":
			if m.Mode == BrowserSelectFolder {
				m.ErrMsg = "Open a drive first (Enter), then press n to create a subfolder."
			}
		case "p":
			m.Stage = stagePastePath
			m.input.SetValue(m.SavedDefault)
			m.input.CursorEnd()
			m.input.Placeholder = pathPlaceholder(m.Mode)
			m.ErrMsg = ""
			return m.input.Focus()
		}
		m.clampCursor()
		return nil
	}

	// Entries browsing stage
	switch key {
	case "esc", "q":
		m.Cancelled = true
		return nil
	case "d":
		m.RefreshDrives()
	case "backspace", "left", "h":
		m.UpDir()
	case "up", "k":
		if m.Cursor > 0 {
			m.Cursor--
			m.ErrMsg = ""
		}
	case "down", "j":
		if m.Cursor < m.totalRows()-1 {
			m.Cursor++
			m.ErrMsg = ""
		}
	case "enter":
		if m.hasSelectRow() && m.Cursor == 0 {
			m.confirmFolder(m.Current)
			return nil
		}
		idx := m.Cursor
		if m.hasSelectRow() {
			idx--
		}
		if idx >= 0 && idx < len(m.Entries) {
			e := m.Entries[idx]
			if e.IsDir {
				m.EnterDir(e.Path)
			} else if m.Mode == BrowserSelectCookieFile {
				m.Selected = e.Path
				m.Done = true
			}
		}
	case "right", "l":
		idx := m.Cursor
		if m.hasSelectRow() {
			if m.Cursor == 0 {
				return nil
			}
			idx--
		}
		if idx >= 0 && idx < len(m.Entries) && m.Entries[idx].IsDir {
			m.EnterDir(m.Entries[idx].Path)
		}
	case " ", "s":
		if m.Mode == BrowserSelectFolder {
			m.confirmFolder(m.Current)
			return nil
		}
		if m.Cursor >= 0 && m.Cursor < len(m.Entries) && !m.Entries[m.Cursor].IsDir {
			m.Selected = m.Entries[m.Cursor].Path
			m.Done = true
		}
	case "n", "c":
		if m.Mode == BrowserSelectFolder {
			m.Stage = stageNewFolder
			m.input.SetValue("")
			m.input.Placeholder = "New folder name (e.g. ReelVault)"
			m.ErrMsg = ""
			return m.input.Focus()
		}
	case "p":
		m.Stage = stagePastePath
		m.input.SetValue(m.Current)
		m.input.CursorEnd()
		m.input.Placeholder = pathPlaceholder(m.Mode)
		m.ErrMsg = ""
		return m.input.Focus()
	}
	m.clampCursor()
	return nil
}

func (m *BrowserModel) visibleRows() int {
	if m.Height < 6 {
		return 6
	}
	return m.Height
}

func (m BrowserModel) driveForCurrent() (fsutil.DriveInfo, bool) {
	var best fsutil.DriveInfo
	found := false
	for _, d := range m.Drives {
		if pathHasPrefix(m.Current, d.Root) {
			if !found || len(d.Root) > len(best.Root) {
				best = d
				found = true
			}
		}
	}
	return best, found
}

func (m BrowserModel) entryCounts() (dirs, files int) {
	for _, e := range m.Entries {
		if e.IsDir {
			dirs++
		} else {
			files++
		}
	}
	return dirs, files
}

func pathPlaceholder(mode BrowserMode) string {
	if mode == BrowserSelectCookieFile {
		return `D:\cookies.txt`
	}
	return `D:\Instagram-Archives`
}

func renderDriveBar(usedFrac float64, width int) string {
	if width < 8 {
		width = 8
	}
	if usedFrac < 0 {
		usedFrac = 0
	}
	if usedFrac > 1 {
		usedFrac = 1
	}
	filled := int(usedFrac*float64(width) + 0.5)
	if filled > width {
		filled = width
	}
	return strings.Repeat("━", filled) + strings.Repeat("─", width-filled)
}

func (m BrowserModel) pastePreview(th Theme) string {
	raw := fsutil.StripSurroundingQuotes(m.input.Value())
	if raw == "" {
		return ""
	}
	clean := normalizeAbsPath(raw)
	info, err := os.Stat(clean)
	if m.Mode == BrowserSelectCookieFile {
		if err != nil {
			return th.StatusWarn.Render("○ File not found yet")
		}
		if info.IsDir() {
			return th.StatusInfo.Render("▸ Folder — Enter will open it")
		}
		return th.StatusOK.Render(fmt.Sprintf("● Ready (%s)", fsutil.FormatBytes(info.Size())))
	}
	if err == nil {
		if info.IsDir() {
			return th.StatusOK.Render("● Folder exists — Enter confirms & verifies write access")
		}
		return th.StatusErr.Render("● Path is a file, not a folder")
	}
	return th.StatusInfo.Render("○ Folder does not exist yet — Enter will create it")
}

func (m BrowserModel) View(th Theme, width int) string {
	cardWidth := minInt(maxInt(width-4, 54), 92)
	innerWidth := maxInt(cardWidth-10, 40)

	var b strings.Builder
	b.WriteString(th.RenderBreadcrumb("Vault", m.Title) + "\n\n")

	if m.Stage == stageNewFolder {
		b.WriteString(th.Label.Render("Parent   ") + th.Value.Render(m.Current) + "\n\n")
		b.WriteString(th.Label.Render("New subfolder name") + "\n")
		b.WriteString(m.input.View() + "\n")
		if m.ErrMsg != "" {
			b.WriteString("\n" + th.StatusErr.Render("● "+m.ErrMsg))
		}
		b.WriteString("\n\n" + th.RenderHelpBar("Enter", "create & enter", "Esc", "cancel"))
		return th.PanelActive.Width(cardWidth).Render(b.String())
	}

	if m.Stage == stagePastePath {
		b.WriteString(th.Label.Render("Type or paste a full path (quotes are stripped automatically)") + "\n\n")
		b.WriteString(m.input.View() + "\n")
		if prev := m.pastePreview(th); prev != "" {
			b.WriteString("\n" + prev)
		}
		if m.ErrMsg != "" {
			b.WriteString("\n" + th.StatusErr.Render("● "+m.ErrMsg))
		}
		b.WriteString("\n\n" + th.RenderHelpBar("Enter", "confirm", "Esc", "cancel"))
		return th.PanelActive.Width(cardWidth).Render(b.String())
	}

	if m.Stage == stageDrives {
		b.WriteString(th.Label.Render("Choose a drive") + "\n")
		if m.SavedDefault != "" {
			b.WriteString(th.Muted.Render("Saved default  "+m.SavedDefault) + "\n")
		}
		b.WriteString(th.RenderDivider(innerWidth) + "\n")
		if len(m.Drives) == 0 {
			b.WriteString(th.Muted.Render("  No drives detected — press p to enter a path.") + "\n")
		}
		for i, d := range m.Drives {
			name := d.Root
			if d.Label != "" {
				name += " " + th.Muted.Render(d.Label)
			}
			badge := ""
			if m.Mode == BrowserSelectFolder && pathHasPrefix(m.SavedDefault, d.Root) {
				badge = "  " + th.StatusOK.Render("● default")
			}
			bar := ""
			space := ""
			if d.TotalBytes > 0 {
				used := float64(d.TotalBytes-d.FreeBytes) / float64(d.TotalBytes)
				bar = "  " + th.Muted.Render(renderDriveBar(used, 12))
				space = fmt.Sprintf("  %s free / %s", fsutil.FormatBytesUint(d.FreeBytes), fsutil.FormatBytesUint(d.TotalBytes))
			}
			line := fmt.Sprintf("%-18s%s%s%s", name, bar, th.Muted.Render(space), badge)
			if i == m.Cursor {
				b.WriteString(th.MenuSelected.Render("▎ "+line) + "\n")
			} else {
				b.WriteString(th.MenuItem.Render("  "+line) + "\n")
			}
		}
		if m.ErrMsg != "" {
			b.WriteString("\n" + th.StatusErr.Render("● "+m.ErrMsg) + "\n")
		}
		b.WriteString("\n")
		if m.Mode == BrowserSelectFolder {
			b.WriteString(th.RenderHelpBar("↑↓", "move", "Enter", "open drive", "s", "select root", "p", "type path", "Esc", "back"))
		} else {
			b.WriteString(th.RenderHelpBar("↑↓", "move", "Enter", "open drive", "p", "type path", "Esc", "back"))
		}
		return th.PanelActive.Width(cardWidth).Render(b.String())
	}

	// stageEntries
	locLine := th.Value.Render(fsutil.MiddleEllipsis(m.Current, maxInt(innerWidth-14, 30)))
	if m.Mode == BrowserSelectFolder && isSamePath(m.Current, m.SavedDefault) {
		locLine += "  " + th.StatusOK.Render("● saved default")
	}
	b.WriteString(th.Label.Render("Location  ") + locLine + "\n")

	dirs, files := m.entryCounts()
	meta := fmt.Sprintf("%d folder(s)", dirs)
	if m.Mode == BrowserSelectCookieFile {
		meta += fmt.Sprintf("  ·  %d .txt file(s)", files)
	}
	if drv, ok := m.driveForCurrent(); ok && drv.TotalBytes > 0 {
		meta += fmt.Sprintf("  ·  %s free on %s", fsutil.FormatBytesUint(drv.FreeBytes), drv.Root)
	}
	b.WriteString(th.Muted.Render(meta) + "\n")
	if m.InfoMsg != "" {
		b.WriteString(th.StatusOK.Render("● "+m.InfoMsg) + "\n")
	}
	if m.ErrMsg != "" {
		b.WriteString(th.StatusErr.Render("● "+m.ErrMsg) + "\n")
	}
	b.WriteString(th.RenderDivider(innerWidth) + "\n")

	total := m.totalRows()
	rows := m.visibleRows()
	end := m.Scroll + rows
	if end > total {
		end = total
	}
	hasSel := m.hasSelectRow()
	for i := m.Scroll; i < end; i++ {
		if hasSel && i == 0 {
			folderLabel := filepath.Base(m.Current)
			if folderLabel == "" || folderLabel == "." || folderLabel == string(filepath.Separator) {
				folderLabel = m.Current
			}
			line := fmt.Sprintf("✓ Save here  (%s)", fsutil.MiddleEllipsis(folderLabel, 44))
			if i == m.Cursor {
				b.WriteString(th.MenuSelected.Render("▎ "+th.StatusOK.Render(line)) + "\n")
			} else {
				b.WriteString(th.MenuItem.Render("  "+th.StatusOK.Render(line)) + "\n")
			}
			continue
		}
		entryIdx := i
		if hasSel {
			entryIdx--
		}
		if entryIdx < 0 || entryIdx >= len(m.Entries) {
			continue
		}
		e := m.Entries[entryIdx]
		icon := "▸ "
		suffix := ""
		if !e.IsDir {
			icon = "  "
			suffix = "  " + th.Muted.Render(fsutil.FormatBytes(e.Size))
		} else if m.Mode == BrowserSelectFolder && isSamePath(e.Path, m.SavedDefault) {
			suffix = "  " + th.StatusOK.Render("● default")
		}
		name := fsutil.MiddleEllipsis(e.Name, maxInt(innerWidth-20, 28))
		line := icon + name + suffix
		if i == m.Cursor {
			b.WriteString(th.MenuSelected.Render("▎ "+line) + "\n")
		} else {
			b.WriteString(th.MenuItem.Render("  "+line) + "\n")
		}
	}

	if len(m.Entries) == 0 {
		if m.Mode == BrowserSelectCookieFile {
			b.WriteString(th.Muted.Render("  No subfolders or .txt files here — press ← to go up or d for drives.") + "\n")
		} else {
			b.WriteString(th.Muted.Render("  Empty folder — press Enter on 'Save here', or n to create a subfolder.") + "\n")
		}
	} else if total > rows {
		b.WriteString(th.Muted.Render(fmt.Sprintf("  Showing %d–%d of %d", m.Scroll+1, end, total)) + "\n")
	}

	b.WriteString("\n")
	if m.Mode == BrowserSelectFolder {
		if cardWidth < 86 {
			b.WriteString(th.RenderHelpBar("↑↓", "move", "Enter", "select / open", "s", "save here", "n", "new folder") + "\n")
			b.WriteString(th.RenderHelpBar("←", "up", "d", "drives", "p", "type path", "Esc", "back"))
		} else {
			b.WriteString(th.RenderHelpBar("↑↓", "move", "Enter", "select/open", "s", "save here", "n", "new folder", "←", "up", "d", "drives", "p", "path", "Esc", "back"))
		}
	} else {
		b.WriteString(th.RenderHelpBar("↑↓", "move", "Enter", "open / pick", "←", "up", "d", "drives", "p", "path", "Esc", "back"))
	}
	return th.PanelActive.Width(cardWidth).Render(b.String())
}
