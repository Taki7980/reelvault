package fsutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

const invalidWinChars = `<>:"/\|?*`

var reservedWinNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// Entry represents a single directory or file entry returned by ListDir.
type Entry struct {
	Name    string
	Path    string
	IsDir   bool
	Size    int64
	ModTime time.Time
}

// ListDir reads dir and returns subdirectories sorted alphabetically (case-insensitive)
// first, followed by matching files when showFiles is true.
func ListDir(dir string, showFiles bool, extFilter string) ([]Entry, error) {
	cleaned := filepath.Clean(StripSurroundingQuotes(dir))
	items, err := os.ReadDir(cleaned)
	if err != nil {
		return nil, fmt.Errorf("list directory %q: %w", cleaned, err)
	}

	filter := strings.ToLower(strings.TrimSpace(extFilter))
	if filter != "" && !strings.HasPrefix(filter, ".") {
		filter = "." + filter
	}

	var dirs, files []Entry
	for _, item := range items {
		name := item.Name()
		isDir := item.IsDir()
		if !isDir && !showFiles {
			continue
		}
		if !isDir && filter != "" && !strings.EqualFold(filepath.Ext(name), filter) {
			continue
		}

		var size int64
		var modTime time.Time
		if info, err := item.Info(); err == nil {
			size = info.Size()
			modTime = info.ModTime()
		}

		entry := Entry{
			Name:    name,
			Path:    filepath.Join(cleaned, name),
			IsDir:   isDir,
			Size:    size,
			ModTime: modTime,
		}
		if isDir {
			dirs = append(dirs, entry)
		} else {
			files = append(files, entry)
		}
	}

	sortEntries := func(s []Entry) {
		sort.Slice(s, func(i, j int) bool {
			li, lj := strings.ToLower(s[i].Name), strings.ToLower(s[j].Name)
			if li != lj {
				return li < lj
			}
			return s[i].Name < s[j].Name
		})
	}
	sortEntries(dirs)
	sortEntries(files)

	out := make([]Entry, 0, len(dirs)+len(files))
	out = append(out, dirs...)
	out = append(out, files...)
	return out, nil
}

// CreateFolder validates name against traversal and reserved Windows characters,
// creates parent/name with os.MkdirAll, and returns the full created path.
func CreateFolder(parent, name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return "", fmt.Errorf("invalid folder name %q", name)
	}
	if strings.ContainsAny(trimmed, invalidWinChars) {
		return "", fmt.Errorf("folder name %q contains invalid characters", name)
	}
	if strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("folder name %q cannot contain '..'", name)
	}
	if strings.HasSuffix(trimmed, ".") || strings.HasSuffix(trimmed, " ") {
		return "", fmt.Errorf("folder name %q cannot end with a dot or space", name)
	}

	full := filepath.Join(filepath.Clean(StripSurroundingQuotes(parent)), trimmed)
	if err := os.MkdirAll(full, 0o755); err != nil {
		return "", fmt.Errorf("create folder %q: %w", full, err)
	}
	return full, nil
}

// ValidateDestination checks that path is non-empty, contains no invalid Windows
// characters outside a leading drive colon, and does not point to an existing file.
func ValidateDestination(path string) error {
	cleaned := strings.TrimSpace(StripSurroundingQuotes(path))
	if cleaned == "" {
		return fmt.Errorf("destination path is empty")
	}

	check := cleaned
	// Allow a single leading Windows drive letter colon (e.g., "C:\...").
	if len(check) >= 2 && unicode.IsLetter(rune(check[0])) && check[1] == ':' {
		check = check[2:]
	}
	if strings.ContainsAny(check, `<>:"|?*`) {
		return fmt.Errorf("destination path %q contains invalid characters", path)
	}

	if info, err := os.Stat(cleaned); err == nil && !info.IsDir() {
		return fmt.Errorf("destination path %q is an existing file, not a directory", cleaned)
	}
	return nil
}

// EnsureWritable creates dir if necessary and verifies write access with a temporary probe file.
func EnsureWritable(dir string) error {
	cleaned := filepath.Clean(StripSurroundingQuotes(dir))
	if err := os.MkdirAll(cleaned, 0o755); err != nil {
		return fmt.Errorf("create directory %q: %w", cleaned, err)
	}
	probe, err := os.CreateTemp(cleaned, ".reelvault-write-probe-*")
	if err != nil {
		return fmt.Errorf("directory %q is not writable: %w", cleaned, err)
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)
	return nil
}

// AtomicWriteFile writes data to a temp file in the same directory, syncs, closes,
// and atomically renames it into place.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	cleaned := filepath.Clean(path)
	dir := filepath.Dir(cleaned)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create parent directory %q: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, cleaned); err != nil {
		cleanup()
		return fmt.Errorf("rename temp file to %q: %w", cleaned, err)
	}
	return nil
}

// SanitizeFilename produces a safe cross-platform filename by stripping control and
// reserved Windows characters, guarding reserved device names, and truncating to maxLen runes.
func SanitizeFilename(name string, maxLen int) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(invalidWinChars, r) {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}

	s := strings.TrimSpace(b.String())
	s = strings.TrimRight(s, ". ")
	if s == "" {
		return "unnamed"
	}

	base := s
	ext := ""
	if dot := strings.LastIndexByte(s, '.'); dot > 0 {
		base = s[:dot]
		ext = s[dot:]
	}
	if _, reserved := reservedWinNames[strings.ToUpper(base)]; reserved {
		base = "_" + base
		s = base + ext
	}

	if maxLen > 0 {
		runes := []rune(s)
		if len(runes) > maxLen {
			s = strings.TrimRight(string(runes[:maxLen]), ". ")
			if s == "" {
				return "unnamed"
			}
		}
	}
	return s
}

// FormatBytes formats a signed byte count in human-readable binary units.
func FormatBytes(b int64) string {
	if b < 0 {
		return "-" + FormatBytesUint(uint64(-b))
	}
	return FormatBytesUint(uint64(b))
}

// FormatBytesUint formats an unsigned byte count in human-readable binary units.
func FormatBytesUint(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// FormatDuration formats d concisely for terminal output.
func FormatDuration(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	total := int64(d.Seconds())
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// MiddleEllipsis shortens s to at most maxLen runes by replacing the middle with "...".
func MiddleEllipsis(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	keep := maxLen - 3
	left := keep / 2
	right := keep - left
	return string(runes[:left]) + "..." + string(runes[len(runes)-right:])
}

// DetectFFmpeg returns the resolved path to ffmpeg if present on PATH, otherwise "".
func DetectFFmpeg() string {
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return ""
	}
	return p
}

// StripSurroundingQuotes trims surrounding whitespace and matching single or double quotes.
func StripSurroundingQuotes(s string) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) >= 2 {
		if (trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') ||
			(trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'') {
			return trimmed[1 : len(trimmed)-1]
		}
	}
	return trimmed
}
