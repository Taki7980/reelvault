package instagram

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
	rverrors "github.com/Taki7980/reelvault/internal/errors"
	"github.com/Taki7980/reelvault/internal/target"
)

const (
	// DefaultBaseURL is Instagram's web origin. Overridable in tests via ClientOptions.BaseURL.
	DefaultBaseURL = "https://www.instagram.com"
	// IGWebAppID is Instagram's standard web client application identifier.
	IGWebAppID = "936619743392459"
	// DefaultUserAgent mimics a modern desktop browser matching typical cookies.txt exports.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36"
)

var copyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 256*1024)
		return &b
	},
}

var fileWriterPool = sync.Pool{
	New: func() any {
		return bufio.NewWriterSize(nil, 256*1024)
	},
}

// ClientOptions configures an Instagram HTTP/2 Client.
type ClientOptions struct {
	BaseURL           string
	UserAgent         string
	Cookies           *cookies.Jar
	DelaySeconds      float64
	MaxRetries        int
	RetryWait         time.Duration
	ProxyURL          string
	UseTLSFingerprint bool
	HTTPClient        *http.Client
}

// Client performs pure-Go HTTP/2 requests to Instagram web/REST endpoints and CDN media URLs.
// It strictly honors zero-bypass policy: any login wall, challenge, checkpoint, or 429 halt
// is surfaced immediately as a typed ClassifiedError.
type Client struct {
	baseURL    string
	userAgent  string
	cookies    *cookies.Jar
	delay      time.Duration
	maxRetries int
	retryWait  time.Duration
	httpClient *http.Client

	rateMu   sync.Mutex
	lastReq  time.Time
	dirCache sync.Map // avoids repeated os.MkdirAll syscalls for shared section dirs
	onRetry  func(wait time.Duration, err error)

	// Dynamic public web session tokens extracted from Instagram SSR HTML (no hardcoded doc_ids).
	webCSRF         string
	webLSD          string
	webCookies      map[string]string
	postsDocID      string
	reelsDocID      string
	postDetailDocID string

	// Dynamic logged-in Polaris GraphQL tokens discovered from HTML/JS bundles (cached 12h).
	authLSD    string
	authFBDTSG string
	authDocIDs map[string]string
}

// NewClient constructs a Client with tuned HTTP/2 pooling and no short body timeout
// (using per-request context + ResponseHeaderTimeout instead).
func NewClient(opts ClientOptions) *Client {
	base := strings.TrimRight(opts.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	ua := opts.UserAgent
	if ua == "" {
		ua = DefaultUserAgent
	}
	hc := opts.HTTPClient
	if hc == nil {
		checkRedir := func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return rverrors.New(rverrors.CatBlocked, "too many redirects", nil)
			}
			p := strings.ToLower(req.URL.Path)
			if strings.Contains(p, "/accounts/login") {
				return rverrors.New(rverrors.CatAuthRequired, "Instagram redirected to login — attach valid cookies.txt to continue", nil)
			}
			if strings.Contains(p, "/challenge") || strings.Contains(p, "/checkpoint") {
				return rverrors.New(rverrors.CatBlocked, "Instagram requires a browser verification challenge — complete it in your browser (no bypass attempted)", nil)
			}
			return nil
		}
		if opts.UseTLSFingerprint && strings.HasPrefix(strings.ToLower(base), "https://") {
			if tc, err := NewChromeHTTPClient(opts.ProxyURL, checkRedir); err == nil {
				hc = tc
			}
		}
		if hc == nil {
			hc = &http.Client{
				Transport:     standardProxyTransport(opts.ProxyURL),
				CheckRedirect: checkRedir,
			}
		}
	}
	retryWait := opts.RetryWait
	if retryWait <= 0 {
		retryWait = 20 * time.Second
	}
	var delay time.Duration
	if opts.DelaySeconds > 0 {
		delay = time.Duration(opts.DelaySeconds * float64(time.Second))
	}
	return &Client{
		baseURL:    base,
		userAgent:  ua,
		cookies:    opts.Cookies,
		delay:      delay,
		maxRetries: opts.MaxRetries,
		retryWait:  retryWait,
		httpClient: hc,
	}
}

// SetCookies swaps the active cookie jar safely before starting a new operation.
func (c *Client) SetCookies(jar *cookies.Jar) {
	c.rateMu.Lock()
	c.cookies = jar
	c.rateMu.Unlock()
}

