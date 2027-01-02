package cookies

import (
	"bufio"
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	SourceFile    = "file"
	SourceFirefox = "firefox"
	SourceEnv     = "env"
	SourceNone    = "none"
)

// Cookie represents a single parsed HTTP cookie.
type Cookie struct {
	Domain            string
	Path              string
	Name              string
	Value             string
	Secure            bool
	IncludeSubdomains bool
	Expires           int64
	HttpOnly          bool
}

// String returns a redacted representation of the cookie.
func (c Cookie) String() string {
	return fmt.Sprintf("Cookie{Domain:%q, Path:%q, Name:%q, Value:[REDACTED], Secure:%t, HttpOnly:%t, Expires:%d}",
		c.Domain, c.Path, c.Name, c.Secure, c.HttpOnly, c.Expires)
}

// Jar holds Instagram cookies loaded from a single source.
type Jar struct {
	Source     string
	SourceKind string
	Cookies    []Cookie
	ExpiresAt  time.Time
}

// Summary contains non-sensitive metadata about a Jar.
type Summary struct {
	Source       string
	SourceKind   string
	CookieCount  int
	HasSessionID bool
	HasCSRF      bool
	HasUserID    bool
	Expired      bool
	ExpiresAt    time.Time
}

// String returns a redacted summary string of the Jar.
func (j *Jar) String() string {
	if j == nil {
		return "Jar{SourceKind:\"none\", CookieCount:0}"
	}
	s := j.Summary(time.Now())
	return fmt.Sprintf("Jar{Source:%q, SourceKind:%q, CookieCount:%d, HasSessionID:%t, HasCSRF:%t, HasUserID:%t, Expired:%t}",
		s.Source, s.SourceKind, s.CookieCount, s.HasSessionID, s.HasCSRF, s.HasUserID, s.Expired)
}

func (j *Jar) find(name string) (Cookie, bool) {
	if j == nil {
		return Cookie{}, false
	}
	for _, c := range j.Cookies {
		if strings.EqualFold(c.Name, name) && c.Value != "" {
			return c, true
		}
	}
	return Cookie{}, false
}

// HasSessionID reports whether a non-empty sessionid cookie is present.
func (j *Jar) HasSessionID() bool {
	_, ok := j.find("sessionid")
	return ok
}

// SessionID returns the sessionid cookie value, or empty string if absent. Never print it.
func (j *Jar) SessionID() string {
	c, _ := j.find("sessionid")
	return c.Value
}

// CSRFToken returns the csrftoken cookie value, or empty string if absent.
func (j *Jar) CSRFToken() string {
	if c, ok := j.find("csrftoken"); ok {
		return c.Value
	}
	return ""
}

// DSUserID returns the ds_user_id cookie value, or empty string if absent.
func (j *Jar) DSUserID() string {
	if c, ok := j.find("ds_user_id"); ok {
		return c.Value
	}
	return ""
}

// IsExpired reports whether the jar's sessionid cookie (or jar ExpiresAt) is expired at now.
func (j *Jar) IsExpired(now time.Time) bool {
	if j == nil {
		return false
	}
	if c, ok := j.find("sessionid"); ok && c.Expires > 0 {
		return now.Unix() >= c.Expires
	}
	if !j.ExpiresAt.IsZero() {
		return !now.Before(j.ExpiresAt)
	}
	return false
}

// IsAuthenticated reports whether a non-empty, non-expired sessionid cookie exists.
func (j *Jar) IsAuthenticated() bool {
	if j == nil || !j.HasSessionID() {
		return false
	}
	return !j.IsExpired(time.Now())
}

