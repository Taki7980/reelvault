package dedupe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/corona10/goimagehash"
	"golang.org/x/sync/errgroup"
)

// Options configures smart exact + perceptual image deduplication.
type Options struct {
	MaxDistance       int  // Maximum pHash Hamming distance (0 = exact SHA-256 only; default 2 when negative).
	AllowSameCarousel bool // When false (default), never treat distinct slides in the same carousel folder as pHash duplicates.
	Apply             bool // When true, replace duplicate files with hardlinks to the kept copy (or remove if RemoveOnly is true).
	RemoveOnly        bool // When true (and Apply is true), delete duplicates instead of hardlinking.
	Workers           int
}

// DuplicateGroup groups identical or visually near-duplicate images under a single kept file.
type DuplicateGroup struct {
	Reason     string   `json:"reason"` // "sha256" or "phash"
	MaxDist    int      `json:"max_distance,omitempty"`
	Keep       string   `json:"keep"`
	KeepBytes  int64    `json:"keep_bytes"`
	Duplicates []string `json:"duplicates"`
	SavedBytes int64    `json:"saved_bytes"`
	Applied    int      `json:"applied"`
}

// Report summarizes a deduplication scan or apply run.
type Report struct {
	Root         string           `json:"root"`
	ScannedFiles int              `json:"scanned_files"`
	Groups       []DuplicateGroup `json:"groups"`
	TotalDupes   int              `json:"total_dupes"`
	SavedBytes   int64            `json:"saved_bytes"`
	Applied      int              `json:"applied"`
}

type hashedImage struct {
	path   string
	size   int64
	sha256 string
	phash  *goimagehash.ImageHash
}

