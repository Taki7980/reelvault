package instagram

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/dedupe"
	"github.com/Taki7980/reelvault/internal/layout"
	"github.com/Taki7980/reelvault/internal/store"
)

// itemDateLayout is the date at the start of every saved file name.
const itemDateLayout = "2006-01-02_15-04-05"

// savedItem is what one section folder already holds for a post.
type savedItem struct {
	date     string
	files    []string // absolute paths, slide order
	hasVideo bool
}

// indexSection lists the finished files of a clean-layout section folder by post ID. A full
// profile then costs no API requests for the posts that are already on disk.
func indexSection(archiveDir, section string) map[string]savedItem {
	dir := layout.SectionFolderWithLayout(archiveDir, section, layout.LayoutClean)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make(map[string]savedItem, len(entries))
	for _, e := range entries {
		if e.IsDir() || layout.IsTempFile(e.Name()) || !layout.IsMediaFile(e.Name()) {
			continue
		}
		name, ok := layout.ParseItemName(e.Name())
		if !ok || name.Thumb {
			continue
		}
		if fi, err := e.Info(); err != nil || fi.Size() == 0 {
			continue
		}
		it := out[name.ID]
		it.date = name.Date
		it.files = append(it.files, filepath.Join(dir, e.Name())) // ReadDir sorts, so slides stay in order
		it.hasVideo = it.hasVideo || layout.IsVideoFile(e.Name())
		out[name.ID] = it
	}
	return out
}

func (s savedItem) relFiles(archiveDir string) []string {
	out := make([]string, 0, len(s.files))
	for _, f := range s.files {
		if rel, err := filepath.Rel(archiveDir, f); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out
}

// lookupSaved finds an item by either of its IDs: posts are named after the post and reels after
// the media.
func lookupSaved(saved map[string]savedItem, it MediaItem) (savedItem, bool) {
	for _, id := range []string{it.PostID, it.MediaID} {
		if id == "" {
			continue
		}
		if s, ok := saved[id]; ok {
			return s, true
		}
	}
	return savedItem{}, false
}

// covers reports whether the files on disk are everything the item has. An item whose size is not
// known yet is looked up instead of being assumed complete.
func (s savedItem) covers(it MediaItem) bool {
	slides := max(int64(len(it.Slides)), asInt64(it.Raw["carousel_media_count"]),
		int64(len(asSlice(it.Raw["carousel_media"]))),
		int64(len(asSlice(nestedVal(it.Raw, "edge_sidecar_to_children", "edges")))))
	switch {
	case slides > 1:
		return int64(len(s.files)) >= slides
	case asInt64(it.Raw["media_type"]) == 8:
		return false
	case it.IsVideo:
		return s.hasVideo
	default:
		return slides == 1
	}
}

// linkFromSection makes a post that is already saved in the other grid section appear in this one
// too. A hard link takes no extra space and needs no second download.
func linkFromSection(archiveDir, section string, it MediaItem, src savedItem) (string, bool) {
	if !it.IsVideo || !src.hasVideo || len(src.files) != 1 {
		return "", false
	}
	taken := it.TakenAt
	if taken.IsZero() {
		taken, _ = time.Parse(itemDateLayout, src.date)
	}
	dest := layout.MediaPath(archiveDir, layout.Placement{
		Section: section, Mode: layout.LayoutClean, TakenAt: taken,
		PostID: it.PostID, MediaID: it.MediaID, SlideIndex: 1, SlideCount: 1,
		Ext: filepath.Ext(src.files[0]), Mark: itemMark(section, it, nil),
	})
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", false
	}
	if _, err := dedupe.HardlinkOrCopy(src.files[0], dest); err != nil {
		return "", false
	}
	other := "posts"
	if section == "posts" {
		other = "reels"
	}
	meta := func(sec string) string {
		return layout.MetadataPathWithLayout(archiveDir, sec, layout.LayoutClean, taken, it.PostID, "")
	}
	if _, err := os.Stat(meta(other)); err == nil {
		_, _ = dedupe.HardlinkOrCopy(meta(other), meta(section)) // the details are optional
	}
	return dest, true
}

