package layout

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Layout mode constants control how downloaded files are arranged inside an archive folder.
const (
	LayoutClean     = "clean"
	LayoutOrganized = "organized"
	LayoutFlat      = "flat"
)

// NormalizeLayout normalizes a layout name. If flat is true, LayoutFlat wins.
// Empty values default to LayoutOrganized for backward compatibility.
func NormalizeLayout(mode string, flat bool) string {
	if flat {
		return LayoutFlat
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case LayoutClean:
		return LayoutClean
	case LayoutFlat:
		return LayoutFlat
	default:
		return LayoutOrganized
	}
}

// SectionDirs maps a ReelVault logical section name to its organized directory name.
var SectionDirs = map[string]string{
	"profile":    "00_profile",
	"posts":      "01_posts",
	"reels":      "02_reels",
	"stories":    "03_stories",
	"highlights": "04_highlights",
	"tagged":     "05_tagged",
	"igtv":       "06_igtv",
	"saved":      "07_saved",
	"reposts":    "08_reposts",
}

// CleanSectionDirs maps a ReelVault logical section name to its clean directory name.
var CleanSectionDirs = map[string]string{
	"profile":    "profile",
	"posts":      "posts",
	"reels":      "reels",
	"stories":    "stories",
	"highlights": "highlights",
	"tagged":     "tagged",
	"igtv":       "igtv",
	"saved":      "saved",
	"reposts":    "reposts",
}

// OrderedSectionDirs lists numbered section folders in display order.
var OrderedSectionDirs = []string{
	"00_profile",
	"01_posts",
	"02_reels",
	"03_stories",
	"04_highlights",
	"05_tagged",
	"06_igtv",
	"07_saved",
	"08_reposts",
}