// IsAuthenticated reports whether the client currently carries a valid non-expired sessionid cookie.
func (c *Client) IsAuthenticated() bool {
	c.rateMu.Lock()
	jar := c.cookies
	c.rateMu.Unlock()
	return jar != nil && jar.IsAuthenticated()
}

// OwnUserID returns the ds_user_id cookie value parsed as int64, or 0 if unauthenticated.
func (c *Client) OwnUserID() int64 {
	c.rateMu.Lock()
	jar := c.cookies
	c.rateMu.Unlock()
	if jar == nil {
		return 0
	}
	return asInt64(jar.DSUserID())
}

// SetOnRetry registers an optional callback invoked before each retry backoff sleep.
func (c *Client) SetOnRetry(fn func(wait time.Duration, err error)) {
	c.rateMu.Lock()
	c.onRetry = fn
	c.rateMu.Unlock()
}

func (c *Client) notifyRetry(attempt int, wait time.Duration, err error) {
	c.rateMu.Lock()
	fn := c.onRetry
	c.rateMu.Unlock()
	if fn != nil {
		fn(wait, err)
	}
}

func (c *Client) waitRateLimit(ctx context.Context) error {
	c.rateMu.Lock()
	delay := c.delay
	last := c.lastReq
	c.rateMu.Unlock()
	if delay <= 0 || last.IsZero() {
		c.rateMu.Lock()
		c.lastReq = time.Now()
		c.rateMu.Unlock()
		return nil
	}
	// Polite +/-15% jitter around configured delay
	target := time.Duration(float64(delay) * (0.85 + rand.Float64()*0.30))
	wait := target - time.Since(last)
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	c.rateMu.Lock()
	c.lastReq = time.Now()
	c.rateMu.Unlock()
	return nil
}

func (c *Client) applyHeaders(req *http.Request, isAPI bool) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if isAPI {
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("X-IG-App-ID", IGWebAppID)
		req.Header.Set("X-ASBD-ID", "359341")
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		req.Header.Set("Origin", c.baseURL)
		req.Header.Set("Referer", c.baseURL+"/")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Dest", "empty")
	} else {
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Referer", DefaultBaseURL+"/")
	}

	c.rateMu.Lock()
	jar := c.cookies
	c.rateMu.Unlock()
	if isAPI && jar != nil {
		if hdr := jar.CookieHeader(); hdr != "" {
			req.Header.Set("Cookie", hdr)
		}
		if csrf := jar.CSRFToken(); csrf != "" {
			req.Header.Set("X-CSRFToken", csrf)
		}
	}
}

// GetJSON executes a rate-limited, retry-bounded GET request and decodes the JSON object.
func (c *Client) GetJSON(ctx context.Context, pathAndQuery string) (map[string]any, error) {
	return c.doJSON(ctx, http.MethodGet, pathAndQuery, "")
}

// PostFormJSON executes a rate-limited, retry-bounded form-encoded POST request and decodes JSON.
func (c *Client) PostFormJSON(ctx context.Context, path string, form url.Values) (map[string]any, error) {
	return c.doJSON(ctx, http.MethodPost, path, form.Encode())
}

func (c *Client) doJSON(ctx context.Context, method, pathAndQuery, formBody string) (map[string]any, error) {
	fullURL := c.baseURL + pathAndQuery
	var out map[string]any

	err := rverrors.RetryWithBackoff(ctx, c.maxRetries, c.retryWait, func(attempt int) error {
		if err := c.waitRateLimit(ctx); err != nil {
			return err
		}
		var bodyReader io.Reader
		if formBody != "" {
			bodyReader = strings.NewReader(formBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return rverrors.New(rverrors.CatValidation, fmt.Sprintf("build request %s: %v", pathAndQuery, err), err)
		}
		c.applyHeaders(req, true)
		if formBody != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Preserve typed redirect errors (login_required / challenge)
			if rverrors.IsRestriction(err) {
				return err
			}
			return rverrors.New(rverrors.CatTransient, fmt.Sprintf("network error requesting %s", pathAndQuery), err)
		}
		defer resp.Body.Close()

		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		if readErr != nil {
			return rverrors.New(rverrors.CatTransient, "read API response body", readErr)
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			return rverrors.NewHTTP(resp.StatusCode, "Instagram rate limited (HTTP 429) — please wait before retrying")
		}
		if resp.StatusCode >= 400 {
			snippet := summarizeErrorBody(raw)
			return rverrors.NewHTTP(resp.StatusCode, snippet)
		}

		var doc map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			lower := strings.ToLower(string(raw))
			if strings.Contains(lower, "accounts/login") || strings.Contains(lower, "loginpage") {
				return rverrors.New(rverrors.CatAuthRequired, "Instagram returned login page — attach fresh cookies.txt", nil)
			}
			return rverrors.New(rverrors.CatTransient, "Instagram returned non-JSON response (possible rate limit or login gate)", err)
		}

		// Inspect Instagram application-level error payloads returned with HTTP 200.
		if apiErr := inspectInstagramStatus(doc); apiErr != nil {
			return apiErr
		}
		out = doc
		return nil
	}, c.notifyRetry)

	if err != nil {
		return nil, err
	}
	return out, nil
}

