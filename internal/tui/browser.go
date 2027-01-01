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

// BrowserModel is a self-contained interactive drive and folder browser.
// On Windows it lists logical drives with free space. In folder mode, row 0
// is always a selectable "Save here" action so any folder can be confirmed
// with arrows and Enter.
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
	ti.Prompt = "> "
	ti.SetWidth(48)
	st := textinput.DefaultDarkStyles()
	st.Cursor.Blink = false
	ti.SetStyles(st)

	m := BrowserModel{
		Mode:   mode,
		Title:  title,
		Height: 10,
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
				return nil
			}
			m.input.Blur()
			m.input.SetValue("")
			m.EnterDir(created)
			m.InfoMsg = "Folder created. Press Enter to save here."
			return nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.ErrMsg = ""
		return cmd
	}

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
				return nil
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
		case "s", "space", " ":
			if m.Mode == BrowserSelectFolder && m.Cursor >= 0 && m.Cursor < len(m.Drives) {
				m.confirmFolder(m.Drives[m.Cursor].Root)
			}
		case "n", "c":
			if m.Mode == BrowserSelectFolder {
				m.ErrMsg = "Open a drive first (Enter), then press n to create a folder."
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
	case "space", " ", "s":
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
			m.input.Placeholder = "New folder name"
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
	if m.Height < 4 {
		return 4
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
	return `D:\Instagram`
}

func (m BrowserModel) pastePreview(th Theme, width int) string {
	raw := fsutil.StripSurroundingQuotes(m.input.Value())
	if raw == "" {
		return ""
	}
	clean := normalizeAbsPath(raw)
	info, err := os.Stat(clean)
	if m.Mode == BrowserSelectCookieFile {
		if err != nil {
			return th.Dim.Render(truncateWidth("File not found yet.", width))
		}
		if info.IsDir() {
			return th.Dim.Render(truncateWidth("Folder. Press Enter to open it.", width))
		}
		return th.Primary.Render(truncateWidth(fmt.Sprintf("Ready (%s).", fsutil.FormatBytes(info.Size())), width))
	}
	if err == nil {
		if info.IsDir() {
			return th.Primary.Render(truncateWidth("Folder exists. Press Enter to use it.", width))
		}
		return th.Bold.Render(truncateWidth("Error: path is a file, not a folder.", width))
	}
	return th.Dim.Render(truncateWidth("Folder does not exist yet. Press Enter to create it.", width))
}

func (m BrowserModel) View(th Theme, width, height int) string {
	if width < 40 {
		width = 40
	}
	if height < 12 {
		height = 12
	}
	th.applyTextInputStyles(&m.input)
	m.input.SetWidth(maxInt(width-6, 20))

	header := th.RenderHeader("ReelVault / "+m.Title, "", width)
	var body []string
	body = append(body, th.RenderDivider(width))

	if m.Stage == stageNewFolder {
		body = append(body, th.Dim.Render("Inside   ")+th.Primary.Render(middleTruncateWidth(m.Current, maxInt(width-9, 16))))
		body = append(body, "")
		body = append(body, th.Primary.Render("New folder name:"))
		body = append(body, truncateWidth(m.input.View(), width))
		if m.ErrMsg != "" {
			body = append(body, "")
			body = append(body, th.Bold.Render(truncateWidth("Error: "+m.ErrMsg, width)))
		}
		footer := th.RenderKeyHints(width, "Enter", "create", "Esc", "cancel")
		return composeScreen(header, body, footer, height)
	}

	if m.Stage == stagePastePath {
		body = append(body, th.Dim.Render(truncateWidth("Type or paste a full path:", width)))
		body = append(body, truncateWidth(m.input.View(), width))
		if prev := m.pastePreview(th, width); prev != "" {
			body = append(body, "")
			body = append(body, prev)
		}
		if m.ErrMsg != "" {
			body = append(body, "")
			body = append(body, th.Bold.Render(truncateWidth("Error: "+m.ErrMsg, width)))
		}
		footer := th.RenderKeyHints(width, "Enter", "confirm", "Esc", "cancel")
		return composeScreen(header, body, footer, height)
	}

	if m.Stage == stageDrives {
		body = append(body, th.Primary.Render("Choose a drive"))
		if m.SavedDefault != "" {
			body = append(body, th.Dim.Render("Current  "+middleTruncateWidth(m.SavedDefault, maxInt(width-9, 16))))
		}
		body = append(body, "")
		if len(m.Drives) == 0 {
			body = append(body, th.Dim.Render(truncateWidth("  No drives found. Press p to type a path.", width)))
		}
		// Reserve lines for header(1), divider(1), subtitle(1-2), blank(1), optional err(1), footer(2)
		maxList := maxInt(height-len(body)-4, 3)
		m.Height = maxList
		m.clampCursor()
		end := minInt(m.Scroll+maxList, len(m.Drives))
		for i := m.Scroll; i < end; i++ {
			d := m.Drives[i]
			name := d.Root
			if d.Label != "" {
				name += " " + d.Label
			}
			space := ""
			if d.TotalBytes > 0 {
				space = fmt.Sprintf("%s free of %s", fsutil.FormatBytesUint(d.FreeBytes), fsutil.FormatBytesUint(d.TotalBytes))
			}
			tag := ""
			if m.Mode == BrowserSelectFolder && pathHasPrefix(m.SavedDefault, d.Root) {
				tag = " (current)"
			}
			linePlain := name
			if space != "" {
				linePlain = fmt.Sprintf("%-18s  %s%s", truncateWidth(name, 18), space, tag)
			} else if tag != "" {
				linePlain += tag
			}
			linePlain = truncateWidth(linePlain, maxInt(width-2, 10))
			if i == m.Cursor {
				body = append(body, th.RenderFocusPrefix(true)+th.Bold.Render(linePlain))
			} else {
				body = append(body, th.RenderFocusPrefix(false)+th.Primary.Render(linePlain))
			}
		}
		if m.ErrMsg != "" {
			body = append(body, "")
			body = append(body, th.Bold.Render(truncateWidth("Note: "+m.ErrMsg, width)))
		}
		var footer string
		if m.Mode == BrowserSelectFolder {
			footer = th.RenderKeyHints(width, "Up/Down", "move", "Enter", "open", "s", "select", "p", "path", "Esc", "back")
		} else {
			footer = th.RenderKeyHints(width, "Up/Down", "move", "Enter", "open", "p", "path", "Esc", "back")
		}
		return composeScreen(header, body, footer, height)
	}

	// stageEntries
	locLabel := "Folder  "
	locVal := middleTruncateWidth(m.Current, maxInt(width-len(locLabel), 16))
	body = append(body, th.Dim.Render(locLabel)+th.Primary.Render(locVal))

	dirs, files := m.entryCounts()
	meta := fmt.Sprintf("%d folders", dirs)
	if dirs == 1 {
		meta = "1 folder"
	}
	if m.Mode == BrowserSelectCookieFile {
		meta += fmt.Sprintf(", %d .txt files", files)
	}
	if drv, ok := m.driveForCurrent(); ok && drv.TotalBytes > 0 {
		meta += fmt.Sprintf("  (%s free)", fsutil.FormatBytesUint(drv.FreeBytes))
	}
	body = append(body, th.Dim.Render(truncateWidth(meta, width)))
	if m.InfoMsg != "" {
		body = append(body, th.Accent.Render(truncateWidth(m.InfoMsg, width)))
	}
	if m.ErrMsg != "" {
		body = append(body, th.Bold.Render(truncateWidth("Error: "+m.ErrMsg, width)))
	}
	body = append(body, th.RenderDivider(width))

	// Available rows for entries list
	maxList := maxInt(height-len(body)-3, 3)
	m.Height = maxList
	m.clampCursor()

	total := m.totalRows()
	end := minInt(m.Scroll+maxList, total)
	hasSel := m.hasSelectRow()
	rowBudget := maxInt(width-2, 10)

	for i := m.Scroll; i < end; i++ {
		focused := i == m.Cursor
		if hasSel && i == 0 {
			folderLabel := filepath.Base(m.Current)
			if folderLabel == "" || folderLabel == "." || folderLabel == string(filepath.Separator) {
				folderLabel = m.Current
			}
			line := truncateWidth("Save here ("+folderLabel+")", rowBudget)
			if focused {
				body = append(body, th.RenderFocusPrefix(true)+th.Accent.Render(line))
			} else {
				body = append(body, th.RenderFocusPrefix(false)+th.Bold.Render(line))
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
		var line string
		if e.IsDir {
			suffix := "/"
			if m.Mode == BrowserSelectFolder && isSamePath(e.Path, m.SavedDefault) {
				suffix = "/  (current)"
			}
			name := middleTruncateWidth(e.Name, maxInt(rowBudget-len(suffix), 8))
			line = truncateWidth(name+suffix, rowBudget)
		} else {
			sizeText := fsutil.FormatBytes(e.Size)
			nameW := maxInt(rowBudget-len(sizeText)-2, 8)
			name := middleTruncateWidth(e.Name, nameW)
			line = truncateWidth(padRightWidth(name, nameW)+"  "+sizeText, rowBudget)
		}
		if focused {
			body = append(body, th.RenderFocusPrefix(true)+th.Bold.Render(line))
		} else {
			body = append(body, th.RenderFocusPrefix(false)+th.Primary.Render(line))
		}
	}

	if len(m.Entries) == 0 && len(body) < height-2 {
		if m.Mode == BrowserSelectCookieFile {
			body = append(body, th.Dim.Render(truncateWidth("  No subfolders or .txt files here. Press Left to go up.", width)))
		} else {
			body = append(body, th.Dim.Render(truncateWidth("  Empty folder. Press Enter to save here, or n for new folder.", width)))
		}
	}

	var footer string
	if m.Mode == BrowserSelectFolder {
		footer = th.RenderKeyHints(width, "Enter", "open/save", "s", "save here", "n", "new", "Left", "up", "d", "drives", "p", "path", "Esc", "back")
	} else {
		footer = th.RenderKeyHints(width, "Enter", "open/pick", "Left", "up", "d", "drives", "p", "path", "Esc", "back")
	}
	return composeScreen(header, body, footer, height)
}