var (
	videoExts = map[string]bool{".mp4": true, ".mov": true, ".m4v": true, ".webm": true, ".mkv": true}
	imageExts = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true, ".heic": true}
	tempExts  = map[string]bool{".part": true, ".temp": true, ".ytdl": true, ".tmp": true}

	itemFileRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}_\d{2}-\d{2}-\d{2})_(\d+)(?:_(\d+))?(.*)$`)
)

// IsTempFile reports whether a filename represents an incomplete/temp download artifact.
func IsTempFile(name string) bool {
	lower := strings.ToLower(name)
	for ext := range tempExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// IsMediaFile reports whether a filename has a recognized photo or video extension.
func IsMediaFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return videoExts[ext] || imageExts[ext]
}

// IsVideoFile reports whether a filename has a video extension.
func IsVideoFile(name string) bool {
	return videoExts[strings.ToLower(filepath.Ext(name))]
}

// IsImageFile reports whether a filename has an image extension.
func IsImageFile(name string) bool {
	return imageExts[strings.ToLower(filepath.Ext(name))]
}

// SectionFolder returns the directory path for a logical section inside archiveDir.
func SectionFolder(archiveDir, section string, flat bool) string {
	return SectionFolderWithLayout(archiveDir, section, NormalizeLayout("", flat))
}

// SectionFolderWithLayout returns the directory path for a logical section using the given layout mode.
func SectionFolderWithLayout(archiveDir, section, mode string) string {
	switch NormalizeLayout(mode, false) {
	case LayoutFlat:
		return archiveDir
	case LayoutClean:
		if sub, ok := CleanSectionDirs[section]; ok {
			return filepath.Join(archiveDir, sub)
		}
		return filepath.Join(archiveDir, section)
	default:
		if sub, ok := SectionDirs[section]; ok {
			return filepath.Join(archiveDir, sub)
		}
		return filepath.Join(archiveDir, section)
	}
}

// HighlightFolder returns the organized folder for a specific highlight reel.
func HighlightFolder(archiveDir string, index int, title, highlightID string, flat bool) string {
	return HighlightFolderWithLayout(archiveDir, index, title, highlightID, NormalizeLayout("", flat))
}

// HighlightFolderWithLayout returns the folder for a specific highlight reel using the given layout mode.
// Only the organized layout gives each highlight its own folder.
func HighlightFolderWithLayout(archiveDir string, index int, title, highlightID, mode string) string {
	base := SectionFolderWithLayout(archiveDir, "highlights", mode)
	if NormalizeLayout(mode, false) != LayoutOrganized {
		return base
	}
	safeTitle := sanitizeSegment(title, 48)
	if safeTitle == "" {
		safeTitle = "highlight"
	}
	safeID := sanitizeSegment(highlightID, 48)
	return filepath.Join(base, fmt.Sprintf("%02d_%s_%s", index, safeTitle, safeID))
}

// MediaDestPath resolves the exact file path for a downloaded media item in organized or flat layout.
func MediaDestPath(archiveDir, section string, flat bool, takenAt time.Time, postID, mediaID string, slideIndex, slideCount int, ext string, isThumb bool, highlightDir string) string {
	return MediaDestPathWithLayout(archiveDir, section, NormalizeLayout("", flat), takenAt, postID, mediaID, slideIndex, slideCount, ext, isThumb, highlightDir)
}

// MediaDestPathWithLayout resolves the file path for a downloaded media item in clean, organized, or flat layout.
func MediaDestPathWithLayout(archiveDir, section, mode string, takenAt time.Time, postID, mediaID string, slideIndex, slideCount int, ext string, isThumb bool, highlightDir string) string {
	return MediaPath(archiveDir, Placement{
		Section:      section,
		Mode:         mode,
		TakenAt:      takenAt,
		PostID:       postID,
		MediaID:      mediaID,
		SlideIndex:   slideIndex,
		SlideCount:   slideCount,
		Ext:          ext,
		IsThumb:      isThumb,
		HighlightDir: highlightDir,
	})
}

// Placement describes one file so MediaPath can name and place it.
type Placement struct {
	Section    string
	Mode       string
	TakenAt    time.Time
	PostID     string
	MediaID    string
	SlideIndex int // 1-indexed
	SlideCount int
	Ext        string
	IsThumb    bool
	// Mark is a short label added at the end of the name, for example "trial",
	// "from-someuser" or a highlight title. Only the clean and flat layouts use it.
	Mark string
	// HighlightDir is used by the organized layout only.
	HighlightDir string
}

// MediaPath returns where a media file belongs.
//
// The clean layout has exactly one folder per section and nothing below it:
//
//	posts/2026-01-02_15-04-05_<id>_01.jpg        carousel slide 1
//	reels/2026-01-02_15-04-05_<id>_trial.mp4     marked trial reel
//	highlights/2026-01-02_15-04-05_<id>_Rome.jpg highlight named "Rome"
func MediaPath(archiveDir string, p Placement) string {
	ext := p.Ext
	if ext == "" {
		ext = ".jpg"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	ext = strings.ToLower(ext)

	ts := timestampPrefix(p.TakenAt)
	id := p.PostID
	if id == "" {
		id = p.MediaID
	}
	if (p.Section == "stories" || p.Section == "reels") && p.MediaID != "" {
		id = p.MediaID
	}

	norm := NormalizeLayout(p.Mode, false)
	stem := ts + "_" + id
	if p.SlideCount > 1 && p.SlideIndex > 0 {
		stem += fmt.Sprintf("_%02d", p.SlideIndex)
	}
	if p.IsThumb {
		stem += "p"
	} else if mark := sanitizeSegment(p.Mark, 48); mark != "" && norm != LayoutOrganized {
		stem += "_" + mark
	}
	name := stem + ext

	if norm == LayoutFlat {
		return filepath.Join(archiveDir, name)
	}

	base := SectionFolderWithLayout(archiveDir, p.Section, norm)
	if norm == LayoutClean {
		if p.IsThumb {
			return filepath.Join(archiveDir, ".meta", "thumbnails", p.Section, name)
		}
		return filepath.Join(base, name)
	}

	if p.Section == "highlights" && p.HighlightDir != "" {
		base = p.HighlightDir
	}
	if p.IsThumb {
		return filepath.Join(base, "thumbnails", name)
	}
	if p.SlideCount > 1 && p.Section != "reels" && p.Section != "stories" && p.Section != "igtv" {
		return filepath.Join(base, "carousels", ts+"_"+id, fmt.Sprintf("%02d%s", p.SlideIndex, ext))
	}
	if videoExts[ext] {
		return filepath.Join(base, "videos", name)
	}
	return filepath.Join(base, "photos", name)
}

func timestampPrefix(t time.Time) string {
	if t.IsZero() {
		return "0000-00-00_00-00-00"
	}
	return t.UTC().Format("2006-01-02_15-04-05")
}

// ItemName is a parsed ReelVault file name.
type ItemName struct {
	Date  string // 2006-01-02_15-04-05
	ID    string
	Slide string // "01", "02", ... or empty
	Mark  string // "trial", "from-user", a highlight title, or empty
	Thumb bool
}

// Key returns the "<date>_<id>" part that links a file to its metadata JSON.
func (n ItemName) Key() string { return n.Date + "_" + n.ID }

// ParseItemName splits a file name such as 2026-01-02_15-04-05_123_02_from-user.jpg.
// ok is false for files ReelVault did not name.
func ParseItemName(name string) (ItemName, bool) {
	m := itemFileRe.FindStringSubmatch(strings.TrimSuffix(name, filepath.Ext(name)))
	if m == nil {
		return ItemName{}, false
	}
	n := ItemName{Date: m[1], ID: m[2], Slide: m[3]}
	rest := m[4]
	// Slide numbers are two digits. Anything else is a label that starts with a digit,
	// such as a highlight called "2024 trip" or "18th birthday".
	if n.Slide != "" && (len(n.Slide) != 2 || (rest != "" && rest != "p" && rest[0] != '_')) {
		rest = "_" + n.Slide + rest
		n.Slide = ""
	}
	switch {
	case rest == "p":
		n.Thumb = true
	case strings.HasPrefix(rest, "_"):
		n.Mark = rest[1:]
	}
	return n, true
}

var (
	oldCarouselDirRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}_\d{2}-\d{2}-\d{2}_\d+$`)
	oldSlideRe       = regexp.MustCompile(`^(\d{2,3})(\..+)$`)
	oldHighlightRe   = regexp.MustCompile(`^\d{2}_(.+)$`)
)

