package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Taki7980/reelvault/internal/dedupe"
	"github.com/Taki7980/reelvault/internal/doctor"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/gallery"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

// --- My downloads (screenDownloads) ---

var downloadActions = []struct {
	label string
	desc  string
}{
	{"Check saved folders", "Look for empty, leftover, or broken files"},
	{"Clean temp files", "Remove leftover .part, .temp and .ytdl files"},
	{"Organize loose files", "Sort loose files into section folders"},
	{"Find duplicate images", "Scan for exact and near-duplicate photos"},
	{"Build offline gallery", "Create gallery.html for each saved folder"},
	{"Change downloads folder", "Pick another drive or folder"},
}

func (m Model) handleDownloadsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.scr = screenHome
		m.focusHomeInput()
		return m, nil
	case "up", "k":
		if m.downloadsCursor > 0 {
			m.downloadsCursor--
		}
	case "down", "j":
		if m.downloadsCursor < len(downloadActions)-1 {
			m.downloadsCursor++
		}
	case "enter":
		switch m.downloadsCursor {
		case 0:
			return m, m.runAuditCmd(false)
		case 1:
			return m, m.runAuditCmd(true)
		case 2:
			return m, m.runOrganizeCmd()
		case 3:
			return m, m.runDedupeCmd(false)
		case 4:
			return m, m.runGalleryCmd()
		case 5:
			m.browserPurpose = "manage_root"
			m.browser = m.openFolderBrowser("Choose Downloads Folder", m.manageRoot)
			m.scr = screenDriveBrowser
		}
	}
	return m, nil
}

func (m Model) viewDownloads(width, height int) string {
	header := m.theme.RenderHeader("ReelVault / My downloads", "", width)
	var body []string
	body = append(body, m.theme.RenderDivider(width))

	root := m.manageRoot
	if root == "" {
		root = "(not set)"
	}
	body = append(body, m.theme.Dim.Render("Folder  ")+m.theme.Primary.Render(middleTruncateWidth(root, maxInt(width-8, 14))))
	body = append(body, "")

	rowBudget := maxInt(width-2, 10)
	for i, act := range downloadActions {
		focused := i == m.downloadsCursor
		prefix := m.theme.RenderFocusPrefix(focused)
		if rowBudget > 44 {
			left := padRightWidth(act.label, 24)
			right := truncateWidth(act.desc, rowBudget-26)
			if focused {
				body = append(body, prefix+m.theme.Bold.Render(left)+"  "+m.theme.Dim.Render(right))
			} else {
				body = append(body, prefix+m.theme.Primary.Render(left)+"  "+m.theme.Dim.Render(right))
			}
		} else {
			label := truncateWidth(act.label, rowBudget)
			if focused {
				body = append(body, prefix+m.theme.Bold.Render(label))
			} else {
				body = append(body, prefix+m.theme.Primary.Render(label))
			}
		}
	}

	if m.downloadsMsg != "" {
		body = append(body, "")
		body = append(body, m.theme.Accent.Render(truncateWidth(m.downloadsMsg, width)))
	}
	if m.downloadsErr != "" {
		body = append(body, "")
		body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.downloadsErr, width)))
	}

	if len(m.auditReports) > 0 {
		body = append(body, "")
		avail := maxInt(height-3-len(body), 0)
		for i := 0; i < len(m.auditReports) && i < avail; i++ {
			rep := m.auditReports[i]
			status := "OK  "
			if !rep.Healthy() {
				status = "WARN"
			}
			line := fmt.Sprintf("  %s  %-18s  %4d files  %s",
				status,
				truncateWidth(filepath.Base(rep.Folder), 18),
				rep.MediaFiles,
				fsutil.FormatBytes(rep.TotalBytes),
			)
			body = append(body, m.theme.Dim.Render(truncateWidth(line, width)))
		}
	}

	footer := m.theme.RenderKeyHints(width, "Up/Down", "move", "Enter", "run", "Esc", "back")
	return composeScreen(header, body, footer, height)
}

