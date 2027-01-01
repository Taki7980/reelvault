package instagram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

	if t.Kind == target.KindShare {
		emitProgress(sink, ProgressEvent{
			Phase:   PhaseLookup,
			Message: "Resolving share link " + t.Raw + "...",
		})
		resolved, err := c.ResolveShareURL(ctx, t.Raw)
		if err != nil {
			return summary, err
		}
		t = resolved
	}

	if t.Kind == target.KindHighlight {
		if !c.IsAuthenticated() {
			return summary, rverrors.New(rverrors.CatAuthRequired, "highlight links require cookies.txt authentication", nil)
		}
		doc, err := c.FetchReelsMedia(ctx, "highlight:"+t.HighlightID)
		if err != nil {
			return summary, err
		}
		items := ParseReelsMedia(doc, "highlights", "highlight:"+t.HighlightID)
		if len(items) == 0 {
			return summary, rverrors.New(rverrors.CatNotFound, fmt.Sprintf("highlight %s not found or empty", t.HighlightID), nil)
		}
		summary.SingleMedia = &items[0]
		summary.PostsCount = CountEstimate{Known: true, Exact: true, Count: int64(len(items))}
		return summary, nil
	}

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
	var initialCursor string
	var usedPublicWeb bool

	if t.Kind == target.KindUserID {
		if !c.IsAuthenticated() {
			return summary, rverrors.New(rverrors.CatAuthRequired, "numeric user ID lookup requires cookies.txt authentication", nil)
		}
		doc, err := c.FetchUserInfoByID(ctx, t.UserID)
		if err != nil {
			return summary, err
		}
		prof, initialPosts, initialCursor, hasNext = ParseProfileFromWebInfo(doc)
	} else {
		var err error
		prof, initialPosts, initialCursor, hasNext, usedPublicWeb, err = c.fetchProfileAuto(ctx, t.Username)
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
	hasNext = hasNext || postsCount < prof.MediaCount || prof.MediaCount == 0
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
		items, err := c.collectPosts(ctx, prof.ID, prof.Username, usedPublicWeb, initialPosts, initialCursor, true, SyncOptions{MaxCount: limit}, nil, nil, nil)
		postsCount = int64(len(items))
		partial = err != nil || postsCount < prof.MediaCount || (!fullPreview && postsCount >= int64(limit))
		if err != nil {
			summary.Warnings = append(summary.Warnings, "Posts preview stopped early: "+err.Error())
		}
		videoCount, carouselCount = 0, 0
		for _, it := range items {
			if it.IsVideo {
				videoCount++
			}
			if len(it.Slides) > 1 {
				carouselCount++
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
		SectionItems:  make(map[string]int64),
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

	// Resolve /share/ links to their real post, reel, or profile target.
	if t.Kind == target.KindShare {
		emitProgress(sink, ProgressEvent{Phase: PhaseLookup, Section: "share", Message: "Resolving share link " + t.Raw + "..."})
		resolved, err := c.ResolveShareURL(ctx, t.Raw)
		if err != nil {
			return res, err
		}
		t = resolved
	}

	// Single highlight album link (/stories/highlights/<id>/)
	if t.Kind == target.KindHighlight {
		return c.syncHighlightTarget(ctx, t, opts, sink, started, res)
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

	sections := opts.Sections
	if len(sections) == 0 {
		sections = target.ResolveSections(nil, nil, c.IsAuthenticated())
	}
	res.SectionsRequested = sections

	// Resolve archive folder (matches ReelVault naming)
	folderName := fsutil.SanitizeFilename(prof.Username, 80)
	if opts.Flat {
		folderName = fmt.Sprintf("instagram-%d-%s", prof.ID, modeLabel(c.IsAuthenticated()))
	}
	archiveDir, err := opts.archiveFolder(folderName)
	if err != nil {
		return res, err
	}
	res.ArchiveDir = archiveDir

	// Rescan from the head. A discovery cursor cannot prove files reached disk.
	var st *store.Store
	var archiveSet map[string]struct{}
	if !opts.NoResume && !opts.ZipOnly {
		cache, err := store.IndexDir(opts.OutputDir)
		if err != nil {
			return res, err
		}
		res.DBPath = filepath.Join(cache, folderName+".reelvault.sqlite3")
		st, err = store.Open(res.DBPath)
		if err != nil {
			return res, fmt.Errorf("open sqlite store: %w", err)
		}
		defer st.Close()
		if opts.FastUpdate {
			archiveSet, _ = st.LoadEntrySet(ctx)
		}

	}

	// Track known post IDs (and optionally file paths) for --dedupe-reels / --hardlink-dedupe
	layoutMode := layout.NormalizeLayout(opts.Layout, opts.Flat)
	postIDsForDedupe := make(map[string]bool)
	postFilePaths := make(map[string]string)
	if opts.DedupeReels {
		if existing, err := layout.CollectValidMediaIDs(layout.SectionFolderWithLayout(archiveDir, "posts", layoutMode)); err == nil {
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
			Phase:     PhaseWaiting,
			Section:   sec,
			WaitUntil: time.Now().Add(wait),
			Message:   fmt.Sprintf("%s — waiting %s before retry (%v)", label, wait.Round(time.Second), rErr),
		})
	})
	defer c.SetOnRetry(nil)

	var cachedPosts []MediaItem
	var catalogItems []layout.CatalogEntry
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

		switch sec {
		case "posts":
			items, fetchErr = c.collectPosts(ctx, prof.ID, prof.Username, usedPublicWeb, initialPosts, initialCursor, initialHasNext || int64(len(initialPosts)) < prof.MediaCount || prof.MediaCount == 0, opts, st, archiveSet, func(n int) {
				emit(PhaseScanning, sec, secIdx+1, "", 0, 0, 0, fmt.Sprintf("Discovered %d posts...", n))
			})
			for _, it := range items {
				postIDsForDedupe[it.PostID] = true
			}
			cachedPosts = items
		case "reels":
			useAuthReelsGQL := false
			items, fetchErr = c.collectPagedSection(ctx, sec, nil, "", opts, st, archiveSet, func(cur string) (map[string]any, error) {
				if usedPublicWeb {
					return c.FetchPublicReelsPage(ctx, prof.Username, cur)
				}
				if useAuthReelsGQL {
					return c.FetchAuthPolarisReelsPage(ctx, prof.ID, prof.Username, cur)
				}
				doc, err := c.FetchClipsPage(ctx, prof.ID, cur)
				if err != nil && c.IsAuthenticated() && !rverrors.IsRestriction(err) && rverrors.CategoryOf(err) != rverrors.CatRateLimited {
					// Switching from REST to GraphQL mid-pagination requires a GraphQL cursor, so start from head;
					// collectPagedSection's seen map deduplicates already-collected reels.
					gCur := cur
					if gCur != "" {
						gCur = ""
					}
					if gDoc, gErr := c.FetchAuthPolarisReelsPage(ctx, prof.ID, prof.Username, gCur); gErr == nil {
						useAuthReelsGQL = true
						return gDoc, nil
					}
				}
				return doc, err
			}, func(n int) {
				emit(PhaseScanning, sec, secIdx+1, "", 0, 0, 0, fmt.Sprintf("Discovered %d reels...", n))
			})
			// Fetch trial reels when authenticated (best-effort; ignores non-restriction 404/403).
			if c.IsAuthenticated() && !usedPublicWeb && !rverrors.IsRestriction(fetchErr) && rverrors.CategoryOf(fetchErr) != rverrors.CatRateLimited {
				if trialItems, tErr := c.collectTrialReels(ctx, prof.ID, opts, st, archiveSet); tErr == nil && len(trialItems) > 0 {
					seenReels := make(map[string]bool, len(items))
					for _, it := range items {
						seenReels[it.PostID] = true
					}
					for _, tr := range trialItems {
						tr.IsTrial = true
						if !seenReels[tr.PostID] {
							seenReels[tr.PostID] = true
							items = append(items, tr)
						}
					}
				}
			}
		case "reposts":
			if !c.IsAuthenticated() {
				res.SectionErrors[sec] = "auth_required: attach cookies.txt to archive reposts"
				continue
			}
			items, fetchErr = c.collectPagedSection(ctx, sec, nil, "", opts, st, archiveSet, func(cur string) (map[string]any, error) {
				return c.FetchAuthRepostsPage(ctx, prof.ID, prof.Username, cur)
			}, func(n int) {
				emit(PhaseScanning, sec, secIdx+1, "", 0, 0, 0, fmt.Sprintf("Discovered %d reposts...", n))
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
			items, fetchErr = c.collectPagedSection(ctx, sec, nil, "", opts, st, archiveSet, func(cur string) (map[string]any, error) {
				return c.FetchTaggedPage(ctx, prof.ID, cur)
			}, nil)
		case "saved":
			if !c.IsAuthenticated() {
				res.SectionErrors[sec] = "auth_required: attach cookies.txt to archive saved posts"
				continue
			}
			items, fetchErr = c.collectPagedSection(ctx, sec, nil, "", opts, st, archiveSet, func(cur string) (map[string]any, error) {
				return c.FetchSavedPage(ctx, cur)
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
				allPosts, pErr := c.collectPosts(ctx, prof.ID, prof.Username, false, initialPosts, initialCursor, initialHasNext, opts, st, archiveSet, nil)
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

		if fetchErr == nil && (!opts.FastUpdate || opts.ZipOnly) && opts.MaxCount == 0 {
			expected := map[string]int64{"posts": prof.MediaCount, "reels": prof.ClipsCount}[sec]
			if int64(len(items)) < expected {
				fetchErr = fmt.Errorf("Instagram returned %d of %d %s. Check access and retry", len(items), expected, sec)
			}
		}
		// Save highlight covers & title.txt (only organized layout uses per-highlight subfolders)
		hlDirs := make(map[string]string, len(highlights))
		hlTitles := make(map[string]string, len(highlights))
		for _, h := range highlights {
			if ctx.Err() != nil {
				break
			}
			hlTitles[h.ID] = h.Title
			hd := layout.HighlightFolderWithLayout(archiveDir, h.Index, h.Title, h.ID, layoutMode)
			hlDirs[h.ID] = hd
			if layoutMode == layout.LayoutOrganized {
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
			if fetchErr == nil {
				fetchErr = fmt.Errorf("missing full media for %d items. Retry to finish", hydrateFailed)
			}
			// Keep photos/carousels that already have downloadable media URLs; only drop items
			// with no usable media (e.g. unhydrated videos that only have a thumbnail image).
			toDownload = slices.DeleteFunc(toDownload, func(it MediaItem) bool {
				return it.NeedsDetail && !hasDownloadableMedia(it)
			})
		}

		// Adjust total expected dynamically as real counts are discovered
		if curExp := atomic.LoadInt64(&totalExpected); atomic.LoadInt64(&totalDone)+int64(len(toDownload)) > curExp {
			atomic.StoreInt64(&totalExpected, atomic.LoadInt64(&totalDone)+int64(len(toDownload)))
		}

		// Download section media concurrently with bounded errgroup + URL-refresh retry passes
		prevSaved := atomic.LoadInt64(&totalDownloaded) + atomic.LoadInt64(&totalSkipped)
		secCatalog, secUnavail, dlErr := c.downloadSectionItems(ctx, sec, toDownload, archiveDir, hlDirs, hlTitles, opts, st, postFilePaths, secIdx+1, &totalDone, &totalDownloaded, &totalSkipped, &totalFailed, &totalBytes, emit, sink)
		catalogItems = append(catalogItems, secCatalog...)
		res.Unavailable = append(res.Unavailable, secUnavail...)
		res.SectionItems[sec] = (atomic.LoadInt64(&totalDownloaded) + atomic.LoadInt64(&totalSkipped)) - prevSaved

		if fetchErr != nil {
			res.SectionErrors[sec] = fetchErr.Error()
			if rverrors.IsRestriction(fetchErr) || rverrors.CategoryOf(fetchErr) == rverrors.CatRateLimited {
				if sec == "posts" || sec == "reels" || sec == "tagged" || sec == "saved" {
					stoppedByRestriction = true
					res.StoppedReason = fetchErr.Error()
					res.ErrorCategory = string(rverrors.CategoryOf(fetchErr))
				}
			}
		} else if dlErr != nil && !errors.Is(dlErr, context.Canceled) {
			res.SectionErrors[sec] = dlErr.Error()
		} else if ctx.Err() == nil {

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

	// Write catalog.json, offline gallery.html, rich INDEX.md, FTS5 search index & optional manifest.json
	profSummary := layout.ProfileSummary{
		Username:    prof.Username,
		FullName:    prof.FullName,
		UserID:      prof.ID,
		Biography:   prof.Biography,
		ExternalURL: prof.ExternalURL,
		Followers:   prof.FollowerCount,
		Following:   prof.FollowingCount,
		MediaCount:  prof.MediaCount,
		Verified:    prof.IsVerified,
		Private:     prof.IsPrivate,
		Layout:      layoutMode,
	}
	if !opts.NoMetadata && ctx.Err() == nil && len(catalogItems) > 0 {
		if cp, cErr := layout.WriteCatalogJSON(archiveDir, layout.Catalog{
			GeneratedAt: time.Now().UTC().Format(time.RFC3339),
			Profile:     profSummary,
			Items:       catalogItems,
		}); cErr == nil {
			res.CatalogPath = cp
			profSummary.HasCatalog = true
		}
	}
	if !opts.NoGallery && ctx.Err() == nil && (res.Downloaded > 0 || res.Skipped > 0) {
		if gp, gErr := gallery.GenerateStaticWithTitle(archiveDir, prof.Username); gErr == nil {
			res.GalleryPath = gp
			profSummary.HasGallery = true
		}
	}
	stats, _ := layout.SummarizeFolder(archiveDir)
	if !opts.Flat {
		_ = layout.WriteRichIndexMarkdown(archiveDir, profSummary, stats, time.Now().UTC())
	}
	if st != nil && ctx.Err() == nil {
		_, _ = st.RebuildFTSFromArchive(ctx, archiveDir, prof.Username)
	}

	// Optional streaming ZIP_STORED archive (never overwrite previous ZIP if incomplete/cancelled!)
	if opts.ZipOnly && res.Complete {
		zipPath := filepath.Join(opts.OutputDir, folderName+".zip")
		emit(PhaseZip, "zip", len(sections), filepath.Base(zipPath), 0, stats.TotalBytes, 0, "Creating streaming ZIP archive...")
		res.finishZip(ctx, zipPath, func(p zipper.Progress) {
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
			Output:            res.OutputPath(),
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
	// Preserve "reels" for direct /reel/ (including trial reel) links so public detail/embed fallbacks check /reel/{code}/.
	fetchSection := "posts"
	if t.MediaKind == target.MediaReel {
		fetchSection = "reels"
	}
	var items []MediaItem
	if c.IsAuthenticated() {
		if doc, rErr := c.FetchMediaInfo(ctx, mid); rErr == nil {
			items, _, _ = ParseFeedResponse(doc, fetchSection)
		}
		if len(items) == 0 {
			it, pErr := c.FetchPublicMediaDetail(ctx, fmt.Sprintf("%d", mid), t.Shortcode, fetchSection)
			if pErr != nil {
				return res, pErr
			}
			items = []MediaItem{it}
		}
	} else {
		it, pErr := c.FetchPublicMediaDetail(ctx, fmt.Sprintf("%d", mid), t.Shortcode, fetchSection)
		if pErr == nil {
			items = []MediaItem{it}
		} else {
			doc, rErr := c.FetchMediaInfo(ctx, mid)
			if rErr != nil {
				return res, pErr
			}
			items, _, _ = ParseFeedResponse(doc, fetchSection)
		}
	}
	folderName := fmt.Sprintf("media_%s_%s", t.MediaKind, t.Shortcode)
	if len(items) > 0 && items[0].NeedsDetail {
		if c.hydrateMediaDetails(ctx, fetchSection, items, 1, opts.MaxWorkers, nil) > 0 {
			return res, fmt.Errorf("incomplete media for %s", t.Shortcode)
		}
	}
	if len(items) == 0 && opts.UseYTDLPFallback && opts.YTDLPPath != "" && t.Shortcode != "" {
		destDir, dErr := opts.archiveFolder(folderName)
		if dErr != nil {
			return res, dErr
		}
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
				if gp, gErr := gallery.GenerateStaticWithTitle(destDir, folderName); gErr == nil {
					res.GalleryPath = gp
				}
			}
			if opts.ZipOnly {
				res.finishZip(ctx, filepath.Join(opts.OutputDir, folderName+".zip"), nil)
				if !res.Complete {
					return res, fmt.Errorf("ZIP export: %v", res.SectionErrors)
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
	archiveDir, dirErr := opts.archiveFolder(folderName)
	if dirErr != nil {
		return res, dirErr
	}
	res.ArchiveDir = archiveDir
	res.Username = items[0].OwnerUser
	res.UserID = items[0].OwnerID
	res.SectionsRequested = []string{"media"}

	var done, downloaded, skipped, failed, totalBytes int64
	singleCatalog, singleUnavail, err := c.downloadSectionItems(ctx, fetchSection, items, archiveDir, nil, nil, opts, nil, nil, 1, &done, &downloaded, &skipped, &failed, &totalBytes,
		func(phase ProgressPhase, sec string, secIdx int, file string, fDone, fTotal int64, speed float64, msg string) {
			emitProgress(sink, ProgressEvent{
				Phase: phase, Section: sec, SectionIndex: 1, SectionTotal: 1,
				DoneItems: atomic.LoadInt64(&done), TotalItems: int64(len(items)),
				Downloaded: atomic.LoadInt64(&downloaded), Skipped: atomic.LoadInt64(&skipped), Failed: atomic.LoadInt64(&failed),
				CurrentFile: file, FileDoneBytes: fDone, FileTotalBytes: fTotal, TotalBytes: atomic.LoadInt64(&totalBytes),
				SpeedBPS: speed, Elapsed: time.Since(started), Message: msg,
			})
		}, sink)
	res.Unavailable = append(res.Unavailable, singleUnavail...)
	if res.SectionItems != nil {
		res.SectionItems[fetchSection] = downloaded + skipped
	}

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
	singleSummary := layout.ProfileSummary{
		Username: folderName,
		UserID:   res.UserID,
		Layout:   layout.NormalizeLayout(opts.Layout, opts.Flat),
	}
	if !opts.NoMetadata && ctx.Err() == nil && len(singleCatalog) > 0 {
		if cp, cErr := layout.WriteCatalogJSON(archiveDir, layout.Catalog{
			GeneratedAt: time.Now().UTC().Format(time.RFC3339),
			Profile:     singleSummary,
			Items:       singleCatalog,
		}); cErr == nil {
			res.CatalogPath = cp
			singleSummary.HasCatalog = true
		}
	}
	if !opts.NoGallery && ctx.Err() == nil && (res.Downloaded > 0 || res.Skipped > 0) {
		title := res.Username
		if title == "" {
			title = folderName
		}
		if gp, gErr := gallery.GenerateStaticWithTitle(archiveDir, title); gErr == nil {
			res.GalleryPath = gp
			singleSummary.HasGallery = true
		}
	}
	stats, _ := layout.SummarizeFolder(archiveDir)
	if !opts.Flat {
		_ = layout.WriteRichIndexMarkdown(archiveDir, singleSummary, stats, time.Now().UTC())
	}
	if opts.ZipOnly && res.Complete {
		res.finishZip(ctx, filepath.Join(opts.OutputDir, folderName+".zip"), nil)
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
			Output:            res.OutputPath(),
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
	layoutMode := layout.NormalizeLayout(opts.Layout, opts.Flat)
	profDir := layout.SectionFolderWithLayout(archiveDir, "profile", layoutMode)
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		return err
	}
	// Clean, structured profile_info.txt
	var b strings.Builder
	fmt.Fprintf(&b, "Username:    @%s\n", prof.Username)
	if prof.FullName != "" {
		fmt.Fprintf(&b, "Full Name:   %s\n", prof.FullName)
	}
	if prof.ID > 0 {
		fmt.Fprintf(&b, "User ID:     %d\n", prof.ID)
	}
	fmt.Fprintf(&b, "Profile URL: https://www.instagram.com/%s/\n", prof.Username)
	fmt.Fprintf(&b, "Visibility:  %s", map[bool]string{true: "Private", false: "Public"}[prof.IsPrivate])
	if prof.IsVerified {
		b.WriteString(" (Verified)")
	}
	b.WriteString("\n")
	if prof.Category != "" {
		fmt.Fprintf(&b, "Category:    %s\n", prof.Category)
	}
	fmt.Fprintf(&b, "Followers:   %d\n", prof.FollowerCount)
	fmt.Fprintf(&b, "Following:   %d\n", prof.FollowingCount)
	fmt.Fprintf(&b, "Media Count: %d\n", prof.MediaCount)
	if prof.ExternalURL != "" {
		fmt.Fprintf(&b, "Website:     %s\n", prof.ExternalURL)
	}
	fmt.Fprintf(&b, "Archived:    %s\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))
	if bio := strings.TrimSpace(prof.Biography); bio != "" {
		fmt.Fprintf(&b, "\nBiography:\n%s\n", bio)
	}
	if err := fsutil.AtomicWriteFile(filepath.Join(profDir, "profile_info.txt"), []byte(b.String()), 0o644); err != nil {
		return err
	}

	if !opts.NoMetadata && prof.Raw != nil {
		metaDir := profDir
		if layoutMode == layout.LayoutClean {
			metaDir = filepath.Join(archiveDir, ".meta", "metadata", "profile")
		} else if layoutMode == layout.LayoutOrganized {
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
		var full MediaItem
		var bestPartial MediaItem
		var err error
		if c.IsAuthenticated() {
			id := asInt64(orig.MediaID)
			if id == 0 && orig.Shortcode != "" {
				if derived, sErr := target.ShortcodeToMediaID(orig.Shortcode); sErr == nil {
					id = derived
				}
			}
			if id > 0 {
				doc, detailErr := c.FetchMediaInfo(ctx, id)
				if rverrors.IsRestriction(detailErr) || rverrors.CategoryOf(detailErr) == rverrors.CatRateLimited {
					failed.Add(1)
					return
				}
				if detailErr == nil {
					media, _, _ := ParseFeedResponse(doc, sec)
					if len(media) > 0 {
						if !media[0].NeedsDetail {
							full = media[0]
						} else if len(media[0].Slides) > len(bestPartial.Slides) {
							bestPartial = media[0]
						}
					}
				}
			}
		}
		if full.PostID == "" {
			cand, pubErr := c.FetchPublicMediaDetail(ctx, orig.MediaID, orig.Shortcode, sec)
			if pubErr == nil && !cand.NeedsDetail {
				full = cand
			} else {
				err = pubErr
				if pubErr == nil && len(cand.Slides) > len(bestPartial.Slides) {
					bestPartial = cand
				}
			}
		}
		sameItem := func(cand MediaItem) bool {
			if orig.PostID == "" || cand.PostID == "" || orig.PostID == cand.PostID {
				return true
			}
			return orig.Shortcode != "" && cand.Shortcode != "" && orig.Shortcode == cand.Shortcode
		}
		mergeMeta := func(dst *MediaItem) {
			if dst.PostID == "" {
				dst.PostID = orig.PostID
			}
			if dst.MediaID == "" {
				dst.MediaID = orig.MediaID
			}
			if dst.Caption == "" {
				dst.Caption = orig.Caption
			}
			if dst.PlayCount == 0 {
				dst.PlayCount = orig.PlayCount
			}
			if dst.LikeCount == 0 {
				dst.LikeCount = orig.LikeCount
			}
			if dst.CommentCnt == 0 {
				dst.CommentCnt = orig.CommentCnt
			}
			if dst.TakenAt.IsZero() {
				dst.TakenAt = orig.TakenAt
			}
			if dst.ProductType == "" {
				dst.ProductType = orig.ProductType
			}
		}
		expectedSlides := max(int64(len(orig.Slides)), asInt64(orig.Raw["carousel_media_count"]),
			int64(len(asSlice(orig.Raw["carousel_media"]))), int64(len(asSlice(nestedVal(orig.Raw, "edge_sidecar_to_children", "edges")))))
		if err != nil || full.PostID == "" || full.NeedsDetail || !sameItem(full) ||
			int64(len(full.Slides)) < expectedSlides || (orig.IsVideo && !full.IsVideo) {
			// If we retrieved a better partial payload (e.g. most slides of a carousel), keep its slides
			// while still counting this item as partially hydrated.
			if bestPartial.PostID != "" && sameItem(bestPartial) && len(bestPartial.Slides) > len(orig.Slides) &&
				(!orig.IsVideo || hasDownloadableMedia(bestPartial)) {
				mergeMeta(&bestPartial)
				bestPartial.NeedsDetail = true
				items[idx] = bestPartial
			}
			failed.Add(1)
			return
		}
		mergeMeta(&full)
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
	opts SyncOptions,
	st *store.Store,
	archiveSet map[string]struct{},
	onCount func(int),
) ([]MediaItem, error) {
	if !initialHasNext {
		return initial, nil
	}
	if !usedPublicWeb && userID <= 0 {
		return initial, errors.New("missing profile ID for pagination")
	}
	// REST and embedded GraphQL cursors differ.
	if !usedPublicWeb {
		initialCursor = ""
	}
	useAuthGQL := false
	return c.collectPagedSection(ctx, "posts", initial, initialCursor, opts, st, archiveSet, func(cursor string) (map[string]any, error) {
		if usedPublicWeb {
			return c.FetchPublicPostsPage(ctx, username, cursor)
		}
		if useAuthGQL {
			return c.FetchAuthPolarisPostsPage(ctx, username, cursor)
		}
		doc, err := c.FetchUserFeedPage(ctx, userID, cursor)
		if err != nil && c.IsAuthenticated() && !rverrors.IsRestriction(err) && rverrors.CategoryOf(err) != rverrors.CatRateLimited {
			gCur := cursor
			if gCur != "" {
				gCur = ""
			}
			if gDoc, gErr := c.FetchAuthPolarisPostsPage(ctx, username, gCur); gErr == nil {
				useAuthGQL = true
				doc, err = gDoc, nil
			}
		}
		return doc, err
	}, onCount)
}

// hasDownloadableMedia reports whether an item has at least one real media URL to download
// (preventing a video thumbnail from being saved as a substitute for a missing video).
func hasDownloadableMedia(it MediaItem) bool {
	if len(it.Slides) == 0 {
		return false
	}
	if it.IsVideo && len(it.Slides) == 1 {
		return it.Slides[0].Primary.URL != "" && it.Slides[0].Primary.IsVideo
	}
	for _, sl := range it.Slides {
		if sl.Primary.URL != "" && (!sl.IsVideo || sl.Primary.IsVideo) {
			return true
		}
	}
	return false
}

func (c *Client) collectPagedSection(
	ctx context.Context,
	section string,
	initial []MediaItem, cursor string,
	opts SyncOptions,
	st *store.Store,
	archiveSet map[string]struct{},
	fetch func(cursor string) (map[string]any, error),
	onCount func(int),
) ([]MediaItem, error) {
	var items []MediaItem
	seen := make(map[string]int)
	for _, it := range initial {
		if _, exists := seen[it.PostID]; !exists {
			seen[it.PostID] = len(items)
			items = append(items, it)
		}
	}
	seenCursors := map[string]bool{cursor: true}
	for {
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
		batch, next, more, valid := parseFeedPage(doc, section)
		if !valid {
			return items, fmt.Errorf("Instagram returned an unrecognized %s page after %d items", section, len(items))
		}
		stopFast := false
		for _, it := range batch {
			if idx, exists := seen[it.PostID]; exists {
				// The profile grid can contain only a preview of a later feed item.
				if items[idx].NeedsDetail && !it.NeedsDetail {
					items[idx] = it
				}
				continue
			}
			if opts.FastUpdate && (archiveSet != nil || st != nil) && !it.IsPinned {
				if hasArchivedItem(ctx, st, archiveSet, section, it, opts.DedupeReels) {
					stopFast = true
					break
				}
			}
			seen[it.PostID] = len(items)
			items = append(items, it)
		}
		if onCount != nil {
			onCount(len(items))
		}
		if stopFast || !more {
			break
		}
		if next == "" || seenCursors[next] {
			return items, fmt.Errorf("%s pagination stalled after %d items", section, len(items))
		}
		seenCursors[next] = true
		cursor = next
	}
	return items, nil
}

func (c *Client) syncHighlightTarget(ctx context.Context, t target.Target, opts SyncOptions, sink ProgressSink, started time.Time, res SyncResult) (SyncResult, error) {
	if !c.IsAuthenticated() {
		return res, rverrors.New(rverrors.CatAuthRequired, "highlight links require cookies.txt authentication", nil)
	}
	hid := "highlight:" + t.HighlightID
	doc, err := c.FetchReelsMedia(ctx, hid)
	if err != nil {
		return res, err
	}
	items := ParseReelsMedia(doc, "highlights", hid)
	if len(items) == 0 {
		return res, rverrors.New(rverrors.CatNotFound, fmt.Sprintf("highlight %s not found or empty", t.HighlightID), nil)
	}
	folderName := fmt.Sprintf("highlight_%s", t.HighlightID)
	archiveDir, dirErr := opts.archiveFolder(folderName)
	if dirErr != nil {
		return res, dirErr
	}
	res.ArchiveDir = archiveDir
	res.Username = items[0].OwnerUser
	res.UserID = items[0].OwnerID
	res.SectionsRequested = []string{"highlights"}

	hlDirs := map[string]string{hid: layout.HighlightFolderWithLayout(archiveDir, 1, t.HighlightID, hid, layout.NormalizeLayout(opts.Layout, opts.Flat))}
	hlTitles := map[string]string{hid: t.HighlightID}
	var done, downloaded, skipped, failed, totalBytes int64
	_, unavail, dlErr := c.downloadSectionItems(ctx, "highlights", items, archiveDir, hlDirs, hlTitles, opts, nil, nil, 1, &done, &downloaded, &skipped, &failed, &totalBytes,
		func(phase ProgressPhase, sec string, secIdx int, file string, fDone, fTotal int64, speed float64, msg string) {
			emitProgress(sink, ProgressEvent{
				Phase: phase, Section: sec, SectionIndex: 1, SectionTotal: 1,
				DoneItems: atomic.LoadInt64(&done), TotalItems: int64(len(items)),
				Downloaded: atomic.LoadInt64(&downloaded), Skipped: atomic.LoadInt64(&skipped), Failed: atomic.LoadInt64(&failed),
				CurrentFile: file, FileDoneBytes: fDone, FileTotalBytes: fTotal, TotalBytes: atomic.LoadInt64(&totalBytes),
				SpeedBPS: speed, Elapsed: time.Since(started), Message: msg,
			})
		}, sink)

	res.Unavailable = append(res.Unavailable, unavail...)
	res.SectionItems["highlights"] = downloaded + skipped
	res.Downloaded = downloaded
	res.Skipped = skipped
	res.Failed = failed
	res.BytesDownloaded = totalBytes
	res.Complete = ctx.Err() == nil && dlErr == nil && failed == 0
	if res.Complete {
		res.SectionsCompleted = []string{"highlights"}
	}
	res.Elapsed = time.Since(started)
	finalPhase := PhaseDone
	finalMsg := fmt.Sprintf("Highlight complete: %d saved, %d skipped, %d failed", res.Downloaded, res.Skipped, res.Failed)
	if ctx.Err() != nil {
		finalPhase = PhaseCancelled
		finalMsg = "Paused cleanly (Ctrl+C) — .part files preserved"
	} else if !res.Complete {
		finalPhase = PhaseError
	}
	emitProgress(sink, ProgressEvent{
		Phase: finalPhase, Section: "complete", SectionIndex: 1, SectionTotal: 1,
		DoneItems: done, TotalItems: int64(len(items)),
		Downloaded: res.Downloaded, Skipped: res.Skipped, Failed: res.Failed,
		TotalBytes: res.BytesDownloaded, Elapsed: res.Elapsed, Message: finalMsg,
	})
	return res, dlErr
}

func (c *Client) collectTrialReels(ctx context.Context, userID int64, opts SyncOptions, st *store.Store, archiveSet map[string]struct{}) ([]MediaItem, error) {
	return c.collectPagedSection(ctx, "reels", nil, "", opts, st, archiveSet, func(cur string) (map[string]any, error) {
		return c.FetchTrialClipsPage(ctx, userID, cur)
	}, nil)
}

func itemMark(section string, it MediaItem, hlTitles map[string]string) string {
	switch section {
	case "reels":
		if it.IsTrial {
			return "trial"
		}
	case "reposts":
		if it.OwnerUser != "" {
			return "from-" + it.OwnerUser
		}
	case "highlights":
		if hlTitles != nil {
			return hlTitles[it.HighlightID]
		}
	}
	return ""
}

func (c *Client) refreshMediaItem(ctx context.Context, orig MediaItem, section string) (MediaItem, error) {
	if c.IsAuthenticated() {
		id := asInt64(orig.MediaID)
		if id == 0 && orig.Shortcode != "" {
			if derived, err := target.ShortcodeToMediaID(orig.Shortcode); err == nil {
				id = derived
			}
		}
		if id > 0 {
			doc, err := c.FetchMediaInfo(ctx, id)
			if err != nil {
				return MediaItem{}, err
			}
			media, _, _ := ParseFeedResponse(doc, section)
			if len(media) > 0 {
				return media[0], nil
			}
			return MediaItem{}, rverrors.New(rverrors.CatNotFound, "media no longer available", nil)
		}
	}
	if orig.Shortcode != "" || orig.MediaID != "" {
		return c.FetchPublicMediaDetail(ctx, orig.MediaID, orig.Shortcode, section)
	}
	return MediaItem{}, rverrors.New(rverrors.CatNotFound, "missing media identifier for refresh", nil)
}

func (c *Client) downloadSectionItems(
	ctx context.Context,
	section string,
	items []MediaItem,
	archiveDir string,
	hlDirs map[string]string,
	hlTitles map[string]string,
	opts SyncOptions,
	st *store.Store,
	postFilePaths map[string]string,
	secIdx int,
	totalDone, totalDownloaded, totalSkipped, totalFailed, totalBytes *int64,
	emit func(ProgressPhase, string, int, string, int64, int64, float64, string),
	sink ProgressSink,
) ([]layout.CatalogEntry, []UnavailableItem, error) {
	if len(items) == 0 {
		return nil, nil, nil
	}
	layoutMode := layout.NormalizeLayout(opts.Layout, opts.Flat)
	type slideJob struct {
		item       MediaItem
		slide      Slide
		slideCount int
		hlDir      string
		mark       string
		metaOnce   *sync.Once
		remaining  *atomic.Int32
		lastErr    error
	}

	jobs := make([]slideJob, 0, len(items))
	catalog := make([]layout.CatalogEntry, 0, len(items))
	var batchMu sync.Mutex
	var unavailable []UnavailableItem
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
		mark := itemMark(section, item, hlTitles)
		sc := len(item.Slides)
		if sc == 0 {
			atomic.AddInt64(totalDone, 1)
			notify(PhaseDownload, section, secIdx, "", 0, 0, 0, "")
			continue
		}
		rem := &atomic.Int32{}
		rem.Store(int32(sc))
		metaOnce := &sync.Once{}
		relFiles := make([]string, 0, sc)
		for _, sl := range item.Slides {
			dest := layout.MediaPath(archiveDir, layout.Placement{
				Section:      section,
				Mode:         layoutMode,
				TakenAt:      item.TakenAt,
				PostID:       item.PostID,
				MediaID:      sl.MediaID,
				SlideIndex:   sl.Index,
				SlideCount:   sc,
				Ext:          sl.Primary.Ext,
				Mark:         mark,
				HighlightDir: hlDir,
			})
			if rel, rErr := filepath.Rel(archiveDir, dest); rErr == nil {
				relFiles = append(relFiles, filepath.ToSlash(rel))
			}
			jobs = append(jobs, slideJob{
				item:       item,
				slide:      sl,
				slideCount: sc,
				hlDir:      hlDir,
				mark:       mark,
				metaOnce:   metaOnce,
				remaining:  rem,
			})
		}
		itemType := "photo"
		if sc > 1 {
			itemType = "carousel"
		} else if item.IsVideo {
			itemType = "video"
		}
		igURL := ""
		if item.Shortcode != "" {
			if section == "reels" || item.ProductType == "clips" {
				igURL = "https://www.instagram.com/reel/" + item.Shortcode + "/"
			} else {
				igURL = "https://www.instagram.com/p/" + item.Shortcode + "/"
			}
		}
		takenStr := ""
		if !item.TakenAt.IsZero() {
			takenStr = item.TakenAt.UTC().Format(time.RFC3339)
		}
		catalog = append(catalog, layout.CatalogEntry{
			Section:   section,
			PostID:    item.PostID,
			Shortcode: item.Shortcode,
			URL:       igURL,
			Type:      itemType,
			TakenAt:   takenStr,
			Caption:   item.Caption,
			Hashtags:  extractHashtags(item.Caption),
			Location:  item.Location,
			Likes:     item.LikeCount,
			Comments:  item.CommentCnt,
			Plays:     item.PlayCount,
			Files:     relFiles,
		})
	}

	if len(jobs) == 0 {
		return catalog, nil, nil
	}

	runPass := func(passJobs []slideJob, countCompletion bool) ([]slideJob, error) {
		var pending []slideJob
		var pendingMu sync.Mutex
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(opts.MaxWorkers)

		for _, job := range passJobs {
			j := job
			g.Go(func() error {
				if gctx.Err() != nil {
					return gctx.Err()
				}
				it := j.item
				sl := j.slide
				defer func() {
					if countCompletion && j.remaining.Add(-1) == 0 {
						atomic.AddInt64(totalDone, 1)
						notify(PhaseDownload, section, secIdx, "", 0, 0, 0, "")
					}
				}()

				// Write per-post metadata JSON concurrently (once per post) so CDN downloads start immediately.
				if !opts.NoMetadata && it.Raw != nil && j.metaOnce != nil {
					j.metaOnce.Do(func() {
						metaPath := layout.MetadataPathWithLayout(archiveDir, section, layoutMode, it.TakenAt, it.PostID, j.hlDir)
						if fi, err := os.Stat(metaPath); err != nil || fi.Size() == 0 {
							if rawBytes, err := json.MarshalIndent(it.Raw, "", "  "); err == nil {
								_ = fsutil.AtomicWriteFile(metaPath, rawBytes, 0o644)
							}
						}
					})
				}

				entryKey := store.ArchiveKey(section, it.PostID, sl.MediaID, opts.DedupeReels)
				dest := layout.MediaPath(archiveDir, layout.Placement{
					Section:      section,
					Mode:         layoutMode,
					TakenAt:      it.TakenAt,
					PostID:       it.PostID,
					MediaID:      sl.MediaID,
					SlideIndex:   sl.Index,
					SlideCount:   j.slideCount,
					Ext:          sl.Primary.Ext,
					Mark:         j.mark,
					HighlightDir: j.hlDir,
				})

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
					if err != nil && gctx.Err() == nil && sl.Primary.URL != "" && sl.Primary.IsVideo {
						// Graceful fallback to progressive MP4 if DASH mux fails (progressive already includes audio).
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
					j.lastErr = err
					pendingMu.Lock()
					pending = append(pending, j)
					pendingMu.Unlock()
					notify(PhaseDownload, section, secIdx, fileName, 0, 0, 0, "Queued for retry: "+err.Error())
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
					thumbDest := layout.MediaPath(archiveDir, layout.Placement{
						Section:      section,
						Mode:         layoutMode,
						TakenAt:      it.TakenAt,
						PostID:       it.PostID,
						MediaID:      sl.MediaID,
						SlideIndex:   sl.Index,
						SlideCount:   j.slideCount,
						Ext:          sl.Thumbnail.Ext,
						IsThumb:      true,
						HighlightDir: j.hlDir,
					})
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
		return pending, err
	}

	pending, err := runPass(jobs, true)

	// Multi-pass retry loop with URL refresh so expired CDN links or transient drops do not skip items.
	retryPasses := min(opts.MaxRetries, 2)
	for pass := 1; pass <= retryPasses && len(pending) > 0 && ctx.Err() == nil; pass++ {
		wait := opts.RetryWait
		if wait <= 0 {
			wait = 2 * time.Second
		}
		wait = min(wait*time.Duration(pass), 60*time.Second)
		emitProgress(sink, ProgressEvent{
			Phase:        PhaseWaiting,
			Section:      section,
			SectionIndex: secIdx,
			DoneItems:    atomic.LoadInt64(totalDone),
			Downloaded:   atomic.LoadInt64(totalDownloaded),
			Skipped:      atomic.LoadInt64(totalSkipped),
			Failed:       atomic.LoadInt64(totalFailed),
			Pending:      int64(len(pending)),
			WaitUntil:    time.Now().Add(wait),
			Message:      fmt.Sprintf("Waiting %s before retry pass %d (%d pending item(s))", wait.Round(time.Second), pass, len(pending)),
		})
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			err = ctx.Err()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			break
		}

		// Refresh media URLs once per PostID before retrying.
		refreshed := make(map[string]MediaItem)
		deleted := make(map[string]string)
		nextJobs := make([]slideJob, 0, len(pending))
		for _, pj := range pending {
			pid := pj.item.PostID
			if reason, isGone := deleted[pid]; isGone {
				if rverrors.CategoryOf(pj.lastErr) == rverrors.CatNotFound {
					igURL := ""
					if pj.item.Shortcode != "" {
						igURL = "https://www.instagram.com/p/" + pj.item.Shortcode + "/"
					}
					unavailable = append(unavailable, UnavailableItem{
						Section: section,
						ID:      pid,
						URL:     igURL,
						Reason:  reason,
					})
					continue
				}
			}
			fresh, ok := refreshed[pid]
			if !ok {
				fItem, fErr := c.refreshMediaItem(ctx, pj.item, section)
				if fErr == nil && len(fItem.Slides) > 0 {
					fresh = fItem
					refreshed[pid] = fresh
					ok = true
				} else if rverrors.CategoryOf(fErr) == rverrors.CatNotFound && rverrors.CategoryOf(pj.lastErr) == rverrors.CatNotFound {
					deleted[pid] = fErr.Error()
					igURL := ""
					if pj.item.Shortcode != "" {
						igURL = "https://www.instagram.com/p/" + pj.item.Shortcode + "/"
					}
					unavailable = append(unavailable, UnavailableItem{
						Section: section,
						ID:      pid,
						URL:     igURL,
						Reason:  fErr.Error(),
					})
					continue
				}
			}
			if ok {
				for _, fsl := range fresh.Slides {
					if (pj.slide.MediaID != "" && fsl.MediaID == pj.slide.MediaID) || fsl.Index == pj.slide.Index {
						pj.slide = fsl
						break
					}
				}
			}
			nextJobs = append(nextJobs, pj)
		}
		if len(nextJobs) == 0 {
			pending = nil
			break
		}
		pending, err = runPass(nextJobs, false)
	}

	if ctx.Err() == nil && len(pending) > 0 {
		for _, pj := range pending {
			atomic.AddInt64(totalFailed, 1)
			notify(PhaseDownload, section, secIdx, pj.slide.MediaID, 0, 0, 0, "Failed: "+pj.lastErr.Error())
		}
	}

	if st != nil && len(records) > 0 {
		_ = st.RecordMediaBatch(context.Background(), records)
	}
	return catalog, unavailable, err
}

func extractHashtags(caption string) []string {
	if caption == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, field := range strings.Fields(caption) {
		if !strings.HasPrefix(field, "#") || len(field) < 2 {
			continue
		}
		tag := strings.TrimRight(field, ".,!?;:)\"]}'")
		if len(tag) < 2 {
			continue
		}
		lower := strings.ToLower(tag)
		if !seen[lower] {
			seen[lower] = true
			out = append(out, tag)
		}
	}
	return out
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

func (o SyncOptions) archiveFolder(name string) (string, error) {
	if o.ZipOnly {
		// Never package or remove an existing user folder.
		return os.MkdirTemp(o.OutputDir, ".reelvault-"+name+"-")
	}
	dir := filepath.Join(o.OutputDir, name)
	return dir, os.MkdirAll(dir, 0755)
}

func (r *SyncResult) OutputPath() string {
	if r.ZipPath != "" {
		return r.ZipPath
	}
	return r.ArchiveDir
}

// Only called for a private staging folder. Keep partial downloads on failure.
func (r *SyncResult) finishZip(ctx context.Context, path string, progress zipper.ProgressFunc) {
	if _, err := zipper.CreateArchive(ctx, r.ArchiveDir, path, progress); err != nil {
		r.Complete = false
		r.SectionErrors["zip"] = err.Error()
		return
	}
	r.ZipPath = path
	if err := os.RemoveAll(r.ArchiveDir); err != nil {
		r.Complete = false
		r.SectionErrors["cleanup"] = err.Error()
		return
	}
	r.ArchiveDir, r.GalleryPath, r.CatalogPath = "", "", ""
}
