package tui

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/progress"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/instagram"
)

// FormatRemainingText reports progress in a single line.
func FormatRemainingText(donePct float64) string {
	if math.IsNaN(donePct) || math.IsInf(donePct, 0) {
		donePct = 0
	}
	if donePct < 0 {
		donePct = 0
	}
	if donePct > 100 {
		donePct = 100
	}
	return fmt.Sprintf("%.1f%% complete", donePct)
}

// throttledSink coalesces high-frequency progress events from worker goroutines
// so the TUI updates smoothly (at most a few times per second) and never blocks
// workers or leaks channels when a run stops.
type throttledSink struct {
	mu          sync.Mutex
	ch          chan instagram.ProgressEvent
	closed      bool
	lastEmit    time.Time
	lastPhase   instagram.ProgressPhase
	lastSection string
	minInterval time.Duration
}

func newThrottledSink(minInterval time.Duration) *throttledSink {
	if minInterval <= 0 {
		minInterval = 200 * time.Millisecond
	}
	return &throttledSink{
		ch:          make(chan instagram.ProgressEvent, 1),
		minInterval: minInterval,
	}
}

func (s *throttledSink) OnProgress(ev instagram.ProgressEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	now := time.Now()
	important := ev.Phase != s.lastPhase ||
		ev.Section != s.lastSection ||
		ev.Phase == instagram.PhaseWaiting ||
		ev.Phase == instagram.PhaseDone ||
		ev.Phase == instagram.PhaseError ||
		ev.Phase == instagram.PhaseCancelled
	if !important && !s.lastEmit.IsZero() && now.Sub(s.lastEmit) < s.minInterval {
		return
	}
	s.lastEmit = now
	s.lastPhase = ev.Phase
	s.lastSection = ev.Section

	// Replace any unread frame with the newest event without ever blocking.
	select {
	case s.ch <- ev:
	default:
		select {
		case <-s.ch:
		default:
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

func (s *throttledSink) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

func (s *throttledSink) Events() <-chan instagram.ProgressEvent {
	return s.ch
}

// sectionProgress tracks the live status of one section during a download.
type sectionProgress struct {
	Status string // "pending", "active", "done"
	Done   int64
	Total  int64
}

// RenderDownloadView renders the fixed-position download progress screen.
// Lines stay at fixed positions so the layout does not jump during a run.
func RenderDownloadView(
	th Theme,
	bar progress.Model,
	targetLabel string,
	ev instagram.ProgressEvent,
	sections []string,
	secStates map[string]sectionProgress,
	now time.Time,
	confirmStop bool,
	stopping bool,
	width, height int,
) string {
	if width < 40 {
		width = 40
	}
	if height < 14 {
		height = 14
	}

	barWidth := minInt(maxInt(width-8, 20), 64)
	bar.SetWidth(barWidth)

	donePct, _ := ev.RemainingPercent()
	header := th.RenderHeader("ReelVault / Downloading "+targetLabel, "", width)

	// Row 1: Fixed status line (current section or PhaseWaiting countdown or stopping)
	var statusLine string
	switch {
	case stopping:
		statusLine = th.Bold.Render(truncateWidth("Stopping. Files already saved are kept.", width))
	case ev.Phase == instagram.PhaseWaiting:
		msg := "Instagram asked us to slow down."
		if !ev.WaitUntil.IsZero() {
			rem := ev.WaitUntil.Sub(now)
			if rem < 0 {
				rem = 0
			}
			msg += " Continuing in " + formatCountdown(rem)
		} else {
			msg += " Continuing soon."
		}
		statusLine = th.Primary.Render(truncateWidth(msg, width))
	case ev.Phase == instagram.PhaseZip:
		statusLine = th.Primary.Render(truncateWidth("Creating ZIP archive", width))
	case ev.Phase == instagram.PhaseOrganize:
		statusLine = th.Primary.Render(truncateWidth("Organizing saved files", width))
	case ev.Phase == instagram.PhaseScanning:
		secName := sectionDisplayName(ev.Section)
		if secName == "" {
			secName = "account"
		}
		scan := "Scanning " + secName
		if ev.Message != "" && !strings.HasPrefix(ev.Message, "Processing") {
			scan += "  " + ev.Message // a long list takes minutes, so show that it moves
		}
		statusLine = th.Primary.Render(truncateWidth(scan, width))
	case ev.Phase == instagram.PhaseLookup || ev.Phase == instagram.PhaseIdle || ev.Phase == "":
		statusLine = th.Primary.Render(truncateWidth("Starting download", width))
	default:
		secName := sectionDisplayName(ev.Section)
		if secName == "" {
			secName = "Downloading"
		}
		if ev.TotalItems > 0 {
			statusLine = th.Primary.Render(truncateWidth(fmt.Sprintf("%s  %s of %s", secName, formatComma(ev.DoneItems), formatComma(ev.TotalItems)), width))
		} else if ev.DoneItems > 0 {
			statusLine = th.Primary.Render(truncateWidth(fmt.Sprintf("%s  %s items", secName, formatComma(ev.DoneItems)), width))
		} else {
			statusLine = th.Primary.Render(truncateWidth(secName, width))
		}
	}

	// Row 2: Single overall progress bar + percentage
	pctLabel := fmt.Sprintf(" %3.0f%%", donePct)
	barView := bar.ViewAs(donePct / 100.0)
	barLine := barView + th.Dim.Render(pctLabel)

	// Row 3: Fixed stats line (saved, size, speed, elapsed, optional retry/failed)
	statsParts := []string{
		fmt.Sprintf("Saved %s", formatComma(ev.Downloaded)),
	}
	if ev.Skipped > 0 {
		statsParts = append(statsParts, fmt.Sprintf("Already had %s", formatComma(ev.Skipped)))
	}
	if ev.TotalBytes > 0 {
		statsParts = append(statsParts, fsutil.FormatBytes(ev.TotalBytes))
	} else {
		statsParts = append(statsParts, "0 B")
	}
	if ev.SpeedBPS > 0 {
		statsParts = append(statsParts, formatSizeHuman(int64(ev.SpeedBPS))+"/s")
	} else {
		statsParts = append(statsParts, "-")
	}
	statsParts = append(statsParts, formatDur(ev.Elapsed))
	if ev.Pending > 0 {
		statsParts = append(statsParts, fmt.Sprintf("%s to retry", formatComma(ev.Pending)))
	}
	if ev.Failed > 0 {
		statsParts = append(statsParts, fmt.Sprintf("Failed %s", formatComma(ev.Failed)))
	}
	statsLine := th.Dim.Render(truncateWidth(strings.Join(statsParts, "   "), width))

	// Row 4: Fixed current file line (always present so layout never jumps)
	fileText := "-"
	if ev.CurrentFile != "" {
		fileText = ev.CurrentFile
		if ev.FileTotalBytes > 0 {
			fileText += fmt.Sprintf(" (%s / %s)", formatSizeHuman(ev.FileDoneBytes), formatSizeHuman(ev.FileTotalBytes))
		}
	}
	filePrefix := "File   "
	fileLine := th.Dim.Render(filePrefix) + th.Primary.Render(middleTruncateWidth(fileText, maxInt(width-len(filePrefix), 12)))

	body := []string{
		th.RenderDivider(width),
		statusLine,
		barLine,
		statsLine,
		fileLine,
		"",
	}

	// Fixed-position per-section rows
	maxSecRows := maxInt(height-len(body)-4, 0)
	shown := 0
	for _, sec := range sections {
		if shown >= maxSecRows {
			break
		}
		st := secStates[sec]
		name := padRightWidth(sectionDisplayName(sec), 14)
		var mark, detail string
		switch st.Status {
		case "done":
			mark = th.Accent.Render("✓")
			if st.Total > 0 {
				detail = th.Dim.Render(fmt.Sprintf("%s done", formatComma(st.Total)))
			} else if st.Done > 0 {
				detail = th.Dim.Render(fmt.Sprintf("%s done", formatComma(st.Done)))
			} else {
				detail = th.Dim.Render("done")
			}
		case "active":
			mark = th.Accent.Render(">")
			if st.Total > 0 {
				detail = th.Primary.Render(fmt.Sprintf("%s of %s", formatComma(st.Done), formatComma(st.Total)))
			} else {
				detail = th.Primary.Render("working")
			}
		default:
			mark = th.Faint.Render("-")
			detail = th.Faint.Render("waiting")
		}
		rowPrefix := mark + " " + th.Primary.Render(name) + " "
		if st.Status == "pending" || st.Status == "" {
			rowPrefix = mark + " " + th.Dim.Render(name) + " "
		}
		// Ensure line stays within width
		detailPlainW := maxInt(width-17, 6)
		_ = detailPlainW
		line := rowPrefix + detail
		body = append(body, line)
		shown++
	}

	// Reserve one fixed status/confirm slot below the section list
	body = append(body, "")
	if confirmStop {
		body = append(body, th.Bold.Render(truncateWidth("Stop? Files already saved are kept. (Enter = stop, Esc = keep going)", width)))
	} else if ev.Message != "" && ev.Phase != instagram.PhaseWaiting && !stopping {
		body = append(body, th.Dim.Render(truncateWidth(ev.Message, width)))
	} else {
		body = append(body, "")
	}

	var footer string
	if confirmStop {
		footer = th.RenderKeyHints(width, "Enter", "stop", "Esc", "keep going", "Ctrl+C", "quit")
	} else {
		footer = th.RenderKeyHints(width, "Esc", "stop", "Ctrl+C", "quit")
	}
	return composeScreen(header, body, footer, height)
}

// PlainProgressSink writes line-buffered progress updates for non-TTY pipes or --json mode.
type PlainProgressSink struct {
	mu       sync.Mutex
	w        io.Writer
	jsonMode bool
	quiet    bool
	lastEmit time.Time
	lastSec  string
	lastPh   instagram.ProgressPhase
}

func NewPlainProgressSink(w io.Writer, jsonMode, quiet bool) *PlainProgressSink {
	return &PlainProgressSink{w: w, jsonMode: jsonMode, quiet: quiet}
}

func (s *PlainProgressSink) OnProgress(ev instagram.ProgressEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.quiet && ev.Phase != instagram.PhaseError && ev.Phase != instagram.PhaseDone {
		return
	}
	now := time.Now()
	force := ev.Phase != s.lastPh ||
		ev.Section != s.lastSec ||
		ev.Phase == instagram.PhaseWaiting ||
		ev.Phase == instagram.PhaseDone ||
		ev.Phase == instagram.PhaseError ||
		ev.Phase == instagram.PhaseCancelled
	if !force && now.Sub(s.lastEmit) < 400*time.Millisecond {
		return
	}
	s.lastEmit = now
	s.lastPh = ev.Phase
	s.lastSec = ev.Section

	if s.jsonMode {
		donePct, remPct := ev.RemainingPercent()
		payload := struct {
			instagram.ProgressEvent
			DonePercent      float64 `json:"done_percent"`
			RemainingPercent float64 `json:"remaining_percent"`
			RemainingText    string  `json:"remaining_text"`
		}{
			ProgressEvent:    ev,
			DonePercent:      donePct,
			RemainingPercent: remPct,
			RemainingText:    FormatRemainingText(donePct),
		}
		line, err := json.Marshal(payload)
		if err == nil {
			_, _ = fmt.Fprintf(s.w, "%s\n", line)
		}
		return
	}

	if ev.Phase == instagram.PhaseWaiting {
		waitText := "Instagram asked us to slow down."
		if !ev.WaitUntil.IsZero() {
			waitText += " Continuing in " + formatCountdown(time.Until(ev.WaitUntil))
		}
		_, _ = fmt.Fprintf(s.w, "[WAITING] %s\n", waitText)
		return
	}

	donePct, _ := ev.RemainingPercent()
	progressText := FormatRemainingText(donePct)
	if ev.Phase == instagram.PhaseScanning {
		progressText = "searching" // the total is not known yet, so a percentage would mislead
	}
	extra := ""
	if ev.Pending > 0 {
		extra = fmt.Sprintf(" retry=%d", ev.Pending)
	}
	_, _ = fmt.Fprintf(s.w, "[%s] %s | %s | saved=%d skipped=%d failed=%d%s | %s\n",
		strings.ToUpper(string(ev.Phase)),
		ev.Section,
		progressText,
		ev.Downloaded, ev.Skipped, ev.Failed,
		extra,
		ev.Message,
	)
}

func formatSizeHuman(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func formatDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	h := d / time.Hour
	d -= h * time.Hour
	m := d / time.Minute
	d -= m * time.Minute
	s := d / time.Second
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}
