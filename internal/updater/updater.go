package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// Repo is the canonical GitHub repository slug.
	Repo = "Taki7980/reelvault"

	defaultLatestReleaseURL = "https://api.github.com/repos/" + Repo + "/releases/latest"
	defaultReleaseBaseURL   = "https://github.com/" + Repo + "/releases/download"

	maxMetadataBytes = 1 << 20   // 1 MiB
	maxBinaryBytes   = 256 << 20 // 256 MiB
)

var semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// Options configures a self-update or update-check operation.
type Options struct {
	CurrentVersion   string
	TargetVersion    string // Optional explicit X.Y.Z (without leading v).
	ExecutablePath   string // Path to replace; defaults to os.Executable().
	CheckOnly        bool
	Force            bool
	GOOS             string
	GOARCH           string
	LatestReleaseURL string
	ReleaseBaseURL   string
	HTTPClient       *http.Client
	AuthToken        string // Optional GitHub token sent only to api.github.com.
	Progress         func(downloaded, total int64)
}

// Result reports the outcome of Check or Update.
type Result struct {
	CurrentVersion string
	LatestVersion  string
	AssetName      string
	ExecutablePath string
	SHA256         string
	UpdateAvail    bool
	Updated        bool
	BytesWritten   int64
}

// AssetName returns the canonical release asset name for the given version and platform.
func AssetName(version, goos, goarch string) string {
	v := NormalizeVersion(version)
	name := fmt.Sprintf("reelvault-v%s-%s-%s", v, goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// NormalizeVersion trims a leading "v"/"V", whitespace, and any "-go" dev suffix.
func NormalizeVersion(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	s = strings.TrimSuffix(s, "-go")
	return s
}

// CompareVersions compares two strict X.Y.Z semantic versions.
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareVersions(a, b string) (int, error) {
	pa, err := parseSemver(a)
	if err != nil {
		return 0, err
	}
	pb, err := parseSemver(b)
	if err != nil {
		return 0, err
	}
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1, nil
		}
		if pa[i] > pb[i] {
			return 1, nil
		}
	}
	return 0, nil
}

func parseSemver(raw string) ([3]int, error) {
	var out [3]int
	v := NormalizeVersion(raw)
	if !semverRe.MatchString(v) {
		return out, fmt.Errorf("invalid semantic version %q (expected X.Y.Z)", raw)
	}
	parts := strings.Split(v, ".")
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return out, fmt.Errorf("invalid version number %q: %w", raw, err)
		}
		out[i] = n
	}
	return out, nil
}

// ParseChecksum extracts the expected lowercase hex SHA-256 digest for asset from SHA256SUMS text.
func ParseChecksum(sums []byte, asset string) (string, error) {
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == asset {
			digest := strings.ToLower(fields[0])
			if len(digest) != 64 {
				return "", fmt.Errorf("malformed SHA-256 digest for %s", asset)
			}
			if _, err := hex.DecodeString(digest); err != nil {
				return "", fmt.Errorf("malformed SHA-256 hex for %s: %w", asset, err)
			}
			return digest, nil
		}
	}
	return "", fmt.Errorf("no SHA-256 checksum listed for %s", asset)
}

// CleanupOld removes stale ".old" backup binaries left behind by earlier Windows self-updates.
// Errors are intentionally ignored because a running process still holds a lock on its own file.
func CleanupOld(exe string) {
	if exe == "" {
		return
	}
	dir := filepath.Dir(exe)
	base := filepath.Base(exe) + ".old"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), base) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// Run checks GitHub Releases for the latest (or requested) version of ReelVault,
