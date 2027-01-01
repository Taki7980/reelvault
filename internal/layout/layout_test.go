package layout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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
	if !strings.HasSuffix(pCarousel, filepath.Join("posts", "2026-04-12_09-30-15_222_02.jpg")) {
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

func TestCleanLayoutPutsEveryFileDirectlyInItsSectionFolder(t *testing.T) {
	ts := time.Date(2026, 4, 12, 9, 30, 15, 0, time.UTC)
	tests := []struct {
		name string
		p    Placement
		want string
	}{
		{"carousel slide", Placement{Section: "posts", PostID: "1", MediaID: "9", SlideIndex: 3, SlideCount: 10}, "posts/2026-04-12_09-30-15_1_03.jpg"},
		{"trial reel", Placement{Section: "reels", PostID: "1", MediaID: "1", Ext: "mp4", Mark: "trial"}, "reels/2026-04-12_09-30-15_1_trial.mp4"},
		{"repost slide", Placement{Section: "reposts", PostID: "1", SlideIndex: 1, SlideCount: 2, Mark: "from-nasa.gov"}, "reposts/2026-04-12_09-30-15_1_01_from-nasa.gov.jpg"},
		{"highlight", Placement{Section: "highlights", PostID: "1", MediaID: "1", Mark: "Rome / 2026 \u2764", HighlightDir: "ignored"}, "highlights/2026-04-12_09-30-15_1_Rome_2026_\u2764.jpg"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.p.Mode, tc.p.TakenAt = LayoutClean, ts
			if got := filepath.ToSlash(MediaPath("root", tc.p)); got != "root/"+tc.want {
				t.Fatalf("got %q, want %q", got, "root/"+tc.want)
			}
		})
	}
}

func TestLongMarksAreCutBetweenCharacters(t *testing.T) {
	got := filepath.Base(MediaPath("root", Placement{Section: "highlights", Mode: LayoutClean, PostID: "1", Mark: "a" + strings.Repeat("\u2764", 40)}))
	if !utf8.ValidString(got) {
		t.Fatalf("file name is not valid UTF-8: %q", got)
	}
}

func TestParseItemName(t *testing.T) {
	const pre = "2026-04-12_09-30-15_"
	tests := map[string]ItemName{
		pre + "123.jpg":                     {ID: "123"},
		pre + "123p.jpg":                    {ID: "123", Thumb: true},
		pre + "123_02.jpg":                  {ID: "123", Slide: "02"},
		pre + "123_02p.jpg":                 {ID: "123", Slide: "02", Thumb: true},
		pre + "123_trial.mp4":               {ID: "123", Mark: "trial"},
		pre + "123_02_from-nasa.gov.mp4":    {ID: "123", Slide: "02", Mark: "from-nasa.gov"},
		pre + "123_2024_trip.mp4":           {ID: "123", Mark: "2024_trip"},
		pre + "123_18th_birthday.mp4":       {ID: "123", Mark: "18th_birthday"},
		"0000-00-00_00-00-00_123_trial.mp4": {Date: "0000-00-00_00-00-00", ID: "123", Mark: "trial"},
	}
	for name, want := range tests {
		if want.Date == "" {
			want.Date = "2026-04-12_09-30-15"
		}
		got, ok := ParseItemName(name)
		if !ok || got != want {
			t.Errorf("ParseItemName(%q) = %+v, %v; want %+v", name, got, ok, want)
		}
	}
	if _, ok := ParseItemName("holiday.jpg"); ok {
		t.Error("a file ReelVault did not name must not parse")
	}
}

func TestFlattenCleanLayoutUpgradesOldArchive(t *testing.T) {
	dir := t.TempDir()
	const day = "2026-04-12_09-30-15_"
	mustWrite(t, filepath.Join(dir, "posts", day+"222", "01.jpg"), "slide1")
	mustWrite(t, filepath.Join(dir, "posts", day+"222", "02.mp4"), "slide2")
	mustWrite(t, filepath.Join(dir, "highlights", "01_Rome", day+"333.mp4"), "clip")
	mustWrite(t, filepath.Join(dir, "highlights", "01_Rome", "title.txt"), "Rome")
	mustWrite(t, filepath.Join(dir, "highlights", "01_Rome", "cover.jpg"), "cover")
	mustWrite(t, filepath.Join(dir, "posts", "my own folder", "note.txt"), "mine")
	// A newer copy already sits at the new location and must survive untouched.
	mustWrite(t, filepath.Join(dir, "posts", day+"444", "01.jpg"), "old")
	mustWrite(t, filepath.Join(dir, "posts", day+"444_01.jpg"), "new")

	moved, err := FlattenCleanLayout(dir)
	if err != nil {
		t.Fatalf("flatten: %v", err)
	}
	if got := moved["posts/"+day+"222/01.jpg"]; got != "posts/"+day+"222_01.jpg" {
		t.Errorf("moved map has %q for slide 1", got)
	}
	for rel, want := range map[string]string{
		"posts/" + day + "222_01.jpg":             "slide1",
		"posts/" + day + "222_02.mp4":             "slide2",
		"highlights/" + day + "333_Rome.mp4":      "clip",
		"posts/my own folder/note.txt":            "mine",
		"posts/" + day + "444_01.jpg":             "new",
		"posts/" + day + "444/01.jpg":             "old",
		".meta/thumbnails/highlights/01_Rome.jpg": "cover",
	} {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", rel, b, err, want)
		}
	}
	for _, gone := range []string{"posts/" + day + "222", "highlights/01_Rome"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(gone))); !os.IsNotExist(err) {
			t.Errorf("empty folder %s should be gone (err=%v)", gone, err)
		}
	}
	again, err := FlattenCleanLayout(dir)
	if err != nil || len(again) != 0 {
		t.Errorf("second run moved %v, err %v; want nothing", again, err)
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
