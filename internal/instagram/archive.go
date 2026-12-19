package instagram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Taki7980/reelvault/internal/companions"
	"github.com/Taki7980/reelvault/internal/dedupe"
	rverrors "github.com/Taki7980/reelvault/internal/errors"
	"github.com/Taki7980/reelvault/internal/fsutil"
	"github.com/Taki7980/reelvault/internal/gallery"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
	"github.com/Taki7980/reelvault/internal/zipper"
	"golang.org/x/sync/errgroup"
)

const quickPreviewMaxItems = 36

// LookupProfile resolves a profile/userid/media target and returns a PreviewSummary.
func (c *Client) LookupProfile(ctx context.Context, t target.Target, fullPreview bool, sink ProgressSink) (PreviewSummary, error) {
	summary := PreviewSummary{
		Authenticated: c.IsAuthenticated(),
		ScannedAt:     time.Now().UTC(),
	}
	emitProgress(sink, ProgressEvent{
		Phase:   PhaseLookup,
		Message: "Looking up " + t.Raw + "...",
	})

	if t.Kind == target.KindMedia {
		mid, err := target.ShortcodeToMediaID(t.Shortcode)
		if err != nil {
			return summary, rverrors.New(rverrors.CatValidation, fmt.Sprintf("invalid shortcode %q", t.Shortcode), err)
		}
		if c.IsAuthenticated() {
			if doc, err := c.FetchMediaInfo(ctx, mid); err == nil {
				items, _, _ := ParseFeedResponse(doc, "posts")
				if len(items) > 0 {
					summary.SingleMedia = &items[0]
					summary.PostsCount = CountEstimate{Known: true, Exact: true, Count: 1}
					return summary, nil
				}
			}
			it, err := c.FetchPublicMediaDetail(ctx, fmt.Sprintf("%d", mid), t.Shortcode, "posts")
			if err != nil {
				return summary, err
			}
			summary.SingleMedia = &it
			summary.PostsCount = CountEstimate{Known: true, Exact: true, Count: 1}
			return summary, nil
		}
		it, err := c.FetchPublicMediaDetail(ctx, fmt.Sprintf("%d", mid), t.Shortcode, "posts")
		if err != nil {
			// Fallback to REST v1 endpoint (e.g. mock test servers or public REST access).
			doc, rErr := c.FetchMediaInfo(ctx, mid)
			if rErr != nil {
				return summary, err
			}
			items, _, _ := ParseFeedResponse(doc, "posts")
			if len(items) == 0 {
				return summary, err
			}
			it = items[0]
		}
		summary.SingleMedia = &it
		summary.PostsCount = CountEstimate{Known: true, Exact: true, Count: 1}
		return summary, nil
	}

	var prof *ProfileInfo
	var initialPosts []MediaItem
	var hasNext bool
	var usedPublicWeb bool

	if t.Kind == target.KindUserID {
		if !c.IsAuthenticated() {
			return summary, rverrors.New(rverrors.CatAuthRequired, "numeric user ID lookup requires cookies.txt authentication", nil)
		}
		doc, err := c.FetchUserInfoByID(ctx, t.UserID)
		if err != nil {
			return summary, err
		}
		prof, initialPosts, _, hasNext = ParseProfileFromWebInfo(doc)
	} else {
		var err error
		prof, initialPosts, _, hasNext, usedPublicWeb, err = c.fetchProfileAuto(ctx, t.Username)
		if err != nil {
			return summary, err
		}
	}

	if prof == nil {
		return summary, rverrors.New(rverrors.CatNotFound, fmt.Sprintf("profile %q not found", t.Raw), nil)
	}
	summary.Profile = prof

	// Count initial items
	videoCount := int64(0)
	carouselCount := int64(0)
	for _, it := range initialPosts {
		if it.IsVideo {
			videoCount++
		}
		if len(it.Slides) > 1 {
			carouselCount++
		}
	}

	postsCount := int64(len(initialPosts))
	partial := hasNext
	if prof.IsPrivate && !prof.FollowedByUser && c.OwnUserID() != prof.ID {
		summary.Warnings = append(summary.Warnings, "Private account — follow and authenticate with cookies.txt (--allow-private) to archive media.")
		summary.PostsCount = CountEstimate{Known: prof.MediaCount > 0, Exact: prof.MediaCount > 0, Count: prof.MediaCount, Note: "reported by Instagram"}
		return summary, nil
	}

	// Optional paginated scan for preview counts.
	// When using public web SSR with a known og:description MediaCount, return it immediately
	// in quick preview mode to avoid burning extra requests before the user confirms download.
	if usedPublicWeb && !fullPreview && prof.MediaCount > 0 {
		summary.PostsCount = CountEstimate{
			Known: true,
			Exact: true,
			Count: prof.MediaCount,
			Note:  "reported by Instagram",
		}
		if prof.HasClips {
			summary.ReelsCount = CountEstimate{Known: false, Note: "available (public reels tab)"}
		}
		summary.VideosCount = CountEstimate{Known: videoCount > 0, Partial: hasNext, Count: videoCount}
		summary.CarouselCount = carouselCount
		return summary, nil
	}
	limit := quickPreviewMaxItems
	if fullPreview {
		limit = 0 // unlimited
	}
	if hasNext && (fullPreview || postsCount < int64(limit)) && (prof.ID > 0 || usedPublicWeb) {
		emitProgress(sink, ProgressEvent{
			Phase:   PhaseScanning,
			Section: "posts",
			Message: "Scanning post inventory...",
		})
		seen := make(map[string]bool, len(initialPosts))
		for _, it := range initialPosts {
			seen[it.PostID] = true
		}
		cur := ""
		seenCursors := map[string]bool{}
		emptyPages := 0
		for page := 0; page < 50; page++ {
			if ctx.Err() != nil {
				break
			}
			var doc map[string]any
			var err error
			if usedPublicWeb {
				doc, err = c.FetchPublicPostsPage(ctx, prof.Username, cur)
			} else {
				doc, err = c.FetchUserFeedPage(ctx, prof.ID, cur)
				if err != nil && c.IsAuthenticated() && !rverrors.IsRestriction(err) && rverrors.CategoryOf(err) != rverrors.CatRateLimited {
					if gDoc, gErr := c.FetchAuthPolarisPostsPage(ctx, prof.Username, cur); gErr == nil {
						doc, err = gDoc, nil
					}
				}
			}
			if err != nil {
				summary.Warnings = append(summary.Warnings, "Posts preview stopped early: "+err.Error())
				break
			}
			batch, nc, more := ParseFeedResponse(doc, "posts")
			added := 0
			for _, it := range batch {
				if seen[it.PostID] {
					continue
				}
				seen[it.PostID] = true
				added++
				postsCount++
				if it.IsVideo {
					videoCount++
				}
				if len(it.Slides) > 1 {
					carouselCount++
				}
			}
			if added == 0 {
				emptyPages++
				if emptyPages >= 3 {
					partial = false
					break
				}
			} else {
				emptyPages = 0
			}
			if !more || nc == "" || seenCursors[nc] {
				partial = false
				break
			}
			seenCursors[nc] = true
			cur = nc
			if !fullPreview && postsCount >= int64(limit) {
				partial = true
				break
			}
		}
	}

	summary.PostsCount = CountEstimate{
		Known:   true,
		Exact:   !partial,
		Partial: partial,
		Count:   postsCount,
	}
	if prof.ClipsCount > 0 {
		summary.ReelsCount = CountEstimate{Known: true, Exact: true, Count: prof.ClipsCount}
	} else if prof.HasClips {
		summary.ReelsCount = CountEstimate{Known: false, Note: "available (count hidden without auth)"}
	}
	summary.VideosCount = CountEstimate{Known: videoCount > 0, Exact: !partial, Partial: partial, Count: videoCount}
	summary.CarouselCount = carouselCount
	return summary, nil
}