// CookieHeader formats all cookies as an HTTP Cookie header value.
func (j *Jar) CookieHeader() string {
	if j == nil || len(j.Cookies) == 0 {
		return ""
	}
	parts := make([]string, 0, len(j.Cookies))
	for _, c := range j.Cookies {
		if c.Name == "" {
			continue
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

// HTTPJar builds a standard *cookiejar.Jar populated for Instagram URLs.
func (j *Jar) HTTPJar() *cookiejar.Jar {
	cj, _ := cookiejar.New(nil)
	if j == nil || len(j.Cookies) == 0 {
		return cj
	}
	httpCookies := make([]*http.Cookie, 0, len(j.Cookies))
	for _, c := range j.Cookies {
		hc := &http.Cookie{
			Name:     c.Name,
			Value:    c.Value,
			Path:     c.Path,
			Domain:   c.Domain,
			Secure:   c.Secure,
			HttpOnly: c.HttpOnly,
		}
		if hc.Path == "" {
			hc.Path = "/"
		}
		if c.Expires > 0 {
			hc.Expires = time.Unix(c.Expires, 0).UTC()
		}
		httpCookies = append(httpCookies, hc)
	}
	for _, rawURL := range []string{"https://www.instagram.com", "https://instagram.com"} {
		if u, err := url.Parse(rawURL); err == nil {
			cj.SetCookies(u, httpCookies)
		}
	}
	return cj
}

// Summary returns non-sensitive diagnostic metadata about the Jar.
func (j *Jar) Summary(now time.Time) Summary {
	if j == nil {
		return Summary{SourceKind: SourceNone}
	}
	return Summary{
		Source:       j.Source,
		SourceKind:   j.SourceKind,
		CookieCount:  len(j.Cookies),
		HasSessionID: j.HasSessionID(),
		HasCSRF:      j.CSRFToken() != "",
		HasUserID:    j.DSUserID() != "",
		Expired:      j.IsExpired(now),
		ExpiresAt:    j.ExpiresAt,
	}
}

func computeExpiresAt(cookies []Cookie) time.Time {
	// Prefer sessionid expiry if present and non-zero.
	for _, c := range cookies {
		if strings.EqualFold(c.Name, "sessionid") && c.Expires > 0 {
			return time.Unix(c.Expires, 0).UTC()
		}
	}
	// Otherwise earliest non-zero expiry.
	var earliest int64
	for _, c := range cookies {
		if c.Expires > 0 && (earliest == 0 || c.Expires < earliest) {
			earliest = c.Expires
		}
	}
	if earliest > 0 {
		return time.Unix(earliest, 0).UTC()
	}
	return time.Time{}
}

// ParseNetscape parses a Netscape cookies.txt stream, filtering for instagram.com domains.
// Parse errors never include raw line contents to protect credentials.
func ParseNetscape(r io.Reader, source string) (*Jar, error) {
	if r == nil {
		return nil, errors.New("cookies: nil reader")
	}
	jar := &Jar{
		Source:     source,
		SourceKind: SourceFile,
	}
	scanner := bufio.NewScanner(r)
	// Allow long cookie lines up to 1MB.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	lineNum := 0
	for scanner.Scan() {
		lineNum++
		raw := strings.TrimRight(scanner.Text(), "\r\n")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		httpOnly := false
		line := raw
		if strings.HasPrefix(trimmed, "#HttpOnly_") {
			httpOnly = true
			line = strings.TrimPrefix(strings.TrimLeft(raw, " "), "#HttpOnly_")
		} else if strings.HasPrefix(trimmed, "#") {
			continue
		}

		fields := strings.Split(line, "\t")
		if len(fields) < 7 {
			// Skip malformed lines for unrelated domains in all-domains browser exports.
			if !strings.Contains(strings.ToLower(line), "instagram.com") {
				continue
			}
			return nil, fmt.Errorf("cookies: malformed line %d in %s (details redacted to protect credentials)", lineNum, source)
		}

		domain := strings.TrimSpace(fields[0])
		if !strings.Contains(strings.ToLower(domain), "instagram.com") {
			continue
		}

		includeSub, err := parseNetscapeBool(fields[1])
		if err != nil {
			return nil, fmt.Errorf("cookies: invalid flag on line %d in %s (details redacted to protect credentials)", lineNum, source)
		}
		path := strings.TrimSpace(fields[2])
		if path == "" {
			path = "/"
		}
		secure, err := parseNetscapeBool(fields[3])
		if err != nil {
			return nil, fmt.Errorf("cookies: invalid secure flag on line %d in %s (details redacted to protect credentials)", lineNum, source)
		}
		expires, err := strconv.ParseInt(strings.TrimSpace(fields[4]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cookies: invalid expiry on line %d in %s (details redacted to protect credentials)", lineNum, source)
		}
		name := strings.TrimSpace(fields[5])
		value := strings.Join(fields[6:], "\t")
		if name == "" {
			return nil, fmt.Errorf("cookies: empty cookie name on line %d in %s (details redacted to protect credentials)", lineNum, source)
		}

		cookie := Cookie{
			Domain:            domain,
			IncludeSubdomains: includeSub,
			Path:              path,
			Secure:            secure,
			Expires:           expires,
			Name:              name,
			Value:             value,
			HttpOnly:          httpOnly,
		}
		// Some browser extensions export every cookie twice. A browser only ever sends one.
		at := slices.IndexFunc(jar.Cookies, func(c Cookie) bool {
			return c.Name == name && c.Path == path && strings.EqualFold(c.Domain, domain)
		})
		if at >= 0 {
			jar.Cookies[at] = cookie
			continue
		}
		jar.Cookies = append(jar.Cookies, cookie)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("cookies: read error in %s (details redacted to protect credentials)", source)
	}
	jar.ExpiresAt = computeExpiresAt(jar.Cookies)
	return jar, nil
}

func parseNetscapeBool(s string) (bool, error) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "TRUE", "1":
		return true, nil
	case "FALSE", "0":
		return false, nil
	default:
		return false, errors.New("invalid bool")
	}
}

// LoadFile reads a cookies.txt or a login saved by SaveLogin, without modifying it.
func LoadFile(path string) (*Jar, error) {
	cleaned := strings.TrimSpace(path)
	cleaned = strings.Trim(cleaned, `"'`)
	if cleaned == "" {
		return nil, errors.New("cookies: empty file path")
	}
	raw, err := os.ReadFile(cleaned)
	if err != nil {
		return nil, fmt.Errorf("cookies: open %q: %w", cleaned, err)
	}
	text, err := openLogin(raw)
	if err != nil {
		return nil, err
	}
	jar, err := ParseNetscape(bytes.NewReader(text), cleaned)
	if err != nil {
		return nil, err
	}
	jar.SourceKind = SourceFile
	return jar, nil
}

// LoadFromFirefox searches standard Firefox profile directories for Instagram cookies.
func LoadFromFirefox() (*Jar, error) {
	roots := defaultFirefoxProfileRoots()
	var lastErr error
	for _, root := range roots {
		if root == "" {
			continue
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			continue
		}
		jar, err := LoadFromFirefoxProfiles(root)
		if err == nil {
			return jar, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("cookies: no Firefox profiles directory found")
}

func defaultFirefoxProfileRoots() []string {
	var roots []string
	if appData := os.Getenv("APPDATA"); appData != "" {
		roots = append(roots, filepath.Join(appData, "Mozilla", "Firefox", "Profiles"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if runtime.GOOS == "darwin" {
			roots = append(roots, filepath.Join(home, "Library", "Application Support", "Firefox", "Profiles"))
		}
		roots = append(roots, filepath.Join(home, ".mozilla", "firefox"))
		if runtime.GOOS != "darwin" {
			roots = append(roots, filepath.Join(home, "Library", "Application Support", "Firefox", "Profiles"))
		}
	}
	return roots
}

type profileCandidate struct {
	dbPath string
	mtime  time.Time
}

// LoadFromFirefoxProfiles scans profilesRoot for Firefox profile directories containing cookies.sqlite,
// sorted by modification time descending, and loads Instagram cookies from the first profile with a sessionid.
func LoadFromFirefoxProfiles(profilesRoot string) (*Jar, error) {
	entries, err := os.ReadDir(profilesRoot)
	if err != nil {
		return nil, fmt.Errorf("cookies: read firefox profiles %q: %w", profilesRoot, err)
	}

	var candidates []profileCandidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dbPath := filepath.Join(profilesRoot, entry.Name(), "cookies.sqlite")
		info, err := os.Stat(dbPath)
		if err != nil || info.IsDir() {
			continue
		}
		candidates = append(candidates, profileCandidate{
			dbPath: dbPath,
			mtime:  info.ModTime(),
		})
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("cookies: no cookies.sqlite found under %q", profilesRoot)
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].mtime.After(candidates[j].mtime)
	})

	var lastErr error
	for _, cand := range candidates {
		jar, err := loadFirefoxCookiesDB(cand.dbPath)
		if err != nil {
			lastErr = err
			continue
		}
		if jar.HasSessionID() {
			return jar, nil
		}
		lastErr = fmt.Errorf("cookies: firefox profile %q has no Instagram sessionid", filepath.Base(filepath.Dir(cand.dbPath)))
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("cookies: no Instagram sessionid found in Firefox profiles")
}

func loadFirefoxCookiesDB(srcDB string) (*Jar, error) {
	tmpDir, err := os.MkdirTemp("", "reelvault-ff-cookies-*")
	if err != nil {
		return nil, fmt.Errorf("cookies: create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	dstDB := filepath.Join(tmpDir, "cookies.sqlite")
	if err := copyFile(srcDB, dstDB); err != nil {
		return nil, fmt.Errorf("cookies: copy firefox cookies db: %w", err)
	}
	// Copy optional WAL/SHM sidecars if present.
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := srcDB + suffix
		if _, err := os.Stat(sidecar); err == nil {
			_ = copyFile(sidecar, dstDB+suffix)
		}
	}

	dsn := fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(dstDB))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("cookies: open firefox sqlite: %w", err)
	}
	defer db.Close()

	rows, err := db.Query(`SELECT host, name, value, path, isSecure, expiry FROM moz_cookies WHERE host LIKE '%instagram.com%'`)
	if err != nil {
		return nil, fmt.Errorf("cookies: query firefox sqlite: %w", err)
	}
	defer rows.Close()

	jar := &Jar{
		Source:     srcDB,
		SourceKind: SourceFirefox,
	}
	for rows.Next() {
		var (
			host     string
			name     string
			value    string
			path     string
			isSecure int
			expiry   int64
		)
		if err := rows.Scan(&host, &name, &value, &path, &isSecure, &expiry); err != nil {
			return nil, errors.New("cookies: scan firefox row (details redacted to protect credentials)")
		}
		if path == "" {
			path = "/"
		}
		jar.Cookies = append(jar.Cookies, Cookie{
			Domain:            host,
			IncludeSubdomains: strings.HasPrefix(host, "."),
			Path:              path,
			Secure:            isSecure != 0,
			Expires:           expiry,
			Name:              name,
			Value:             value,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("cookies: iterate firefox rows (details redacted to protect credentials)")
	}
	jar.ExpiresAt = computeExpiresAt(jar.Cookies)
	return jar, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

// Resolve loads cookies according to priority:
// 1. cookiesFile (if non-empty)
// 2. browser == "firefox"
// 3. REELVAULT_COOKIES_FILE env var (unless noCookies is true; expired env cookies fall back to empty public jar)
// 4. Empty public jar with SourceKind == "none".
func Resolve(cookiesFile, browser string, noCookies bool) (*Jar, error) {
	if strings.TrimSpace(cookiesFile) != "" {
		return LoadFile(cookiesFile)
	}
	if strings.EqualFold(strings.TrimSpace(browser), "firefox") {
		return LoadFromFirefox()
	}
	if !noCookies {
		if envPath := strings.TrimSpace(os.Getenv("REELVAULT_COOKIES_FILE")); envPath != "" {
			jar, err := LoadFile(envPath)
			if err != nil {
				return nil, err
			}
			jar.SourceKind = SourceEnv
			if jar.IsExpired(time.Now()) {
				return &Jar{SourceKind: SourceNone}, nil
			}
			return jar, nil
		}
	}
	return &Jar{SourceKind: SourceNone}, nil
}
