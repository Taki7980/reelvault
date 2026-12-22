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

// RenderContextualProgress renders a calm, high-clarity dual-bar progress card.
func RenderContextualProgress(th Theme, overallBar, fileBar progress.Model, ev instagram.ProgressEvent, width int) string {
	cardWidth := minInt(maxInt(width-4, 54), 92)
	innerWidth := cardWidth - 8
	if innerWidth < 28 {
		innerWidth = 28
	}
	barWidth := innerWidth
	if barWidth > 72 {
		barWidth = 72
	}
	overallBar.SetWidth(barWidth)
	fileBar.SetWidth(barWidth)

	donePct, _ := ev.RemainingPercent()
	filePct := 0.0
	if ev.FileTotalBytes > 0 {
		filePct = float64(ev.FileDoneBytes) / float64(ev.FileTotalBytes)
	} else if donePct > 0 {
		filePct = donePct / 100.0
	}
	if filePct < 0 {
		filePct = 0
	}
	if filePct > 1 {
		filePct = 1
	}

	var b strings.Builder
	phaseLabel := strings.ToUpper(string(ev.Phase))
	if phaseLabel == "" {
		phaseLabel = "WORKING"
	}
	secLabel := ev.Section
	if secLabel == "" {
		secLabel = "initializing"
	}

	b.WriteString(th.RenderBreadcrumb("Vault", "Progress", phaseLabel))
	if ev.SectionTotal > 0 {
		b.WriteString(th.Muted.Render(fmt.Sprintf("   ·   Section %d of %d (%s)", maxInt(ev.SectionIndex, 1), ev.SectionTotal, secLabel)))
	}
	b.WriteString("\n\n")

	// Hero contextual progress line
	b.WriteString(th.RemainText.Render(FormatRemainingText(donePct)))
	b.WriteString("\n")
	b.WriteString(overallBar.ViewAs(donePct / 100.0))
	b.WriteString("\n\n")

	// Quiet tabular stats row
	primaryLabel := "Items"
	itemsText := fmt.Sprintf("%d", ev.DoneItems)
	if ev.Phase == instagram.PhaseZip {
		primaryLabel = "Packed"
		if ev.FileTotalBytes > 0 {
			itemsText = fmt.Sprintf("%s / %s", formatSizeHuman(ev.FileDoneBytes), formatSizeHuman(ev.FileTotalBytes))
		} else {
			itemsText = formatSizeHuman(ev.FileDoneBytes)
		}
	} else if ev.TotalItems > 0 {
		itemsText = fmt.Sprintf("%d / %d", ev.DoneItems, ev.TotalItems)
	}
	b.WriteString(fmt.Sprintf("%s %s    %s %s    %s %s    %s %s    %s %s",
		th.Muted.Render(primaryLabel), th.Value.Render(itemsText),
		th.Muted.Render("Saved"), th.StatusOK.Render(fmt.Sprintf("%d", ev.Downloaded)),
		th.Muted.Render("Skipped"), th.Value.Render(fmt.Sprintf("%d", ev.Skipped)),
		th.Muted.Render("Failed"), failedStyle(th, ev.Failed),
		th.Muted.Render("Elapsed"), th.Value.Render(formatDur(ev.Elapsed)),
	))

	// Active transfer section separated by a hairline rule
	fileName := ev.CurrentFile
	if len([]rune(fileName)) > barWidth-10 {
		fileName = string([]rune(fileName)[:barWidth-13]) + "..."
	}
	if fileName != "" {
		b.WriteString("\n\n" + th.RenderDivider(barWidth) + "\n")
		b.WriteString(th.Label.Render("Transfer  ") + th.Value.Render(fileName) + "\n")
		b.WriteString(fileBar.ViewAs(filePct) + "\n")
		meta := fmt.Sprintf("%s of %s", formatSizeHuman(ev.FileDoneBytes), formatSizeOrUnknown(ev.FileTotalBytes))
		if ev.SpeedBPS > 0 {
			meta += fmt.Sprintf("  ·  %s/s", formatSizeHuman(int64(ev.SpeedBPS)))
		}
		if ev.ETA > 0 {
			meta += fmt.Sprintf("  ·  %s remaining", formatDur(ev.ETA))
		}
		b.WriteString(th.Muted.Render(meta))
	}
	if ev.Message != "" {
		b.WriteString("\n\n" + th.StatusInfo.Render(ev.Message))
	}

	return th.PanelActive.Width(cardWidth).Render(b.String())
}

func failedStyle(th Theme, n int64) string {
	s := fmt.Sprintf("%d", n)
	if n > 0 {
		return th.StatusErr.Render(s)
	}
	return th.Muted.Render(s)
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
	force := ev.Phase != s.lastPh || ev.Section != s.lastSec || ev.Phase == instagram.PhaseDone || ev.Phase == instagram.PhaseError || ev.Phase == instagram.PhaseCancelled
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

	donePct, _ := ev.RemainingPercent()
	_, _ = fmt.Fprintf(s.w, "[%s] %s | %s | saved=%d skipped=%d failed=%d | %s\n",
		strings.ToUpper(string(ev.Phase)),
		ev.Section,
		FormatRemainingText(donePct),
		ev.Downloaded, ev.Skipped, ev.Failed,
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

func formatSizeOrUnknown(b int64) string {
	if b <= 0 {
		return "?"
	}
	return formatSizeHuman(b)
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

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