// SyncTarget archives a profile or single media item end-to-end with resume, deduplication,
// bounded concurrency, progress reporting, INDEX.md, manifest.json, and streaming ZIP.
func (c *Client) SyncTarget(ctx context.Context, t target.Target, opts SyncOptions, sink ProgressSink) (SyncResult, error) {
	started := time.Now()
	res := SyncResult{
		SectionErrors: make(map[string]string),
	}

	if opts.OutputDir == "" {
		opts.OutputDir = "reelvault-archives"
	}
	if err := fsutil.ValidateDestination(opts.OutputDir); err != nil {
		return res, rverrors.New(rverrors.CatValidation, err.Error(), err)
	}
	if err := fsutil.EnsureWritable(opts.OutputDir); err != nil {
		return res, rverrors.New(rverrors.CatValidation, err.Error(), err)
	}

	if opts.MaxWorkers <= 0 {
		opts.MaxWorkers = 4
	}
	if opts.MaxWorkers > 8 {
		opts.MaxWorkers = 8
	}

	// Single post/Reel/TV target
	if t.Kind == target.KindMedia {
		return c.syncSingleMedia(ctx, t, opts, sink, started, res)
	}

	// Lookup profile first
	emitProgress(sink, ProgressEvent{Phase: PhaseLookup, Section: "profile", Message: "Fetching profile metadata for " + t.Raw + "..."})
	var prof *ProfileInfo
	var initialPosts []MediaItem
	var initialCursor string
	var initialHasNext bool
	var usedPublicWeb bool

	if t.Kind == target.KindUserID {
		if !c.IsAuthenticated() {
			return res, rverrors.New(rverrors.CatAuthRequired, "numeric user ID requires cookies.txt authentication", nil)
		}
		doc, err := c.FetchUserInfoByID(ctx, t.UserID)
		if err != nil {
			return res, err
		}
		prof, initialPosts, initialCursor, initialHasNext = ParseProfileFromWebInfo(doc)
	} else {
		var err error
		prof, initialPosts, initialCursor, initialHasNext, usedPublicWeb, err = c.fetchProfileAuto(ctx, t.Username)
		if err != nil {
			return res, err
		}
	}
	if prof == nil {
		return res, rverrors.New(rverrors.CatNotFound, fmt.Sprintf("profile %q not found", t.Raw), nil)
	}

	res.Username = prof.Username
	res.UserID = prof.ID
	if prof.IsPrivate && !opts.AllowPrivate && c.OwnUserID() != prof.ID {
		return res, rverrors.New(rverrors.CatPrivate, fmt.Sprintf("@%s is private — authenticate as a follower and enable --allow-private", prof.Username), nil)
	}

	isOwn := c.OwnUserID() > 0 && c.OwnUserID() == prof.ID
	sections := opts.Sections
	if len(sections) == 0 {
		sections = target.ResolveSections(nil, nil, c.IsAuthenticated(), isOwn)
	}
	res.SectionsRequested = sections

	// Resolve archive folder (matches ReelVault naming)
	folderName := fsutil.SanitizeFilename(prof.Username, 80)
	if opts.Flat {
		folderName = fmt.Sprintf("instagram-%d-%s", prof.ID, modeLabel(c.IsAuthenticated()))
	}
	archiveDir := filepath.Join(opts.OutputDir, folderName)
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return res, fmt.Errorf("create archive folder: %w", err)
	}
	res.ArchiveDir = archiveDir

	// Open pure-Go SQLite resume DB + atomic state.json
	var st *store.Store
	var archiveSet map[string]struct{}
	statePath := filepath.Join(opts.OutputDir, folderName+".reelvault.state.json")
	dbPath := filepath.Join(opts.OutputDir, folderName+".reelvault.sqlite3")
	res.DBPath = dbPath
	resumeState := store.ResumeState{Cursors: map[string]string{}}
	if !opts.NoResume {
		var err error
		st, err = store.Open(dbPath)
		if err != nil {
			return res, fmt.Errorf("open sqlite store: %w", err)
		}
		defer st.Close()
		if opts.FastUpdate {
			archiveSet, _ = st.LoadEntrySet(ctx)
		}
		if loaded, err := store.LoadState(statePath); err == nil && loaded.Cursors != nil {
			resumeState = loaded
		}
	}

	// Track known post IDs (and optionally file paths) for --dedupe-reels / --hardlink-dedupe
	postIDsForDedupe := make(map[string]bool)
	postFilePaths := make(map[string]string)
	if opts.DedupeReels {
		if existing, err := layout.CollectValidMediaIDs(layout.SectionFolder(archiveDir, "posts", opts.Flat)); err == nil {
			for k := range existing {
				postIDsForDedupe[k] = true
			}
		}
		if opts.HardlinkDedupe && st != nil && !opts.NoResume {
			if recs, err := st.ListMediaBySection(ctx, "posts"); err == nil {
				for _, r := range recs {
					if r.PostID != "" && r.RelPath != "" {
						postFilePaths[r.PostID] = filepath.Join(archiveDir, filepath.FromSlash(r.RelPath))
					}
				}
			}
		}
	}

	var totalDone, totalExpected, totalDownloaded, totalSkipped, totalFailed, totalBytes int64
	if prof.MediaCount > 0 {
		totalExpected = prof.MediaCount + 1 // +1 for profile info/avatar
	}

	emit := func(phase ProgressPhase, sec string, secIdx int, file string, fDone, fTotal int64, speed float64, msg string) {
		var eta time.Duration
		if speed > 0 && fTotal > fDone {
			eta = time.Duration(float64(fTotal-fDone)/speed) * time.Second
		}
		emitProgress(sink, ProgressEvent{
			Phase:          phase,
			Section:        sec,
			SectionIndex:   secIdx,
			SectionTotal:   len(sections),
			DoneItems:      atomic.LoadInt64(&totalDone),
			TotalItems:     atomic.LoadInt64(&totalExpected),
			Downloaded:     atomic.LoadInt64(&totalDownloaded),
			Skipped:        atomic.LoadInt64(&totalSkipped),
			Failed:         atomic.LoadInt64(&totalFailed),
			CurrentFile:    file,
			FileDoneBytes:  fDone,
			FileTotalBytes: fTotal,
			TotalBytes:     atomic.LoadInt64(&totalBytes),
			SpeedBPS:       speed,
			ETA:            eta,
			Elapsed:        time.Since(started),
			Message:        msg,
		})
	}

	stoppedByRestriction := false
	// Surface live retry/rate-limit backoff countdowns to the user instead of pausing silently.
	var retrySec atomic.Value
	retrySec.Store("api")
	c.SetOnRetry(func(wait time.Duration, rErr error) {
		sec, _ := retrySec.Load().(string)
		cat := rverrors.CategoryOf(rErr)
		label := "Retrying"
		if cat == rverrors.CatRateLimited {
			label = "Rate limited"
		}
		emitProgress(sink, ProgressEvent{
			Phase:   PhaseScanning,
			Section: sec,
			Message: fmt.Sprintf("%s — waiting %s before retry (%v)", label, wait.Round(time.Second), rErr),
		})
	})
	defer c.SetOnRetry(nil)

	var cachedPosts []MediaItem
	for secIdx, sec := range sections {
		if ctx.Err() != nil {
			res.StoppedReason = "cancelled by user (Ctrl+C)"
			res.ErrorCategory = "cancelled"
			break
		}
		retrySec.Store(sec)

		emit(PhaseScanning, sec, secIdx+1, "", 0, 0, 0, fmt.Sprintf("Processing section %s...", sec))

		if sec == "profile" {
			err := c.saveProfileAssets(ctx, prof, archiveDir, opts, &totalDownloaded, &totalSkipped, &totalBytes)
			atomic.AddInt64(&totalDone, 1)
			if err != nil {
				res.SectionErrors[sec] = err.Error()
			} else {
				res.SectionsCompleted = append(res.SectionsCompleted, sec)
			}
			continue
		}

		// Collect section items politely (1 paginated worker)
		var items []MediaItem
		var highlights []HighlightTray
		var fetchErr error
		cursor := ""
		if !opts.NoResume {
			cursor = resumeState.Cursors[sec]
		}

		switch sec {
		case "posts":
			items, fetchErr = c.collectPosts(ctx, prof.ID, prof.Username, usedPublicWeb, initialPosts, initialCursor, initialHasNext, cursor, opts, st, archiveSet, func(nc string) {
				resumeState.Cursors[sec] = nc
				_ = store.SaveState(statePath, resumeState)
			}, func(n int) {
				emit(PhaseScanning, sec, secIdx+1, "", 0, 0, 0, fmt.Sprintf("Discovered %d posts...", n))
			})
			for _, it := range items {
				postIDsForDedupe[it.PostID] = true
			}
			cachedPosts = items
		case "reels":
			items, fetchErr = c.collectPagedSection(ctx, sec, cursor, opts, st, archiveSet, func(cur string) (map[string]any, error) {
				if usedPublicWeb {
					return c.FetchPublicReelsPage(ctx, prof.Username, cur)
				}
				doc, err := c.FetchClipsPage(ctx, prof.ID, cur)
				if err != nil && c.IsAuthenticated() && !rverrors.IsRestriction(err) && rverrors.CategoryOf(err) != rverrors.CatRateLimited {
					if gDoc, gErr := c.FetchAuthPolarisReelsPage(ctx, prof.ID, prof.Username, cur); gErr == nil {
						return gDoc, nil
					}
				}
				return doc, err
			}, func(nc string) {
				resumeState.Cursors[sec] = nc
				_ = store.SaveState(statePath, resumeState)
			}, func(n int) {
				emit(PhaseScanning, sec, secIdx+1, "", 0, 0, 0, fmt.Sprintf("Discovered %d reels...", n))
			})
		case "stories":
			if !c.IsAuthenticated() {
				res.SectionErrors[sec] = "auth_required: attach cookies.txt to archive active stories"
				continue
			}
			doc, err := c.FetchReelsMedia(ctx, fmt.Sprintf("%d", prof.ID))
			if err != nil && !rverrors.IsRestriction(err) && rverrors.CategoryOf(err) != rverrors.CatRateLimited {
				if gDoc, gErr := c.FetchAuthStoriesGraphQL(ctx, prof.ID, prof.Username); gErr == nil {
					doc, err = gDoc, nil
				}
			}
			if err != nil {
				fetchErr = err
			} else {
				items = ParseReelsMedia(doc, "stories", "")
			}
		case "highlights":
			if !c.IsAuthenticated() {
				res.SectionErrors[sec] = "auth_required: attach cookies.txt to archive highlights"
				continue
			}
			trayDoc, err := c.FetchHighlightsTray(ctx, prof.ID)
			if err != nil {
				fetchErr = err
			} else {
				highlights = ParseHighlightsTray(trayDoc)
				for _, h := range highlights {
					if ctx.Err() != nil {
						break
					}
					hDoc, err := c.FetchReelsMedia(ctx, h.ID)
					if err != nil {
						if rverrors.IsRestriction(err) {
							fetchErr = err
							break
						}
						continue
					}
					items = append(items, ParseReelsMedia(hDoc, "highlights", h.ID)...)
				}
			}
		case "tagged":
			if !c.IsAuthenticated() {
				res.SectionErrors[sec] = "auth_required: attach cookies.txt to archive tagged posts"
				continue
			}
			items, fetchErr = c.collectPagedSection(ctx, sec, cursor, opts, st, archiveSet, func(cur string) (map[string]any, error) {
				return c.FetchTaggedPage(ctx, prof.ID, cur)
			}, func(nc string) {
				resumeState.Cursors[sec] = nc
				_ = store.SaveState(statePath, resumeState)
			}, nil)
		case "saved":
			if !c.IsAuthenticated() {
				res.SectionErrors[sec] = "auth_required: attach cookies.txt to archive saved posts"
				continue
			}
			items, fetchErr = c.collectPagedSection(ctx, sec, cursor, opts, st, archiveSet, func(cur string) (map[string]any, error) {
				return c.FetchSavedPage(ctx, cur)
			}, func(nc string) {
				resumeState.Cursors[sec] = nc
				_ = store.SaveState(statePath, resumeState)
			}, nil)
		case "reposts":
			items, fetchErr = c.collectPagedSection(ctx, sec, cursor, opts, st, archiveSet, func(cur string) (map[string]any, error) {
				return c.FetchRepostsPage(ctx, prof.ID, cur)
			}, func(nc string) {
				resumeState.Cursors[sec] = nc
				_ = store.SaveState(statePath, resumeState)
			}, nil)
		case "igtv":
			// Collect IGTV / long-form video items from embedded profile timeline and cached posts.
			seenIGTV := make(map[string]bool)
			if prof.Raw != nil {
				if felix := nestedMap(prof.Raw, "edge_felix_video_timeline"); felix != nil {
					for _, e := range asSlice(felix["edges"]) {
						if node := nestedMap(asMap(e), "node"); node != nil {
							if it, ok := ParseMediaNode(node, "igtv"); ok && !seenIGTV[it.PostID] {
								seenIGTV[it.PostID] = true
								items = append(items, it)
							}
						}
					}
				}
			}
			for _, it := range cachedPosts {
				if it.ProductType == "igtv" && !seenIGTV[it.PostID] {
					seenIGTV[it.PostID] = true
					copyIt := it
					copyIt.Section = "igtv"
					items = append(items, copyIt)
				}
			}
			if len(items) == 0 && len(cachedPosts) == 0 && !usedPublicWeb && c.IsAuthenticated() && prof.ID > 0 {
				// No cached posts yet (e.g. user ran --include igtv alone): fetch feed once and filter.
				allPosts, pErr := c.collectPosts(ctx, prof.ID, prof.Username, false, initialPosts, initialCursor, initialHasNext, "", opts, st, archiveSet, nil, nil)
				if pErr != nil {
					fetchErr = pErr
				} else {
					for _, it := range allPosts {
						if it.ProductType == "igtv" && !seenIGTV[it.PostID] {
							seenIGTV[it.PostID] = true
							copyIt := it
							copyIt.Section = "igtv"
							items = append(items, copyIt)
						}
					}
				}
			}
			if len(items) == 0 && fetchErr == nil {
				res.SectionsCompleted = append(res.SectionsCompleted, sec)
				continue
			}
		default:
			continue
		}

		// Save highlight covers & title.txt
		hlDirs := make(map[string]string, len(highlights))
		for _, h := range highlights {
			if ctx.Err() != nil {
				break
			}
			hd := layout.HighlightFolder(archiveDir, h.Index, h.Title, h.ID, opts.Flat)
			hlDirs[h.ID] = hd
			if err := os.MkdirAll(hd, 0o755); err == nil {
				_ = fsutil.AtomicWriteFile(filepath.Join(hd, "title.txt"), []byte(h.Title+"\n"), 0o644)
				if h.CoverURL != "" {
					coverDest := filepath.Join(hd, "cover"+inferExt(h.CoverURL, ".jpg"))
					if fi, err := os.Stat(coverDest); err != nil || fi.Size() == 0 {
						if dr, err := c.DownloadFile(ctx, h.CoverURL, coverDest, nil); err == nil {
							atomic.AddInt64(&totalDownloaded, 1)
							atomic.AddInt64(&totalBytes, dr.Bytes)
						}
					}
				}
			}
		}

		// Filter items (date bounds, only-videos/only-photos, dedupe-reels, max-count)
		// When HardlinkDedupe is enabled, keep duplicate reels so downloadSectionItems hardlinks them
		// into 02_reels/ with zero extra disk usage instead of hiding them from that folder.
		filterOpts := opts
		if opts.HardlinkDedupe {
			filterOpts.DedupeReels = false
		}
		filtered := filterItems(items, filterOpts, sec, postIDsForDedupe)

		// On --fast-update, skip GraphQL detail hydration for posts already recorded in SQLite.
		var skipHydrate map[string]bool
		if opts.FastUpdate && st != nil && !opts.NoResume {
			if recs, err := st.ListMediaBySection(ctx, sec); err == nil && len(recs) > 0 {
				skipHydrate = make(map[string]bool, len(recs))
				for _, r := range recs {
					skipHydrate[r.PostID] = true
				}
			}
		}

		// Hydrate any Polaris grid stubs so every photo is original high-res, every carousel
		// includes ALL slides, and every video/reel uses the highest-quality progressive MP4.
		var toDownload []MediaItem
		if len(skipHydrate) > 0 {
			for _, it := range filtered {
				if it.NeedsDetail && skipHydrate[it.PostID] {
					atomic.AddInt64(&totalSkipped, 1)
					atomic.AddInt64(&totalDone, 1)
					continue
				}
				toDownload = append(toDownload, it)
			}
		} else {
			toDownload = filtered
		}
		if hydrateFailed := c.hydrateMediaDetails(ctx, sec, toDownload, secIdx+1, opts.MaxWorkers, emit); hydrateFailed > 0 {
			emit(PhaseScanning, sec, secIdx+1, "", 0, 0, 0,
				fmt.Sprintf("Warning: %d item(s) could not be upgraded to full resolution (kept grid preview)", hydrateFailed))
		}

		// Adjust total expected dynamically as real counts are discovered
		if curExp := atomic.LoadInt64(&totalExpected); atomic.LoadInt64(&totalDone)+int64(len(toDownload)) > curExp {
			atomic.StoreInt64(&totalExpected, atomic.LoadInt64(&totalDone)+int64(len(toDownload)))
		}

		// Download section media concurrently with bounded errgroup
		dlErr := c.downloadSectionItems(ctx, sec, toDownload, archiveDir, hlDirs, opts, st, postFilePaths, secIdx+1, &totalDone, &totalDownloaded, &totalSkipped, &totalFailed, &totalBytes, emit)

		if fetchErr != nil {
			res.SectionErrors[sec] = fetchErr.Error()
			if rverrors.IsRestriction(fetchErr) || rverrors.CategoryOf(fetchErr) == rverrors.CatRateLimited {
				// Keep resume cursor pinned on failure!
				if sec == "posts" || sec == "reels" || sec == "tagged" || sec == "saved" || sec == "reposts" {
					stoppedByRestriction = true
					res.StoppedReason = fetchErr.Error()
					res.ErrorCategory = string(rverrors.CategoryOf(fetchErr))
				}
			}
		} else if dlErr != nil && !errors.Is(dlErr, context.Canceled) {
			res.SectionErrors[sec] = dlErr.Error()
		} else if ctx.Err() == nil {
			delete(resumeState.Cursors, sec)
			if !opts.NoResume {
				_ = store.SaveState(statePath, resumeState)
			}
			res.SectionsCompleted = append(res.SectionsCompleted, sec)
		}

		if stoppedByRestriction {
			break
		}
	}

	res.Downloaded = atomic.LoadInt64(&totalDownloaded)
	res.Skipped = atomic.LoadInt64(&totalSkipped)
	res.Failed = atomic.LoadInt64(&totalFailed)
	res.BytesDownloaded = atomic.LoadInt64(&totalBytes)
	res.Complete = ctx.Err() == nil && !stoppedByRestriction && len(res.SectionErrors) == 0 && res.Failed == 0

	// Clear state.json on clean completion
	if res.Complete && !opts.NoResume {
		_ = store.ClearState(statePath)
	}

	// Write INDEX.md, offline gallery.html, FTS5 search index & optional manifest.json
	stats, _ := layout.SummarizeFolder(archiveDir)
	if !opts.Flat {
		_ = layout.WriteIndexMarkdown(archiveDir, prof.Username, prof.ID, stats, time.Now().UTC())
	}
	if !opts.NoGallery && ctx.Err() == nil && (res.Downloaded > 0 || res.Skipped > 0) {
		if gp, gErr := gallery.GenerateStatic(archiveDir); gErr == nil {
			res.GalleryPath = gp
		}
	}
	if st != nil && ctx.Err() == nil {
		_, _ = st.RebuildFTSFromArchive(ctx, archiveDir, prof.Username)
	}

	// Optional streaming ZIP_STORED archive (never overwrite previous ZIP if incomplete/cancelled!)
	if !opts.NoZip && res.Complete && ctx.Err() == nil {
		zipPath := filepath.Join(opts.OutputDir, folderName+".zip")
		emit(PhaseZip, "zip", len(sections), filepath.Base(zipPath), 0, stats.TotalBytes, 0, "Creating streaming ZIP archive...")
		_, zErr := zipper.CreateArchive(ctx, archiveDir, zipPath, func(p zipper.Progress) {
			emitProgress(sink, ProgressEvent{
				Phase:          PhaseZip,
				Section:        "zip",
				SectionIndex:   len(sections),
				SectionTotal:   len(sections),
				DoneItems:      p.DoneBytes,
				TotalItems:     p.TotalBytes,
				Downloaded:     res.Downloaded,
				Skipped:        res.Skipped,
				Failed:         res.Failed,
				CurrentFile:    p.CurrentFile,
				FileDoneBytes:  p.DoneBytes,
				FileTotalBytes: p.TotalBytes,
				TotalBytes:     res.BytesDownloaded,
				Elapsed:        time.Since(started),
				Message:        zipper.FormatRemaining(p.DoneBytes, p.TotalBytes),
			})
		})
		if zErr == nil {
			res.ZipPath = zipPath
		} else if !errors.Is(zErr, context.Canceled) {
			res.SectionErrors["zip"] = zErr.Error()
		}
	}

	if opts.WriteManifest {
		manifestPath := filepath.Join(opts.OutputDir, folderName+".manifest.json")
		m := layout.Manifest{
			Engine:            "native-go",
			Kind:              "profile",
			Username:          prof.Username,
			UserID:            prof.ID,
			Mode:              modeLabel(c.IsAuthenticated()),
			StartedAt:         started.UTC().Format(time.RFC3339),
			FinishedAt:        time.Now().UTC().Format(time.RFC3339),
			Complete:          res.Complete,
			SectionsRequested: res.SectionsRequested,
			SectionsCompleted: res.SectionsCompleted,
			Stats:             stats,
			Output:            archiveDir,
			Error:             res.StoppedReason,
		}
		if err := layout.WriteManifest(manifestPath, m); err == nil {
			res.ManifestPath = manifestPath
		}
	}

	res.Elapsed = time.Since(started)
	finalPhase := PhaseDone
	finalMsg := fmt.Sprintf("Archive complete: %d saved, %d skipped, %d failed", res.Downloaded, res.Skipped, res.Failed)
	if ctx.Err() != nil {
		finalPhase = PhaseCancelled
		finalMsg = "Paused cleanly (Ctrl+C) — .part files and resume state preserved"
	} else if !res.Complete {
		finalPhase = PhaseError
		if res.StoppedReason != "" {
			finalMsg = res.StoppedReason
		} else {
			finalMsg = fmt.Sprintf("Finished with %d section warning(s)", len(res.SectionErrors))
		}
	}
	doneItems := atomic.LoadInt64(&totalDone)
	if res.Complete && doneItems > 0 {
		totalExpected = doneItems
	}
	if usedPublicWeb && !opts.FastUpdate && prof.MediaCount > 0 && res.Downloaded+res.Skipped < prof.MediaCount && res.Complete {
		finalMsg = fmt.Sprintf("Archive complete: %d saved, %d skipped, %d failed (Instagram caps logged-out pagination; attach cookies.txt for all %d+ items, stories & highlights)",
			res.Downloaded, res.Skipped, res.Failed, prof.MediaCount)
	}
	emitProgress(sink, ProgressEvent{
		Phase:        finalPhase,
		Section:      "complete",
		SectionIndex: len(sections),
		SectionTotal: len(sections),
		DoneItems:    doneItems,
		TotalItems:   atomic.LoadInt64(&totalExpected),
		Downloaded:   res.Downloaded,
		Skipped:      res.Skipped,
		Failed:       res.Failed,
		TotalBytes:   res.BytesDownloaded,
		Elapsed:      res.Elapsed,
		Message:      finalMsg,
	})
	return res, nil
}

