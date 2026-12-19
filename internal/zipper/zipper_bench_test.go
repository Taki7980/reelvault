package zipper

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkCreateArchiveMedia(b *testing.B) {
	srcDir := b.TempDir()
	// 40 x 1 MiB incompressible-ish synthetic media files (~40 MiB total)
	chunk := bytes.Repeat([]byte("0123456789abcdef"), 64*1024) // 1 MiB
	const fileCount = 40
	for i := 0; i < fileCount; i++ {
		name := fmt.Sprintf("clip_%02d.mp4", i)
		if err := os.WriteFile(filepath.Join(srcDir, name), chunk, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	destDir := b.TempDir()
	destZip := filepath.Join(destDir, "archive.zip")
	totalBytes := int64(fileCount * len(chunk))

	b.SetBytes(totalBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := CreateArchive(context.Background(), srcDir, destZip, nil); err != nil {
			b.Fatal(err)
		}
	}
}