func inspectInstagramStatus(doc map[string]any) error {
	if doc == nil {
		return nil
	}
	if reqLogin, _ := doc["require_login"].(bool); reqLogin {
		return rverrors.New(rverrors.CatAuthRequired, "Instagram requires login (require_login=true) — attach valid cookies.txt", nil)
	}
	status := strings.ToLower(asString(doc["status"]))
	if status == "fail" {
		msg := firstNonEmpty(asString(doc["message"]), asString(doc["error_type"]), "Instagram API returned status=fail")
		cat := rverrors.ClassifyMessage(msg)
		return rverrors.New(cat, msg, nil)
	}
	return nil
}

func summarizeErrorBody(raw []byte) string {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) == nil {
		if msg := firstNonEmpty(asString(doc["message"]), asString(doc["error_type"])); msg != "" {
			return msg
		}
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "empty error response from Instagram"
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "<!doctype") || strings.Contains(lower, "<html") || strings.Contains(lower, "<head") {
		title := extractHTMLTitle(s)
		titleLower := strings.ToLower(title)
		if strings.Contains(titleLower, "page not found") {
			return "Instagram returned Page Not Found (endpoint may be gated/moved or profile does not exist)"
		}
		if strings.Contains(titleLower, "log in") || strings.Contains(titleLower, "login") {
			return "Instagram returned an HTML login page — attach valid cookies.txt or try again"
		}
		if strings.Contains(titleLower, "challenge") || strings.Contains(titleLower, "checkpoint") {
			return "Instagram requires a browser verification challenge — complete it in your browser"
		}
		if title != "" && !strings.EqualFold(title, "instagram") {
			return title
		}
		if strings.Contains(lower, "login_required") || strings.Contains(lower, `"require_login":true`) {
			return "Instagram returned an HTML login page — attach valid cookies.txt or try again"
		}
		return "Instagram returned an HTML error page (account may not exist, or may require login)"
	}
	if len(s) > 180 {
		s = s[:180] + "..."
	}
	return s
}

func extractHTMLTitle(s string) string {
	lower := strings.ToLower(s)
	start := strings.Index(lower, "<title")
	if start < 0 {
		return ""
	}
	gt := strings.Index(s[start:], ">")
	if gt < 0 {
		return ""
	}
	contentStart := start + gt + 1
	end := strings.Index(lower[contentStart:], "</title>")
	if end < 0 {
		return ""
	}
	t := strings.TrimSpace(s[contentStart : contentStart+end])
	t = strings.ReplaceAll(t, "\n", " ")
	t = strings.ReplaceAll(t, "\r", " ")
	return strings.TrimSpace(t)
}

// FetchWebProfile fetches /api/v1/users/web_profile_info/?username=...
func (c *Client) FetchWebProfile(ctx context.Context, username string) (map[string]any, error) {
	q := url.Values{}
	q.Set("username", username)
	return c.GetJSON(ctx, "/api/v1/users/web_profile_info/?"+q.Encode())
}

// FetchUserInfoByID fetches /api/v1/users/{id}/info/ (requires auth in most cases).
func (c *Client) FetchUserInfoByID(ctx context.Context, userID int64) (map[string]any, error) {
	return c.GetJSON(ctx, fmt.Sprintf("/api/v1/users/%d/info/", userID))
}