func (c *Client) syncSingleMedia(ctx context.Context, t target.Target, opts SyncOptions, sink ProgressSink, started time.Time, res SyncResult) (SyncResult, error) {
	mid, err := target.ShortcodeToMediaID(t.Shortcode)
	if err != nil {
		return res, rverrors.New(rverrors.CatValidation, fmt.Sprintf("invalid shortcode %q", t.Shortcode), err)
	}
	var items []MediaItem
	if c.IsAuthenticated() {
		if doc, rErr := c.FetchMediaInfo(ctx, mid); rErr == nil {
			items, _, _ = ParseFeedResponse(doc, "posts")
		}
		if len(items) == 0 {
			it, pErr := c.FetchPublicMediaDetail(ctx, fmt.Sprintf("%d", mid), t.Shortcode, "posts")
			if pErr != nil {
				return res, pErr
			}
			items = []MediaItem{it}
		}
	} else {
		it, pErr := c.FetchPublicMediaDetail(ctx, fmt.Sprintf("%d", mid), t.Shortcode, "posts")
		if pErr == nil {
			items = []MediaItem{it}
		} else {
			doc, rErr := c.FetchMediaInfo(ctx, mid)
			if rErr != nil {
				return res, pErr
			}
			items, _, _ = ParseFeedResponse(doc, "posts")
		}
	}
	if len(items) == 0 && opts.UseYTDLPFallback && opts.YTDLPPath != "" && t.Shortcode != "" {
		destDir := filepath.Join(opts.OutputDir, fmt.Sprintf("media_%s_%s", t.MediaKind, t.Shortcode))
		fallbackPath := "p"
		if t.MediaKind == target.MediaReel {
			fallbackPath = "reel"
		} else if t.MediaKind == target.MediaTV {
			fallbackPath = "tv"
		}
		fallbackURL := "https://www.instagram.com/" + fallbackPath + "/" + t.Shortcode + "/"
		emitProgress(sink, ProgressEvent{Phase: PhaseDownload, Section: "media", Message: "Trying optional yt-dlp fallback..."})
		saved, yItem, yErr := companions.FallbackYTDLP(ctx, opts.YTDLPPath, fallbackURL, opts.CookiesFile, destDir)
		if yErr == nil && saved != "" {
			var sz int64
			if fi, sErr := os.Stat(saved); sErr == nil {
				sz = fi.Size()
			}
			res.ArchiveDir = destDir
			res.Downloaded = 1
			res.BytesDownloaded = sz
			res.Complete = true
			if yItem != nil {
				res.Username = yItem.Uploader
			}
			res.SectionsRequested = []string{"media"}
			res.SectionsCompleted = []string{"media"}
			res.Elapsed = time.Since(started)
			if !opts.NoGallery {
				if gp, gErr := gallery.GenerateStatic(destDir); gErr == nil {
					res.GalleryPath = gp
				}
			}
			emitProgress(sink, ProgressEvent{
				Phase: PhaseDone, Section: "complete", SectionIndex: 1, SectionTotal: 1,
				DoneItems: 1, TotalItems: 1, Downloaded: 1, TotalBytes: sz, Elapsed: res.Elapsed,
				Message: "Media saved via yt-dlp fallback: " + filepath.Base(saved),
			})
			return res, nil
		}
	}
	if len(items) == 0 {
		return res, rverrors.New(rverrors.CatNotFound, "media item not found", nil)
	}
	folderName := fmt.Sprintf("media_%s_%s", t.MediaKind, t.Shortcode)
	archiveDir := filepath.Join(opts.OutputDir, folderName)
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return res, err
	}
	res.ArchiveDir = archiveDir
	res.Username = items[0].OwnerUser
	res.UserID = items[0].OwnerID
	res.SectionsRequested = []string{"media"}

	var done, downloaded, skipped, failed, totalBytes int64
	err = c.downloadSectionItems(ctx, "posts", items, archiveDir, nil, opts, nil, nil, 1, &done, &downloaded, &skipped, &failed, &totalBytes,
		func(phase ProgressPhase, sec string, secIdx int, file string, fDone, fTotal int64, speed float64, msg string) {
			emitProgress(sink, ProgressEvent{
				Phase: phase, Section: sec, SectionIndex: 1, SectionTotal: 1,
				DoneItems: atomic.LoadInt64(&done), TotalItems: int64(len(items)),
				Downloaded: atomic.LoadInt64(&downloaded), Skipped: atomic.LoadInt64(&skipped), Failed: atomic.LoadInt64(&failed),
				CurrentFile: file, FileDoneBytes: fDone, FileTotalBytes: fTotal, TotalBytes: atomic.LoadInt64(&totalBytes),
				SpeedBPS: speed, Elapsed: time.Since(started), Message: msg,
			})
		})

	res.Downloaded = downloaded
	res.Skipped = skipped
	res.Failed = failed
	res.BytesDownloaded = totalBytes
	res.Complete = ctx.Err() == nil && err == nil && failed == 0
	if ctx.Err() != nil {
		res.StoppedReason = "cancelled by user (Ctrl+C)"
		res.ErrorCategory = "cancelled"
	}
	if res.Complete {
		res.SectionsCompleted = []string{"media"}
	}
	stats, _ := layout.SummarizeFolder(archiveDir)
	if !opts.Flat {
		_ = layout.WriteIndexMarkdown(archiveDir, folderName, res.UserID, stats, time.Now().UTC())
	}
	if !opts.NoGallery && ctx.Err() == nil && (res.Downloaded > 0 || res.Skipped > 0) {
		if gp, gErr := gallery.GenerateStatic(archiveDir); gErr == nil {
			res.GalleryPath = gp
		}
	}
	if !opts.NoZip && res.Complete {
		zipPath := filepath.Join(opts.OutputDir, folderName+".zip")
		if _, zErr := zipper.CreateArchive(ctx, archiveDir, zipPath, nil); zErr == nil {
			res.ZipPath = zipPath
		}
	}
	if opts.WriteManifest {
		manifestPath := filepath.Join(opts.OutputDir, folderName+".manifest.json")
		m := layout.Manifest{
			Engine:            "native-go",
			Kind:              "media",
			Username:          res.Username,
			UserID:            res.UserID,
			Mode:              modeLabel(c.IsAuthenticated()),
			StartedAt:         started.UTC().Format(time.RFC3339),
			FinishedAt:        time.Now().UTC().Format(time.RFC3339),
			Complete:          res.Complete,
			SectionsRequested: res.SectionsRequested,
			SectionsCompleted: res.SectionsCompleted,
			Stats:             stats,
			Output:            archiveDir,
			Error:             res.StoppedReason,
		}
		if mErr := layout.WriteManifest(manifestPath, m); mErr == nil {
			res.ManifestPath = manifestPath
		}
	}
	res.Elapsed = time.Since(started)
	finalPhase := PhaseDone
	finalMsg := fmt.Sprintf("Media archive complete: %d saved, %d skipped, %d failed", res.Downloaded, res.Skipped, res.Failed)
	if ctx.Err() != nil {
		finalPhase = PhaseCancelled
		finalMsg = "Paused cleanly (Ctrl+C) — .part files preserved"
	} else if !res.Complete {
		finalPhase = PhaseError
		if err != nil {
			finalMsg = err.Error()
		}
	}
	emitProgress(sink, ProgressEvent{
		Phase: finalPhase, Section: "complete", SectionIndex: 1, SectionTotal: 1,
		DoneItems: done, TotalItems: int64(len(items)),
		Downloaded: res.Downloaded, Skipped: res.Skipped, Failed: res.Failed,
		TotalBytes: res.BytesDownloaded, Elapsed: res.Elapsed, Message: finalMsg,
	})
	if ctx.Err() != nil {
		return res, nil
	}
	return res, err
}

