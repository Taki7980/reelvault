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
	_ = zw.Close()
	_ = f.Close()

	destRoot := filepath.Join(tmp, "archives")
	res, err := Import(context.Background(), zipPath, destRoot, "demo_meta")
	if err != nil {
		t.Fatalf("Import meta zip failed: %v", err)
	}
	if res.SourceKind != "meta_zip" || res.Imported != 2 {
		t.Fatalf("unexpected import result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(tmp, "evil_escape.jpg")); !os.IsNotExist(err) {
		t.Fatalf("zip-slip escape file should not exist outside archive dir")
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
}