// loadCatalogEntries reads the previous catalog so that items which are not fetched again keep
// their captions and counts.
func loadCatalogEntries(archiveDir string) map[string]layout.CatalogEntry {
	raw, err := os.ReadFile(filepath.Join(archiveDir, "catalog.json"))
	if err != nil {
		return nil
	}
	var cat layout.Catalog
	if json.Unmarshal(raw, &cat) != nil {
		return nil
	}
	out := make(map[string]layout.CatalogEntry, len(cat.Items))
	for _, e := range cat.Items {
		out[e.Section+"/"+e.PostID] = e
	}
	return out
}

// reuseSaved splits items into those already on disk, which only need a catalog entry, and those
// that still have to be fetched. Only the clean layout has one predictable folder per section.
func reuseSaved(archiveDir, section string, items []MediaItem, previous map[string]layout.CatalogEntry, hlTitles map[string]string) (rest []MediaItem, done []layout.CatalogEntry, files int, linked []store.MediaRecord) {
	saved := indexSection(archiveDir, section)
	var other map[string]savedItem
	otherSection := map[string]string{"posts": "reels", "reels": "posts"}[section]
	if otherSection != "" {
		other = indexSection(archiveDir, otherSection)
	}
	if len(saved) == 0 && len(other) == 0 {
		return items, nil, 0, nil
	}
	for _, it := range items {
		have, ok := lookupSaved(saved, it)
		ok = ok && have.covers(it)
		if !ok {
			if src, inOther := lookupSaved(other, it); inOther {
				if dest, made := linkFromSection(archiveDir, section, it, src); made {
					have, ok = savedItem{date: src.date, files: []string{dest}, hasVideo: true}, true
					rel := savedItem{files: have.files}.relFiles(archiveDir)
					rec := store.MediaRecord{
						Entry: store.ArchiveKey(section, it.PostID, it.MediaID, false), Section: section,
						PostID: it.PostID, MediaID: it.MediaID, Shortcode: it.Shortcode,
						RelPath: strings.Join(rel, ""), MediaType: "video", ArchivedAt: time.Now().UTC().Unix(),
					}
					if t, err := time.Parse(itemDateLayout, src.date); err == nil {
						rec.TakenAt = t.Unix()
					}
					if fi, err := os.Stat(dest); err == nil {
						rec.SizeBytes = fi.Size()
					}
					linked = append(linked, rec)
				}
			}
		}
		if !ok {
			rest = append(rest, it)
			continue
		}
		entry, known := previous[section+"/"+it.PostID]
		if !known {
			entry, known = previous[otherSection+"/"+it.PostID]
		}
		if !known || !it.NeedsDetail {
			entry = newCatalogEntry(section, it, nil)
			if t, err := time.Parse(itemDateLayout, have.date); entry.TakenAt == "" && err == nil {
				entry.TakenAt = t.UTC().Format(time.RFC3339)
			}
		}
		entry.Section = section
		entry.Files = have.relFiles(archiveDir)
		done = append(done, entry)
		files += len(have.files)
	}
	return rest, done, files, linked
}

// newCatalogEntry describes one item for catalog.json and the offline gallery.
func newCatalogEntry(section string, item MediaItem, files []string) layout.CatalogEntry {
	itemType := "photo"
	if len(item.Slides) > 1 || len(files) > 1 {
		itemType = "carousel"
	} else if item.IsVideo {
		itemType = "video"
	}
	igURL := ""
	if item.Shortcode != "" {
		kind := "/p/"
		if section == "reels" || item.ProductType == "clips" {
			kind = "/reel/"
		}
		igURL = "https://www.instagram.com" + kind + item.Shortcode + "/"
	}
	takenStr := ""
	if !item.TakenAt.IsZero() {
		takenStr = item.TakenAt.UTC().Format(time.RFC3339)
	}
	return layout.CatalogEntry{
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
		Files:     files,
	}
}
