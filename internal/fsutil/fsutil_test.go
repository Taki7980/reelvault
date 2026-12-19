package fsutil

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestListDrives(t *testing.T) {
	drives := ListDrives()
	if len(drives) == 0 {
		t.Fatal("ListDrives returned no drives")
	}
	if drives[0].Root == "" {
		t.Fatal("first drive has empty Root")
	}
}

func TestListDirAndCreateFolder(t *testing.T) {
	root := t.TempDir()
	sub, err := CreateFolder(root, "beta")
	if err != nil {
		t.Fatalf("CreateFolder(beta) error: %v", err)
	}
	if filepath.Base(sub) != "beta" {
		t.Fatalf("unexpected created path: %s", sub)
	}
	if _, err := CreateFolder(root, "Alpha"); err != nil {
		t.Fatalf("CreateFolder(Alpha) error: %v", err)
	}
	if _, err := CreateFolder(root, "../escape"); err == nil {
		t.Fatal("expected error for traversal folder name")
	}
	if _, err := CreateFolder(root, "bad:name"); err == nil {
		t.Fatal("expected error for invalid char folder name")
	}

	if err := os.WriteFile(filepath.Join(root, "a.json"), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write a.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatalf("write b.txt: %v", err)
	}

	entries, err := ListDir(root, true, ".json")
	if err != nil {
		t.Fatalf("ListDir error: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3 (Alpha, beta, a.json)", len(entries))
	}
	if entries[0].Name != "Alpha" || !entries[0].IsDir {
		t.Fatalf("entries[0] = %+v, want dir Alpha", entries[0])
	}
	if entries[1].Name != "beta" || !entries[1].IsDir {
		t.Fatalf("entries[1] = %+v, want dir beta", entries[1])
	}
	if entries[2].Name != "a.json" || entries[2].IsDir {
		t.Fatalf("entries[2] = %+v, want file a.json", entries[2])
	}
}

func TestValidateAndEnsureWritable(t *testing.T) {
	root := t.TempDir()
	if err := ValidateDestination(""); err == nil {
		t.Fatal("expected error for empty destination")
	}
	if err := ValidateDestination(`C:\bad*path`); err == nil {
		t.Fatal("expected error for invalid char in destination")
	}
	f := filepath.Join(root, "file.txt")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := ValidateDestination(f); err == nil {
		t.Fatal("expected error when destination is existing file")
	}
	targetDir := filepath.Join(root, "nested", "out")
	if err := EnsureWritable(targetDir); err != nil {
		t.Fatalf("EnsureWritable error: %v", err)
	}
}

func TestAtomicWriteFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "data.txt")
	if err := AtomicWriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile error: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile error: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("got %q, want hello", string(got))
	}
}

func TestHelpers(t *testing.T) {
	if got := SanitizeFilename("CON.txt", 32); got != "_CON.txt" {
		t.Fatalf("SanitizeFilename reserved = %q, want _CON.txt", got)
	}
	if got := SanitizeFilename("a:b*c?.mp4", 32); got != "a_b_c_.mp4" {
		t.Fatalf("SanitizeFilename chars = %q, want a_b_c_.mp4", got)
	}
	if got := FormatBytes(1536); got != "1.5 KiB" {
		t.Fatalf("FormatBytes(1536) = %q, want 1.5 KiB", got)
	}
	if got := FormatDuration(65 * time.Second); got != "1m05s" {
		t.Fatalf("FormatDuration(65s) = %q, want 1m05s", got)
	}
	if got := MiddleEllipsis("abcdefghij", 7); got != "ab...ij" {
		t.Fatalf("MiddleEllipsis = %q, want ab...ij", got)
	}
	if got := StripSurroundingQuotes(` "C:\My Folder" `); got != `C:\My Folder` {
		t.Fatalf("StripSurroundingQuotes = %q, want C:\\My Folder", got)
	}
}