// --- Search (screenSearch) ---

func (m Model) handleSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.searchInput.Blur()
		m.scr = screenHome
		m.focusHomeInput()
		return m, nil
	case "up":
		if m.searchScroll > 0 {
			m.searchScroll--
		}
		return m, nil
	case "down":
		if len(m.searchHits) > 0 {
			m.searchScroll++
		}
		return m, nil
	case "enter":
		q := strings.TrimSpace(m.searchInput.Value())
		if q == "" {
			return m, nil
		}
		m.searching = true
		m.searchErr = ""
		return m, m.runSearchCmd(q)
	}
	var cmd tea.Cmd
	m.searchInput, cmd = m.searchInput.Update(msg)
	return m, cmd
}

func (m Model) viewSearch(width, height int) string {
	header := m.theme.RenderHeader("ReelVault / Search", "", width)
	var body []string
	body = append(body, m.theme.RenderDivider(width))

	root := m.manageRoot
	if root == "" {
		root = "(not set)"
	}
	body = append(body, m.theme.Dim.Render("Folder  ")+m.theme.Primary.Render(middleTruncateWidth(root, maxInt(width-8, 14))))
	body = append(body, "")

	m.searchInput.SetWidth(maxInt(width-5, 16))
	body = append(body, truncateWidth(m.searchInput.View(), width))
	body = append(body, "")

	if m.searching {
		body = append(body, m.theme.Dim.Render(truncateWidth("Searching saved downloads...", width)))
	} else if m.searchErr != "" {
		body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.searchErr, width)))
	} else if m.searchQuery == "" {
		body = append(body, m.theme.Dim.Render(truncateWidth("Type a word or #hashtag and press Enter.", width)))
	} else if len(m.searchHits) == 0 {
		body = append(body, m.theme.Dim.Render(truncateWidth(fmt.Sprintf("No matches found for %q.", m.searchQuery), width)))
	} else {
		body = append(body, m.theme.Dim.Render(truncateWidth(fmt.Sprintf("%d match(es) for %q", len(m.searchHits), m.searchQuery), width)))
		avail := maxInt(height-3-len(body), 1)
		scroll := m.searchScroll
		maxScroll := maxInt(len(m.searchHits)-avail, 0)
		if scroll > maxScroll {
			scroll = maxScroll
		}
		end := minInt(scroll+avail, len(m.searchHits))
		for i := scroll; i < end; i++ {
			h := m.searchHits[i]
			sec := h.Section
			if sec == "" {
				sec = "posts"
			}
			prefix := fmt.Sprintf("  @%s (%s) ", h.Username, sec)
			snipW := maxInt(width-len(prefix), 10)
			snip := truncateWidth(strings.Join(strings.Fields(h.Snippet), " "), snipW)
			body = append(body, m.theme.Primary.Render(truncateWidth(prefix+snip, width)))
		}
	}

	footer := m.theme.RenderKeyHints(width, "Enter", "search", "Up/Down", "scroll", "Esc", "back")
	return composeScreen(header, body, footer, height)
}

// --- Watched accounts (screenWatch) ---

