package tui

import (
	"fmt"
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
// On Windows it enumerates logical drives (C:\, D:\, V:\, ...) with free space.
// Users can navigate into subfolders, go up, create a new subfolder, or paste a path directly.
type BrowserModel struct {
	Mode      BrowserMode
	Title     string
	Stage     browserStage
	Drives    []fsutil.DriveInfo
	Current   string
	Entries   []fsutil.Entry
	Cursor    int
	Scroll    int
	Height    int
	ErrMsg    string
	InfoMsg   string
	Done      bool
	Cancelled bool
	Selected  string

	input textinput.Model
}

func NewBrowserModel(mode BrowserMode, title, initialDir string) BrowserModel {
	ti := textinput.New()
	ti.CharLimit = 512
	ti.SetWidth(52)

	m := BrowserModel{
		Mode:   mode,
		Title:  title,
		Height: 12,
		Drives: fsutil.ListDrives(),
		input:  ti,
	}
	if initialDir != "" {
		clean := filepath.Clean(fsutil.StripSurroundingQuotes(initialDir))
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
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

func cookieFilter(mode BrowserMode) string {
	if mode == BrowserSelectCookieFile {
		return ".txt"
	}
	return ""
}

func (m *BrowserModel) RefreshDrives() {
	m.Drives = fsutil.ListDrives()
	m.Stage = stageDrives
	m.Current = ""
	m.Cursor = 0
	m.Scroll = 0
	m.ErrMsg = ""
	m.InfoMsg = ""
}

func (m *BrowserModel) EnterDir(dir string) {
	clean := filepath.Clean(fsutil.StripSurroundingQuotes(dir))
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
}

func (m *BrowserModel) UpDir() {
	if m.Stage != stageEntries || m.Current == "" {
		m.RefreshDrives()
		return
	}
	parent := filepath.Dir(m.Current)
	if parent == m.Current {
		m.RefreshDrives()
		return
	}
	m.EnterDir(parent)
}

func (m *BrowserModel) Update(msg tea.Msg) (tea.Cmd) {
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

	// Modal text inputs (Create Subfolder / Paste Path)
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
			m.InfoMsg = "Created folder: " + created
			return nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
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
			m.input.Blur()
			if m.Mode == BrowserSelectCookieFile {
				m.Selected = filepath.Clean(raw)
				m.Done = true
				return nil
			}
			if err := fsutil.ValidateDestination(raw); err != nil {
				m.ErrMsg = err.Error()
				return nil
			}
			clean := filepath.Clean(raw)
			if abs, err := filepath.Abs(clean); err == nil {
				clean = abs
			}
			m.Selected = clean
			m.Done = true
			return nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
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
			}
		case "down", "j":
			if m.Cursor < len(m.Drives)-1 {
				m.Cursor++
			}
		case "enter", "right", "l":
			if m.Cursor >= 0 && m.Cursor < len(m.Drives) {
				m.EnterDir(m.Drives[m.Cursor].Root)
			}
		case "p":
			m.Stage = stagePastePath
			m.input.SetValue("")
			m.input.Placeholder = pathPlaceholder(m.Mode)
			m.ErrMsg = ""
			return m.input.Focus()
		}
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
			if m.Cursor < m.Scroll {
				m.Scroll = m.Cursor
			}
		}
	case "down", "j":
		if m.Cursor < len(m.Entries)-1 {
			m.Cursor++
			if m.Cursor >= m.Scroll+m.visibleRows() {
				m.Scroll = m.Cursor - m.visibleRows() + 1
			}
		}
	case "enter", "right", "l":
		if m.Cursor >= 0 && m.Cursor < len(m.Entries) {
			e := m.Entries[m.Cursor]
			if e.IsDir {
				m.EnterDir(e.Path)
			} else if m.Mode == BrowserSelectCookieFile {
				m.Selected = e.Path
				m.Done = true
			}
		}
	case " ", "s":
		if m.Mode == BrowserSelectFolder {
			if err := fsutil.ValidateDestination(m.Current); err != nil {
				m.ErrMsg = err.Error()
				return nil
			}
			m.Selected = m.Current
			m.Done = true
		} else if m.Cursor >= 0 && m.Cursor < len(m.Entries) && !m.Entries[m.Cursor].IsDir {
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
		m.input.Placeholder = pathPlaceholder(m.Mode)
		m.ErrMsg = ""
		return m.input.Focus()
	}
	return nil
}

func (m *BrowserModel) visibleRows() int {
	if m.Height < 5 {
		return 5
	}
	return m.Height
}

func pathPlaceholder(mode BrowserMode) string {
	if mode == BrowserSelectCookieFile {
		return `D:\path\to\cookies.txt`
	}
	return `D:\InstagramArchives`
}