func (c *Client) saveProfileAssets(ctx context.Context, prof *ProfileInfo, archiveDir string, opts SyncOptions, downloaded, skipped, totalBytes *int64) error {
	profDir := layout.SectionFolder(archiveDir, "profile", opts.Flat)
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		return err
	}
	// profile_info.txt
	var b strings.Builder
	fmt.Fprintf(&b, "Username: %s\n", prof.Username)
	fmt.Fprintf(&b, "Full Name: %s\n", prof.FullName)
	fmt.Fprintf(&b, "User ID: %d\n", prof.ID)
	fmt.Fprintf(&b, "Verified: %t\n", prof.IsVerified)
	fmt.Fprintf(&b, "Private: %t\n", prof.IsPrivate)
	fmt.Fprintf(&b, "Category: %s\n", prof.Category)
	fmt.Fprintf(&b, "Followers: %d\n", prof.FollowerCount)
	fmt.Fprintf(&b, "Following: %d\n", prof.FollowingCount)
	fmt.Fprintf(&b, "Media Count: %d\n", prof.MediaCount)
	fmt.Fprintf(&b, "External URL: %s\n", prof.ExternalURL)
	fmt.Fprintf(&b, "\nBiography:\n%s\n", prof.Biography)
	if err := fsutil.AtomicWriteFile(filepath.Join(profDir, "profile_info.txt"), []byte(b.String()), 0o644); err != nil {
		return err
	}

	if !opts.NoMetadata && prof.Raw != nil {
		metaDir := profDir
		if !opts.Flat {
			metaDir = filepath.Join(profDir, "metadata")
		}
		if rawBytes, err := json.MarshalIndent(prof.Raw, "", "  "); err == nil {
			_ = fsutil.AtomicWriteFile(filepath.Join(metaDir, prof.Username+"_info.json"), rawBytes, 0o644)
		}
	}

	if prof.ProfilePicURL != "" {
		ext := inferExt(prof.ProfilePicURL, ".jpg")
		picPath := filepath.Join(profDir, prof.Username+"_profile_pic"+ext)
		if fi, err := os.Stat(picPath); err == nil && fi.Size() > 0 {
			atomic.AddInt64(skipped, 1)
			return nil
		}
		dr, err := c.DownloadFile(ctx, prof.ProfilePicURL, picPath, nil)
		if err != nil {
			return err
		}
		atomic.AddInt64(downloaded, 1)
		atomic.AddInt64(totalBytes, dr.Bytes)
	}
	return nil
}

