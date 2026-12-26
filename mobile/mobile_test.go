package mobile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

func TestCheckSession(t *testing.T) {
	emptyJSON, err := CheckSession("")
	if err != nil {
		t.Fatalf("empty CheckSession failed: %v", err)
	}
	var empty map[string]any
	if err := json.Unmarshal([]byte(emptyJSON), &empty); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if empty["authenticated"] != false {
		t.Fatalf("expected unauthenticated, got %v", empty["authenticated"])
	}

	netscape := "# Netscape HTTP Cookie File\n" +
		".instagram.com\tTRUE\t/\tTRUE\t1999999999\tsessionid\tsecret-token-value\n" +
		".instagram.com\tTRUE\t/\tTRUE\t1999999999\tds_user_id\t12345678\n" +
		".instagram.com\tTRUE\t/\tTRUE\t1999999999\tcsrftoken\tabcdef\n"
	outJSON, err := CheckSession(netscape)
	if err != nil {
		t.Fatalf("valid CheckSession failed: %v", err)
	}
	if len(outJSON) == 0 {
		t.Fatal("expected non-empty json")
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(outJSON), &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if parsed["authenticated"] != true || parsed["user_id"] != "12345678" {
		t.Fatalf("unexpected session summary: %s", outJSON)
	}
	if contains(outJSON, "secret-token-value") {
		t.Fatal("session secret leaked into JSON output")
	}
}

func TestListVaultAndCacheSearch(t *testing.T) {
	tmp := t.TempDir()
	profileDir := filepath.Join(tmp, "alice")
	if err := os.MkdirAll(filepath.Join(profileDir, "posts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "posts", "2026-01-01_123.jpg"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "bob.zip"), []byte("zipdata"), 0o644); err != nil {
		t.Fatal(err)
	}

	raw, err := ListVault(tmp)
	if err != nil {
		t.Fatalf("ListVault failed: %v", err)
	}
	var list []VaultProfile
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatalf("decode vault json: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 entries, got %d: %s", len(list), raw)
	}

	eng := NewEngine(t.TempDir())
	sr, err := eng.SearchVault("sunset", 10)
	if err != nil {
		t.Fatalf("SearchVault on empty cache failed: %v", err)
	}
	if sr != "[]" {
		t.Fatalf("expected empty search results, got %s", sr)
	}
}

func TestDeleteArchiveAndProxyValidation(t *testing.T) {
	badPaths := []string{"", "   ", ".", "relative/path", string(filepath.Separator)}
	for _, p := range badPaths {
		if err := DeleteArchive(p); err == nil {
			t.Errorf("expected DeleteArchive(%q) to fail", p)
		}
	}
	if _, _, err := newClient("", "balanced", "ftp://example.com:21"); err == nil {
		t.Error("expected unsupported proxy scheme error")
	}
	if _, _, err := newClient("", "balanced", "http://"); err == nil {
		t.Error("expected empty proxy host error")
	}
}

func TestSyncDateValidation(t *testing.T) {
	eng := NewEngine(t.TempDir())
	cases := []string{
		`{"target":"alice","since":"2026-99-99"}`,
		`{"target":"alice","until":"not-a-date"}`,
		`{"target":"alice","since":"2026-12-10","until":"2026-12-01"}`,
	}
	for _, cfg := range cases {
		if _, err := eng.Sync(cfg, "", nil); err == nil {
			t.Errorf("expected Sync(%s) to reject invalid dates", cfg)
		}
	}
}

func TestNewEngineSetsAndroidEnvFallback(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", "")

	dataDir := t.TempDir()
	applyMobileEnv(dataDir)

	if got := os.Getenv("HOME"); got != dataDir {
		t.Fatalf("expected HOME=%q, got %q", dataDir, got)
	}
	if got := os.Getenv("XDG_CACHE_HOME"); got != filepath.Join(dataDir, "cache") {
		t.Fatalf("expected XDG_CACHE_HOME under dataDir, got %q", got)
	}
	if got := os.Getenv("XDG_CONFIG_HOME"); got != filepath.Join(dataDir, "config") {
		t.Fatalf("expected XDG_CONFIG_HOME under dataDir, got %q", got)
	}
	if got := os.Getenv("TMPDIR"); got != filepath.Join(dataDir, "tmp") {
		t.Fatalf("expected TMPDIR under dataDir, got %q", got)
	}
	if _, err := store.IndexDir(t.TempDir()); err != nil {
		t.Fatalf("store.IndexDir failed after applyMobileEnv: %v", err)
	}
}

func TestBeginContextSequenceSafetyAndURLParse(t *testing.T) {
	eng := NewEngine(t.TempDir())
	ctx1, cleanup1 := eng.beginContext()
	ctx2, cleanup2 := eng.beginContext()
	if ctx1.Err() == nil {
		t.Fatal("expected first context to be canceled when second begins")
	}
	cleanup1()
	if ctx2.Err() != nil {
		t.Fatal("expected second context to remain active after stale cleanup1")
	}
	eng.Cancel()
	if ctx2.Err() == nil {
		t.Fatal("expected Cancel to cancel active ctx2 even after stale cleanup1")
	}
	cleanup2()

	parsed, err := target.ParseTarget("https://www.instagram.com/888_afreen_khan?bqrl=ODlwajJ3MjZ1bDRh")
	if err != nil {
		t.Fatalf("ParseTarget failed on shared profile URL with query param: %v", err)
	}
	if parsed.Kind != target.KindProfile || parsed.Username != "888_afreen_khan" {
		t.Fatalf("unexpected parsed target: %+v", parsed)
	}
}

func contains(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && (func() bool {
		for i := 0; i <= len(haystack)-len(needle); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}
