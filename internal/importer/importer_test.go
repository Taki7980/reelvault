package importer

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestImportMetaZipAndZipSlipSafe(t *testing.T) {
	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "meta_export.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("media/posts/202601/../../evil_escape.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("jpegbytes"))
	w2, err := zw.Create("media/reels/202601/clip01.mp4")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w2.Write([]byte("mp4bytes"))
	w3, err := zw.Create("media/reposts/202601/repost01.mp4")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w3.Write([]byte("repostbytes"))
	_ = zw.Close()
	_ = f.Close()

	destRoot := filepath.Join(tmp, "archives")
	res, err := Import(context.Background(), zipPath, destRoot, "demo_meta")
	if err != nil {
		t.Fatalf("Import meta zip failed: %v", err)
	}
	if res.SourceKind != "meta_zip" || res.Imported != 3 {
		t.Fatalf("unexpected import result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(tmp, "evil_escape.jpg")); !os.IsNotExist(err) {
		t.Fatalf("zip-slip escape file should not exist outside archive dir")
	}
	for _, sec := range []string{"posts", "reels", "reposts"} {
		entries, err := os.ReadDir(filepath.Join(res.ArchiveDir, sec))
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected 1 file in clean section %q, got entries=%v err=%v", sec, entries, err)
		}
	}
	if _, err := os.Stat(filepath.Join(res.ArchiveDir, "01_posts")); !os.IsNotExist(err) {
		t.Fatalf("did not expect old numbered folder 01_posts")
	}
	if _, err := os.Stat(res.GalleryPath); err != nil {
		t.Fatalf("expected gallery.html at %s: %v", res.GalleryPath, err)
	}
}

func TestImportInstaloaderFolder(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "instaloader_src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "2026-01-01_12-00-00_UTC.jpg"), []byte("imgbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "2026-01-01_12-00-00_UTC.txt"), []byte("Caption from instaloader"), 0o644); err != nil {
		t.Fatal(err)
	}
	destRoot := filepath.Join(tmp, "archives")
	res, err := Import(context.Background(), src, destRoot, "demo_insta")
	if err != nil {
		t.Fatalf("Import instaloader failed: %v", err)
	}
	if res.SourceKind != "instaloader" || res.Imported != 1 {
		t.Fatalf("unexpected import result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(res.ArchiveDir, "posts", "2026-01-01_12-00-00_UTC.jpg")); err != nil {
		t.Fatalf("expected imported file in clean posts/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.ArchiveDir, ".meta", "metadata", "posts", "2026-01-01_12-00-00_UTC.json")); err != nil {
		t.Fatalf("expected metadata JSON in .meta/metadata/posts/: %v", err)
	}

	// Re-importing the exact same file should skip it.
	res2, err := Import(context.Background(), src, destRoot, "demo_insta")
	if err != nil {
		t.Fatalf("second Import failed: %v", err)
	}
	if res2.Imported != 0 || res2.Skipped != 1 {
		t.Fatalf("expected exact duplicate skipped on re-import, got %+v", res2)
	}

	// Importing a DIFFERENT file with the same name must not overwrite the existing one.
	srcDiff := filepath.Join(tmp, "instaloader_diff")
	if err := os.MkdirAll(srcDiff, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDiff, "2026-01-01_12-00-00_UTC.jpg"), []byte("different-image-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	res3, err := Import(context.Background(), srcDiff, destRoot, "demo_insta")
	if err != nil {
		t.Fatalf("collision Import failed: %v", err)
	}
	if res3.Imported != 1 || res3.Skipped != 0 {
		t.Fatalf("expected colliding different file imported alongside existing, got %+v", res3)
	}
	orig, err := os.ReadFile(filepath.Join(res.ArchiveDir, "posts", "2026-01-01_12-00-00_UTC.jpg"))
	if err != nil || string(orig) != "imgbytes" {
		t.Fatalf("existing file was overwritten: %q err=%v", string(orig), err)
	}
	alt, err := os.ReadFile(filepath.Join(res.ArchiveDir, "posts", "2026-01-01_12-00-00_UTC_2.jpg"))
	if err != nil || string(alt) != "different-image-bytes" {
		t.Fatalf("expected colliding file saved as _2 sibling: %q err=%v", string(alt), err)
	}
}
