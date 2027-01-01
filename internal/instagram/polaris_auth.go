package instagram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/config"
	rverrors "github.com/Taki7980/reelvault/internal/errors"
)

const (
	docIDCacheTTL        = 12 * time.Hour
	authQueryPosts       = "PolarisProfilePostsTabContentQuery_connection"
	authQueryReels       = "PolarisProfileReelsTabContentQuery_connection"
	authQueryStories     = "PolarisStoriesV3ReelPageGalleryQuery"
	authQueryHighlight   = "PolarisStoriesV3HighlightsPageQuery"
	authQueryProfile     = "PolarisProfilePageContentQuery"
	authQueryReposts     = "PolarisProfileRepostsTabContentQuery"
	authQueryRepostsMore = "PolarisProfileRepostsTabContentRefetchQuery"
)

var (
	reFBDTSG    = regexp.MustCompile(`"DTSGInitialData",\[\],\{"token":"([^"]+)"|"DTSGInitData",\[\],\{"token":"([^"]+)"|"fb_dtsg":"([^"]+)"`)
	reBundleURL = regexp.MustCompile(`https://static\.cdninstagram\.com/rsrc\.php/[^"'\\]+\.js`)
	reRelayDoc  = regexp.MustCompile(`id:"(\d{10,20})",metadata:\{[^}]*\},name:"(Polaris[A-Za-z0-9_]+)"`)
	reRelayDoc2 = regexp.MustCompile(`name:"(Polaris[A-Za-z0-9_]+)"[^}]{0,200}?id:"(\d{10,20})"`)
	reProfileID = regexp.MustCompile(`"profile_id":"(\d+)"|profilePage_(\d+)`)
)

type docIDCache struct {
	UpdatedAt int64             `json:"updated_at"`
	DocIDs    map[string]string `json:"doc_ids"`
}

func docIDCachePath() string {
	dir, err := config.CacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "doc_ids.json")
}

