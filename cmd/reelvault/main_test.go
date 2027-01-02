package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/config"
	"github.com/Taki7980/reelvault/internal/cookies"
)

// TestMain keeps every test away from the settings and login of the person running it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "reelvault-test-*")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_CACHE_HOME"} {
		if err := os.Setenv(name, dir); err != nil {
			panic(err)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func TestLogoutDeletesTheLoginAnOlderReleaseStored(t *testing.T) {
	dir, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "cookies.txt")
	jar := &cookies.Jar{Cookies: []cookies.Cookie{{
		Domain: ".instagram.com", Path: "/", Name: "sessionid", Value: "test", Expires: time.Now().Add(time.Hour).Unix(),
	}}}
	if err := cookies.WriteNetscape(old, jar); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"--doctor"}); code != 0 {
		t.Fatalf("doctor exit=%d", code)
	}
	cfg, err := config.Load()
	if err != nil || cfg.CookiesFile == "" || cfg.CookiesFile == old {
		t.Fatalf("login after the upgrade: %q, %v", cfg.CookiesFile, err)
	}
	if code := run([]string{"logout"}); code != 0 {
		t.Fatalf("logout exit=%d", code)
	}
	left, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(left) != 1 || filepath.Base(left[0]) != "config.json" {
		t.Fatalf("files after logout: %v, %v", left, err)
	}
	if code := run([]string{"login", "--check"}); code != 1 {
		t.Fatalf("login --check after logout exit=%d, want 1", code)
	}
}

func TestDamagedSavedLoginDoesNotStopTheTool(t *testing.T) {
	path, err := config.LoginPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# ReelVault encrypted login v1\nbroken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	cfg := config.Defaults()
	cfg.RememberLogin(path)
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"--doctor"}); code != 0 {
		t.Fatalf("exit=%d, want 0", code)
	}
	if code := run([]string{"--doctor", "--cookies-file", path}); code != 2 {
		t.Fatalf("a damaged file named for this run: exit=%d, want 2", code)
	}
}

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
