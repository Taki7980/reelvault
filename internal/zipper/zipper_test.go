package zipper

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateArchiveMethodsAndSkipping(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "posts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "posts", "photo.jpg"), []byte("fake-jpeg-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "meta.json"), []byte(strings.Repeat(`{"k":"v"}`, 50)), 0o644); err != nil {
		t.Fatal(err)
	}
	// Temp files that must be skipped.
	for _, name := range []string{"a.part", "b.temp", "c.ytdl", "d.tmp"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("skip-me"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dest := filepath.Join(t.TempDir(), "archive.zip")
	var ticks []Progress
	prog, err := CreateArchive(context.Background(), src, dest, func(p Progress) {
		ticks = append(ticks, p)
	})
	if err != nil {
		t.Fatalf("CreateArchive failed: %v", err)
	}
	if prog.TotalFiles != 2 || prog.DoneFiles != 2 {
		t.Fatalf("expected 2 files archived, got %+v", prog)
	}
	if prog.DoneBytes != prog.TotalBytes || prog.TotalBytes == 0 {
		t.Fatalf("expected DoneBytes == TotalBytes > 0, got %+v", prog)
	}
	if len(ticks) == 0 || ticks[len(ticks)-1].DoneFiles != 2 {
		t.Fatalf("expected final progress tick, got %+v", ticks)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Errorf("expected .part file to be removed after rename")
	}

	zr, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()

	methods := make(map[string]uint16)
	for _, f := range zr.File {
		methods[f.Name] = f.Method
	}
	if len(methods) != 2 {
		t.Fatalf("expected 2 entries in zip, got %v", methods)
	}
	if methods["posts/photo.jpg"] != zip.Store {
		t.Errorf("expected photo.jpg to use zip.Store, got %d", methods["posts/photo.jpg"])
	}
	if methods["meta.json"] != zip.Deflate {
		t.Errorf("expected meta.json to use zip.Deflate, got %d", methods["meta.json"])
	}
}

func TestCreateArchiveCancelPreservesPreviousZip(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.jpg"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "existing.zip")
	if err := os.WriteFile(dest, []byte("clean-previous-zip"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := CreateArchive(ctx, src, dest, nil)
	if err == nil {
		t.Fatal("expected error on cancelled context")
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "clean-previous-zip" {
		t.Fatalf("previous zip was modified or lost: %q (%v)", string(got), err)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Errorf("expected incomplete .part file to be cleaned up")
	}
}

func TestFormatRemaining(t *testing.T) {
	if got := FormatRemaining(58, 100); got != "We have 42% of 100% remaining" {
		t.Errorf("got %q", got)
	}
	if got := FormatRemaining(0, 0); got != "We have 0% of 100% remaining" {
		t.Errorf("got %q", got)
	}
	if got := FormatRemaining(100, 100); got != "We have 0% of 100% remaining" {
		t.Errorf("got %q", got)
	}
}
