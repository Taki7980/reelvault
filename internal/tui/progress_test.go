package tui

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/progress"
	"github.com/Taki7980/reelvault/internal/instagram"
)

func TestFormatRemainingText(t *testing.T) {
	tests := []struct {
		donePct float64
		want    string
	}{
		{0, "0.0% complete"},
		{1, "1.0% complete"},
		{58.2, "58.2% complete"},
		{100, "100.0% complete"},
	}
	for _, tc := range tests {
		got := FormatRemainingText(tc.donePct)
		if got != tc.want {
			t.Fatalf("donePct=%.1f: got %q, want %q", tc.donePct, got, tc.want)
		}
	}
}

func TestRenderVaultBannerResponsive(t *testing.T) {
	th := NewTheme(true)
	wide := th.RenderVaultBanner(120, "1.0.0", "[AUTH]", "FFmpeg OK")
	if !strings.Contains(wide, "REELVAULT") || !strings.Contains(wide, "Ctrl+C") {
		t.Fatalf("wide banner missing expected vault art/text:\n%s", wide)
	}
	narrow := th.RenderVaultBanner(60, "1.0.0", "[PUBLIC]", "No FFmpeg")
	if !strings.Contains(narrow, "ReelVault") || !strings.Contains(narrow, "Ctrl+C") {
		t.Fatalf("narrow banner missing expected text:\n%s", narrow)
	}
}

func TestRenderContextualProgress(t *testing.T) {
	th := NewTheme(true)
	p1 := progress.New()
	p2 := progress.New()
	ev := instagram.ProgressEvent{
		Phase:          instagram.PhaseDownload,
		Section:        "reels",
		SectionIndex:   2,
		SectionTotal:   3,
		DoneItems:      58,
		TotalItems:     100,
		Downloaded:     44,
		Skipped:        14,
		CurrentFile:    "2026-12-19_reel.mp4",
		FileDoneBytes:  4 * 1024 * 1024,
		FileTotalBytes: 8 * 1024 * 1024,
		SpeedBPS:       3 * 1024 * 1024,
		ETA:            2 * time.Second,
		Elapsed:        15 * time.Second,
	}
	out := RenderContextualProgress(th, p1, p2, ev, 90)
	if !strings.Contains(out, "58.0% complete") {
		t.Fatalf("missing remaining text:\n%s", out)
	}
	if !strings.Contains(out, "2026-12-19_reel.mp4") || !strings.Contains(out, "Saved") {
		t.Fatalf("missing active file/stats:\n%s", out)
	}

	zipEv := instagram.ProgressEvent{
		Phase:          instagram.PhaseZip,
		Section:        "zip",
		DoneItems:      5 * 1024 * 1024,
		TotalItems:     10 * 1024 * 1024,
		FileDoneBytes:  5 * 1024 * 1024,
		FileTotalBytes: 10 * 1024 * 1024,
		CurrentFile:    "creator.zip",
	}
	zipOut := RenderContextualProgress(th, p1, p2, zipEv, 90)
	if !strings.Contains(zipOut, "Packed") || !strings.Contains(zipOut, "5.0 MB / 10.0 MB") {
		t.Fatalf("expected formatted Packed byte progress in zip phase:\n%s", zipOut)
	}
}

func TestPlainProgressSinkJSON(t *testing.T) {
	var buf bytes.Buffer
	sink := NewPlainProgressSink(&buf, true, false)
	sink.OnProgress(instagram.ProgressEvent{
		Phase:      instagram.PhaseDownload,
		Section:    "posts",
		DoneItems:  25,
		TotalItems: 100,
		Downloaded: 25,
		Message:    "ok",
	})
	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON line %q: %v", buf.String(), err)
	}
	if parsed["remaining_text"] != "25.0% complete" {
		t.Fatalf("unexpected remaining_text: %v", parsed["remaining_text"])
	}
}
