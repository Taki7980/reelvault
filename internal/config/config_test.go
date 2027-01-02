package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestLoadFromMissingReturnsDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "does-not-exist.json")
	cfg, err := LoadFrom(p)
	if err != nil {
		t.Fatalf("LoadFrom missing error: %v", err)
	}
	if cfg.DefaultOutput != "reelvault-archives" {
		t.Fatalf("DefaultOutput = %q, want reelvault-archives", cfg.DefaultOutput)
	}
	if cfg.Mode != "balanced" {
		t.Fatalf("Mode = %q, want balanced", cfg.Mode)
	}
	if cfg.MaxWorkers != 4 {
		t.Fatalf("MaxWorkers = %d, want 4", cfg.MaxWorkers)
	}
	if cfg.DelaySeconds != 1.5 {
		t.Fatalf("DelaySeconds = %v, want 1.5", cfg.DelaySeconds)
	}
}

func TestSaveToAndLoadFromRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	want := Config{
		Version:          2,
		DefaultOutput:    "D:\\Archives",
		CookiesFile:      "D:\\cookies.txt",
		RecentTargets:    []string{"alice", "bob"},
		Watchlist:        []string{"heymemo_"},
		Mode:             "fast",
		Layout:           "clean",
		MaxWorkers:       6,
		DelaySeconds:     2.25,
		ProxyURL:         "http://127.0.0.1:8080",
		TLSFingerprint:   true,
		ExtractAudio:     true,
		EmbedMetadata:    true,
		Transcribe:       false,
		HardlinkDedupe:   true,
		UseYTDLPFallback: true,
		NoZip:            true,
		WriteManifest:    true,
		DedupeReels:      true,
		NoColor:          true,
	}
	if err := SaveTo(p, want); err != nil {
		t.Fatalf("SaveTo error: %v", err)
	}
	got, err := LoadFrom(p)
	if err != nil {
		t.Fatalf("LoadFrom error: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestAddRecentTarget(t *testing.T) {
	var cfg Config
	for i := 1; i <= 15; i++ {
		cfg.AddRecentTarget(fmt.Sprintf("user%d", i))
	}
	if len(cfg.RecentTargets) != 12 {
		t.Fatalf("len(RecentTargets) = %d, want 12", len(cfg.RecentTargets))
	}
	if cfg.RecentTargets[0] != "user15" {
		t.Fatalf("first target = %q, want user15", cfg.RecentTargets[0])
	}

	cfg.AddRecentTarget("USER10")
	if cfg.RecentTargets[0] != "USER10" {
		t.Fatalf("first target after duplicate = %q, want USER10", cfg.RecentTargets[0])
	}
	if len(cfg.RecentTargets) != 12 {
		t.Fatalf("len(RecentTargets) after duplicate = %d, want 12", len(cfg.RecentTargets))
	}
}

func TestModePresetAndNormalize(t *testing.T) {
	if got := NormalizeMode("SAFE"); got != "safe" {
		t.Fatalf("NormalizeMode(SAFE) = %q, want safe", got)
	}
	if got := NormalizeMode("invalid"); got != "balanced" {
		t.Fatalf("NormalizeMode(invalid) = %q, want balanced", got)
	}
	w, d, r := ModePreset("fast")
	if w != 8 || d != 0.8 || r != 2 {
		t.Fatalf("ModePreset(fast) = (%d, %v, %d), want (8, 0.8, 2)", w, d, r)
	}
	w, d, r = ModePreset("safe")
	if w != 2 || d != 2.5 || r != 3 {
		t.Fatalf("ModePreset(safe) = (%d, %v, %d), want (2, 2.5, 3)", w, d, r)
	}
}

func TestWatchlistAddRemove(t *testing.T) {
	var cfg Config
	cfg.AddWatchTarget("@heymemo_")
	cfg.AddWatchTarget("HEYMEMO_") // duplicate ignored
	cfg.AddWatchTarget("@alice")
	if len(cfg.Watchlist) != 2 {
		t.Fatalf("len(Watchlist) = %d, want 2", len(cfg.Watchlist))
	}
	if !cfg.RemoveWatchTarget("heymemo_") {
		t.Fatal("expected RemoveWatchTarget(heymemo_) to return true")
	}
	if cfg.RemoveWatchTarget("missing") {
		t.Fatal("expected RemoveWatchTarget(missing) to return false")
	}
	if len(cfg.Watchlist) != 1 || cfg.Watchlist[0] != "@alice" {
		t.Fatalf("unexpected Watchlist: %+v", cfg.Watchlist)
	}
}

func writeFile(t *testing.T, path, body string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func TestLoadCorrectsDefaultsSavedByOldReleases(t *testing.T) {
	for _, tc := range []struct {
		name, body   string
		wantNoZip    bool
		wantSections []string
	}{
		{"old defaults", `{"no_zip": false, "sections": ["posts","reels","profile"]}`, true, nil},
		{"old file with a real choice", `{"no_zip": false, "sections": ["reels"]}`, true, []string{"reels"}},
		{"current file is left alone", `{"version": 2, "no_zip": false, "sections": ["posts","reels","profile"]}`, false, []string{"posts", "reels", "profile"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config.json")
			writeFile(t, p, tc.body, 0)
			cfg, err := LoadFrom(p)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.NoZip != tc.wantNoZip || !reflect.DeepEqual(cfg.Sections, tc.wantSections) {
				t.Fatalf("NoZip=%t Sections=%v, want %t %v", cfg.NoZip, cfg.Sections, tc.wantNoZip, tc.wantSections)
			}
		})
	}
}

func TestLoadFindsStoredLogin(t *testing.T) {
	const older, newer = 2 * time.Hour, time.Hour
	for _, tc := range []struct {
		name      string
		config    string // empty: no config file
		configAge time.Duration
		loginAge  time.Duration // 0: no login file
		want      bool
	}{
		{"login without a config file", "", 0, newer, true},
		{"login stored after the old config was saved", `{}`, older, newer, true},
		{"old config saved after the login: signed out", `{}`, newer, older, false},
		{"new config saved after the login", `{"version": 2}`, newer, older, true},
		{"signed out", `{"version": 2, "signed_out": true}`, older, newer, false},
		{"remember is off", `{"version": 2, "forget_login": true}`, older, newer, false},
		{"no login stored", `{"version": 2}`, older, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p, login := filepath.Join(dir, "config.json"), filepath.Join(dir, "cookies.txt")
			if tc.config != "" {
				writeFile(t, p, tc.config, tc.configAge)
			}
			if tc.loginAge != 0 {
				writeFile(t, login, "# Netscape HTTP Cookie File\n", tc.loginAge)
			}
			cfg, err := LoadFrom(p)
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if tc.want {
				want = login
			}
			if cfg.CookiesFile != want {
				t.Fatalf("CookiesFile = %q, want %q", cfg.CookiesFile, want)
			}
		})
	}
}

func TestProtectedLoginIsPreferred(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cookies.txt"), "old", time.Hour)
	writeFile(t, filepath.Join(dir, "login.dat"), "new", time.Hour)
	cfg, err := LoadFrom(filepath.Join(dir, "config.json"))
	if err != nil || cfg.CookiesFile != filepath.Join(dir, "login.dat") {
		t.Fatalf("login = %q, %v", cfg.CookiesFile, err)
	}
}
