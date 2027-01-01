package gallery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanAndGenerateStatic(t *testing.T) {
	dir := t.TempDir()
	postsDir := filepath.Join(dir, "01_posts", "photos")
	metaDir := filepath.Join(dir, "01_posts", "metadata")
	if err := os.MkdirAll(postsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(postsDir, "2026-01-02_12345.jpg"), []byte("fakejpgdata"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "2026-01-02_12345.json"), []byte(`{"code":"ABC123","taken_at":1767312000,"caption":{"text":"Sunset over Tokyo"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Temp file should be ignored
	if err := os.WriteFile(filepath.Join(postsDir, "2026-01-02_999.jpg.part"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	data, err := ScanArchive(dir)
	if err != nil {
		t.Fatalf("ScanArchive error: %v", err)
	}
	if len(data.Items) != 1 {
		t.Fatalf("expected 1 media item, got %d", len(data.Items))
	}
	if data.Items[0].Caption != "Sunset over Tokyo" || data.Items[0].Shortcode != "ABC123" {
		t.Fatalf("unexpected metadata: %+v", data.Items[0])
	}

	htmlPath, err := GenerateStatic(dir)
	if err != nil {
		t.Fatalf("GenerateStatic error: %v", err)
	}
	raw, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "Sunset over Tokyo") || !strings.Contains(content, "ABC123") {
		t.Fatalf("gallery.html missing expected embedded metadata")
	}
}

func TestGenerateStaticEscapesScriptTagAndNoInnerHTMLMeta(t *testing.T) {
	dir := t.TempDir()
	postsDir := filepath.Join(dir, "01_posts", "photos")
	metaDir := filepath.Join(dir, "01_posts", "metadata")
	_ = os.MkdirAll(postsDir, 0o755)
	_ = os.MkdirAll(metaDir, 0o755)
	_ = os.WriteFile(filepath.Join(postsDir, "2026-01-02_777.jpg"), []byte("img"), 0o644)
	_ = os.WriteFile(filepath.Join(metaDir, "2026-01-02_777.json"), []byte(`{"code":"XSS1","caption":{"text":"</script><img src=x onerror=alert(1)>"}}`), 0o644)

	htmlPath, err := GenerateStatic(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if strings.Contains(content, `"</script>`) {
		t.Fatal("unescaped </script> leaked into gallery.html JSON payload")
	}
	if strings.Contains(content, "lbMeta').innerHTML") {
		t.Fatal("lbMeta should use safe textContent DOM nodes, not innerHTML")
	}
}

func TestGalleryVideoThumbnailAndCustomTitle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".reelvault-creator-12345")
	vidDir := filepath.Join(dir, "02_reels", "videos")
	thumbDir := filepath.Join(dir, "02_reels", "thumbnails")
	_ = os.MkdirAll(vidDir, 0o755)
	_ = os.MkdirAll(thumbDir, 0o755)
	_ = os.WriteFile(filepath.Join(vidDir, "2026-01-02_15-04-05_98765.mp4"), []byte("fakevideo"), 0o644)
	_ = os.WriteFile(filepath.Join(thumbDir, "2026-01-02_15-04-05_98765p.jpg"), []byte("fakethumb"), 0o644)

	data, err := ScanArchive(dir)
	if err != nil {
		t.Fatalf("ScanArchive error: %v", err)
	}
	if len(data.Items) != 1 || data.Items[0].ThumbPath != "02_reels/thumbnails/2026-01-02_15-04-05_98765p.jpg" {
		t.Fatalf("expected video thumbnail matched, got %+v", data.Items)
	}

	htmlPath, err := GenerateStaticWithTitle(dir, "creator")
	if err != nil {
		t.Fatalf("GenerateStaticWithTitle error: %v", err)
	}
	raw, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, `"title":"creator"`) || strings.Contains(content, ".reelvault-creator-12345") {
		t.Fatalf("expected clean title override in gallery.html")
	}
	if !strings.Contains(content, `id="sortBy"`) {
		t.Fatalf("expected sort control in gallery.html")
	}
}

