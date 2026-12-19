package zipper

import (
	"archive/zip"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	copyBufSize      = 256 * 1024
	zipWriteBufSize  = 512 * 1024
	progressInterval = 75 * time.Millisecond
)

var bufPool = sync.Pool{
	New: func() any {
		b := make([]byte, copyBufSize)
		return &b
	},
}

var zipWriterBufPool = sync.Pool{
	New: func() any {
		return bufio.NewWriterSize(nil, zipWriteBufSize)
	},
}

var storeExtensions = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".webp": true,
	".gif":  true,
	".mp4":  true,
	".m4a":  true,
	".webm": true,
	".zip":  true,
	".gz":   true,
	".xz":   true,
}

var skipSuffixes = []string{".part", ".temp", ".ytdl", ".tmp"}

// Progress reports streaming archive progress.
type Progress struct {
	DoneBytes   int64
	TotalBytes  int64
	DoneFiles   int
	TotalFiles  int
	CurrentFile string
}

// ProgressFunc receives periodic progress updates during archiving.
type ProgressFunc func(Progress)

type fileEntry struct {
	absPath string
	relPath string
	info    fs.FileInfo
}

// CreateArchive creates a Zip64 archive at destZip from srcDir atomically via destZip+".part".
func CreateArchive(ctx context.Context, srcDir, destZip string, onProgress ProgressFunc) (Progress, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Progress{}, err
	}
	if strings.TrimSpace(srcDir) == "" || strings.TrimSpace(destZip) == "" {
		return Progress{}, errors.New("zipper: srcDir and destZip are required")
	}

	var entries []fileEntry
	var totalBytes int64

	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if hasSkipSuffix(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		entries = append(entries, fileEntry{
			absPath: path,
			relPath: filepath.ToSlash(rel),
			info:    info,
		})
		totalBytes += info.Size()
		return nil
	})
	if err != nil {
		return Progress{}, fmt.Errorf("zipper: scan %q: %w", srcDir, err)
	}

	if dir := filepath.Dir(destZip); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Progress{}, fmt.Errorf("zipper: mkdir %q: %w", dir, err)
		}
	}

	partPath := destZip + ".part"
	outFile, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return Progress{}, fmt.Errorf("zipper: create %q: %w", partPath, err)
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = outFile.Close()
			_ = os.Remove(partPath)
		}
	}()

	bw := zipWriterBufPool.Get().(*bufio.Writer)
	bw.Reset(outFile)
	defer func() {
		bw.Reset(nil)
		zipWriterBufPool.Put(bw)
	}()

	zw := zip.NewWriter(bw)
	prog := Progress{
		TotalBytes: totalBytes,
		TotalFiles: len(entries),
	}

	lastEmit := time.Time{}
	emit := func(force bool) {
		if onProgress == nil {
			return
		}
		now := time.Now()
		if force || lastEmit.IsZero() || now.Sub(lastEmit) >= progressInterval {
			lastEmit = now
			onProgress(prog)
		}
	}

	bufPtr := bufPool.Get().(*[]byte)
	defer bufPool.Put(bufPtr)
	buf := *bufPtr

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			_ = zw.Close()
			return prog, err
		}
		prog.CurrentFile = entry.relPath
		emit(false)

		hdr, err := zip.FileInfoHeader(entry.info)
		if err != nil {
			_ = zw.Close()
			return prog, fmt.Errorf("zipper: header %q: %w", entry.relPath, err)
		}
		hdr.Name = entry.relPath
		if storeExtensions[strings.ToLower(filepath.Ext(entry.relPath))] {
			hdr.Method = zip.Store
		} else {
			hdr.Method = zip.Deflate
		}

		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return prog, fmt.Errorf("zipper: create entry %q: %w", entry.relPath, err)
		}

		if err := copyWithContext(ctx, w, entry.absPath, buf, func(n int64) {
			prog.DoneBytes += n
			emit(false)
		}); err != nil {
			_ = zw.Close()
			return prog, err
		}
		prog.DoneFiles++
		emit(false)
	}

	if err := zw.Close(); err != nil {
		return prog, fmt.Errorf("zipper: close zip writer: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return prog, fmt.Errorf("zipper: flush zip buffer: %w", err)
	}
	if err := outFile.Close(); err != nil {
		return prog, fmt.Errorf("zipper: close part file: %w", err)
	}
	if err := os.Rename(partPath, destZip); err != nil {
		return prog, fmt.Errorf("zipper: rename %q -> %q: %w", partPath, destZip, err)
	}
	cleanup = false

	emit(true)
	return prog, nil
}

func copyWithContext(ctx context.Context, dst io.Writer, srcPath string, buf []byte, onChunk func(int64)) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("zipper: open %q: %w", srcPath, err)
	}
	defer f.Close()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			written, writeErr := dst.Write(buf[:n])
			if writeErr != nil {
				return fmt.Errorf("zipper: write %q: %w", srcPath, writeErr)
			}
			if written != n {
				return io.ErrShortWrite
			}
			onChunk(int64(written))
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return fmt.Errorf("zipper: read %q: %w", srcPath, readErr)
		}
	}
}

func hasSkipSuffix(name string) bool {
	lower := strings.ToLower(name)
	for _, suf := range skipSuffixes {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

// FormatRemaining formats the remaining percentage as e.g. "We have 42% of 100% remaining".
func FormatRemaining(done, total int64) string {
	if total <= 0 {
		return "We have 0% of 100% remaining"
	}
	if done < 0 {
		done = 0
	}
	if done > total {
		done = total
	}
	remaining := float64(total-done) / float64(total) * 100.0
	pct := int(math.Round(remaining))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf("We have %d%% of 100%% remaining", pct)
}
