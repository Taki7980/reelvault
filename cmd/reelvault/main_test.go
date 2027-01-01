package main

import (
	"testing"
	"time"
)

func TestRunExitCodes(t *testing.T) {
	for _, args := range [][]string{{"--format", "both", "--version"}, {"@demo", "--format", "zip", "--no-zip", "--version"}} {
		if code := run(args); code != 2 {
			t.Fatalf("invalid format %v: %d", args, code)
		}
	}
	if code := run([]string{"@demo", "--format", "zip", "--version"}); code != 0 {
		t.Fatalf("trailing flags: %d", code)
	}
	if code := run([]string{"--layout", "invalid", "--version"}); code != 2 {
		t.Fatalf("invalid --layout exit=%d, want 2", code)
	}
	if code := run([]string{"--layout", "clean", "--version"}); code != 0 {
		t.Fatalf("valid --layout clean exit=%d, want 0", code)
	}
	if code := run([]string{"--version"}); code != 0 {
		t.Fatalf("--version exit=%d, want 0", code)
	}
	if code := run([]string{"version"}); code != 0 {
		t.Fatalf("version subcommand exit=%d, want 0", code)
	}
	if code := run([]string{"update", "extra-arg"}); code != 2 {
		t.Fatalf("update extra arg exit=%d, want 2", code)
	}
	if code := run([]string{"--only-videos", "--only-photos", "@demo"}); code != 2 {
		t.Fatalf("mutually exclusive flags exit=%d, want 2", code)
	}
	if code := run([]string{"--cookies-file", "a.txt", "--cookies-from-browser", "firefox", "@demo"}); code != 2 {
		t.Fatalf("conflicting cookie flags exit=%d, want 2", code)
	}
	if code := run([]string{"--max-count", "-1", "@demo"}); code != 2 {
		t.Fatalf("negative max-count exit=%d, want 2", code)
	}
	if code := run([]string{"--since", "2026-12-01", "--until", "2026-01-01", "@demo"}); code != 2 {
		t.Fatalf("since > until exit=%d, want 2", code)
	}
	if code := run([]string{"--no-tui"}); code != 2 {
		t.Fatalf("no targets non-interactive exit=%d, want 2", code)
	}
	if code := run([]string{"--dry-run", "https://evil.example.com/user"}); code != 2 {
		t.Fatalf("non-IG host exit=%d, want 2", code)
	}
	if code := run([]string{"--doctor", "--no-cookies"}); code != 0 {
		t.Fatalf("--doctor exit=%d, want 0", code)
	}
	if code := run([]string{"--sections", "all", "@demo"}); code != 2 {
		t.Fatalf("unknown flag exit=%d, want 2", code)
	}
	if code := run([]string{"--help"}); code != 0 {
		t.Fatalf("--help exit=%d, want 0", code)
	}
	dir := t.TempDir()
	if code := run([]string{"--audit", "--output", dir}); code != 0 {
		t.Fatalf("--audit empty dir exit=%d, want 0", code)
	}
}

func TestParseDateBound(t *testing.T) {
	start, err := parseDateBound("2026-04-12", false)
	if err != nil || start == nil {
		t.Fatalf("parse start failed: %v", err)
	}
	if start.Hour() != 0 || start.Minute() != 0 || start.Second() != 0 {
		t.Fatalf("unexpected start time: %v", start)
	}

	end, err := parseDateBound("2026-04-12", true)
	if err != nil || end == nil {
		t.Fatalf("parse end failed: %v", err)
	}
	if end.Hour() != 23 || end.Minute() != 59 || end.Second() != 59 {
		t.Fatalf("unexpected end time: %v", end)
	}

	rfc, err := parseDateBound("2026-04-12T10:20:30Z", false)
	if err != nil || rfc == nil || !rfc.Equal(time.Date(2026, 4, 12, 10, 20, 30, 0, time.UTC)) {
		t.Fatalf("parse RFC3339 failed: %v %v", rfc, err)
	}

	if _, err := parseDateBound("not-a-date", false); err == nil {
		t.Fatal("expected error for invalid date")
	}
}

func TestApplyModePreset(t *testing.T) {
	f := cliFlags{mode: "safe", workers: 4, delay: 1.5, retries: 2}
	if err := applyModePreset(&f, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if f.workers != 2 || f.delay != 2.5 || f.retries != 3 {
		t.Fatalf("unexpected safe preset: %+v", f)
	}

	// Explicit --workers overrides preset value while other fields follow preset.
	f2 := cliFlags{mode: "fast", workers: 6, delay: 1.5, retries: 2}
	if err := applyModePreset(&f2, map[string]bool{"workers": true}); err != nil {
		t.Fatal(err)
	}
	if f2.workers != 6 || f2.delay != 0.8 || f2.retries != 2 {
		t.Fatalf("unexpected fast preset with override: %+v", f2)
	}

	f3 := cliFlags{mode: "turbo"}
	if err := applyModePreset(&f3, map[string]bool{}); err == nil {
		t.Fatal("expected error for invalid mode")
	}
	if code := run([]string{"--mode", "invalid", "@demo"}); code != 2 {
		t.Fatalf("invalid --mode exit=%d, want 2", code)
	}
}
