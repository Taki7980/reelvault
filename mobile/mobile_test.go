package mobile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/instagram"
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

type captureListener struct {
	events []string
}

func (c *captureListener) OnProgress(eventJSON string) {
	c.events = append(c.events, eventJSON)
}

func TestParseSyncSectionsValidation(t *testing.T) {
	got, err := parseSyncSections([]string{"posts", "reposts", "igtv", "reposts"}, true)
	if err != nil {
		t.Fatalf("expected reposts and legacy igtv accepted, got err: %v", err)
	}
	if len(got) != 3 || got[0] != "posts" || got[1] != "reposts" || got[2] != "igtv" {
		t.Fatalf("unexpected parsed sections: %v", got)
	}
	if _, err := parseSyncSections([]string{"posts", "not_a_section"}, true); err == nil {
		t.Fatal("expected unknown section error")
	}
	defaultsAuth, err := parseSyncSections(nil, true)
	if err != nil {
		t.Fatalf("expected default auth sections when empty, got err=%v", err)
	}
	wantAuth := []string{"profile", "posts", "reels", "reposts", "stories", "highlights", "tagged"}
	if len(defaultsAuth) != len(wantAuth) {
		t.Fatalf("expected %v, got %v", wantAuth, defaultsAuth)
	}
	for i := range wantAuth {
		if defaultsAuth[i] != wantAuth[i] {
			t.Fatalf("auth default[%d]: expected %q, got %q (%v)", i, wantAuth[i], defaultsAuth[i], defaultsAuth)
		}
	}

	defaultsGuest, err := parseSyncSections(nil, false)
	if err != nil {
		t.Fatalf("expected default guest sections when empty, got err=%v", err)
	}
	wantGuest := []string{"profile", "posts", "reels"}
	if len(defaultsGuest) != len(wantGuest) {
		t.Fatalf("expected %v, got %v", wantGuest, defaultsGuest)
	}
	for i := range wantGuest {
		if defaultsGuest[i] != wantGuest[i] {
			t.Fatalf("guest default[%d]: expected %q, got %q (%v)", i, wantGuest[i], defaultsGuest[i], defaultsGuest)
		}
	}
}

func TestDefaultRetryWaitIsTwentySeconds(t *testing.T) {
	if defaultRetryWait != 20*time.Second {
		t.Fatalf("expected defaultRetryWait 20s, got %s", defaultRetryWait)
	}
}

func TestSinkAdapterForwardsWaitingPendingAndPhaseTransitions(t *testing.T) {
	l := &captureListener{}
	sink := &sinkAdapter{listener: l}

	sink.OnProgress(instagram.ProgressEvent{
		Phase:   instagram.PhaseDownload,
		Pending: 2,
		Message: "downloading",
	})
	// Immediately emit a second event in the same phase -> throttled.
	sink.OnProgress(instagram.ProgressEvent{
		Phase:   instagram.PhaseDownload,
		Pending: 3,
		Message: "throttled",
	})
	// Immediately switch to PhaseWaiting -> must NOT be throttled.
	waitAt := time.Now().Add(30 * time.Second).Truncate(time.Second)
	sink.OnProgress(instagram.ProgressEvent{
		Phase:     instagram.PhaseWaiting,
		Pending:   4,
		WaitUntil: waitAt,
		Message:   "waiting",
	})

	if len(l.events) != 2 {
		t.Fatalf("expected 2 events (download + waiting), got %d: %v", len(l.events), l.events)
	}

	var ev1, ev2 map[string]any
	if err := json.Unmarshal([]byte(l.events[0]), &ev1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(l.events[1]), &ev2); err != nil {
		t.Fatal(err)
	}
	if ev1["wait_until_unix"] != float64(0) || ev1["pending"] != float64(2) {
		t.Fatalf("unexpected download event fields: %v", ev1)
	}
	if ev2["phase"] != "waiting" || ev2["pending"] != float64(4) || int64(ev2["wait_until_unix"].(float64)) != waitAt.Unix() {
		t.Fatalf("unexpected waiting event fields: %v", ev2)
	}
}

func TestMetaPathSkipWindowsAndPosix(t *testing.T) {
	if !isMetaPath(`.meta\thumbnails\posts\a.jpg`) || !isMetaPath(".meta/metadata/posts/a.json") {
		t.Fatal("expected .meta paths with Windows and POSIX separators skipped")
	}
	if isMetaPath(`posts\2026-01-01_123.jpg`) {
		t.Fatal("regular media path should not be treated as .meta")
	}
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "posts"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, ".meta", "thumbnails", "posts"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "posts", "2026-01-01_123.jpg"), []byte("img"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".meta", "thumbnails", "posts", "2026-01-01_123p.jpg"), []byte("thumb"), 0o644)

	count, _ := scanArchiveStats(dir)
	if count != 1 {
		t.Fatalf("expected 1 media file excluding .meta, got %d", count)
	}
	raw, err := ListMedia(dir)
	if err != nil {
		t.Fatal(err)
	}
	var items []VaultMedia
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Section != "posts" {
		t.Fatalf("expected 1 item in posts excluding .meta, got %+v", items)
	}
}

func TestFindAvatarPathMatchesUsernamePrefixedPic(t *testing.T) {
	dir := t.TempDir()
	profDir := filepath.Join(dir, "profile")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(profDir, "alice_profile_pic.webp")
	if err := os.WriteFile(want, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := findAvatarPath(dir); got != want {
		t.Fatalf("expected %q, got %q", want, got)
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

func TestVerifySessionWithoutALogin(t *testing.T) {
	out, err := VerifySession("")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		State   string `json:"state"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.State != "signed_out" || got.Message == "" {
		t.Fatalf("answer = %s, %v", out, err)
	}
}