func (m Model) handleWatchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.watchAdding {
		switch key {
		case "esc":
			m.watchAdding = false
			m.watchInput.Blur()
			m.watchErr = ""
			return m, nil
		case "enter":
			raw := strings.TrimSpace(m.watchInput.Value())
			if raw == "" {
				m.watchErr = "Type a username or Instagram link."
				return m, nil
			}
			if _, err := target.ParseTarget(raw); err != nil {
				m.watchErr = "Not a valid username or Instagram link."
				return m, nil
			}
			if m.cfg.AddWatchTarget(raw) {
				if err := m.saveConfig(); err != nil {
					m.watchErr = "Added for now, but could not save: " + err.Error()
					m.watchMsg = ""
				} else {
					m.watchErr = ""
					m.watchMsg = "Added " + raw
				}
			} else {
				m.watchErr = ""
				m.watchMsg = raw + " is already in your watched list."
			}
			m.watchAdding = false
			m.watchInput.SetValue("")
			m.watchInput.Blur()
			return m, nil
		}
		var cmd tea.Cmd
		m.watchInput, cmd = m.watchInput.Update(msg)
		m.watchErr = ""
		return m, cmd
	}

	listLen := len(m.cfg.Watchlist)
	totalRows := 0
	if listLen > 0 {
		totalRows = 1 + listLen // Row 0 = "Check all watched accounts"
	}

	switch key {
	case "esc":
		m.scr = screenHome
		m.focusHomeInput()
		return m, nil
	case "a":
		m.watchAdding = true
		m.watchInput.SetValue("")
		m.watchInput.Focus()
		m.watchMsg = ""
		m.watchErr = ""
		return m, nil
	case "up", "k":
		if m.watchCursor > 0 {
			m.watchCursor--
		}
	case "down", "j":
		if totalRows > 0 && m.watchCursor < totalRows-1 {
			m.watchCursor++
		}
	case "d":
		if listLen > 0 && m.watchCursor >= 1 && m.watchCursor <= listLen {
			victim := m.cfg.Watchlist[m.watchCursor-1]
			if m.cfg.RemoveWatchTarget(victim) {
				if err := m.saveConfig(); err != nil {
					m.watchErr = "Removed for now, but could not save: " + err.Error()
					m.watchMsg = ""
				} else {
					m.watchErr = ""
					m.watchMsg = "Removed " + victim
				}
				if m.watchCursor > len(m.cfg.Watchlist) {
					m.watchCursor = len(m.cfg.Watchlist)
				}
			}
		}
	case "enter":
		if listLen == 0 {
			return m, nil
		}
		if m.watchCursor == 0 {
			return m.startWatchAllSync()
		}
		idx := m.watchCursor - 1
		if idx >= 0 && idx < listLen {
			raw := m.cfg.Watchlist[idx]
			m.targetInput.SetValue(raw)
			return m.submitHomeTarget(raw)
		}
	}
	return m, nil
}