func TestGalleryCleanLayoutMarksCarouselAndLegacyFolders(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Clean carousel (2 slides, slide 2 is video with slide thumb).
	mustWrite("posts/2026-01-02_15-04-05_111_01.jpg", "slide1")
	mustWrite("posts/2026-01-02_15-04-05_111_02.mp4", "slide2vid")
	mustWrite(".meta/thumbnails/posts/2026-01-02_15-04-05_111_02p.jpg", "slide2thumb")
	mustWrite(".meta/metadata/posts/2026-01-02_15-04-05_111.json", `{"code":"CAR1","taken_at":1767366245,"caption":{"text":"Original post caption"}}`)

	// Trial reel with mark and thumbnail.
	mustWrite("reels/2026-01-03_10-00-00_222_trial.mp4", "trialvid")
	mustWrite(".meta/thumbnails/reels/2026-01-03_10-00-00_222p.jpg", "trialthumb")
	mustWrite(".meta/metadata/reels/2026-01-03_10-00-00_222.json", `{"code":"TRL2","taken_at":1767434400,"caption":{"text":"Trial reel caption"}}`)

	// Repost sharing the SAME post ID "111" and timestamp as the post above, with its own section metadata.
	mustWrite("reposts/2026-01-02_15-04-05_111_from-alice.mp4", "repostvid")
	mustWrite(".meta/metadata/reposts/2026-01-02_15-04-05_111.json", `{"code":"REP3","taken_at":1767366245,"caption":{"text":"Repost caption from Alice"}}`)

	// Highlight with title mark (including characters that must be HTML/JSON-escaped and legal on Windows).
	mustWrite("highlights/2026-01-05_09-00-00_333_Rome_trip_&_co.jpg", "hlimg")
	mustWrite(".meta/metadata/highlights/2026-01-05_09-00-00_333.json", `{"code":"HL4","taken_at":1767603600,"caption":{"text":"Highlight caption <script>alert(1)</script>"}}`)

	// Old-style clean carousel folder.
	mustWrite("posts/2026-01-01_08-00-00_444/01.jpg", "oldslide1")
	mustWrite("posts/2026-01-01_08-00-00_444/02.jpg", "oldslide2")
	mustWrite(".meta/metadata/posts/2026-01-01_08-00-00_444.json", `{"code":"OLD5","taken_at":1767254400,"caption":{"text":"Old carousel folder caption"}}`)

	// Old-style clean highlight folder.
	mustWrite("highlights/01_Summer/2026-01-01_09-00-00_555.jpg", "oldhl")
	mustWrite(".meta/metadata/highlights/2026-01-01_09-00-00_555.json", `{"code":"OHL6","taken_at":1767258000,"caption":{"text":"Old highlight caption"}}`)

	data, err := ScanArchive(dir)
	if err != nil {
		t.Fatalf("ScanArchive failed: %v", err)
	}
	byPath := make(map[string]Item, len(data.Items))
	for _, it := range data.Items {
		byPath[it.RelPath] = it
	}
	if len(byPath) != 8 {
		t.Fatalf("expected 8 items, got %d: %+v", len(byPath), data.Items)
	}

	s1 := byPath["posts/2026-01-02_15-04-05_111_01.jpg"]
	s2 := byPath["posts/2026-01-02_15-04-05_111_02.mp4"]
	if !s1.IsCarousel || !s2.IsCarousel || s1.Caption != "Original post caption" || s2.Caption != "Original post caption" {
		t.Fatalf("clean carousel mismatch: s1=%+v s2=%+v", s1, s2)
	}
	if s2.ThumbPath != ".meta/thumbnails/posts/2026-01-02_15-04-05_111_02p.jpg" {
		t.Fatalf("expected slide 2 thumbnail matched, got %q", s2.ThumbPath)
	}
	// Verify carousel slides are in slide order (01 before 02).
	var idx1, idx2 int
	for i, it := range data.Items {
		if it.RelPath == s1.RelPath {
			idx1 = i
		}
		if it.RelPath == s2.RelPath {
			idx2 = i
		}
	}
	if idx1 >= idx2 {
		t.Fatalf("expected slide 01 (idx %d) before slide 02 (idx %d)", idx1, idx2)
	}

	tr := byPath["reels/2026-01-03_10-00-00_222_trial.mp4"]
	if tr.Caption != "Trial reel caption" || tr.Shortcode != "TRL2" || tr.Mark != "trial" || tr.ThumbPath != ".meta/thumbnails/reels/2026-01-03_10-00-00_222p.jpg" {
		t.Fatalf("trial reel mismatch: %+v", tr)
	}

	rp := byPath["reposts/2026-01-02_15-04-05_111_from-alice.mp4"]
	if rp.Section != "reposts" || rp.Caption != "Repost caption from Alice" || rp.Shortcode != "REP3" || rp.Mark != "from alice" {
		t.Fatalf("repost mismatch: %+v", rp)
	}

	hl := byPath["highlights/2026-01-05_09-00-00_333_Rome_trip_&_co.jpg"]
	if hl.Caption != "Highlight caption <script>alert(1)</script>" || hl.Mark != "Rome trip & co" {
		t.Fatalf("highlight mismatch: %+v", hl)
	}

	oc1 := byPath["posts/2026-01-01_08-00-00_444/01.jpg"]
	oc2 := byPath["posts/2026-01-01_08-00-00_444/02.jpg"]
	if !oc1.IsCarousel || !oc2.IsCarousel || oc1.Caption != "Old carousel folder caption" || oc2.Caption != "Old carousel folder caption" {
		t.Fatalf("old carousel mismatch: oc1=%+v oc2=%+v", oc1, oc2)
	}

	ohl := byPath["highlights/01_Summer/2026-01-01_09-00-00_555.jpg"]
	if ohl.Caption != "Old highlight caption" || ohl.Mark != "Summer" {
		t.Fatalf("old highlight mismatch: %+v", ohl)
	}

	htmlPath, err := GenerateStatic(dir)
	if err != nil {
		t.Fatalf("GenerateStatic failed: %v", err)
	}
	raw, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "reposts: 'Reposts'") {
		t.Fatal("gallery.html missing proper Reposts label")
	}
	if strings.Contains(content, "<script>alert(1)</script>") {
		t.Fatal("unescaped HTML tag leaked into gallery.html JSON payload")
	}
	if strings.Contains(content, "Rome trip & co") {
		t.Fatal("unescaped ampersand leaked into gallery.html JSON payload")
	}
}