// Scan scans root for exact SHA-256 duplicates and visually near-duplicate images (pHash).
// It runs a fast-path size + SHA-256 check before decoding pixels into DCT perceptual hashes.
func Scan(ctx context.Context, root string, opts Options) (Report, error) {
	if opts.MaxDistance < 0 {
		opts.MaxDistance = 2
	}
	if opts.Workers <= 0 {
		opts.Workers = runtime.NumCPU()
		if opts.Workers > 6 {
			opts.Workers = 6
		}
		if opts.Workers < 2 {
			opts.Workers = 2
		}
	}

	var paths []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if layout.IsTempFile(name) || !layout.IsImageFile(name) {
			return nil
		}
		lower := strings.ToLower(strings.ReplaceAll(path, `\`, `/`))
		if strings.HasPrefix(lower, ".meta/") || strings.Contains(lower, "/.meta/") || strings.Contains(lower, "/thumbnails/") || strings.Contains(lower, "/metadata/") {
			return nil
		}
		if in, ok := layout.ParseItemName(name); ok && in.Thumb {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return Report{}, err
	}

	rep := Report{Root: root, ScannedFiles: len(paths)}
	if len(paths) < 2 {
		return rep, nil
	}

	// Fast path when exact-only (MaxDistance == 0): only hash files whose byte size collides!
	candidatePaths := paths
	if opts.MaxDistance == 0 {
		bySize := make(map[int64][]string, len(paths))
		for _, p := range paths {
			if fi, sErr := os.Stat(p); sErr == nil && fi.Size() > 0 {
				bySize[fi.Size()] = append(bySize[fi.Size()], p)
			}
		}
		candidatePaths = candidatePaths[:0]
		for _, group := range bySize {
			if len(group) >= 2 {
				candidatePaths = append(candidatePaths, group...)
			}
		}
		if len(candidatePaths) < 2 {
			return rep, nil
		}
	}

	// Stage 1: Compute SHA-256 (and pHash only when MaxDistance > 0) concurrently in a bounded pool.
	items := make([]hashedImage, 0, len(candidatePaths))
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(opts.Workers)

	for _, p := range candidatePaths {
		path := p
		g.Go(func() error {
			if gctx.Err() != nil {
				return gctx.Err()
			}
			fi, err := os.Stat(path)
			if err != nil || fi.Size() == 0 {
				return nil
			}
			sha, err := fileSHA256(path)
			if err != nil {
				return nil
			}
			var ph *goimagehash.ImageHash
			if opts.MaxDistance > 0 {
				ph, _ = computePHash(path) // Non-fatal for formats stdlib doesn't decode (e.g. webp/heic).
			}
			mu.Lock()
			items = append(items, hashedImage{
				path:   path,
				size:   fi.Size(),
				sha256: sha,
				phash:  ph,
			})
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return rep, err
	}

	// Prefer keeping the largest file (highest quality), breaking ties deterministically by path.
	sort.Slice(items, func(i, j int) bool {
		if items[i].size != items[j].size {
			return items[i].size > items[j].size
		}
		return items[i].path < items[j].path
	})

	used := make(map[int]bool, len(items))

	// Stage 2: Exact SHA-256 duplicate groups.
	bySHA := make(map[string][]int, len(items))
	for i, it := range items {
		bySHA[it.sha256] = append(bySHA[it.sha256], i)
	}
	for _, idxs := range bySHA {
		if len(idxs) < 2 {
			continue
		}
		keep := items[idxs[0]]
		used[idxs[0]] = true
		grp := DuplicateGroup{
			Reason:    "sha256",
			Keep:      keep.path,
			KeepBytes: keep.size,
		}
		for _, di := range idxs[1:] {
			dup := items[di]
			if sameFile(keep.path, dup.path) {
				used[di] = true
				continue
			}
			used[di] = true
			grp.Duplicates = append(grp.Duplicates, dup.path)
			grp.SavedBytes += dup.size
		}
		if len(grp.Duplicates) > 0 {
			if opts.Apply {
				grp.Applied = applyGroup(grp, opts.RemoveOnly)
			}
			rep.Groups = append(rep.Groups, grp)
			rep.TotalDupes += len(grp.Duplicates)
			rep.SavedBytes += grp.SavedBytes
			rep.Applied += grp.Applied
		}
	}

	// Stage 3: Perceptual hash (pHash) near-duplicates across remaining images.
	// Never match distinct slides inside the same Instagram carousel folder (burst/series shots)
	// unless opts.AllowSameCarousel is explicitly enabled.
	if opts.MaxDistance > 0 {
		for i := 0; i < len(items); i++ {
			if used[i] || items[i].phash == nil {
				continue
			}
			keep := items[i]
			var dupes []string
			var saved int64
			maxSeenDist := 0
			for j := i + 1; j < len(items); j++ {
				if used[j] || items[j].phash == nil {
					continue
				}
				if !opts.AllowSameCarousel && sameCarouselDir(keep.path, items[j].path) {
					continue
				}
				dist, err := keep.phash.Distance(items[j].phash)
				if err != nil || dist > opts.MaxDistance {
					continue
				}
				if sameFile(keep.path, items[j].path) {
					used[j] = true
					continue
				}
				used[j] = true
				dupes = append(dupes, items[j].path)
				saved += items[j].size
				if dist > maxSeenDist {
					maxSeenDist = dist
				}
			}
			if len(dupes) > 0 {
				used[i] = true
				grp := DuplicateGroup{
					Reason:     "phash",
					MaxDist:    maxSeenDist,
					Keep:       keep.path,
					KeepBytes:  keep.size,
					Duplicates: dupes,
					SavedBytes: saved,
				}
				if opts.Apply {
					grp.Applied = applyGroup(grp, opts.RemoveOnly)
				}
				rep.Groups = append(rep.Groups, grp)
				rep.TotalDupes += len(grp.Duplicates)
				rep.SavedBytes += grp.SavedBytes
				rep.Applied += grp.Applied
			}
		}
	}

	return rep, nil
}

// HardlinkOrCopy links src to dst without duplicating bytes on disk, falling back to a byte copy
// across different volumes/filesystems.
func HardlinkOrCopy(src, dst string) (linked bool, err error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	if err := os.Link(src, dst); err == nil {
		return true, nil
	}
	// Fallback: atomic temp copy.
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return false, err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return false, copyErr
		}
		return false, closeErr
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	return false, nil
}

func applyGroup(grp DuplicateGroup, removeOnly bool) int {
	applied := 0
	for _, dup := range grp.Duplicates {
		if removeOnly {
			if os.Remove(dup) == nil {
				applied++
			}
			continue
		}
		// Replace duplicate with hardlink to kept copy via safe backup swap.
		bak := dup + ".dedupe_bak"
		if err := os.Rename(dup, bak); err != nil {
			continue
		}
		if err := os.Link(grp.Keep, dup); err != nil {
			_ = os.Rename(bak, dup) // restore cleanly if cross-volume or unsupported
			continue
		}
		_ = os.Remove(bak)
		applied++
	}
	return applied
}

func sameCarouselDir(a, b string) bool {
	da := strings.ReplaceAll(filepath.Dir(a), `\`, `/`)
	db := strings.ReplaceAll(filepath.Dir(b), `\`, `/`)
	if da != db {
		return false
	}
	if strings.Contains(strings.ToLower(da), "/carousels/") {
		return true
	}
	// Clean and flat layout carousel slides: same date_id key with distinct slide numbers.
	na, okA := layout.ParseItemName(filepath.Base(a))
	nb, okB := layout.ParseItemName(filepath.Base(b))
	if okA && okB && na.Key() == nb.Key() && na.Slide != "" && nb.Slide != "" && na.Slide != nb.Slide {
		return true
	}
	// Old clean layout carousel folder: <date>_<postID>/01.jpg, 02.jpg.
	if nd, ok := layout.ParseItemName(filepath.Base(da)); ok && nd.Slide == "" && nd.Mark == "" && !nd.Thumb {
		if isSlideFileName(filepath.Base(a)) && isSlideFileName(filepath.Base(b)) {
			return true
		}
	}
	return false
}

func isSlideFileName(name string) bool {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if len(stem) < 2 || len(stem) > 3 {
		return false
	}
	for _, r := range stem {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func sameFile(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	if errA != nil || errB != nil {
		return false
	}
	return os.SameFile(fa, fb)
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

func computePHash(path string) (*goimagehash.ImageHash, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return goimagehash.PerceptionHash(img)
}