// verifies its SHA-256 digest against SHA256SUMS, and atomically replaces the executable.
func Run(ctx context.Context, opts Options) (Result, error) {
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.LatestReleaseURL == "" {
		opts.LatestReleaseURL = defaultLatestReleaseURL
	}
	if opts.ReleaseBaseURL == "" {
		opts.ReleaseBaseURL = defaultReleaseBaseURL
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				ResponseHeaderTimeout: 30 * time.Second,
				IdleConnTimeout:       60 * time.Second,
			},
		}
	}
	current := NormalizeVersion(opts.CurrentVersion)
	exe := opts.ExecutablePath
	if exe == "" && !opts.CheckOnly {
		resolved, err := os.Executable()
		if err == nil {
			resolved, err = filepath.EvalSymlinks(resolved)
		}
		if err != nil {
			return Result{}, fmt.Errorf("resolve current executable: %w", err)
		}
		exe = resolved
	}

	res := Result{
		CurrentVersion: current,
		ExecutablePath: exe,
	}

	// 1. Resolve target version
	var targetVer string
	if strings.TrimSpace(opts.TargetVersion) != "" {
		targetVer = NormalizeVersion(opts.TargetVersion)
		if !semverRe.MatchString(targetVer) {
			return res, fmt.Errorf("invalid --version %q (expected X.Y.Z)", opts.TargetVersion)
		}
	} else {
		var err error
		targetVer, err = fetchLatestVersion(ctx, client, opts.LatestReleaseURL, current, opts.AuthToken)
		if err != nil {
			return res, err
		}
	}
	res.LatestVersion = targetVer
	res.AssetName = AssetName(targetVer, opts.GOOS, opts.GOARCH)

	cmp, cmpErr := CompareVersions(current, targetVer)
	if cmpErr == nil {
		res.UpdateAvail = cmp < 0
		if !opts.Force && cmp >= 0 && strings.TrimSpace(opts.TargetVersion) == "" {
			return res, nil
		}
		if !opts.Force && cmp == 0 {
			return res, nil
		}
	} else {
		// Unparseable dev version: treat release as newer when strings differ.
		res.UpdateAvail = current != targetVer
		if !opts.Force && current == targetVer {
			return res, nil
		}
	}

	if opts.CheckOnly {
		return res, nil
	}

	// 2. Download and parse SHA256SUMS
	base := strings.TrimRight(opts.ReleaseBaseURL, "/") + "/v" + targetVer
	sumsBody, err := downloadBytes(ctx, client, base+"/SHA256SUMS", current, "", maxMetadataBytes)
	if err != nil {
		return res, fmt.Errorf("fetch SHA256SUMS for v%s: %w", targetVer, err)
	}
	wantHash, err := ParseChecksum(sumsBody, res.AssetName)
	if err != nil {
		return res, err
	}

	// 3. Stream binary to temp file in destination directory while computing SHA-256
	dir := filepath.Dir(exe)
	tmpFile, err := os.CreateTemp(dir, ".reelvault-update-*")
	if err != nil {
		return res, fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	gotHash, written, err := downloadToFile(ctx, client, base+"/"+res.AssetName, current, tmpFile, maxBinaryBytes, opts.Progress)
	if cerr := tmpFile.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return res, fmt.Errorf("download %s: %w", res.AssetName, err)
	}
	if gotHash != wantHash {
		return res, fmt.Errorf("SHA-256 verification failed for %s (expected %s, got %s)", res.AssetName, wantHash, gotHash)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return res, fmt.Errorf("chmod temp binary: %w", err)
	}

	// 4. Atomically swap executable (Windows-safe rename dance)
	if err := ReplaceExecutable(exe, tmpPath); err != nil {
		return res, fmt.Errorf("replace %s: %w", exe, err)
	}
	cleanupTmp = false
	res.SHA256 = gotHash
	res.BytesWritten = written
	res.Updated = true
	return res, nil
}

