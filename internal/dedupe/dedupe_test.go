package dedupe

import (
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func writeTestJPEG(t *testing.T, path string, w, h, quality int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{
				R: uint8((x * 255) / max(w, 1)),
				G: uint8((y * 255) / max(h, 1)),
				B: uint8(((x + y) * 127) / max(w+h, 1)),
				A: 255,
			})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
}

func TestScanExactAndPerceptualAndApplyHardlink(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "orig.jpg")
	exact := filepath.Join(dir, "exact.jpg")
	near := filepath.Join(dir, "near.jpg")

	writeTestJPEG(t, orig, 160, 160, 95)
	b, err := os.ReadFile(orig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exact, b, 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestJPEG(t, near, 160, 160, 55)

	rep, err := Scan(context.Background(), dir, Options{MaxDistance: 6, Apply: false})
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if rep.ScannedFiles != 3 {
		t.Fatalf("expected 3 scanned files, got %d", rep.ScannedFiles)
	}
	if rep.TotalDupes < 1 {
		t.Fatalf("expected at least 1 duplicate detected, got %+v", rep)
	}

	applied, err := Scan(context.Background(), dir, Options{MaxDistance: 6, Apply: true})
	if err != nil {
		t.Fatalf("Apply scan failed: %v", err)
	}
	if applied.Applied < 1 {
		t.Fatalf("expected applied >= 1, got %+v", applied)
	}
	// Both files should still be readable after hardlinking.
	if _, err := os.Stat(orig); err != nil {
		t.Fatalf("orig missing: %v", err)
	}
	if _, err := os.Stat(exact); err != nil {
		t.Fatalf("exact missing: %v", err)
	}
}

func TestHardlinkOrCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	dst := filepath.Join(dir, "sub", "b.bin")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := HardlinkOrCopy(src, dst); err != nil {
		t.Fatalf("HardlinkOrCopy failed: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "payload" {
		t.Fatalf("unexpected dst content: %q err=%v", string(got), err)
	}
}