func (c *Client) fetchProfileAuto(ctx context.Context, username string) (*ProfileInfo, []MediaItem, string, bool, bool, error) {
	if c.IsAuthenticated() {
		doc, err := c.FetchWebProfile(ctx, username)
		if err == nil {
			prof, items, cursor, hasNext := ParseProfileFromWebInfo(doc)
			if prof != nil {
				return prof, items, cursor, hasNext, false, nil
			}
		}
		// Fallback to guest SSR web profile if REST web_profile_info fails (404/429/HTML).
		// Note: PolarisLoggedOutDesktopWWW* uses isolated guest cookies, so this succeeds even
		// when authenticated cookies are attached and Instagram gates /api/v1/users/web_profile_info/.
		prof, items, cursor, hasNext, pErr := c.FetchPublicProfilePage(ctx, username)
		if pErr == nil && prof != nil {
			return prof, items, cursor, hasNext, true, nil
		}
		if err != nil {
			return nil, nil, "", false, false, err
		}
		return nil, nil, "", false, false, pErr
	}

	// Unauthenticated: prefer public SSR HTML + dynamic GraphQL (works without 429/404).
	prof, items, cursor, hasNext, pErr := c.FetchPublicProfilePage(ctx, username)
	if pErr == nil && prof != nil {
		return prof, items, cursor, hasNext, true, nil
	}
	// Fallback to web_profile_info (preserves compatibility with REST mocks and public REST responses).
	doc, err := c.FetchWebProfile(ctx, username)
	if err == nil {
		prof, items, cursor, hasNext := ParseProfileFromWebInfo(doc)
		if prof != nil {
			return prof, items, cursor, hasNext, false, nil
		}
	}
	return nil, nil, "", false, false, pErr
}

