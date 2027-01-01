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
// into ReelVault's clean layout, SQLite DB, FTS5 search index, and gallery.html.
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
		mtype := "image"
		if layout.IsVideoFile(base) {
			mtype = "video"
		}
		takenAt, id, slideIdx, slideCount, mark := derivePlacementFields(base, f.Modified)
		ext := filepath.Ext(base)
		dest := layout.MediaPath(archiveDir, layout.Placement{
			Section:    sec,
			Mode:       layout.LayoutClean,
			TakenAt:    takenAt,
			PostID:     id,
			MediaID:    id,
			SlideIndex: slideIdx,
			SlideCount: slideCount,
			Ext:        ext,
			Mark:       mark,
		})
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return res, err
		}
		rc, err := f.Open()
		if err != nil {
			return res, err
		}
		finalDest, written, sha, skipped, err := writeWithoutOverwrite(dest, rc)
		_ = rc.Close()
		if err != nil {
			return res, err
		}
		if skipped {
			res.Skipped++
			continue
		}
		rel, _ := filepath.Rel(archiveDir, finalDest)
		finalID := strings.TrimSuffix(filepath.Base(finalDest), filepath.Ext(finalDest))
		recs = append(recs, store.MediaRecord{
			Entry:      store.ArchiveKey(sec, finalID, finalID, false),
			Section:    sec,
			PostID:     finalID,
			MediaID:    finalID,
			RelPath:    filepath.ToSlash(rel),
			SHA256:     sha,
			SizeBytes:  written,
			MediaType:  mtype,
			TakenAt:    takenAt.UTC().Unix(),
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
		mtype := "image"
		if layout.IsVideoFile(name) {
			mtype = "video"
		}
		fi, _ := d.Info()
		fallbackTime := time.Now().UTC()
		if fi != nil {
			fallbackTime = fi.ModTime().UTC()
		}
		takenAt, id, slideIdx, slideCount, mark := derivePlacementFields(name, fallbackTime)
		dest := layout.MediaPath(archiveDir, layout.Placement{
			Section:    sec,
			Mode:       layout.LayoutClean,
			TakenAt:    takenAt,
			PostID:     id,
			MediaID:    id,
			SlideIndex: slideIdx,
			SlideCount: slideCount,
			Ext:        filepath.Ext(name),
			Mark:       mark,
		})
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		finalDest, written, sha, skipped, err := writeWithoutOverwrite(dest, f)
		_ = f.Close()
		if err != nil {
			return err
		}
		if skipped {
			res.Skipped++
			return nil
		}
		rel, _ := filepath.Rel(archiveDir, finalDest)
		finalStem := strings.TrimSuffix(filepath.Base(finalDest), filepath.Ext(finalDest))
		// Attempt to copy sibling caption .txt if present (Instaloader convention).
		capPath := strings.TrimSuffix(path, filepath.Ext(path)) + ".txt"
		capText := ""
		if b, err := os.ReadFile(capPath); err == nil {
			capText = strings.TrimSpace(string(b))
		}
		if capText != "" {
			metaPath := layout.MetadataPathWithLayout(archiveDir, sec, layout.LayoutClean, takenAt, id, "")
			if finalDest != dest {
				metaPath = filepath.Join(filepath.Dir(metaPath), finalStem+".json")
			}
			if _, statErr := os.Stat(metaPath); os.IsNotExist(statErr) {
				if os.MkdirAll(filepath.Dir(metaPath), 0o755) == nil {
					raw, _ := json.MarshalIndent(map[string]any{"caption": map[string]any{"text": capText}, "id": finalStem}, "", "  ")
					_ = os.WriteFile(metaPath, raw, 0o644)
				}
			}
		}
		recs = append(recs, store.MediaRecord{
			Entry:      store.ArchiveKey(sec, finalStem, finalStem, false),
			Section:    sec,
			PostID:     finalStem,
			MediaID:    finalStem,
			RelPath:    filepath.ToSlash(rel),
			SHA256:     sha,
			SizeBytes:  written,
			MediaType:  mtype,
			TakenAt:    takenAt.UTC().Unix(),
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
	case strings.Contains(lowerSlash, "repost"):
		return "reposts"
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

func derivePlacementFields(base string, fallbackTime time.Time) (takenAt time.Time, id string, slideIdx, slideCount int, mark string) {
	takenAt = fallbackTime.UTC()
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if in, ok := layout.ParseItemName(base); ok {
		if ts, err := time.Parse("2006-01-02_15-04-05", in.Date); err == nil {
			takenAt = ts.UTC()
		}
		id = in.ID
		if in.Slide != "" {
			if n := atoiSimple(in.Slide); n > 0 {
				slideIdx = n
				slideCount = 2
			}
		}
		mark = in.Mark
		return takenAt, id, slideIdx, slideCount, mark
	}
	// Instaloader convention: 2026-01-01_12-00-00_UTC.jpg
	if len(stem) > 20 && stem[4] == '-' && stem[7] == '-' && stem[10] == '_' && stem[13] == '-' && stem[16] == '-' && stem[19] == '_' {
		if ts, err := time.Parse("2006-01-02_15-04-05", stem[:19]); err == nil {
			return ts.UTC(), stem[20:], 0, 0, ""
		}
	}
	return takenAt, stem, 0, 0, ""
}

func atoiSimple(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeWithoutOverwrite streams r into a temp file, skips exact SHA-256 matches,
// and picks a suffixed sibling name rather than overwriting a different existing file.
func writeWithoutOverwrite(dest string, r io.Reader) (finalDest string, written int64, sha string, skipped bool, err error) {
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".rv-import-*.part")
	if err != nil {
		return "", 0, "", false, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, h), r)
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil {
		if copyErr != nil {
			return "", 0, "", false, copyErr
		}
		return "", 0, "", false, closeErr
	}
	sha = hex.EncodeToString(h.Sum(nil))

	ext := filepath.Ext(dest)
	stem := strings.TrimSuffix(dest, ext)
	candidate := dest
	for n := 2; ; n++ {
		fi, statErr := os.Stat(candidate)
		if os.IsNotExist(statErr) {
			break
		}
		if statErr != nil {
			return "", 0, "", false, statErr
		}
		if fi.Size() == written {
			if existingSHA, hErr := fileSHA256(candidate); hErr == nil && existingSHA == sha {
				return candidate, written, sha, true, nil
			}
		}
		candidate = fmt.Sprintf("%s_%d%s", stem, n, ext)
	}
	if err := os.Rename(tmpName, candidate); err != nil {
		return "", 0, "", false, err
	}
	cleanup = false
	return candidate, written, sha, false, nil
}
