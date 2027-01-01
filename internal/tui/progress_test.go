package tui

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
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

func TestRenderDownloadViewProgressWaitingAndPending(t *testing.T) {
	th := NewTheme(true)
	bar := progress.New(progress.WithFillCharacters('━', '─'), progress.WithoutPercentage())
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	ev := instagram.ProgressEvent{
		Phase:          instagram.PhaseDownload,
		Section:        "reels",
		DoneItems:      42,
		TotalItems:     180,
		Downloaded:     30,
		Skipped:        12,
		Pending:        3,
		CurrentFile:    "2026-12-19_reel.mp4",
		FileDoneBytes:  4 * 1024 * 1024,
		FileTotalBytes: 8 * 1024 * 1024,
		TotalBytes:     40 * 1024 * 1024,
		SpeedBPS:       3 * 1024 * 1024,
		Elapsed:        15 * time.Second,
	}
	states := map[string]sectionProgress{
		"posts": {Status: "done", Total: 120},
		"reels": {Status: "active", Done: 42, Total: 180},
	}
	out := RenderDownloadView(th, bar, "@natgeo", ev, []string{"posts", "reels"}, states, now, false, false, 80, 24)
	if !strings.Contains(out, "Reels  42 of 180") {
		t.Fatalf("expected active section progress:\n%s", out)
	}
	if !strings.Contains(out, "3 to retry") {
		t.Fatalf("expected pending retry count:\n%s", out)
	}
	if strings.Contains(out, "Failed") {
		t.Fatalf("pending items must not be shown as failures:\n%s", out)
	}
	if !strings.Contains(out, "✓") || !strings.Contains(out, "done") {
		t.Fatalf("expected completed section tick and done label:\n%s", out)
	}

	// PhaseWaiting live countdown (1m 20s)
	waitEv := ev
	waitEv.Phase = instagram.PhaseWaiting
	waitEv.WaitUntil = now.Add(80 * time.Second)
	waitOut := RenderDownloadView(th, bar, "@natgeo", waitEv, []string{"posts", "reels"}, states, now, false, false, 80, 24)
	if !strings.Contains(waitOut, "Instagram asked us to slow down. Continuing in 1m 20s") {
		t.Fatalf("expected PhaseWaiting countdown text:\n%s", waitOut)
	}
	if strings.Contains(strings.ToLower(waitOut), "error") {
		t.Fatalf("PhaseWaiting must not be presented as an error:\n%s", waitOut)
	}
	if !strings.Contains(waitOut, "Esc") || !strings.Contains(waitOut, "stop") {
		t.Fatalf("expected Esc stop hint during PhaseWaiting:\n%s", waitOut)
	}
}

func TestThrottledSinkDoesNotBlockOrLeakWithEightWorkers(t *testing.T) {
	sink := newThrottledSink(50 * time.Millisecond)

	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				sink.OnProgress(instagram.ProgressEvent{
					Phase:     instagram.PhaseDownload,
					Section:   "posts",
					DoneItems: int64(i),
				})
			}
		}(w)
	}
	wg.Wait()
	sink.Close()

	// Closing twice is safe and sending after close never panics or blocks.
	sink.Close()
	sink.OnProgress(instagram.ProgressEvent{Phase: instagram.PhaseDone})

	// Draining channel terminates cleanly once closed.
	count := 0
	for range sink.Events() {
		count++
	}
	if count > 2 {
		t.Fatalf("expected coalesced channel to hold at most 1-2 buffered events, got %d", count)
	}
}

func TestPlainProgressSinkJSONAndWaiting(t *testing.T) {
	var buf bytes.Buffer
	sink := NewPlainProgressSink(&buf, true, false)
	sink.OnProgress(instagram.ProgressEvent{
		Phase:      instagram.PhaseDownload,
		Section:    "posts",
		DoneItems:  25,
		TotalItems: 100,
		Downloaded: 25,
		Pending:    2,
		Message:    "ok",
	})
	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON line %q: %v", buf.String(), err)
	}
	if parsed["remaining_text"] != "25.0% complete" {
		t.Fatalf("unexpected remaining_text: %v", parsed["remaining_text"])
	}

	var plain bytes.Buffer
	ps := NewPlainProgressSink(&plain, false, false)
	ps.OnProgress(instagram.ProgressEvent{
		Phase:     instagram.PhaseWaiting,
		WaitUntil: time.Now().Add(45 * time.Second),
	})
	if !strings.Contains(plain.String(), "Instagram asked us to slow down.") {
		t.Fatalf("expected waiting message in plain sink, got %q", plain.String())
	}
}