func (m Model) startWatchAllSync() (tea.Model, tea.Cmd) {
	if len(m.cfg.Watchlist) == 0 {
		m.watchErr = "No watched accounts to check."
		return m, nil
	}
	if !isUsableFolder(m.destDir) {
		m.watchErr = "Set a save folder in Settings first."
		return m, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.syncSeq++
	seq := m.syncSeq
	m.syncCancel = cancel
	sink := newThrottledSink(200 * time.Millisecond)
	m.syncSink = sink
	m.confirmStop = false
	m.stopping = false
	m.lastRunWasWatchlist = true

	secs := loadSectionSelection(m.cfg.Sections, m.jar.IsAuthenticated())
	var ordered []string
	for _, s := range checklistSections {
		if secs[s.id] {
			ordered = append(ordered, s.id)
		}
	}
	if len(ordered) == 0 {
		ordered = target.PublicDefaultSections
	}

	watchlist := append([]string(nil), m.cfg.Watchlist...)
	m.syncTargetLabel = fmt.Sprintf("%d watched accounts", len(watchlist))
	m.syncSections = ordered
	m.secStates = make(map[string]sectionProgress, len(ordered))
	for _, s := range ordered {
		m.secStates[s] = sectionProgress{Status: "pending"}
	}
	m.activeSyncSec = ""
	m.syncEv = instagram.ProgressEvent{
		Phase:   instagram.PhaseLookup,
		Message: "Starting watched accounts check",
	}
	m.scr = screenSyncing

	opts := m.buildSyncOptions(m.destDir, ordered)
	client := m.client
	runCmd := func() tea.Msg {
		defer sink.Close()
		started := time.Now()
		agg := instagram.SyncResult{
			ArchiveDir:    m.destDir,
			Complete:      true,
			SectionItems:  make(map[string]int64),
			SectionErrors: make(map[string]string),
		}
		for i, raw := range watchlist {
			if ctx.Err() != nil {
				agg.Complete = false
				agg.StoppedReason = "Stopped by user."
				break
			}
			t, err := target.ParseTarget(raw)
			if err != nil {
				agg.Complete = false
				agg.SectionErrors[raw] = err.Error()
				continue
			}
			sink.OnProgress(instagram.ProgressEvent{
				Phase:        instagram.PhaseLookup,
				SectionIndex: i + 1,
				SectionTotal: len(watchlist),
				Message:      fmt.Sprintf("Checking %s (%d of %d)", raw, i+1, len(watchlist)),
				Elapsed:      time.Since(started),
			})
			res, sErr := client.SyncTarget(ctx, t, opts, sink)
			agg.Downloaded += res.Downloaded
			agg.Skipped += res.Skipped
			agg.Failed += res.Failed
			agg.BytesDownloaded += res.BytesDownloaded
			for k, v := range res.SectionItems {
				agg.SectionItems[k] += v
			}
			agg.Notes = append(agg.Notes, res.Notes...)
			agg.Unavailable = append(agg.Unavailable, res.Unavailable...)
			for k, v := range res.SectionErrors {
				agg.SectionErrors[raw+" "+k] = v
			}
			if sErr != nil {
				agg.Complete = false
				if ctx.Err() != nil {
					agg.StoppedReason = "Stopped by user."
					break
				}
				agg.SectionErrors[raw] = sErr.Error()
			} else if !res.Complete {
				agg.Complete = false
			}
		}
		agg.Elapsed = time.Since(started)
		if len(agg.SectionErrors) == 0 {
			agg.SectionErrors = nil
		}
		return syncDoneMsg{seq: seq, res: agg}
	}
	return m, tea.Batch(runCmd, waitProgressCmd(seq, sink.Events()), scheduleSyncTick(seq))
}

func (m Model) viewWatch(width, height int) string {
	header := m.theme.RenderHeader("ReelVault / Watched accounts", "", width)
	var body []string
	body = append(body, m.theme.RenderDivider(width))

	if m.watchAdding {
		m.watchInput.SetWidth(maxInt(width-5, 16))
		body = append(body, m.theme.Primary.Render("Add an account to watch:"))
		body = append(body, truncateWidth(m.watchInput.View(), width))
		if m.watchErr != "" {
			body = append(body, "")
			body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.watchErr, width)))
		}
		footer := m.theme.RenderKeyHints(width, "Enter", "add", "Esc", "cancel")
		return composeScreen(header, body, footer, height)
	}

	if len(m.cfg.Watchlist) == 0 {
		body = append(body, m.theme.Primary.Render(truncateWidth("No watched accounts yet.", width)))
		body = append(body, m.theme.Dim.Render(truncateWidth("Press a to add an account you want to check regularly.", width)))
		if m.watchMsg != "" {
			body = append(body, "")
			body = append(body, m.theme.Accent.Render(truncateWidth(m.watchMsg, width)))
		}
		if m.watchErr != "" {
			body = append(body, "")
			body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.watchErr, width)))
		}
		footer := m.theme.RenderKeyHints(width, "a", "add account", "Esc", "back")
		return composeScreen(header, body, footer, height)
	}

	rowBudget := maxInt(width-2, 10)
	rows := make([]string, 0, 1+len(m.cfg.Watchlist))
	rows = append(rows, fmt.Sprintf("Check all watched accounts (%d)", len(m.cfg.Watchlist)))
	rows = append(rows, m.cfg.Watchlist...)

	reservedBelow := 0
	if m.watchMsg != "" || m.watchErr != "" {
		reservedBelow = 2
	}
	maxList := maxInt(height-3-len(body)-reservedBelow, 3)
	start := 0
	if len(rows) > maxList {
		if m.watchCursor >= maxList {
			start = m.watchCursor - maxList + 1
		}
		if start > len(rows)-maxList {
			start = len(rows) - maxList
		}
		if start < 0 {
			start = 0
		}
	}
	end := minInt(start+maxList, len(rows))
	for i := start; i < end; i++ {
		focused := i == m.watchCursor
		label := truncateWidth(rows[i], rowBudget)
		if focused {
			if i == 0 {
				body = append(body, m.theme.RenderFocusPrefix(true)+m.theme.Accent.Render(label))
			} else {
				body = append(body, m.theme.RenderFocusPrefix(true)+m.theme.Bold.Render(label))
			}
		} else {
			body = append(body, m.theme.RenderFocusPrefix(false)+m.theme.Primary.Render(label))
		}
	}

	if m.watchMsg != "" {
		body = append(body, "")
		body = append(body, m.theme.Accent.Render(truncateWidth(m.watchMsg, width)))
	}
	if m.watchErr != "" {
		body = append(body, "")
		body = append(body, m.theme.Bold.Render(truncateWidth("Error: "+m.watchErr, width)))
	}

	footer := m.theme.RenderKeyHints(width, "Enter", "open/check", "a", "add", "d", "remove", "Esc", "back")
	return composeScreen(header, body, footer, height)
}