// FlattenCleanLayout moves files that older versions stored in per-carousel and per-highlight
// subfolders up into the section folder, so an existing archive matches the current layout and
// nothing is downloaded twice. It only touches names ReelVault created, never overwrites a file,
// and only removes a subfolder once it is empty. Returned paths are slash-separated and
// relative to archiveDir, old path to new path.
func FlattenCleanLayout(archiveDir string) (map[string]string, error) {
	moved := make(map[string]string)
	move := func(src, dst string) error {
		if _, err := os.Lstat(dst); err == nil {
			return nil // Keep both; the caller's copy in the section folder wins.
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
		oldRel, err1 := filepath.Rel(archiveDir, src)
		newRel, err2 := filepath.Rel(archiveDir, dst)
		if err1 == nil && err2 == nil {
			moved[filepath.ToSlash(oldRel)] = filepath.ToSlash(newRel)
		}
		return nil
	}

	for section, folder := range CleanSectionDirs {
		secDir := filepath.Join(archiveDir, folder)
		subdirs, err := os.ReadDir(secDir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return moved, err
		}
		for _, sd := range subdirs {
			if !sd.IsDir() {
				continue
			}
			sub := filepath.Join(secDir, sd.Name())
			title := ""
			isCarousel := oldCarouselDirRe.MatchString(sd.Name())
			if !isCarousel {
				m := oldHighlightRe.FindStringSubmatch(sd.Name())
				if section != "highlights" || m == nil {
					continue
				}
				title = m[1]
			}
			files, err := os.ReadDir(sub)
			if err != nil {
				return moved, err
			}
			for _, f := range files {
				if !f.Type().IsRegular() || IsTempFile(f.Name()) {
					continue
				}
				src := filepath.Join(sub, f.Name())
				ext := filepath.Ext(f.Name())
				stem := strings.TrimSuffix(f.Name(), ext)
				var dst string
				switch {
				case isCarousel:
					m := oldSlideRe.FindStringSubmatch(f.Name())
					if m == nil {
						continue
					}
					dst = filepath.Join(secDir, sd.Name()+"_"+m[1]+m[2])
				case f.Name() == "title.txt":
					dst = filepath.Join(archiveDir, ".meta", "metadata", "highlights", sd.Name()+".txt")
				case stem == "cover":
					dst = filepath.Join(archiveDir, ".meta", "thumbnails", "highlights", sd.Name()+ext)
				case itemFileRe.MatchString(f.Name()):
					dst = filepath.Join(secDir, stem+"_"+title+ext)
				default:
					continue
				}
				if err := move(src, dst); err != nil {
					return moved, fmt.Errorf("flatten %s: %w", f.Name(), err)
				}
			}
			_ = os.Remove(sub) // Fails, harmlessly, when something is still inside.
		}
	}
	return moved, nil
}

// MetadataPath returns the JSON sidecar path for a section/item.
func MetadataPath(archiveDir, section string, flat bool, takenAt time.Time, id, highlightDir string) string {
	return MetadataPathWithLayout(archiveDir, section, NormalizeLayout("", flat), takenAt, id, highlightDir)
}

// MetadataPathWithLayout returns the JSON sidecar path for a section/item using the given layout mode.
func MetadataPathWithLayout(archiveDir, section, mode string, takenAt time.Time, id, highlightDir string) string {
	ts := timestampPrefix(takenAt)
	file := fmt.Sprintf("%s_%s.json", ts, sanitizeSegment(id, 64))
	norm := NormalizeLayout(mode, false)
	if norm == LayoutFlat {
		return filepath.Join(archiveDir, file)
	}
	if norm == LayoutClean {
		return filepath.Join(archiveDir, ".meta", "metadata", section, file)
	}
	base := SectionFolderWithLayout(archiveDir, section, norm)
	if section == "highlights" && highlightDir != "" {
		base = highlightDir
	}
	return filepath.Join(base, "metadata", file)
}

// SectionStats aggregates counts and size for a section folder.
type SectionStats struct {
	Files      int   `json:"files"`
	MediaFiles int   `json:"media_files"`
	Photos     int   `json:"photos,omitempty"`
	Videos     int   `json:"videos,omitempty"`
	Bytes      int64 `json:"bytes"`
}

// FolderStats summarizes an entire archive folder.
type FolderStats struct {
	TotalFiles  int                     `json:"total_files"`
	TotalMedia  int                     `json:"total_media"`
	TotalPhotos int                     `json:"total_photos,omitempty"`
	TotalVideos int                     `json:"total_videos,omitempty"`
	TotalBytes  int64                   `json:"total_bytes"`
	Sections    map[string]SectionStats `json:"sections"`
}

// SummarizeFolder walks archiveDir and collects file, media, photo/video, and byte counts.
func SummarizeFolder(archiveDir string) (FolderStats, error) {
	stats := FolderStats{Sections: make(map[string]SectionStats)}
	err := filepath.WalkDir(archiveDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if IsTempFile(name) || strings.EqualFold(name, "INDEX.md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(archiveDir, path)
		if err != nil {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		secKey := "root"
		if len(parts) > 1 {
			secKey = parts[0]
		}
		sec := stats.Sections[secKey]
		sec.Files++
		sec.Bytes += info.Size()
		stats.TotalFiles++
		stats.TotalBytes += info.Size()
		if IsMediaFile(name) && !isMetadataPath(rel) {
			sec.MediaFiles++
			stats.TotalMedia++
			if IsVideoFile(name) {
				sec.Videos++
				stats.TotalVideos++
			} else if IsImageFile(name) {
				sec.Photos++
				stats.TotalPhotos++
			}
		}
		stats.Sections[secKey] = sec
		return nil
	})
	return stats, err
}

func isMetadataPath(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts {
		if strings.EqualFold(p, "metadata") || strings.EqualFold(p, "thumbnails") || strings.EqualFold(p, ".meta") {
			return true
		}
	}
	return false
}

// ProfileSummary carries optional human-readable profile metadata for INDEX.md and catalog.json.
type ProfileSummary struct {
	Username    string `json:"username"`
	FullName    string `json:"full_name,omitempty"`
	UserID      int64  `json:"user_id,omitempty"`
	Biography   string `json:"biography,omitempty"`
	ExternalURL string `json:"external_url,omitempty"`
	Followers   int64  `json:"followers,omitempty"`
	Following   int64  `json:"following,omitempty"`
	MediaCount  int64  `json:"media_count,omitempty"`
	Verified    bool   `json:"verified,omitempty"`
	Private     bool   `json:"private,omitempty"`
	Layout      string `json:"layout,omitempty"`
	HasGallery  bool   `json:"-"`
	HasCatalog  bool   `json:"-"`
}

// WriteIndexMarkdown writes INDEX.md matching ReelVault's layout.
func WriteIndexMarkdown(archiveDir, username string, userID int64, stats FolderStats, now time.Time) error {
	return WriteRichIndexMarkdown(archiveDir, ProfileSummary{Username: username, UserID: userID}, stats, now)
}

// WriteRichIndexMarkdown writes a clean, structured INDEX.md with profile details, quick links, and section breakdown.
func WriteRichIndexMarkdown(archiveDir string, prof ProfileSummary, stats FolderStats, now time.Time) error {
	var b strings.Builder
	username := prof.Username
	fmt.Fprintf(&b, "# Instagram Archive: %s\n\n", username)
	folderLabel := filepath.Base(archiveDir)
	if strings.HasPrefix(folderLabel, ".reelvault-") && username != "" {
		folderLabel = username
	}
	fmt.Fprintf(&b, "- **Folder:** `%s`\n", folderLabel)
	if prof.FullName != "" {
		fmt.Fprintf(&b, "- **Name:** %s\n", prof.FullName)
	}
	if prof.UserID > 0 {
		fmt.Fprintf(&b, "- **User ID:** `%d`\n", prof.UserID)
	}
	if username != "" && !strings.HasPrefix(username, "media_") {
		fmt.Fprintf(&b, "- **Profile:** https://www.instagram.com/%s/\n", username)
	}
	if prof.Followers > 0 || prof.Following > 0 {
		fmt.Fprintf(&b, "- **Audience:** %d followers · %d following\n", prof.Followers, prof.Following)
	}
	if prof.Layout != "" {
		fmt.Fprintf(&b, "- **Layout:** `%s`\n", prof.Layout)
	}
	fmt.Fprintf(&b, "- **Updated (UTC):** %s\n", now.UTC().Format("2006-01-02 15:04:05 UTC"))
	fmt.Fprintf(&b, "- **Total Media Files:** %d (%d photos, %d videos)\n", stats.TotalMedia, stats.TotalPhotos, stats.TotalVideos)
	fmt.Fprintf(&b, "- **Total Size:** %s\n", formatSize(stats.TotalBytes))
	if prof.HasGallery || prof.HasCatalog {
		var links []string
		if prof.HasGallery {
			links = append(links, "[gallery.html](gallery.html)")
		}
		if prof.HasCatalog {
			links = append(links, "[catalog.json](catalog.json)")
		}
		fmt.Fprintf(&b, "- **Quick Open:** %s\n", strings.Join(links, " · "))
	}
	if bio := strings.TrimSpace(prof.Biography); bio != "" {
		b.WriteString("\n> " + strings.ReplaceAll(bio, "\n", "\n> ") + "\n")
	}
	b.WriteString("\n## Categorized Contents\n\n")
	b.WriteString("| Category | Photos | Videos | Media Files | Total Files | Size |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")

	keys := make([]string, 0, len(stats.Sections))
	for k := range stats.Sections {
		if k == ".meta" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := stats.Sections[k]
		label := k
		if k != "root" {
			label = k + "/"
		}
		fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %d | %s |\n", label, s.Photos, s.Videos, s.MediaFiles, s.Files, formatSize(s.Bytes))
	}

	return atomicWrite(filepath.Join(archiveDir, "INDEX.md"), []byte(b.String()), 0o644)
}

// CatalogEntry is a clean, normalized record for one archived post, reel, story, or highlight item.
type CatalogEntry struct {
	Section   string   `json:"section"`
	PostID    string   `json:"post_id"`
	Shortcode string   `json:"shortcode,omitempty"`
	URL       string   `json:"url,omitempty"`
	Type      string   `json:"type"`
	TakenAt   string   `json:"taken_at,omitempty"`
	Caption   string   `json:"caption,omitempty"`
	Hashtags  []string `json:"hashtags,omitempty"`
	Location  string   `json:"location,omitempty"`
	Likes     int64    `json:"likes,omitempty"`
	Comments  int64    `json:"comments,omitempty"`
	Plays     int64    `json:"plays,omitempty"`
	Files     []string `json:"files"`
}

// Catalog is the clean, human- and script-friendly content index written as catalog.json.
type Catalog struct {
	SchemaVersion int            `json:"schema_version"`
	GeneratedAt   string         `json:"generated_at"`
	Profile       ProfileSummary `json:"profile"`
	TotalItems    int            `json:"total_items"`
	Items         []CatalogEntry `json:"items"`
}

// WriteCatalogJSON atomically writes catalog.json inside archiveDir.
func WriteCatalogJSON(archiveDir string, cat Catalog) (string, error) {
	cat.SchemaVersion = 1
	cat.TotalItems = len(cat.Items)
	data, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal catalog: %w", err)
	}
	data = append(data, '\n')
	dest := filepath.Join(archiveDir, "catalog.json")
	if err := atomicWrite(dest, data, 0o644); err != nil {
		return "", err
	}
	return dest, nil
}

// Manifest is ReelVault's schema v2 run manifest JSON written beside the archive folder.
type Manifest struct {
	SchemaVersion     int         `json:"schema_version"`
	Tool              string      `json:"tool"`
	Engine            string      `json:"engine"`
	Kind              string      `json:"kind"`
	Username          string      `json:"username"`
	UserID            int64       `json:"userid,omitempty"`
	Mode              string      `json:"mode"`
	StartedAt         string      `json:"started_at"`
	FinishedAt        string      `json:"finished_at"`
	Complete          bool        `json:"complete"`
	SectionsRequested []string    `json:"sections_requested"`
	SectionsCompleted []string    `json:"sections_completed"`
	Stats             FolderStats `json:"stats"`
	Output            string      `json:"output"`
	Error             string      `json:"error,omitempty"`
}

// WriteManifest atomically writes <folder>.manifest.json.
func WriteManifest(path string, m Manifest) error {
	m.SchemaVersion = 2
	if m.Tool == "" {
		m.Tool = "reelvault"
	}
	if m.Engine == "" {
		m.Engine = "native-go"
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	data = append(data, '\n')
	return atomicWrite(path, data, 0o644)
}

// AuditReport summarizes an archive health audit.
type AuditReport struct {
	Folder        string   `json:"folder"`
	TotalFiles    int      `json:"total_files"`
	MediaFiles    int      `json:"media_files"`
	TotalBytes    int64    `json:"total_bytes"`
	ZeroByteFiles []string `json:"zero_byte_files"`
	TempFiles     []string `json:"temp_files"`
	CorruptJSON   []string `json:"corrupt_json"`
	Unreadable    []string `json:"unreadable"`
	CleanedFiles  int      `json:"cleaned_files"`
}

// Healthy returns true when no corrupt, zero-byte, temp, or unreadable files were found.
func (r AuditReport) Healthy() bool {
	return len(r.ZeroByteFiles) == 0 && len(r.TempFiles) == 0 && len(r.CorruptJSON) == 0 && len(r.Unreadable) == 0
}

// AuditFolder inspects an archive directory for 0-byte files, temp/part artifacts, and corrupt JSON.
// When cleanTemp is true, temp/part/ytdl files (excluding symlinks) are removed.
func AuditFolder(dir string, cleanTemp bool) (AuditReport, error) {
	rep := AuditReport{Folder: dir}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			rep.Unreadable = append(rep.Unreadable, path)
			return nil
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if IsTempFile(name) {
			if cleanTemp {
				if err := os.Remove(path); err == nil {
					rep.CleanedFiles++
					return nil
				}
			}
			rep.TempFiles = append(rep.TempFiles, path)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			rep.Unreadable = append(rep.Unreadable, path)
			return nil
		}
		rep.TotalFiles++
		rep.TotalBytes += info.Size()
		if info.Size() == 0 {
			rep.ZeroByteFiles = append(rep.ZeroByteFiles, path)
			return nil
		}
		if IsMediaFile(name) {
			rep.MediaFiles++
		}
		if strings.HasSuffix(strings.ToLower(name), ".json") {
			data, err := os.ReadFile(path)
			if err != nil {
				rep.Unreadable = append(rep.Unreadable, path)
				return nil
			}
			if !json.Valid(bytes.TrimSpace(data)) {
				rep.CorruptJSON = append(rep.CorruptJSON, path)
			}
		}
		return nil
	})
	return rep, err
}

