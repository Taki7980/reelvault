package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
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