// ReplaceExecutable replaces targetPath with stagedPath on the same filesystem.
// On Windows a running executable cannot be overwritten directly, so it is
// renamed to targetPath.old first and cleaned up on the next run.
func ReplaceExecutable(targetPath, stagedPath string) error {
	CleanupOld(targetPath)

	if _, err := os.Lstat(targetPath); errors.Is(err, os.ErrNotExist) {
		return os.Rename(stagedPath, targetPath)
	} else if err != nil {
		return err
	}

	oldPath := targetPath + ".old"
	if _, err := os.Lstat(oldPath); err == nil {
		oldPath = fmt.Sprintf("%s.old-%d", targetPath, time.Now().UnixNano())
	}
	if err := os.Rename(targetPath, oldPath); err != nil {
		return err
	}
	if err := os.Rename(stagedPath, targetPath); err != nil {
		_ = os.Rename(oldPath, targetPath)
		return err
	}
	_ = os.Remove(oldPath) // May fail on Windows while this process executes from it; cleaned up next run.
	return nil
}

func fetchLatestVersion(ctx context.Context, client *http.Client, endpoint, current, authToken string) (string, error) {
	body, err := downloadBytes(ctx, client, endpoint, current, authToken, maxMetadataBytes)
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			return "", fmt.Errorf("no GitHub release found for %s yet (push a release or run install.ps1/go install): %w", Repo, err)
		}
		return "", fmt.Errorf("check latest release: %w", err)
	}
	var rel struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(body, &rel); err != nil {
		return "", fmt.Errorf("parse latest release response: %w", err)
	}
	v := NormalizeVersion(rel.TagName)
	if !semverRe.MatchString(v) {
		return "", fmt.Errorf("unexpected latest release tag %q", rel.TagName)
	}
	return v, nil
}

func downloadBytes(ctx context.Context, client *http.Client, rawURL, current, authToken string, limit int64) ([]byte, error) {
	req, err := newRequest(ctx, rawURL, current, authToken)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, formatHTTPError(rawURL, resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("GET %s: response exceeds %d bytes", rawURL, limit)
	}
	return data, nil
}

func downloadToFile(
	ctx context.Context,
	client *http.Client,
	rawURL, current string,
	dst io.Writer,
	limit int64,
	progress func(downloaded, total int64),
) (string, int64, error) {
	req, err := newRequest(ctx, rawURL, current, "")
	if err != nil {
		return "", 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, formatHTTPError(rawURL, resp)
	}
	if resp.ContentLength > limit {
		return "", 0, fmt.Errorf("binary exceeds maximum allowed size (%d bytes)", limit)
	}

	hasher := sha256.New()
	mw := io.MultiWriter(dst, hasher)
	buf := make([]byte, 64*1024)
	var total int64
	lastTick := time.Time{}

	for {
		if err := ctx.Err(); err != nil {
			return "", total, err
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > limit {
				return "", total, fmt.Errorf("binary exceeds maximum allowed size (%d bytes)", limit)
			}
			if _, werr := mw.Write(buf[:n]); werr != nil {
				return "", total, werr
			}
			if progress != nil && (lastTick.IsZero() || time.Since(lastTick) >= 80*time.Millisecond) {
				progress(total, resp.ContentLength)
				lastTick = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", total, rerr
		}
	}
	if resp.ContentLength > 0 && total != resp.ContentLength {
		return "", total, fmt.Errorf("truncated download: got %d of %d bytes", total, resp.ContentLength)
	}
	if progress != nil {
		progress(total, resp.ContentLength)
	}
	return hex.EncodeToString(hasher.Sum(nil)), total, nil
}

func newRequest(ctx context.Context, rawURL, current, authToken string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "reelvault/"+current)
	if authToken != "" {
		if u, err := url.Parse(rawURL); err == nil && strings.EqualFold(u.Hostname(), "api.github.com") {
			req.Header.Set("Authorization", "Bearer "+authToken)
			req.Header.Set("Accept", "application/vnd.github+json")
		}
	}
	return req, nil
}

func formatHTTPError(rawURL string, resp *http.Response) error {
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return fmt.Errorf("GET %s: GitHub API rate limit reached (%s); try again later or set GITHUB_TOKEN", rawURL, resp.Status)
		}
	}
	return fmt.Errorf("GET %s: %s", rawURL, resp.Status)
}