// --- Check setup (screenSetup) ---

func (m Model) handleSetupKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "enter":
		m.scr = screenHome
		m.focusHomeInput()
		return m, nil
	case "r":
		m.doctorChecks = m.runDoctorChecks()
		m.setupScroll = 0
		return m, nil
	case "up", "k":
		if m.setupScroll > 0 {
			m.setupScroll--
		}
	case "down", "j":
		m.setupScroll++
	}
	return m, nil
}

func (m Model) viewSetup(width, height int) string {
	header := m.theme.RenderHeader("ReelVault / Check setup", "", width)
	var body []string
	body = append(body, m.theme.RenderDivider(width))

	avail := maxInt(height-3-len(body), 3)
	scroll := m.setupScroll
	maxScroll := maxInt(len(m.doctorChecks)-avail, 0)
	if scroll > maxScroll {
		scroll = maxScroll
	}
	if scroll < 0 {
		scroll = 0
	}
	end := minInt(scroll+avail, len(m.doctorChecks))

	for i := scroll; i < end; i++ {
		c := m.doctorChecks[i]
		statusText := "Note"
		var statusStyled string
		switch c.Status {
		case doctor.StatusOK:
			statusText = "OK  "
			statusStyled = m.theme.Accent.Render(statusText)
		case doctor.StatusWarn:
			statusText = "Warn"
			statusStyled = m.theme.Bold.Render(statusText)
		case doctor.StatusFail:
			statusText = "Fail"
			statusStyled = m.theme.Bold.Render(statusText)
		default:
			statusText = "Note"
			statusStyled = m.theme.Dim.Render(statusText)
		}
		nameW := minInt(16, width/3)
		namePart := padRightWidth(c.Name, nameW)
		detailW := maxInt(width-4-2-nameW-2, 8)
		detailPart := truncateWidth(strings.Join(strings.Fields(c.Detail), " "), detailW)
		body = append(body, statusStyled+"  "+m.theme.Primary.Render(namePart)+"  "+m.theme.Dim.Render(detailPart))
	}

	var footer string
	if maxScroll > 0 {
		footer = m.theme.RenderKeyHints(width, "Up/Down", "scroll", "r", "recheck", "Esc", "back")
	} else {
		footer = m.theme.RenderKeyHints(width, "r", "recheck", "Esc", "back")
	}
	return composeScreen(header, body, footer, height)
}

// --- Background commands for secondary screens ---

