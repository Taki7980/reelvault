package layout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMediaDestPath(t *testing.T) {
	ts := time.Date(2026, 4, 12, 9, 30, 15, 0, time.UTC)
	root := t.TempDir()

	tests := []struct {
		name       string
		section    string
		flat       bool
		slideIdx   int
		slideCount int
		ext        string
		isThumb    bool
		wantSuffix string
	}{
		{"single photo", "posts", false, 1, 1, ".jpg", false, filepath.Join("01_posts", "photos", "2026-04-12_09-30-15_111.jpg")},
		{"single video", "posts", false, 1, 1, ".mp4", false, filepath.Join("01_posts", "videos", "2026-04-12_09-30-15_111.mp4")},
		{"carousel slide", "posts", false, 2, 4, ".jpg", false, filepath.Join("01_posts", "carousels", "2026-04-12_09-30-15_111", "02.jpg")},
		{"reel uses mediaID", "reels", false, 1, 1, ".mp4", false, filepath.Join("02_reels", "videos", "2026-04-12_09-30-15_222.mp4")},
		{"story thumb", "stories", false, 1, 1, ".jpg", true, filepath.Join("03_stories", "thumbnails", "2026-04-12_09-30-15_222p.jpg")},
		{"flat layout", "posts", true, 1, 1, ".jpg", false, "2026-04-12_09-30-15_111.jpg"},
		{"repost video", "reposts", false, 1, 1, ".mp4", false, filepath.Join("08_reposts", "videos", "2026-04-12_09-30-15_111.mp4")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MediaDestPath(root, tc.section, tc.flat, ts, "111", "222", tc.slideIdx, tc.slideCount, tc.ext, tc.isThumb, "")
			if !strings.HasSuffix(got, tc.wantSuffix) {
				t.Fatalf("got %q, want suffix %q", got, tc.wantSuffix)
			}
		})
	}
}

func TestHighlightFolder(t *testing.T) {
	got := HighlightFolder("/tmp/archive", 1, "Summer: Trips / 2026!", "17890", false)
	if !strings.Contains(got, filepath.Join("04_highlights", "01_Summer_Trips_2026!_17890")) {
		t.Fatalf("unexpected highlight folder: %q", got)
	}
}

func TestAuditCleanTempAndSummarize(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "01_posts", "photos", "2026-01-01_00-00-00_1001.jpg"), "jpegbytes")
	mustWrite(t, filepath.Join(dir, "01_posts", "photos", "2026-01-01_00-00-00_1002.jpg"), "")
	mustWrite(t, filepath.Join(dir, "01_posts", "videos", "2026-01-01_00-00-00_1003.mp4.part"), "partial")
	mustWrite(t, filepath.Join(dir, "01_posts", "metadata", "2026-01-01_00-00-00_1001.json"), `{"ok":true}`)
	mustWrite(t, filepath.Join(dir, "01_posts", "metadata", "bad.json"), `{not-json`)

	rep, err := AuditFolder(dir, false)
	if err != nil {
		t.Fatalf("audit failed: %v", err)
	}
	if rep.Healthy() {
		t.Fatal("expected unhealthy report before cleaning")
	}
	if len(rep.ZeroByteFiles) != 1 || len(rep.TempFiles) != 1 || len(rep.CorruptJSON) != 1 {
		t.Fatalf("unexpected audit counts: zero=%d temp=%d bad=%d", len(rep.ZeroByteFiles), len(rep.TempFiles), len(rep.CorruptJSON))
	}

	rep2, err := AuditFolder(dir, true)
	if err != nil {
		t.Fatalf("audit clean failed: %v", err)
	}
	if rep2.CleanedFiles != 1 {
		t.Fatalf("expected 1 cleaned temp file, got %d", rep2.CleanedFiles)
	}

	stats, err := SummarizeFolder(dir)
	if err != nil {
		t.Fatalf("summarize failed: %v", err)
	}
	if stats.TotalMedia != 2 {
		t.Fatalf("expected 2 media files (excluding metadata/temp), got %d", stats.TotalMedia)
	}

	if err := WriteIndexMarkdown(dir, "demo_user", 42, stats, time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("write index failed: %v", err)
	}
	idx, err := os.ReadFile(filepath.Join(dir, "INDEX.md"))
	if err != nil {
		t.Fatalf("read index failed: %v", err)
	}
	if !strings.Contains(string(idx), "# Instagram Archive: demo_user") || !strings.Contains(string(idx), "`01_posts/`") {
		t.Fatalf("unexpected INDEX.md:\n%s", string(idx))
	}
}