// FindArchiveFolders finds ReelVault archive folders directly inside root.
func FindArchiveFolders(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".reelvault-") {
			continue
		}
		full := filepath.Join(root, e.Name())
		if isArchiveFolder(full, root, e.Name()) {
			found = append(found, full)
		}
	}
	sort.Strings(found)
	return found, nil
}

func isArchiveFolder(full, root, name string) bool {
	if data, err := os.ReadFile(filepath.Join(full, "INDEX.md")); err == nil {
		if strings.HasPrefix(string(data), "# Instagram Archive:") {
			return true
		}
	}
	for _, sec := range OrderedSectionDirs {
		if fi, err := os.Stat(filepath.Join(full, sec)); err == nil && fi.IsDir() {
			return true
		}
	}
	for _, sec := range []string{"posts", "reels", "reposts", "profile", "stories", "highlights", "tagged", "saved"} {
		if fi, err := os.Stat(filepath.Join(full, sec)); err == nil && fi.IsDir() {
			return true
		}
	}
	if _, err := os.Stat(filepath.Join(full, "catalog.json")); err == nil {
		return true
	}
	for _, suffix := range []string{".reelvault.sqlite3", ".reelvault.state.json", ".manifest.json"} {
		if _, err := os.Stat(filepath.Join(root, name+suffix)); err == nil {
			return true
		}
	}
	return strings.HasPrefix(strings.ToLower(name), "instagram-")
}

