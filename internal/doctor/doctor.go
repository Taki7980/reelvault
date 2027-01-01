package doctor

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	_ "modernc.org/sqlite"
)

// Status represents the outcome of a diagnostic check.
type Status string

const (
	StatusOK   Status = "OK"
	StatusWarn Status = "WARN"
	StatusFail Status = "FAIL"
	StatusInfo Status = "INFO"
)

// Check represents a single diagnostic check result.
type Check struct {
	Name   string
	Status Status
	Detail string
}

// Options configures local diagnostic checks.
type Options struct {
	Version        string
	OutputDir      string
	CookiesSummary string
	HasSessionID   bool
	AuthSource     string
	FFmpegPath     string
	YTDLPPath      string
	ExifToolPath   string
	WhisperPath    string
	TLSProfile     string
	IsTTY          bool
	ColorEnabled   bool
	Drives         []string
}

// Run executes zero-network local diagnostics and returns the ordered check results.
func Run(opts Options) []Check {
	var checks []Check

	// 1. ReelVault version
	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = "dev"
	}
	checks = append(checks, Check{
		Name:   "ReelVault",
		Status: StatusOK,
		Detail: ver,
	})

	// 2. Go runtime
	checks = append(checks, Check{
		Name:   "Go Runtime",
		Status: StatusOK,
		Detail: fmt.Sprintf("%s (%s/%s)", runtime.Version(), runtime.GOOS, runtime.GOARCH),
	})

	// 3. Terminal UI
	checks = append(checks, Check{
		Name:   "Terminal UI",
		Status: StatusInfo,
		Detail: fmt.Sprintf("tty=%t color=%t", opts.IsTTY, opts.ColorEnabled),
	})

	// 4. SQLite engine
	checks = append(checks, checkSQLite())

	// 5. Built-in MP4 muxer & optional companion tools
	checks = append(checks, Check{
		Name:   "MP4 Muxer",
		Status: StatusOK,
		Detail: "built-in pure-Go lossless DASH muxer (no FFmpeg required for HD Reels)",
	})
	checks = append(checks, checkFFmpeg(opts.FFmpegPath))
	checks = append(checks, checkOptionalTool("yt-dlp", "yt-dlp", opts.YTDLPPath, "optional fallback engine"))
	checks = append(checks, checkOptionalTool("ExifTool", "exiftool", opts.ExifToolPath, "optional EXIF/XMP embedding"))
	checks = append(checks, checkOptionalTool("Whisper", "whisper-cli", opts.WhisperPath, "optional audio transcription"))
	tlsDetail := "standard Go net/http"
	if strings.TrimSpace(opts.TLSProfile) != "" {
		tlsDetail = opts.TLSProfile
	}
	checks = append(checks, Check{Name: "TLS Fingerprint", Status: StatusInfo, Detail: tlsDetail})

	// 6. Auth / Cookies (never leaks cookie values)
	checks = append(checks, checkAuth(opts))

	// 7. Temp directory writability
	checks = append(checks, probeDir("Temp Dir", os.TempDir(), false))

	// 8. Cache directory writability
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		checks = append(checks, probeDir("Cache Dir", cacheDir, false))
	} else {
		checks = append(checks, Check{
			Name:   "Cache Dir",
			Status: StatusWarn,
			Detail: "user cache dir unavailable",
		})
	}

	// 9. Output directory writability
	if strings.TrimSpace(opts.OutputDir) != "" {
		checks = append(checks, probeDir("Output Dir", opts.OutputDir, true))
	} else {
		checks = append(checks, Check{
			Name:   "Output Dir",
			Status: StatusInfo,
			Detail: "not configured",
		})
	}

	// 10. Drives summary
	if len(opts.Drives) > 0 {
		checks = append(checks, Check{
			Name:   "Drives",
			Status: StatusInfo,
			Detail: strings.Join(opts.Drives, ", "),
		})
	} else {
		checks = append(checks, Check{
			Name:   "Drives",
			Status: StatusInfo,
			Detail: "none reported",
		})
	}

	return checks
}