func TestCollectValidMediaIDsAndOrganize(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "2026-02-01_10-00-00_55555.jpg"), "ok")
	mustWrite(t, filepath.Join(dir, "2026-02-01_10-00-00_66666.mp4.part"), "keep")

	moved, err := OrganizeFlatFiles(dir, "posts")
	if err != nil {
		t.Fatalf("organize failed: %v", err)
	}
	if moved != 1 {
		t.Fatalf("expected 1 moved file, got %d", moved)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-02-01_10-00-00_66666.mp4.part")); err != nil {
		t.Fatal("expected .part file to remain untouched")
	}

	ids, err := CollectValidMediaIDs(filepath.Join(dir, "01_posts"))
	if err != nil {
		t.Fatalf("collect ids failed: %v", err)
	}
	if !ids["55555"] {
		t.Fatalf("expected media ID 55555 in %v", ids)
	}
}

func TestFindArchiveFolders(t *testing.T) {
	root := t.TempDir()
	arch := filepath.Join(root, "creator")
	mustWrite(t, filepath.Join(arch, "INDEX.md"), "# Instagram Archive: creator\n")
	mustWrite(t, filepath.Join(root, "other", "notes.txt"), "hi")

	found, err := FindArchiveFolders(root)
	if err != nil {
		t.Fatalf("find archives failed: %v", err)
	}
	if len(found) != 1 || found[0] != arch {
		t.Fatalf("expected [%s], got %v", arch, found)
	}
}

func TestCleanLayoutAndCatalogJSON(t *testing.T) {
	ts := time.Date(2026, 4, 12, 9, 30, 15, 0, time.UTC)
	root := t.TempDir()

	pPhoto := MediaDestPathWithLayout(root, "posts", LayoutClean, ts, "111", "111", 1, 1, ".jpg", false, "")
	if !strings.HasSuffix(pPhoto, filepath.Join("posts", "2026-04-12_09-30-15_111.jpg")) {
		t.Fatalf("unexpected clean photo path: %q", pPhoto)
	}
	pCarousel := MediaDestPathWithLayout(root, "posts", LayoutClean, ts, "222", "222", 2, 3, ".jpg", false, "")
	if !strings.HasSuffix(pCarousel, filepath.Join("posts", "2026-04-12_09-30-15_222", "02.jpg")) {
		t.Fatalf("unexpected clean carousel path: %q", pCarousel)
	}
	pThumb := MediaDestPathWithLayout(root, "reels", LayoutClean, ts, "333", "333", 1, 1, ".jpg", true, "")
	if !strings.HasSuffix(pThumb, filepath.Join(".meta", "thumbnails", "reels", "2026-04-12_09-30-15_333p.jpg")) {
		t.Fatalf("unexpected clean thumb path: %q", pThumb)
	}
	pMeta := MetadataPathWithLayout(root, "posts", LayoutClean, ts, "111", "")
	if !strings.HasSuffix(pMeta, filepath.Join(".meta", "metadata", "posts", "2026-04-12_09-30-15_111.json")) {
		t.Fatalf("unexpected clean metadata path: %q", pMeta)
	}

	mustWrite(t, pPhoto, "img")
	mustWrite(t, pThumb, "thumb")
	catPath, err := WriteCatalogJSON(root, Catalog{
		GeneratedAt: ts.Format(time.RFC3339),
		Profile:     ProfileSummary{Username: "creator", Layout: LayoutClean},
		Items: []CatalogEntry{{
			Section: "posts",
			PostID:  "111",
			Type:    "photo",
			Files:   []string{"posts/2026-04-12_09-30-15_111.jpg"},
		}},
	})
	if err != nil {
		t.Fatalf("WriteCatalogJSON failed: %v", err)
	}
	if _, err := os.Stat(catPath); err != nil {
		t.Fatalf("catalog.json missing: %v", err)
	}
	stats, err := SummarizeFolder(root)
	if err != nil {
		t.Fatalf("SummarizeFolder failed: %v", err)
	}
	if stats.TotalPhotos != 1 || stats.TotalMedia != 1 {
		t.Fatalf("expected 1 photo (excluding .meta thumb), got photos=%d media=%d", stats.TotalPhotos, stats.TotalMedia)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