func (c *Client) hydrateMediaDetails(
	ctx context.Context,
	sec string,
	items []MediaItem,
	secIdx int,
	maxWorkers int,
	emit func(ProgressPhase, string, int, string, int64, int64, float64, string),
) int {
	var indices []int
	for i := range items {
		if items[i].NeedsDetail {
			indices = append(indices, i)
		}
	}
	need := len(indices)
	if need == 0 {
		return 0
	}

	// Cap concurrent detail hydration at 3 workers to stay polite while eliminating serial latency.
	workers := maxWorkers
	if workers <= 0 || workers > 3 {
		workers = 3
	}
	// If we have not yet bootstrapped postDetailDocID/LSD, hydrate the first item serially so
	// all remaining workers can reuse the lightweight GraphQL POST path.
	c.rateMu.Lock()
	warmed := c.postDetailDocID != "" && c.webLSD != ""
	c.rateMu.Unlock()

	var done, failed atomic.Int64
	hydrateOne := func(idx int) {
		if ctx.Err() != nil {
			return
		}
		d := done.Add(1)
		orig := items[idx]
		if emit != nil {
			emit(PhaseScanning, sec, secIdx, orig.Shortcode, d, int64(need), 0,
				fmt.Sprintf("Loading full-resolution details (%d/%d)...", d, need))
		}
		full, err := c.FetchPublicMediaDetail(ctx, orig.MediaID, orig.Shortcode, sec)
		if err != nil {
			failed.Add(1)
			return
		}
		// Preserve section and any grid metadata omitted by detail response.
		if full.Caption == "" {
			full.Caption = orig.Caption
		}
		if full.PlayCount == 0 {
			full.PlayCount = orig.PlayCount
		}
		if full.LikeCount == 0 {
			full.LikeCount = orig.LikeCount
		}
		if full.CommentCnt == 0 {
			full.CommentCnt = orig.CommentCnt
		}
		if full.TakenAt.IsZero() {
			full.TakenAt = orig.TakenAt
		}
		if full.ProductType == "" {
			full.ProductType = orig.ProductType
		}
		items[idx] = full
	}

	start := 0
	if !warmed && len(indices) > 0 {
		hydrateOne(indices[0])
		start = 1
	}
	if start >= len(indices) {
		return int(failed.Load())
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for _, idx := range indices[start:] {
		i := idx
		g.Go(func() error {
			if gctx.Err() != nil {
				return gctx.Err()
			}
			hydrateOne(i)
			return nil
		})
	}
	_ = g.Wait()
	return int(failed.Load())
}

func (c *Client) collectPosts(
	ctx context.Context,
	userID int64,
	username string,
	usedPublicWeb bool,
	initial []MediaItem,
	initialCursor string,
	initialHasNext bool,
	resumeCursor string,
	opts SyncOptions,
	st *store.Store,
	archiveSet map[string]struct{},
	onCursor func(string),
	onCount func(int),
) ([]MediaItem, error) {
	items := make([]MediaItem, 0, len(initial))
	seen := make(map[string]bool, len(initial))
	addItem := func(it MediaItem) bool {
		if seen[it.PostID] {
			return false
		}
		seen[it.PostID] = true
		items = append(items, it)
		return true
	}

	cursor := resumeCursor
	if cursor == "" {
		for _, it := range initial {
			addItem(it)
		}
		if onCount != nil {
			onCount(len(items))
		}
		if !initialHasNext {
			return items, nil
		}
		if usedPublicWeb {
			cursor = initialCursor
		} else {
			// Start REST v1 /api/v1/feed/user/ from "" (deduped via seen) rather than GraphQL end_cursor.
			cursor = ""
		}
	}

	if !usedPublicWeb && userID <= 0 {
		return items, nil
	}

	seenCursors := map[string]bool{}
	emptyPages := 0
	const maxPages = 2000
	for page := 0; page < maxPages; page++ {
		if opts.MaxCount > 0 && len(items) >= opts.MaxCount {
			break
		}
		if ctx.Err() != nil {
			return items, ctx.Err()
		}
		var doc map[string]any
		var err error
		if usedPublicWeb {
			doc, err = c.FetchPublicPostsPage(ctx, username, cursor)
		} else {
			doc, err = c.FetchUserFeedPage(ctx, userID, cursor)
			if err != nil && c.IsAuthenticated() && !rverrors.IsRestriction(err) && rverrors.CategoryOf(err) != rverrors.CatRateLimited {
				if gDoc, gErr := c.FetchAuthPolarisPostsPage(ctx, username, cursor); gErr == nil {
					doc, err = gDoc, nil
				}
			}
		}
		if err != nil {
			return items, err
		}
		batch, next, more := ParseFeedResponse(doc, "posts")
		stopFast := false
		added := 0
		for _, it := range batch {
			if opts.FastUpdate && (archiveSet != nil || st != nil) && !it.IsPinned {
				if hasArchivedItem(ctx, st, archiveSet, "posts", it, opts.DedupeReels) {
					stopFast = true
					break
				}
			}
			if addItem(it) {
				added++
			}
		}
		if onCount != nil {
			onCount(len(items))
		}
		if added == 0 {
			emptyPages++
			if emptyPages >= 3 {
				break
			}
		} else {
			emptyPages = 0
		}
		if stopFast || !more || next == "" || seenCursors[next] {
			break
		}
		seenCursors[next] = true
		cursor = next
		if onCursor != nil {
			onCursor(cursor)
		}
	}
	return items, nil
}

func (c *Client) collectPagedSection(
	ctx context.Context,
	section string,
	resumeCursor string,
	opts SyncOptions,
	st *store.Store,
	archiveSet map[string]struct{},
	fetch func(cursor string) (map[string]any, error),
	onCursor func(string),
	onCount func(int),
) ([]MediaItem, error) {
	var items []MediaItem
	seen := make(map[string]bool)
	seenCursors := map[string]bool{}
	emptyPages := 0
	cursor := resumeCursor
	const maxPages = 2000

	for page := 0; page < maxPages; page++ {
		if opts.MaxCount > 0 && len(items) >= opts.MaxCount {
			break
		}
		if ctx.Err() != nil {
			return items, ctx.Err()
		}
		doc, err := fetch(cursor)
		if err != nil {
			return items, err
		}
		batch, next, more := ParseFeedResponse(doc, section)
		stopFast := false
		added := 0
		for _, it := range batch {
			if seen[it.PostID] {
				continue
			}
			if opts.FastUpdate && (archiveSet != nil || st != nil) && !it.IsPinned {
				if hasArchivedItem(ctx, st, archiveSet, section, it, opts.DedupeReels) {
					stopFast = true
					break
				}
			}
			seen[it.PostID] = true
			items = append(items, it)
			added++
		}
		if onCount != nil {
			onCount(len(items))
		}
		if added == 0 {
			emptyPages++
			if emptyPages >= 3 {
				break
			}
		} else {
			emptyPages = 0
		}
		if stopFast || !more || next == "" || seenCursors[next] {
			break
		}
		seenCursors[next] = true
		cursor = next
		if onCursor != nil {
			onCursor(cursor)
		}
	}
	return items, nil
}

func (c *Client) downloadSectionItems(
	ctx context.Context,
	section string,
	items []MediaItem,
	archiveDir string,
	hlDirs map[string]string,
	opts SyncOptions,
	st *store.Store,
	postFilePaths map[string]string,
	secIdx int,
	totalDone, totalDownloaded, totalSkipped, totalFailed, totalBytes *int64,
	emit func(ProgressPhase, string, int, string, int64, int64, float64, string),
) error {
	if len(items) == 0 {
		return nil
	}
	type slideJob struct {
		item       MediaItem
		slide      Slide
		slideCount int
		hlDir      string
		remaining  *atomic.Int32
	}

	jobs := make([]slideJob, 0, len(items))
	var batchMu sync.Mutex
	records := make([]store.MediaRecord, 0, len(items))
	notify := func(phase ProgressPhase, sec string, secIdx int, file string, fDone, fTotal int64, speed float64, msg string) {
		if emit != nil {
			emit(phase, sec, secIdx, file, fDone, fTotal, speed, msg)
		}
	}

	for _, item := range items {
		hlDir := ""
		if section == "highlights" && hlDirs != nil {
			hlDir = hlDirs[item.HighlightID]
		}
		if !opts.NoMetadata && item.Raw != nil {
			metaPath := layout.MetadataPath(archiveDir, section, opts.Flat, item.TakenAt, item.PostID, hlDir)
			// Skip redundant JSON marshal + atomic temp write when sidecar already exists.
			if fi, err := os.Stat(metaPath); err != nil || fi.Size() == 0 {
				if rawBytes, err := json.MarshalIndent(item.Raw, "", "  "); err == nil {
					_ = fsutil.AtomicWriteFile(metaPath, rawBytes, 0o644)
				}
			}
		}
		sc := len(item.Slides)
		if sc == 0 {
			atomic.AddInt64(totalDone, 1)
			notify(PhaseDownload, section, secIdx, "", 0, 0, 0, "")
			continue
		}
		rem := &atomic.Int32{}
		rem.Store(int32(sc))
		for _, sl := range item.Slides {
			jobs = append(jobs, slideJob{
				item:       item,
				slide:      sl,
				slideCount: sc,
				hlDir:      hlDir,
				remaining:  rem,
			})
		}
	}

	if len(jobs) == 0 {
		return nil
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(opts.MaxWorkers)

	for _, job := range jobs {
		j := job
		g.Go(func() error {
			if gctx.Err() != nil {
				return gctx.Err()
			}
			it := j.item
			sl := j.slide
			defer func() {
				if j.remaining.Add(-1) == 0 {
					atomic.AddInt64(totalDone, 1)
					notify(PhaseDownload, section, secIdx, "", 0, 0, 0, "")
				}
			}()

			entryKey := store.ArchiveKey(section, it.PostID, sl.MediaID, opts.DedupeReels)
			dest := layout.MediaDestPath(archiveDir, section, opts.Flat, it.TakenAt, it.PostID, sl.MediaID, sl.Index, j.slideCount, sl.Primary.Ext, false, j.hlDir)

			// Skip if already present and non-empty
			if fi, err := os.Stat(dest); err == nil && fi.Size() > 0 {
				if section == "posts" && postFilePaths != nil && sl.Index == 1 {
					batchMu.Lock()
					postFilePaths[it.PostID] = dest
					batchMu.Unlock()
				}
				atomic.AddInt64(totalSkipped, 1)
				return nil
			}

			// Hardlink deduplication: if a reel was already saved under 01_posts/, link it into 02_reels/ with 0 extra disk bytes.
			if opts.HardlinkDedupe && opts.DedupeReels && section == "reels" && postFilePaths != nil {
				batchMu.Lock()
				srcExisting := postFilePaths[it.PostID]
				batchMu.Unlock()
				if srcExisting != "" {
					if fi, sErr := os.Stat(srcExisting); sErr == nil && fi.Size() > 0 {
						if _, lErr := dedupe.HardlinkOrCopy(srcExisting, dest); lErr == nil {
							atomic.AddInt64(totalSkipped, 1)
							return nil
						}
					}
				}
			}

			fileName := filepath.Base(dest)
			chunkCB := func(done, total int64, speed float64) {
				notify(PhaseDownload, section, secIdx, fileName, done, total, speed, "Downloading "+fileName)
			}
			var dr DownloadResult
			var err error
			if dv, da, useDASH := shouldPreferDASH(sl, opts.FFmpegPath); useDASH {
				dr, err = c.downloadAndMuxDASH(gctx, opts.FFmpegPath, dv, da, dest, chunkCB)
				if err != nil && gctx.Err() == nil && sl.Primary.URL != "" {
					// Graceful fallback to progressive MP4 if FFmpeg remux fails.
					dr, err = c.DownloadFile(gctx, sl.Primary.URL, dest, chunkCB)
				}
			} else {
				dr, err = c.DownloadFile(gctx, sl.Primary.URL, dest, chunkCB)
			}
			if err != nil && opts.UseYTDLPFallback && opts.YTDLPPath != "" && it.Shortcode != "" && gctx.Err() == nil {
				// Optional external yt-dlp fallback for a failed individual item.
				fallbackURL := "https://www.instagram.com/p/" + it.Shortcode + "/"
				if saved, _, yErr := companions.FallbackYTDLP(gctx, opts.YTDLPPath, fallbackURL, opts.CookiesFile, filepath.Dir(dest)); yErr == nil && saved != "" {
					if fi, sErr := os.Stat(saved); sErr == nil && fi.Size() > 0 {
						dest = saved
						dr = DownloadResult{Bytes: fi.Size()}
						err = nil
					}
				}
			}
			if err != nil {
				if gctx.Err() != nil {
					return gctx.Err()
				}
				atomic.AddInt64(totalFailed, 1)
				notify(PhaseDownload, section, secIdx, fileName, 0, 0, 0, "Failed: "+err.Error())
				return nil
			}
			atomic.AddInt64(totalDownloaded, 1)
			atomic.AddInt64(totalBytes, dr.Bytes)

			// Record saved post file path so subsequent Reels hardlink with 0 extra disk usage.
			if section == "posts" && postFilePaths != nil && sl.Index == 1 {
				batchMu.Lock()
				postFilePaths[it.PostID] = dest
				batchMu.Unlock()
			}

			// Optional companion post-processing (best-effort, non-fatal).
			if opts.EmbedMetadata && opts.ExifToolPath != "" && gctx.Err() == nil {
				_ = companions.EmbedMetadata(gctx, opts.ExifToolPath, dest, companions.MetadataFields{
					Caption:   it.Caption,
					Username:  it.OwnerUser,
					Shortcode: it.Shortcode,
					Location:  it.Location,
					TakenAt:   it.TakenAt,
				})
			}
			if sl.IsVideo && gctx.Err() == nil {
				if opts.ExtractAudio && opts.FFmpegPath != "" {
					m4aDest := strings.TrimSuffix(dest, filepath.Ext(dest)) + ".m4a"
					_ = companions.ExtractAudio(gctx, opts.FFmpegPath, dest, m4aDest)
				}
				if opts.Transcribe && opts.WhisperPath != "" {
					_, _ = companions.Transcribe(gctx, opts.WhisperPath, dest, filepath.Dir(dest))
				}
			}

			// Optional video thumbnail
			if !opts.NoThumbnails && sl.IsVideo && sl.Thumbnail.URL != "" {
				thumbDest := layout.MediaDestPath(archiveDir, section, opts.Flat, it.TakenAt, it.PostID, sl.MediaID, sl.Index, j.slideCount, sl.Thumbnail.Ext, true, j.hlDir)
				if fi, err := os.Stat(thumbDest); err != nil || fi.Size() == 0 {
					if tdr, tErr := c.DownloadFile(gctx, sl.Thumbnail.URL, thumbDest, nil); tErr == nil {
						atomic.AddInt64(totalBytes, tdr.Bytes)
					}
				}
			}

			rel, _ := filepath.Rel(archiveDir, dest)
			mtype := "image"
			if sl.IsVideo {
				mtype = "video"
			}
			batchMu.Lock()
			records = append(records, store.MediaRecord{
				Entry:      entryKey,
				Section:    section,
				PostID:     it.PostID,
				MediaID:    sl.MediaID,
				Shortcode:  it.Shortcode,
				RelPath:    filepath.ToSlash(rel),
				SHA256:     dr.SHA256,
				SizeBytes:  dr.Bytes,
				MediaType:  mtype,
				TakenAt:    it.TakenAt.Unix(),
				ArchivedAt: time.Now().UTC().Unix(),
			})
			batchMu.Unlock()
			return nil
		})
	}

	err := g.Wait()
	if st != nil && len(records) > 0 {
		_ = st.RecordMediaBatch(context.Background(), records)
	}
	return err
}

func filterItems(items []MediaItem, opts SyncOptions, section string, postIDs map[string]bool) []MediaItem {
	// Deterministic newest-first ordering
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].TakenAt.After(items[j].TakenAt)
	})
	out := make([]MediaItem, 0, len(items))
	for _, it := range items {
		if opts.DedupeReels && section == "reels" && postIDs[it.PostID] {
			continue
		}
		if opts.Since != nil && !it.TakenAt.IsZero() && it.TakenAt.Before(*opts.Since) {
			continue
		}
		if opts.Until != nil && !it.TakenAt.IsZero() && it.TakenAt.After(*opts.Until) {
			continue
		}
		if opts.OnlyVideos && !it.IsVideo {
			continue
		}
		if opts.OnlyPhotos && it.IsVideo {
			continue
		}
		out = append(out, it)
		if opts.MaxCount > 0 && len(out) >= opts.MaxCount {
			break
		}
	}
	return out
}

func hasArchivedItem(ctx context.Context, st *store.Store, archiveSet map[string]struct{}, section string, it MediaItem, dedupeReels bool) bool {
	if archiveSet != nil {
		if len(it.Slides) > 0 {
			for _, sl := range it.Slides {
				key := store.ArchiveKey(section, it.PostID, sl.MediaID, dedupeReels)
				if _, ok := archiveSet[key]; ok {
					return true
				}
			}
		}
		key := store.ArchiveKey(section, it.PostID, it.MediaID, dedupeReels)
		_, ok := archiveSet[key]
		return ok
	}
	if len(it.Slides) > 0 {
		for _, sl := range it.Slides {
			key := store.ArchiveKey(section, it.PostID, sl.MediaID, dedupeReels)
			if ok, _ := st.HasEntry(ctx, key); ok {
				return true
			}
		}
	}
	key := store.ArchiveKey(section, it.PostID, it.MediaID, dedupeReels)
	ok, _ := st.HasEntry(ctx, key)
	return ok
}

func modeLabel(auth bool) string {
	if auth {
		return "authenticated"
	}
	return "public"
}

func emitProgress(sink ProgressSink, ev ProgressEvent) {
	if sink != nil {
		sink.OnProgress(ev)
	}
}