// OrganizeFlatFiles moves top-level media/metadata files matching ReelVault's naming
// convention into organized photos/, videos/, metadata/, thumbnails/ subfolders while preserving temp/part files.
func OrganizeFlatFiles(archiveDir, defaultSection string) (int, error) {
	moved := 0
	entries, err := os.ReadDir(archiveDir)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := e.Name()
		if IsTempFile(name) || strings.EqualFold(name, "INDEX.md") || strings.EqualFold(name, "profile_info.txt") {
			continue
		}
		if !itemFileRe.MatchString(name) {
			continue
		}
		src := filepath.Join(archiveDir, name)
		secDir := SectionFolder(archiveDir, defaultSection, false)
		ext := strings.ToLower(filepath.Ext(name))
		var dstDir string
		switch {
		case ext == ".json" || ext == ".xz" || ext == ".txt":
			dstDir = filepath.Join(secDir, "metadata")
		case strings.Contains(strings.TrimSuffix(name, ext), "p") && imageExts[ext]:
			dstDir = filepath.Join(secDir, "thumbnails")
		case videoExts[ext]:
			dstDir = filepath.Join(secDir, "videos")
		case imageExts[ext]:
			dstDir = filepath.Join(secDir, "photos")
		default:
			continue
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			return moved, err
		}
		dst := filepath.Join(dstDir, name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := os.Rename(src, dst); err != nil {
			return moved, err
		}
		moved++
	}
	return moved, nil
}