func loadDocIDCache() map[string]string {
	p := docIDCachePath()
	if p == "" {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var c docIDCache
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	if time.Since(time.Unix(c.UpdatedAt, 0)) > docIDCacheTTL || len(c.DocIDs) == 0 {
		return nil
	}
	return c.DocIDs
}

func saveDocIDCache(ids map[string]string) {
	if len(ids) == 0 {
		return
	}
	p := docIDCachePath()
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	raw, err := json.MarshalIndent(docIDCache{
		UpdatedAt: time.Now().Unix(),
		DocIDs:    ids,
	}, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(p, raw, 0o600)
}

// extractAuthTokens extracts fb_dtsg, lsd, profile_id, and any inline Polaris queryIDs from logged-in HTML.
func (c *Client) extractAuthTokens(pageHTML string) (profileID int64) {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if c.authDocIDs == nil {
		if cached := loadDocIDCache(); cached != nil {
			c.authDocIDs = cached
		} else {
			c.authDocIDs = make(map[string]string)
		}
	}
	if m := reLSDToken.FindStringSubmatch(pageHTML); len(m) == 2 && m[1] != "" {
		c.authLSD = m[1]
	}
	if m := reFBDTSG.FindStringSubmatch(pageHTML); len(m) >= 2 {
		if tok := firstNonEmpty(m[1], m[2], m[3]); tok != "" {
			c.authFBDTSG = tok
		}
	}
	if m := reProfileID.FindStringSubmatch(pageHTML); len(m) >= 2 {
		profileID = asInt64(firstNonEmpty(m[1], m[2]))
	}
	for name, id := range extractQueryIDPairs(pageHTML) {
		c.authDocIDs[name] = id
	}
	return profileID
}

// discoverAuthDocIDs follows Instagram's JS bundles referenced by logged-in HTML (gallery-dl pattern)
// to locate current numeric GraphQL doc_ids dynamically, caching them for 12h.
func (c *Client) discoverAuthDocIDs(ctx context.Context, pageHTML string) {
	c.rateMu.Lock()
	if c.authDocIDs == nil {
		c.authDocIDs = make(map[string]string)
	}
	if cached := loadDocIDCache(); cached != nil {
		for k, v := range cached {
			c.authDocIDs[k] = v
		}
	}
	haveCore := c.authDocIDs[authQueryPosts] != "" && c.authDocIDs[authQueryReels] != ""
	c.rateMu.Unlock()
	if haveCore {
		return
	}

	urls := reBundleURL.FindAllString(pageHTML, -1)
	seen := make(map[string]bool)
	checked := 0
	updated := false
	for _, u := range urls {
		if checked >= 12 || ctx.Err() != nil {
			break
		}
		if seen[u] {
			continue
		}
		seen[u] = true
		checked++

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "*/*")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			continue
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		_ = resp.Body.Close()
		if rErr != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		s := string(body)
		if !strings.Contains(s, "Polaris") {
			continue
		}
		c.rateMu.Lock()
		for _, m := range reRelayDoc.FindAllStringSubmatch(s, -1) {
			if len(m) == 3 {
				c.authDocIDs[m[2]] = m[1]
				updated = true
			}
		}
		for _, m := range reRelayDoc2.FindAllStringSubmatch(s, -1) {
			if len(m) == 3 {
				c.authDocIDs[m[1]] = m[2]
				updated = true
			}
		}
		done := c.authDocIDs[authQueryPosts] != "" && c.authDocIDs[authQueryReels] != "" && c.authDocIDs[authQueryStories] != ""
		c.rateMu.Unlock()
		if done {
			break
		}
	}
	if updated {
		c.rateMu.Lock()
		snapshot := make(map[string]string, len(c.authDocIDs))
		for k, v := range c.authDocIDs {
			snapshot[k] = v
		}
		c.rateMu.Unlock()
		saveDocIDCache(snapshot)
	}
}

func (c *Client) ensureAuthSession(ctx context.Context, username string) (int64, error) {
	if !c.IsAuthenticated() {
		return 0, rverrors.New(rverrors.CatAuthRequired, "authenticated session required", nil)
	}
	path := "/"
	if username != "" {
		path = "/" + url.PathEscape(username) + "/"
	}
	if err := c.waitRateLimit(ctx); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Sec-Fetch-Site", "none")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	c.rateMu.Lock()
	if c.cookies != nil {
		if hdr := c.cookies.CookieHeader(); hdr != "" {
			req.Header.Set("Cookie", hdr)
		}
	}
	c.rateMu.Unlock()

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode >= 400 {
		return 0, rverrors.NewHTTP(resp.StatusCode, summarizeErrorBody(raw))
	}
	htmlStr := string(raw)
	pid := c.extractAuthTokens(htmlStr)
	c.discoverAuthDocIDs(ctx, htmlStr)
	return pid, nil
}

// PostAuthGraphQL sends an authenticated Polaris GraphQL POST using fb_dtsg, lsd, and session cookies.
func (c *Client) PostAuthGraphQL(ctx context.Context, friendlyName, referer string, variables map[string]any) (map[string]any, error) {
	if !c.IsAuthenticated() {
		return nil, rverrors.New(rverrors.CatAuthRequired, "authenticated GraphQL requires cookies.txt", nil)
	}
	c.rateMu.Lock()
	docID := c.authDocIDs[friendlyName]
	lsd := c.authLSD
	dtsg := c.authFBDTSG
	var cookieHdr, csrf string
	if c.cookies != nil {
		cookieHdr = c.cookies.CookieHeader()
		csrf = c.cookies.CSRFToken()
	}
	c.rateMu.Unlock()
	if docID == "" {
		return nil, rverrors.New(rverrors.CatNotFound, "doc_id not discovered for "+friendlyName, nil)
	}

	varsBytes, err := json.Marshal(variables)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	form.Set("variables", string(varsBytes))
	form.Set("doc_id", docID)
	form.Set("fb_api_req_friendly_name", friendlyName)
	if lsd != "" {
		form.Set("lsd", lsd)
	}
	if dtsg != "" {
		form.Set("fb_dtsg", dtsg)
	}

	var out map[string]any
	err = rverrors.RetryWithBackoff(ctx, c.maxRetries, c.retryWait, func(attempt int) error {
		if err := c.waitRateLimit(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/graphql/query", strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-IG-App-ID", IGWebAppID)
		req.Header.Set("X-ASBD-ID", "359341")
		req.Header.Set("X-FB-Friendly-Name", friendlyName)
		req.Header.Set("Origin", c.baseURL)
		req.Header.Set("Referer", firstNonEmpty(referer, c.baseURL+"/"))
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Dest", "empty")
		if csrf != "" {
			req.Header.Set("X-CSRFToken", csrf)
		}
		if lsd != "" {
			req.Header.Set("X-FB-LSD", lsd)
		}
		if cookieHdr != "" {
			req.Header.Set("Cookie", cookieHdr)
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if rverrors.IsRestriction(err) {
				return err
			}
			return rverrors.New(rverrors.CatTransient, "network error calling auth GraphQL", err)
		}
		defer resp.Body.Close()
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		if rErr != nil {
			return rverrors.New(rverrors.CatTransient, "read auth GraphQL response", rErr)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			return rverrors.NewHTTP(resp.StatusCode, "Instagram rate limited (HTTP 429)")
		}
		if resp.StatusCode >= 400 {
			return rverrors.NewHTTP(resp.StatusCode, summarizeErrorBody(raw))
		}
		var doc map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return rverrors.New(rverrors.CatTransient, "auth GraphQL returned non-JSON response", err)
		}
		if apiErr := inspectInstagramStatus(doc); apiErr != nil {
			return apiErr
		}
		out = doc
		return nil
	}, c.notifyRetry)
	return out, err
}

