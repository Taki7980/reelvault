package importer

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/gallery"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/store"
)

// Result summarizes an archive import operation.
type Result struct {
	SourceKind  string `json:"source_kind"` // "meta_zip" or "instaloader"
	ArchiveDir  string `json:"archive_dir"`
	DBPath      string `json:"db_path"`
	GalleryPath string `json:"gallery_path,omitempty"`
	Imported    int    `json:"imported"`
	Skipped     int    `json:"skipped"`
	BytesCopied int64  `json:"bytes_copied"`
}

// Import imports either an official Meta Instagram ZIP export or an Instaloader folder
// into ReelVault's organized numbered layout, SQLite DB, FTS5 search index, and gallery.html.
func Import(ctx context.Context, srcPath, destRoot, archiveName string) (Result, error) {
	fi, err := os.Stat(srcPath)
	if err != nil {
		return Result{}, fmt.Errorf("stat import source: %w", err)
	}
	if archiveName == "" {
		base := filepath.Base(srcPath)
		archiveName = strings.TrimSuffix(base, filepath.Ext(base))
	}
	archiveDir := filepath.Join(destRoot, archiveName)
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return Result{}, err
	}
	dbPath := filepath.Join(destRoot, archiveName+".reelvault.sqlite3")
	st, err := store.Open(dbPath)
	if err != nil {
		return Result{}, err
	}
	defer st.Close()

	var res Result
	if !fi.IsDir() && strings.EqualFold(filepath.Ext(srcPath), ".zip") {
		res, err = importMetaZip(ctx, srcPath, archiveDir, st)
	} else if fi.IsDir() {
		res, err = importFolder(ctx, srcPath, archiveDir, st)
	} else {
		return Result{}, fmt.Errorf("unsupported import source %q (expected Meta .zip export or folder)", srcPath)
	}
	if err != nil {
		return res, err
	}
	res.ArchiveDir = archiveDir
	res.DBPath = dbPath
	stats, _ := layout.SummarizeFolder(archiveDir)
	_ = layout.WriteIndexMarkdown(archiveDir, archiveName, 0, stats, time.Now().UTC())
	if gp, gErr := gallery.GenerateStatic(archiveDir); gErr == nil {
		res.GalleryPath = gp
	}
	return res, nil
}

func importMetaZip(ctx context.Context, zipPath, archiveDir string, st *store.Store) (Result, error) {
	res := Result{SourceKind: "meta_zip"}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return res, fmt.Errorf("open meta export zip: %w", err)
	}
	defer zr.Close()

	var recs []store.MediaRecord
	for _, f := range zr.File {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if f.FileInfo().IsDir() {
			continue
		}
		slash := strings.ToLower(filepath.ToSlash(f.Name))
		if !layout.IsMediaFile(f.Name) {
			continue
		}
		sec := classifyMetaSection(slash)
		base := filepath.Base(f.Name)
		// Guard against zip-slip: always use filepath.Base inside our managed layout.
		sub := "photos"
		mtype := "image"
		if layout.IsVideoFile(base) {
			sub = "videos"
			mtype = "video"
		}
		dest := filepath.Join(layout.SectionFolder(archiveDir, sec, false), sub, base)
		if fi, err := os.Stat(dest); err == nil && fi.Size() > 0 {
			res.Skipped++
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return res, err
		}
		rc, err := f.Open()
		if err != nil {
			return res, err
		}
		written, sha, err := copyWithSHA(dest, rc)
		_ = rc.Close()
		if err != nil {
			return res, err
		}
		rel, _ := filepath.Rel(archiveDir, dest)
		id := strings.TrimSuffix(base, filepath.Ext(base))
		recs = append(recs, store.MediaRecord{
			Entry:      store.ArchiveKey(sec, id, id, false),
			Section:    sec,
			PostID:     id,
			MediaID:    id,
			RelPath:    filepath.ToSlash(rel),
			SHA256:     sha,
			SizeBytes:  written,
			MediaType:  mtype,
			TakenAt:    f.Modified.UTC().Unix(),
			ArchivedAt: time.Now().UTC().Unix(),
		})
		res.Imported++
		res.BytesCopied += written
	}
	if len(recs) > 0 {
		_ = st.RecordMediaBatch(ctx, recs)
	}
	return res, nil
}