func (m Model) runAuditCmd(cleanTemp bool) tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		folders, err := layout.FindArchiveFolders(root)
		if err != nil {
			return auditDoneMsg{err: err}
		}
		var reports []layout.AuditReport
		for _, f := range folders {
			rep, err := layout.AuditFolder(f, cleanTemp)
			if err != nil {
				return auditDoneMsg{err: err}
			}
			reports = append(reports, rep)
		}
		return auditDoneMsg{reports: reports}
	}
}

func (m Model) runOrganizeCmd() tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		folders, err := layout.FindArchiveFolders(root)
		if err != nil {
			return organizeDoneMsg{err: err}
		}
		totalMoved := 0
		for _, f := range folders {
			n, err := layout.OrganizeFlatFiles(f, "posts")
			if err != nil {
				return organizeDoneMsg{err: err}
			}
			totalMoved += n
		}
		return organizeDoneMsg{moved: totalMoved, folders: len(folders)}
	}
}

func (m Model) runSearchCmd(query string) tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		paths, err := store.IndexPaths(root)
		if err != nil {
			return searchDoneMsg{query: query, err: err}
		}
		var all []store.SearchResult
		for _, dbPath := range paths {
			st, oErr := store.Open(dbPath)
			if oErr != nil {
				continue
			}
			hits, sErr := st.Search(ctx, query, 25)
			if sErr == nil && len(hits) == 0 {
				archName := strings.TrimSuffix(filepath.Base(dbPath), ".reelvault.sqlite3")
				archDir := filepath.Join(root, archName)
				if fi, dErr := os.Stat(archDir); dErr == nil && fi.IsDir() {
					_, _ = st.RebuildFTSFromArchive(ctx, archDir, archName)
					hits, _ = st.Search(ctx, query, 25)
				}
			}
			_ = st.Close()
			all = append(all, hits...)
		}
		return searchDoneMsg{query: query, results: all}
	}
}

func (m Model) runDedupeCmd(apply bool) tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		rep, err := dedupe.Scan(ctx, root, dedupe.Options{MaxDistance: 2, Apply: apply})
		return dedupeDoneMsg{report: rep, err: err}
	}
}

func (m Model) runGalleryCmd() tea.Cmd {
	root := m.manageRoot
	return func() tea.Msg {
		folders, err := layout.FindArchiveFolders(root)
		if err != nil {
			return galleryDoneMsg{err: err}
		}
		generated := 0
		for _, f := range folders {
			if _, gErr := gallery.GenerateStatic(f); gErr == nil {
				generated++
			}
		}
		return galleryDoneMsg{count: generated}
	}
}

func (m Model) runDoctorChecks() []doctor.Check {
	sum := m.jar.Summary(m.now())
	drives := fsutil.ListDrives()
	dLabels := make([]string, 0, len(drives))
	for _, d := range drives {
		if d.TotalBytes > 0 {
			dLabels = append(dLabels, fmt.Sprintf("%s (%s free)", d.Root, fsutil.FormatBytesUint(d.FreeBytes)))
		} else {
			dLabels = append(dLabels, d.Root)
		}
	}
	tlsProf := "Standard Go HTTP"
	if m.cfg.TLSFingerprint {
		tlsProf = "Chrome TLS fingerprint"
	}
	return doctor.Run(doctor.Options{
		Version:        m.version,
		OutputDir:      m.destDir,
		CookiesSummary: m.jar.String(),
		HasSessionID:   sum.HasSessionID && !sum.Expired,
		AuthSource:     sum.SourceKind,
		FFmpegPath:     m.tools.FFmpeg,
		YTDLPPath:      m.tools.YTDLP,
		ExifToolPath:   m.tools.ExifTool,
		WhisperPath:    m.tools.Whisper,
		TLSProfile:     tlsProf,
		IsTTY:          true,
		ColorEnabled:   !m.theme.NoColor,
		Drives:         dLabels,
	})
}