// FetchUserFeedPage fetches one page of /api/v1/feed/user/{user_id}/?count=33&max_id=...
func (c *Client) FetchUserFeedPage(ctx context.Context, userID int64, maxID string) (map[string]any, error) {
	q := url.Values{}
	q.Set("count", "33")
	if maxID != "" {
		q.Set("max_id", maxID)
	}
	return c.GetJSON(ctx, fmt.Sprintf("/api/v1/feed/user/%d/?%s", userID, q.Encode()))
}

// FetchClipsPage fetches one page of /api/v1/clips/user/ (Reels tab).
func (c *Client) FetchClipsPage(ctx context.Context, userID int64, maxID string) (map[string]any, error) {
	form := url.Values{}
	form.Set("target_user_id", fmt.Sprintf("%d", userID))
	form.Set("page_size", "12")
	form.Set("include_feed_video", "true")
	if maxID != "" {
		form.Set("max_id", maxID)
	}
	return c.PostFormJSON(ctx, "/api/v1/clips/user/", form)
}

// FetchTrialClipsPage fetches one page of /api/v1/clips/trial_clips/ (Trial Reels for an authenticated account).
func (c *Client) FetchTrialClipsPage(ctx context.Context, userID int64, maxID string) (map[string]any, error) {
	form := url.Values{}
	form.Set("target_user_id", fmt.Sprintf("%d", userID))
	form.Set("page_size", "12")
	if maxID != "" {
		form.Set("max_id", maxID)
	}
	return c.PostFormJSON(ctx, "/api/v1/clips/trial_clips/", form)
}