func (m BrowserModel) View(th Theme, width int) string {
	var b strings.Builder
	b.WriteString(th.RenderBreadcrumb("Vault", m.Title) + "\n\n")

	if m.Stage == stageNewFolder {
		b.WriteString(th.Label.Render("Parent  ") + th.Value.Render(m.Current) + "\n\n")
		b.WriteString(th.Label.Render("New subfolder name\n"))
		b.WriteString(m.input.View() + "\n")
		if m.ErrMsg != "" {
			b.WriteString("\n" + th.StatusErr.Render("● "+m.ErrMsg))
		}
		b.WriteString("\n\n" + th.RenderHelpBar("Enter", "create & open", "Esc", "cancel"))
		return th.PanelActive.Width(minInt(width-4, 92)).Render(b.String())
	}

	if m.Stage == stagePastePath {
		b.WriteString(th.Label.Render("Paste or type a path (surrounding quotes are stripped automatically):\n\n"))
		b.WriteString(m.input.View() + "\n")
		if m.ErrMsg != "" {
			b.WriteString("\n" + th.StatusErr.Render("● "+m.ErrMsg))
		}
		b.WriteString("\n\n" + th.RenderHelpBar("Enter", "confirm", "Esc", "cancel"))
		return th.PanelActive.Width(minInt(width-4, 92)).Render(b.String())
	}

	if m.Stage == stageDrives {
		b.WriteString(th.Label.Render("Select a drive") + "\n\n")
		if len(m.Drives) == 0 {
			b.WriteString(th.Muted.Render("  No drives detected — press p to enter a path.") + "\n")
		}
		for i, d := range m.Drives {
			label := d.Root
			if d.Label != "" {
				label += "  " + th.Muted.Render(d.Label)
			}
			if d.TotalBytes > 0 {
				label += fmt.Sprintf("   ·   %s free of %s", fsutil.FormatBytesUint(d.FreeBytes), fsutil.FormatBytesUint(d.TotalBytes))
			}
			if i == m.Cursor {
				b.WriteString(th.MenuSelected.Render("▎ "+label) + "\n")
			} else {
				b.WriteString(th.MenuItem.Render("  "+label) + "\n")
			}
		}
		if m.ErrMsg != "" {
			b.WriteString("\n" + th.StatusErr.Render("● "+m.ErrMsg) + "\n")
		}
		b.WriteString("\n" + th.RenderHelpBar("↑↓", "move", "Enter", "open drive", "p", "type path", "Esc", "back"))
		return th.PanelActive.Width(minInt(width-4, 92)).Render(b.String())
	}

	// stageEntries
	b.WriteString(th.Label.Render("Location  ") + th.Value.Render(m.Current) + "\n")
	if m.InfoMsg != "" {
		b.WriteString(th.StatusOK.Render("● "+m.InfoMsg) + "\n")
	}
	if m.ErrMsg != "" {
		b.WriteString(th.StatusErr.Render("● "+m.ErrMsg) + "\n")
	}
	b.WriteString(th.RenderDivider(minInt(width-12, 82)) + "\n")

	if len(m.Entries) == 0 {
		if m.Mode == BrowserSelectCookieFile {
			b.WriteString(th.Muted.Render("  No subfolders or .txt files here.") + "\n")
		} else {
			b.WriteString(th.Muted.Render("  Empty folder — press s to select here, or n to create a subfolder.") + "\n")
		}
	} else {
		rows := m.visibleRows()
		end := m.Scroll + rows
		if end > len(m.Entries) {
			end = len(m.Entries)
		}
		for i := m.Scroll; i < end; i++ {
			e := m.Entries[i]
			icon := "▸ "
			suffix := ""
			if !e.IsDir {
				icon = "  "
				suffix = "  " + th.Muted.Render(fsutil.FormatBytes(e.Size))
			}
			name := e.Name
			if len(name) > 62 {
				name = fsutil.MiddleEllipsis(name, 62)
			}
			line := icon + name + suffix
			if i == m.Cursor {
				b.WriteString(th.MenuSelected.Render("▎ "+line) + "\n")
			} else {
				b.WriteString(th.MenuItem.Render("  "+line) + "\n")
			}
		}
		if len(m.Entries) > rows {
			b.WriteString(th.Muted.Render(fmt.Sprintf("  %d–%d of %d items", m.Scroll+1, end, len(m.Entries))) + "\n")
		}
	}

	b.WriteString("\n")
	if m.Mode == BrowserSelectFolder {
		b.WriteString(th.RenderHelpBar("↑↓", "move", "Enter", "open", "s", "select", "n", "new folder", "←", "up", "d", "drives", "p", "path", "Esc", "back"))
	} else {
		b.WriteString(th.RenderHelpBar("↑↓", "move", "Enter", "open / pick", "←", "up", "d", "drives", "p", "path", "Esc", "back"))
	}
	return th.PanelActive.Width(minInt(width-4, 92)).Render(b.String())
}
