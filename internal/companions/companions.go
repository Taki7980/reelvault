package companions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
)

// Info reports which optional companion CLI tools are available on PATH.
// ReelVault stays zero-dependency by default and automatically unlocks these when installed.
type Info struct {
	FFmpeg   string `json:"ffmpeg,omitempty"`
	YTDLP    string `json:"yt_dlp,omitempty"`
	ExifTool string `json:"exiftool,omitempty"`
	Whisper  string `json:"whisper,omitempty"`
}

// Detect locates optional companion tools on PATH.
func Detect() Info {
	var info Info
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		info.FFmpeg = p
	}
	if p, err := exec.LookPath("yt-dlp"); err == nil {
		info.YTDLP = p
	}
	if p, err := exec.LookPath("exiftool"); err == nil {
		info.ExifTool = p
	}
	for _, name := range []string{"whisper-cli", "whisper-cpp", "main", "whisper"} {
		if p, err := exec.LookPath(name); err == nil {
			// Avoid accidentally matching an unrelated "main" binary.
			if name == "main" {
				continue
			}
			info.Whisper = p
			break
		}
	}
	return info
}

// ExtractAudio writes a sidecar .m4a audio track next to videoPath (or inside audioDir) using ffmpeg.
func ExtractAudio(ctx context.Context, ffmpegPath, videoPath, destM4A string) error {
	if ffmpegPath == "" {
		return fmt.Errorf("ffmpeg not found on PATH")
	}
	if err := os.MkdirAll(filepath.Dir(destM4A), 0o755); err != nil {
		return err
	}
	tmp := destM4A + ".part"
	defer func() { _ = os.Remove(tmp) }()
	cmd := exec.CommandContext(ctx, ffmpegPath, "-y", "-loglevel", "error", "-i", videoPath, "-vn", "-c:a", "aac", "-b:a", "128k", tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg extract audio: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return os.Rename(tmp, destM4A)
}

// MetadataFields carries normalized metadata to embed via exiftool.
type MetadataFields struct {
	Caption   string
	Username  string
	Shortcode string
	Location  string
	TakenAt   time.Time
}

// EmbedMetadata writes EXIF/XMP/QuickTime tags into mediaPath using exiftool (-overwrite_original).
func EmbedMetadata(ctx context.Context, exiftoolPath, mediaPath string, m MetadataFields) error {
	if exiftoolPath == "" {
		return fmt.Errorf("exiftool not found on PATH")
	}
	args := []string{"-q", "-overwrite_original"}
	if !m.TakenAt.IsZero() {
		ts := m.TakenAt.UTC().Format("2006:01:02 15:04:05")
		args = append(args,
			"-DateTimeOriginal="+ts,
			"-CreateDate="+ts,
			"-ModifyDate="+ts,
		)
	}
	if m.Caption != "" {
		capTrim := m.Caption
		if len(capTrim) > 1800 {
			capTrim = capTrim[:1800]
		}
		args = append(args, "-Description="+capTrim, "-ImageDescription="+capTrim)
	}
	if m.Username != "" {
		args = append(args, "-Artist=@"+strings.TrimPrefix(m.Username, "@"), "-Author=@"+strings.TrimPrefix(m.Username, "@"))
	}
	if m.Shortcode != "" {
		args = append(args, "-Title="+m.Shortcode, "-Comment=https://www.instagram.com/p/"+m.Shortcode+"/")
	}
	if m.Location != "" {
		args = append(args, "-Location="+m.Location)
	}
	if len(args) == 2 {
		return nil
	}
	args = append(args, mediaPath)
	cmd := exec.CommandContext(ctx, exiftoolPath, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("exiftool embed metadata: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Transcribe invokes whisper-cli/whisper to create a .txt transcript next to videoPath and returns its text.
func Transcribe(ctx context.Context, whisperPath, videoPath, outDir string) (string, error) {
	if whisperPath == "" {
		return "", fmt.Errorf("whisper CLI not found on PATH")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	base := strings.TrimSuffix(filepath.Base(videoPath), filepath.Ext(videoPath))
	txtPath := filepath.Join(outDir, base+".txt")
	if data, err := os.ReadFile(txtPath); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		return strings.TrimSpace(string(data)), nil
	}

	var cmd *exec.Cmd
	lower := strings.ToLower(filepath.Base(whisperPath))
	if strings.Contains(lower, "whisper-cli") || strings.Contains(lower, "whisper-cpp") {
		outPrefix := filepath.Join(outDir, base)
		args := []string{"-f", videoPath, "-otxt", "-osrt", "-of", outPrefix, "-nt"}
		if model := os.Getenv("REELVAULT_WHISPER_MODEL"); model != "" {
			args = append([]string{"-m", model}, args...)
		}
		cmd = exec.CommandContext(ctx, whisperPath, args...)
	} else {
		// OpenAI python whisper CLI interface
		cmd = exec.CommandContext(ctx, whisperPath, videoPath, "--output_dir", outDir, "--output_format", "all", "--verbose", "False")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("whisper transcribe: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(txtPath)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// YTDLPItem represents the JSON metadata extracted by yt-dlp for a single fallback URL.
type YTDLPItem struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Uploader    string `json:"uploader"`
	Ext         string `json:"ext"`
	URL         string `json:"url"`
}

// FallbackYTDLP uses an externally installed yt-dlp binary to fetch a single media URL
// into destDir when native Instagram extraction fails (e.g. abrupt schema changes).
func FallbackYTDLP(ctx context.Context, ytdlpPath, rawURL, cookiesFile, destDir string) (string, *YTDLPItem, error) {
	if ytdlpPath == "" {
		return "", nil, fmt.Errorf("yt-dlp not found on PATH")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", nil, err
	}
	tmpl := filepath.Join(destDir, "%(upload_date)s_%(id)s.%(ext)s")
	args := []string{
		"--no-playlist",
		"--no-warnings",
		"--write-info-json",
		"-o", tmpl,
	}
	if cookiesFile != "" {
		// yt-dlp writes back to the file it is given and cannot read an encrypted login, so it gets a
		// copy that lasts only as long as this call.
		jar, err := cookies.LoadFile(cookiesFile)
		if err != nil {
			return "", nil, err
		}
		tmpDir, err := os.MkdirTemp("", "reelvault-ytdlp-*")
		if err != nil {
			return "", nil, err
		}
		defer os.RemoveAll(tmpDir)
		copyPath := filepath.Join(tmpDir, "cookies.txt")
		if err := cookies.WriteNetscape(copyPath, jar); err != nil {
			return "", nil, err
		}
		args = append(args, "--cookies", copyPath)
	}
	args = append(args, "--print", "after_move:filepath", rawURL)
	cmd := exec.CommandContext(ctx, ytdlpPath, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", nil, fmt.Errorf("yt-dlp fallback failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	saved := ""
	for i := len(lines) - 1; i >= 0; i-- {
		cand := strings.TrimSpace(lines[i])
		if cand != "" {
			if _, sErr := os.Stat(cand); sErr == nil {
				saved = cand
				break
			}
		}
	}
	var item *YTDLPItem
	if saved != "" {
		infoPath := strings.TrimSuffix(saved, filepath.Ext(saved)) + ".info.json"
		if data, rErr := os.ReadFile(infoPath); rErr == nil {
			var parsed YTDLPItem
			if json.Unmarshal(data, &parsed) == nil {
				item = &parsed
			}
		}
	}
	return saved, item, nil
}