func importFolder(ctx context.Context, srcDir, archiveDir string, st *store.Store) (Result, error) {
	res := Result{SourceKind: "instaloader"}
	var recs []store.MediaRecord
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := d.Name()
		if layout.IsTempFile(name) || !layout.IsMediaFile(name) {
			return nil
		}
		relSrc, _ := filepath.Rel(srcDir, path)
		sec := classifyMetaSection(strings.ToLower(filepath.ToSlash(relSrc)))
		sub := "photos"
		mtype := "image"
		if layout.IsVideoFile(name) {
			sub = "videos"
			mtype = "video"
		}
		dest := filepath.Join(layout.SectionFolder(archiveDir, sec, false), sub, name)
		if fi, err := os.Stat(dest); err == nil && fi.Size() > 0 {
			res.Skipped++
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		written, sha, err := copyWithSHA(dest, f)
		_ = f.Close()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(archiveDir, dest)
		id := strings.TrimSuffix(name, filepath.Ext(name))
		// Attempt to copy sibling caption .txt or .json if present (Instaloader convention).
		capPath := strings.TrimSuffix(path, filepath.Ext(path)) + ".txt"
		capText := ""
		if b, err := os.ReadFile(capPath); err == nil {
			capText = strings.TrimSpace(string(b))
		}
		if capText != "" {
			metaDir := filepath.Join(layout.SectionFolder(archiveDir, sec, false), "metadata")
			if os.MkdirAll(metaDir, 0o755) == nil {
				raw, _ := json.MarshalIndent(map[string]any{"caption": map[string]any{"text": capText}, "id": id}, "", "  ")
				_ = os.WriteFile(filepath.Join(metaDir, id+".json"), raw, 0o644)
			}
		}
		fi, _ := d.Info()
		takenUnix := time.Now().UTC().Unix()
		if fi != nil {
			takenUnix = fi.ModTime().UTC().Unix()
		}
		recs = append(recs, store.MediaRecord{
			Entry:      store.ArchiveKey(sec, id, id, false),
			Section:    sec,
			PostID:     id,
			MediaID:    id,
			RelPath:    filepath.ToSlash(rel),
			SHA256:     sha,
			SizeBytes:  written,
			MediaType:  mtype,
			TakenAt:    takenUnix,
			ArchivedAt: time.Now().UTC().Unix(),
		})
		res.Imported++
		res.BytesCopied += written
		return nil
	})
	if len(recs) > 0 {
		_ = st.RecordMediaBatch(ctx, recs)
	}
	return res, err
}

func classifyMetaSection(lowerSlash string) string {
	switch {
	case strings.Contains(lowerSlash, "stories"):
		return "stories"
	case strings.Contains(lowerSlash, "highlight"):
		return "highlights"
	case strings.Contains(lowerSlash, "reel") || strings.Contains(lowerSlash, "clip"):
		return "reels"
	case strings.Contains(lowerSlash, "igtv"):
		return "igtv"
	case strings.Contains(lowerSlash, "tagged"):
		return "tagged"
	case strings.Contains(lowerSlash, "saved"):
		return "saved"
	case strings.Contains(lowerSlash, "profile"):
		return "profile"
	default:
		return "posts"
	}
}

func copyWithSHA(dest string, r io.Reader) (int64, string, error) {
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	mw := io.MultiWriter(f, h)
	n, err := io.Copy(mw, r)
	cerr := f.Close()
	if err != nil || cerr != nil {
		_ = os.Remove(tmp)
		if err != nil {
			return 0, "", err
		}
		return 0, "", cerr
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