func checkSQLite() Check {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return Check{Name: "SQLite Engine", Status: StatusFail, Detail: fmt.Sprintf("open failed: %v", err)}
	}
	defer db.Close()

	var version string
	if err := db.QueryRow(`SELECT sqlite_version()`).Scan(&version); err != nil {
		return Check{Name: "SQLite Engine", Status: StatusFail, Detail: fmt.Sprintf("query failed: %v", err)}
	}
	return Check{
		Name:   "SQLite Engine",
		Status: StatusOK,
		Detail: fmt.Sprintf("modernc.org/sqlite (%s, FTS5 enabled)", version),
	}
}

func checkOptionalTool(label, binName, configuredPath, note string) Check {
	path := strings.TrimSpace(configuredPath)
	if path == "" {
		if found, err := exec.LookPath(binName); err == nil {
			path = found
		}
	}
	if path == "" {
		return Check{Name: label, Status: StatusInfo, Detail: fmt.Sprintf("not found (%s)", note)}
	}
	if _, err := os.Stat(path); err != nil {
		return Check{Name: label, Status: StatusInfo, Detail: fmt.Sprintf("not found at %s (%s)", path, note)}
	}
	return Check{Name: label, Status: StatusOK, Detail: path}
}

func checkFFmpeg(configuredPath string) Check {
	path := strings.TrimSpace(configuredPath)
	if path == "" {
		if found, err := exec.LookPath("ffmpeg"); err == nil {
			path = found
		}
	}
	if path == "" {
		return Check{
			Name:   "FFmpeg",
			Status: StatusInfo,
			Detail: "not found (optional; only needed for --extract-audio)",
		}
	}
	if _, err := os.Stat(path); err != nil {
		return Check{
			Name:   "FFmpeg",
			Status: StatusInfo,
			Detail: fmt.Sprintf("not found at %s (optional)", path),
		}
	}
	return Check{
		Name:   "FFmpeg",
		Status: StatusOK,
		Detail: path,
	}
}

func checkAuth(opts Options) Check {
	sessState := "missing"
	status := StatusWarn
	if opts.HasSessionID {
		sessState = "present"
		status = StatusOK
	}
	source := strings.TrimSpace(opts.AuthSource)
	if source == "" {
		source = "none"
	}
	detail := fmt.Sprintf("sessionid=%s source=%s", sessState, source)
	if sum := strings.TrimSpace(opts.CookiesSummary); sum != "" {
		detail += " (" + sum + ")"
	}
	return Check{
		Name:   "Auth / Cookies",
		Status: status,
		Detail: detail,
	}
}

func probeDir(name, dir string, createIfMissing bool) Check {
	if createIfMissing {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf("%s: mkdir failed: %v", dir, err)}
		}
	}
	f, err := os.CreateTemp(dir, ".reelvault-doctor-probe-*")
	if err != nil {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf("%s: not writable: %v", dir, err)}
	}
	probePath := f.Name()
	_, writeErr := f.WriteString("ok")
	closeErr := f.Close()
	_ = os.Remove(probePath)

	if writeErr != nil {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf("%s: write failed: %v", dir, writeErr)}
	}
	if closeErr != nil {
		return Check{Name: name, Status: StatusFail, Detail: fmt.Sprintf("%s: close failed: %v", dir, closeErr)}
	}
	return Check{
		Name:   name,
		Status: StatusOK,
		Detail: fmt.Sprintf("%s (writable)", filepath.Clean(dir)),
	}
}

// Healthy returns true iff no check has StatusFail.
func Healthy(checks []Check) bool {
	for _, c := range checks {
		if c.Status == StatusFail {
			return false
		}
	}
	return true
}

// FormatReport renders checks as a clean plain-text diagnostic report.
func FormatReport(checks []Check) string {
	var b strings.Builder
	for _, c := range checks {
		fmt.Fprintf(&b, "[%-4s] %-16s %s\n", string(c.Status), c.Name, c.Detail)
	}
	return b.String()
}