// CollectValidMediaIDs scans a section directory for valid (non-zero, non-temp) media IDs.
func CollectValidMediaIDs(sectionDir string) (map[string]bool, error) {
	ids := make(map[string]bool)
	info, err := os.Stat(sectionDir)
	if err != nil || !info.IsDir() {
		return ids, nil
	}
	err = filepath.WalkDir(sectionDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		if IsTempFile(name) || !IsMediaFile(name) {
			return nil
		}
		rel, err := filepath.Rel(sectionDir, path)
		if err == nil && isMetadataPath(rel) {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.Size() == 0 {
			return nil
		}
		if m := itemFileRe.FindStringSubmatch(name); len(m) >= 3 {
			ids[m[2]] = true
		}
		// Carousel folder: carousels/<date>_<postID>/<slide>.ext
		if parts := strings.Split(filepath.ToSlash(rel), "/"); len(parts) >= 3 && parts[0] == "carousels" {
			if idx := strings.LastIndex(parts[1], "_"); idx >= 0 && idx+1 < len(parts[1]) {
				ids[parts[1][idx+1:]] = true
			}
		}
		return nil
	})
	return ids, err
}

func sanitizeSegment(s string, maxLen int) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r < 32 || strings.ContainsRune(`<>:"/\|?*`, r):
			b.WriteByte('_')
		case r == ' ' || r == '\t':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "._ ")
	for strings.Contains(out, "__") {
		out = strings.ReplaceAll(out, "__", "_")
	}
	if maxLen > 0 && len(out) > maxLen {
		cut := maxLen
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = strings.TrimRight(out[:cut], "._ ")
	}
	return out
}

func formatSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func atomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".rv-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}