func (c *Client) hasAuthQuery(name string) bool {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	return c.authDocIDs[name] != "" && c.authLSD != ""
}

// FetchAuthPolarisPostsPage fetches one authenticated page of profile posts via dynamic GraphQL.
func (c *Client) FetchAuthPolarisPostsPage(ctx context.Context, username, cursor string) (map[string]any, error) {
	if !c.hasAuthQuery(authQueryPosts) {
		if _, err := c.ensureAuthSession(ctx, username); err != nil {
			return nil, err
		}
	}
	vars := map[string]any{
		"data": map[string]any{
			"count":                             12,
			"include_reel_media_seen_timestamp": true,
			"include_relationship_info":         true,
			"latest_besties_reel_media":         true,
			"latest_reel_media":                 true,
		},
		"username": username,
		"first":    12,
		"__relay_internal__pv__PolarisSEOIsCrawlerrelayprovider": false,
	}
	if cursor != "" {
		vars["after"] = cursor
	}
	return c.PostAuthGraphQL(ctx, authQueryPosts, c.baseURL+"/"+url.PathEscape(username)+"/", vars)
}

// FetchAuthPolarisReelsPage fetches one authenticated page of profile Reels via dynamic GraphQL.
func (c *Client) FetchAuthPolarisReelsPage(ctx context.Context, userID int64, username, cursor string) (map[string]any, error) {
	if !c.hasAuthQuery(authQueryReels) {
		if _, err := c.ensureAuthSession(ctx, username); err != nil {
			return nil, err
		}
	}
	vars := map[string]any{
		"data": map[string]any{
			"include_feed_video": true,
			"page_size":          12,
			"target_user_id":     fmt.Sprintf("%d", userID),
		},
	}
	if cursor != "" {
		vars["after"] = cursor
		vars["first"] = 12
	}
	return c.PostAuthGraphQL(ctx, authQueryReels, c.baseURL+"/"+url.PathEscape(username)+"/reels/", vars)
}

// FetchAuthStoriesGraphQL fetches active 24h stories via authenticated Polaris GraphQL when REST returns 404/500.
func (c *Client) FetchAuthStoriesGraphQL(ctx context.Context, userID int64, username string) (map[string]any, error) {
	if !c.hasAuthQuery(authQueryStories) {
		if _, err := c.ensureAuthSession(ctx, username); err != nil {
			return nil, err
		}
	}
	vars := map[string]any{
		"reel_ids": []string{fmt.Sprintf("%d", userID)},
	}
	return c.PostAuthGraphQL(ctx, authQueryStories, c.baseURL+"/stories/"+url.PathEscape(username)+"/", vars)
}

// FetchAuthRepostsPage fetches one page of a profile's Reposts tab via authenticated Polaris GraphQL.
func (c *Client) FetchAuthRepostsPage(ctx context.Context, userID int64, username, cursor string) (map[string]any, error) {
	queryName := authQueryReposts
	if cursor != "" {
		queryName = authQueryRepostsMore
	}
	if !c.hasAuthQuery(queryName) {
		if _, err := c.ensureAuthSession(ctx, username); err != nil {
			return nil, err
		}
	}
	vars := map[string]any{
		"__relay_internal__pv__PolarisSEOIsCrawlerrelayprovider":      false,
		"__relay_internal__pv__PolarisShortDramaEnabledrelayprovider": false,
	}
	if cursor == "" {
		vars["user_id"] = fmt.Sprintf("%d", userID)
	} else {
		vars["id"] = fmt.Sprintf("%d", userID)
		vars["max_id"] = cursor
	}
	referer := c.baseURL + "/"
	if username != "" {
		referer = c.baseURL + "/" + url.PathEscape(username) + "/reposts/"
	}
	return c.PostAuthGraphQL(ctx, queryName, referer, vars)
}
