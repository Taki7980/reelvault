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
)

// SectionDir maps a ReelVault logical section name to its organized directory name.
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
	if flat {
		return archiveDir
	}
	if sub, ok := SectionDirs[section]; ok {
		return filepath.Join(archiveDir, sub)
	}
	return filepath.Join(archiveDir, section)
}

// HighlightFolder returns the organized folder for a specific highlight reel.
func HighlightFolder(archiveDir string, index int, title, highlightID string, flat bool) string {
	base := SectionFolder(archiveDir, "highlights", flat)
	safeTitle := sanitizeSegment(title, 48)
	if safeTitle == "" {
		safeTitle = "highlight"
	}
	safeID := sanitizeSegment(highlightID, 48)
	return filepath.Join(base, fmt.Sprintf("%02d_%s_%s", index, safeTitle, safeID))
}

// MediaDestPath resolves the exact file path for a downloaded media item in organized or flat layout.
func MediaDestPath(archiveDir, section string, flat bool, takenAt time.Time, postID, mediaID string, slideIndex, slideCount int, ext string, isThumb bool, highlightDir string) string {
	if ext == "" {
		ext = ".jpg"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	ext = strings.ToLower(ext)

	ts := takenAt.UTC().Format("2006-01-02_15-04-05")
	if takenAt.IsZero() {
		ts = "0000-00-00_00-00-00"
	}
	id := postID
	if id == "" {
		id = mediaID
	}
	if section == "stories" || section == "reels" {
		if mediaID != "" {
			id = mediaID
		}
	}

	var name string
	if isThumb {
		if slideCount > 1 && slideIndex > 0 {
			name = fmt.Sprintf("%s_%s_%02dp%s", ts, id, slideIndex, ext)
		} else {
			name = fmt.Sprintf("%s_%sp%s", ts, id, ext)
		}
	} else if slideCount > 1 && slideIndex > 0 {
		name = fmt.Sprintf("%s_%s_%02d%s", ts, id, slideIndex, ext)
	} else {
		name = fmt.Sprintf("%s_%s%s", ts, id, ext)
	}

	if flat {
		return filepath.Join(archiveDir, name)
	}

	base := SectionFolder(archiveDir, section, false)
	if section == "highlights" && highlightDir != "" {
		base = highlightDir
	}

	if isThumb {
		return filepath.Join(base, "thumbnails", name)
	}
	if slideCount > 1 && section != "reels" && section != "stories" && section != "igtv" {
		carouselDir := filepath.Join(base, "carousels", fmt.Sprintf("%s_%s", ts, id))
		slideName := fmt.Sprintf("%02d%s", slideIndex, ext)
		return filepath.Join(carouselDir, slideName)
	}
	if videoExts[ext] {
		return filepath.Join(base, "videos", name)
	}
	return filepath.Join(base, "photos", name)
}

// MetadataPath returns the JSON sidecar path for a section/item.
func MetadataPath(archiveDir, section string, flat bool, takenAt time.Time, id, highlightDir string) string {
	ts := takenAt.UTC().Format("2006-01-02_15-04-05")
	if takenAt.IsZero() {
		ts = "0000-00-00_00-00-00"
	}
	file := fmt.Sprintf("%s_%s.json", ts, sanitizeSegment(id, 64))
	if flat {
		return filepath.Join(archiveDir, file)
	}
	base := SectionFolder(archiveDir, section, false)
	if section == "highlights" && highlightDir != "" {
		base = highlightDir
	}
	return filepath.Join(base, "metadata", file)
}

// SectionStats aggregates counts and size for a section folder.
type SectionStats struct {
	Files      int   `json:"files"`
	MediaFiles int   `json:"media_files"`
	Bytes      int64 `json:"bytes"`
}

// FolderStats summarizes an entire archive folder.
type FolderStats struct {
	TotalFiles int                     `json:"total_files"`
	TotalMedia int                     `json:"total_media"`
	TotalBytes int64                   `json:"total_bytes"`
	Sections   map[string]SectionStats `json:"sections"`
}

// SummarizeFolder walks archiveDir and collects file, media, and byte counts.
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
		}
		stats.Sections[secKey] = sec
		return nil
	})
	return stats, err
}

func isMetadataPath(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts {
		if strings.EqualFold(p, "metadata") {
			return true
		}
	}
	return false
}

// WriteIndexMarkdown writes INDEX.md matching ReelVault's exact layout.
func WriteIndexMarkdown(archiveDir, username string, userID int64, stats FolderStats, now time.Time) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# Instagram Archive: %s\n\n", username)
	fmt.Fprintf(&b, "- **Folder:** `%s`\n", filepath.Base(archiveDir))
	if userID > 0 {
		fmt.Fprintf(&b, "- **User ID:** `%d`\n", userID)
	}
	fmt.Fprintf(&b, "- **Updated (UTC):** %s\n", now.UTC().Format("2006-01-02 15:04:05 UTC"))
	fmt.Fprintf(&b, "- **Total Media Files:** %d\n", stats.TotalMedia)
	fmt.Fprintf(&b, "- **Total Size:** %s\n\n", formatSize(stats.TotalBytes))
	b.WriteString("## Categorized Contents\n\n")
	b.WriteString("| Category | Media Files | Total Files | Size |\n")
	b.WriteString("| --- | ---: | ---: | ---: |\n")

	keys := make([]string, 0, len(stats.Sections))
	for k := range stats.Sections {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := stats.Sections[k]
		label := k
		if k != "root" {
			label = k + "/"
		}
		fmt.Fprintf(&b, "| `%s` | %d | %d | %s |\n", label, s.MediaFiles, s.Files, formatSize(s.Bytes))
	}

	return atomicWrite(filepath.Join(archiveDir, "INDEX.md"), []byte(b.String()), 0o644)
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
		if !e.IsDir() {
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
		out = strings.TrimRight(out[:maxLen], "._ ")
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
	if err := tmp.Sync(); err != nil {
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