// ResolveShareURL follows an Instagram /share/... redirect and parses the destination target.
// It stops on login/challenge walls and guards against redirect loops.
func (c *Client) ResolveShareURL(ctx context.Context, rawURL string) (target.Target, error) {
	if err := c.waitRateLimit(ctx); err != nil {
		return target.Target{}, err
	}
	reqURL := rawURL
	if strings.HasPrefix(rawURL, "/") {
		reqURL = c.baseURL + rawURL
	} else if u, err := url.Parse(rawURL); err == nil && c.baseURL != DefaultBaseURL {
		// Honor test server BaseURL overrides when resolving /share/ links.
		if bu, bErr := url.Parse(c.baseURL); bErr == nil && bu.Host != "" && strings.Contains(strings.ToLower(u.Host), "instagram.com") {
			u.Scheme = bu.Scheme
			u.Host = bu.Host
			reqURL = u.String()
		}
	}

	resolved := ""
	hc := *c.httpClient
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 6 {
			return rverrors.New(rverrors.CatBlocked, "too many redirects resolving share link", nil)
		}
		p := strings.ToLower(req.URL.Path)
		if strings.Contains(p, "/accounts/login") {
			return rverrors.New(rverrors.CatAuthRequired, "Instagram redirected share link to login — attach valid cookies.txt to resolve it", nil)
		}
		if strings.Contains(p, "/challenge") || strings.Contains(p, "/checkpoint") {
			return rverrors.New(rverrors.CatBlocked, "Instagram requires a browser verification challenge", nil)
		}
		if !strings.HasPrefix(p, "/share/") {
			resolved = req.URL.String()
			return http.ErrUseLastResponse
		}
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return target.Target{}, rverrors.New(rverrors.CatValidation, "invalid share URL", err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	c.rateMu.Lock()
	jar := c.cookies
	c.rateMu.Unlock()
	if jar != nil {
		if hdr := jar.CookieHeader(); hdr != "" {
			req.Header.Set("Cookie", hdr)
		}
	}

	resp, err := hc.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err != nil && resolved == "" {
		if ctx.Err() != nil {
			return target.Target{}, ctx.Err()
		}
		if rverrors.IsRestriction(err) {
			return target.Target{}, err
		}
		return target.Target{}, rverrors.New(rverrors.CatTransient, "could not resolve share link", err)
	}
	if resolved == "" {
		return target.Target{}, rverrors.New(rverrors.CatNotFound, "Instagram share link did not redirect to a post, reel, or profile", nil)
	}
	// If BaseURL was overridden (e.g. httptest), rewrite host back to instagram.com for target.ParseTarget.
	if u, pErr := url.Parse(resolved); pErr == nil && c.baseURL != DefaultBaseURL {
		if bu, bErr := url.Parse(c.baseURL); bErr == nil && strings.EqualFold(u.Host, bu.Host) {
			u.Scheme = "https"
			u.Host = "www.instagram.com"
			resolved = u.String()
		}
	}
	parsed, pErr := target.ParseTarget(resolved)
	if pErr != nil {
		return target.Target{}, rverrors.New(rverrors.CatNotFound, "share link resolved to unsupported URL: "+resolved, pErr)
	}
	if parsed.Kind == target.KindShare {
		return target.Target{}, rverrors.New(rverrors.CatNotFound, "share link redirected back to another share link", nil)
	}
	return parsed, nil
}

// FetchHighlightsTray fetches /api/v1/highlights/{user_id}/highlights_tray/.
func (c *Client) FetchHighlightsTray(ctx context.Context, userID int64) (map[string]any, error) {
	return c.GetJSON(ctx, fmt.Sprintf("/api/v1/highlights/%d/highlights_tray/", userID))
}

// FetchReelsMedia fetches active stories (reel_ids=<uid>) or highlight reels (reel_ids=highlight:<id>).
func (c *Client) FetchReelsMedia(ctx context.Context, reelID string) (map[string]any, error) {
	q := url.Values{}
	q.Set("reel_ids", reelID)
	return c.GetJSON(ctx, "/api/v1/feed/reels_media/?"+q.Encode())
}

// FetchTaggedPage fetches one page of /api/v1/usertags/{user_id}/feed/.
func (c *Client) FetchTaggedPage(ctx context.Context, userID int64, maxID string) (map[string]any, error) {
	q := url.Values{}
	q.Set("count", "12")
	if maxID != "" {
		q.Set("max_id", maxID)
	}
	return c.GetJSON(ctx, fmt.Sprintf("/api/v1/usertags/%d/feed/?%s", userID, q.Encode()))
}

// FetchSavedPage fetches one page of /api/v1/feed/saved/posts/ (authenticated own account).
func (c *Client) FetchSavedPage(ctx context.Context, maxID string) (map[string]any, error) {
	q := url.Values{}
	if maxID != "" {
		q.Set("max_id", maxID)
	}
	return c.GetJSON(ctx, "/api/v1/feed/saved/posts/?"+q.Encode())
}

// FetchMediaInfo fetches /api/v1/media/{media_id}/info/ for a single post, Reel, or TV item.
func (c *Client) FetchMediaInfo(ctx context.Context, mediaID int64) (map[string]any, error) {
	return c.GetJSON(ctx, fmt.Sprintf("/api/v1/media/%d/info/", mediaID))
}

// DownloadResult reports bytes written and SHA-256 checksum for a downloaded file.
type DownloadResult struct {
	Bytes   int64
	SHA256  string
	Resumed bool
}

func (c *Client) ensureDir(dir string) error {
	if _, ok := c.dirCache.Load(dir); ok {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	c.dirCache.Store(dir, struct{}{})
	return nil
}

// DownloadFile downloads rawURL to destPath atomically via destPath+".part", supporting HTTP Range
// resume, sync.Pool 256KB buffers, cached mkdir, streaming SHA-256, and throttled progress callbacks.
func (c *Client) DownloadFile(
	ctx context.Context,
	rawURL string,
	destPath string,
	onChunk func(doneBytes, totalBytes int64, speedBPS float64),
) (DownloadResult, error) {
	if err := c.ensureDir(filepath.Dir(destPath)); err != nil {
		return DownloadResult{}, fmt.Errorf("mkdir for %s: %w", destPath, err)
	}
	partPath := destPath + ".part"
	var res DownloadResult

	err := rverrors.RetryWithBackoff(ctx, c.maxRetries, 3*time.Second, func(attempt int) error {
		var offset int64
		if fi, err := os.Stat(partPath); err == nil && fi.Size() > 0 {
			offset = fi.Size()
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return rverrors.New(rverrors.CatValidation, "invalid media URL", err)
		}
		// Guard against silent mid-stream stalls without cutting off fast large downloads.
		const stallTimeout = 45 * time.Second
		readCtx, cancelRead := context.WithCancel(ctx)
		req = req.WithContext(readCtx)
		var stalled sync.Once
		isStalled := false
		stallTimer := time.AfterFunc(stallTimeout, func() {
			stalled.Do(func() {
				isStalled = true
				cancelRead()
			})
		})
		defer func() {
			stallTimer.Stop()
			cancelRead()
		}()
		c.applyHeaders(req, false)
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isStalled {
				return rverrors.New(rverrors.CatTransient, "media request stalled for 45s — retrying", err)
			}
			return rverrors.New(rverrors.CatTransient, "media download network error", err)
		}
		defer resp.Body.Close()
		stallTimer.Reset(stallTimeout)

		// Handle already-complete partial file (416 Range Not Satisfiable) by restarting cleanly.
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			_ = os.Remove(partPath)
			return rverrors.New(rverrors.CatTransient, "restarting range download", nil)
		}
		if resp.StatusCode >= 400 {
			return rverrors.NewHTTP(resp.StatusCode, fmt.Sprintf("media download failed (HTTP %d)", resp.StatusCode))
		}

		resumed := false
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		totalExpected := resp.ContentLength
		written := int64(0)
		if resp.StatusCode == http.StatusPartialContent && offset > 0 {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
			resumed = true
			written = offset
			if resp.ContentLength > 0 {
				totalExpected = offset + resp.ContentLength
			}
		}

		f, err := os.OpenFile(partPath, flags, 0o644)
		if err != nil {
			return fmt.Errorf("open part file %s: %w", partPath, err)
		}

		bw := fileWriterPool.Get().(*bufio.Writer)
		bw.Reset(f)
		releaseWriter := func() {
			bw.Reset(nil)
			fileWriterPool.Put(bw)
		}

		hasher := sha256.New()
		bufPtr := copyBufPool.Get().(*[]byte)
		defer copyBufPool.Put(bufPtr)
		buf := *bufPtr

		started := time.Now()
		lastTick := started
		sessionBytes := int64(0)

		for {
			if ctx.Err() != nil {
				_ = bw.Flush()
				releaseWriter()
				_ = f.Close()
				return ctx.Err() // preserve .part on Ctrl+C cancel!
			}
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				stallTimer.Reset(stallTimeout)
				if _, wErr := bw.Write(buf[:n]); wErr != nil {
					releaseWriter()
					_ = f.Close()
					return fmt.Errorf("write part file %s: %w", partPath, wErr)
				}
				if !resumed {
					_, _ = hasher.Write(buf[:n])
				}
				written += int64(n)
				sessionBytes += int64(n)

				if onChunk != nil && time.Since(lastTick) >= 80*time.Millisecond {
					secs := time.Since(started).Seconds()
					speed := 0.0
					if secs > 0 {
						speed = float64(sessionBytes) / secs
					}
					onChunk(written, totalExpected, speed)
					lastTick = time.Now()
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				_ = bw.Flush()
				releaseWriter()
				_ = f.Close()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if isStalled {
					return rverrors.New(rverrors.CatTransient, "media stream stalled for 45s — resuming from saved bytes", readErr)
				}
				return rverrors.New(rverrors.CatTransient, "interrupted media stream", readErr)
			}
		}

		flushErr := bw.Flush()
		releaseWriter()
		if flushErr != nil {
			_ = f.Close()
			return fmt.Errorf("flush part file %s: %w", partPath, flushErr)
		}
		if err := f.Close(); err != nil {
			return err
		}

		if totalExpected > 0 && written != totalExpected {
			return rverrors.New(rverrors.CatTransient, fmt.Sprintf("incomplete download: got %d of %d bytes", written, totalExpected), nil)
		}
		if written == 0 {
			_ = os.Remove(partPath)
			return rverrors.New(rverrors.CatTransient, "server returned 0-byte media file", nil)
		}

		if err := os.Rename(partPath, destPath); err != nil {
			return fmt.Errorf("commit media file %s: %w", destPath, err)
		}

		sum := ""
		if resumed {
			// Compute SHA-256 over final combined file.
			if rf, err := os.Open(destPath); err == nil {
				h := sha256.New()
				_, _ = io.CopyBuffer(h, rf, buf)
				_ = rf.Close()
				sum = hex.EncodeToString(h.Sum(nil))
			}
		} else {
			sum = hex.EncodeToString(hasher.Sum(nil))
		}

		if onChunk != nil {
			secs := time.Since(started).Seconds()
			speed := 0.0
			if secs > 0 {
				speed = float64(sessionBytes) / secs
			}
			onChunk(written, written, speed)
		}

		res = DownloadResult{Bytes: written, SHA256: sum, Resumed: resumed}
		return nil
	}, c.notifyRetry)

	return res, err
}
