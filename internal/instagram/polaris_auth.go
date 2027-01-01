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
	"golang.org/x/sync/errgroup"
)

const (
	docIDCacheTTL           = 12 * time.Hour
	authQueryPosts          = "PolarisProfilePostsQuery"
	authQueryReels          = "PolarisProfileReelsTabContentQuery"
	authQueryStories        = "PolarisStoriesV3ReelPageStandaloneQuery"
	authQueryHighlight      = "PolarisStoriesV3ReelPageStandaloneQuery"
	authQueryHighlightsTray = "PolarisProfileStoryHighlightsTrayContentQuery"
	authQueryProfile        = "PolarisProfilePageContentQuery"
	authQueryReposts        = "PolarisProfileRepostsTabContentQuery"
	authQueryRepostsMore    = "PolarisProfileRepostsTabContentRefetchQuery"
	authQueryTagged         = "PolarisProfileTaggedTabContentQuery"
)

var (
	reFBDTSG      = regexp.MustCompile(`"DTSGInitialData",\[\],\{"token":"([^"]+)"|"DTSGInitData",\[\],\{"token":"([^"]+)"|"fb_dtsg":"([^"]+)"`)
	reBundleURL   = regexp.MustCompile(`https://static\.cdninstagram\.com/rsrc\.php/[^"'\\]+\.js`)
	reRelayOp     = regexp.MustCompile(`__d\("(Polaris[A-Za-z0-9_]+)_instagramRelayOperation"[^"]{0,120}"(\d{10,20})"`)
	reRelayDoc    = regexp.MustCompile(`id:"(\d{10,20})",metadata:\{[^}]*\},name:"(Polaris[A-Za-z0-9_]+)"`)
	reRelayDoc2   = regexp.MustCompile(`name:"(Polaris[A-Za-z0-9_]+)"[^}]{0,200}?id:"(\d{10,20})"`)
	reRelayParams = regexp.MustCompile(`__d\("(Polaris[A-Za-z0-9_]+)\$Parameters",\[([^\]]*)\]`)
	reRelayPVKey  = regexp.MustCompile(`"(Polaris[A-Za-z0-9_]+)\.relayprovider"`)
	reProfileID   = regexp.MustCompile(`"profile_id":"(\d+)"|profilePage_(\d+)`)
)

type docIDCache struct {
	UpdatedAt    int64               `json:"updated_at"`
	DocIDs       map[string]string   `json:"doc_ids"`
	ProvidedVars map[string][]string `json:"provided_vars,omitempty"`
}

func docIDCachePath() string {
	dir, err := config.CacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "doc_ids.json")
}

func loadDocIDCache() *docIDCache {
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
	if time.Since(time.Unix(c.UpdatedAt, 0)) > docIDCacheTTL || len(c.DocIDs) == 0 || len(c.ProvidedVars) == 0 {
		return nil
	}
	return &c
}

func saveDocIDCache(ids map[string]string, pvars map[string][]string) {
	if len(ids) == 0 {
		return
	}
	p := docIDCachePath()
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	raw, err := json.MarshalIndent(docIDCache{
		UpdatedAt:    time.Now().Unix(),
		DocIDs:       ids,
		ProvidedVars: pvars,
	}, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(p, raw, 0o600)
}

func (c *Client) initAuthCacheLocked() {
	if c.authDocIDs == nil {
		c.authDocIDs = make(map[string]string)
	}
	if c.authProvidedVars == nil {
		c.authProvidedVars = make(map[string][]string)
	}
	if len(c.authDocIDs) == 0 {
		if cached := loadDocIDCache(); cached != nil {
			for k, v := range cached.DocIDs {
				c.authDocIDs[k] = v
			}
			for k, v := range cached.ProvidedVars {
				c.authProvidedVars[k] = v
			}
		}
	}
}

// extractAuthTokens extracts fb_dtsg, lsd, profile_id, and any inline Polaris queryIDs from logged-in HTML.
func (c *Client) extractAuthTokens(pageHTML string) (profileID int64) {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	c.initAuthCacheLocked()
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

// Instagram's pages reference about 600 script bundles. Any of them can hold the query we need, so
// they are read in parallel waves until it turns up.
const (
	maxDiscoveryBundles  = 800
	discoveryBundleWave  = 24
	discoveryBundleBytes = 8 * 1024 * 1024
)

// bundleQueries is what one script bundle tells us about Instagram's GraphQL queries.
type bundleQueries struct {
	docIDs       map[string]string
	providedVars map[string][]string
}

func parseBundleQueries(js string) bundleQueries {
	out := bundleQueries{docIDs: map[string]string{}, providedVars: map[string][]string{}}
	if !strings.Contains(js, "Polaris") {
		return out
	}
	for _, m := range reRelayOp.FindAllStringSubmatch(js, -1) {
		out.docIDs[m[1]] = m[2]
	}
	for _, m := range reRelayDoc.FindAllStringSubmatch(js, -1) {
		out.docIDs[m[2]] = m[1]
	}
	for _, m := range reRelayDoc2.FindAllStringSubmatch(js, -1) {
		out.docIDs[m[1]] = m[2]
	}
	for _, m := range reRelayParams.FindAllStringSubmatch(js, -1) {
		// An empty list is kept: it says the query needs no provided variables.
		vars := []string{}
		for _, pm := range reRelayPVKey.FindAllStringSubmatch(m[2], -1) {
			vars = append(vars, "__relay_internal__pv__"+pm[1]+"relayprovider")
		}
		out.providedVars[m[1]] = vars
	}
	return out
}

func (c *Client) fetchBundle(ctx context.Context, bundleURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bundleURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "*/*")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, discoveryBundleBytes))
	if err != nil || resp.StatusCode != http.StatusOK {
		return ""
	}
	return string(body)
}

// discoverAuthDocIDs follows Instagram's JS bundles referenced by logged-in HTML to locate current
// numeric GraphQL doc_ids and required Relay providedVariables dynamically, caching them for 12h.
func (c *Client) discoverAuthDocIDs(ctx context.Context, pageHTML, wantedQuery string) {
	wanted := []string{wantedQuery}
	if wantedQuery == "" {
		wanted = []string{
			authQueryProfile, authQueryPosts, authQueryReels, authQueryHighlightsTray,
			authQueryStories, authQueryReposts, authQueryTagged,
		}
	}
	// Complete means the doc_id and the list of variables it needs: they can sit in different bundles.
	complete := func() bool {
		c.rateMu.Lock()
		defer c.rateMu.Unlock()
		c.initAuthCacheLocked()
		for _, name := range wanted {
			if _, known := c.authProvidedVars[name]; c.authDocIDs[name] == "" || !known {
				return false
			}
		}
		return true
	}
	if complete() {
		return
	}

	var urls []string
	seen := make(map[string]bool)
	for _, u := range reBundleURL.FindAllString(pageHTML, -1) {
		if !seen[u] && len(urls) < maxDiscoveryBundles {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	updated := false
	for start := 0; start < len(urls) && ctx.Err() == nil && !complete(); start += discoveryBundleWave {
		wave := urls[start:min(start+discoveryBundleWave, len(urls))]
		found := make([]bundleQueries, len(wave))
		var g errgroup.Group
		g.SetLimit(8)
		for i, u := range wave {
			g.Go(func() error {
				found[i] = parseBundleQueries(c.fetchBundle(ctx, u))
				return nil
			})
		}
		_ = g.Wait()
		c.rateMu.Lock()
		for _, q := range found {
			for name, id := range q.docIDs {
				c.authDocIDs[name] = id
				updated = true
			}
			for name, vars := range q.providedVars {
				c.authProvidedVars[name] = vars
				updated = true
			}
		}
		c.rateMu.Unlock()
	}
	if !updated || ctx.Err() != nil {
		return
	}
	c.rateMu.Lock()
	for _, name := range wanted {
		// Everything was read and no variable list exists: remember that, so it is not searched again.
		if _, known := c.authProvidedVars[name]; !known && c.authDocIDs[name] != "" {
			c.authProvidedVars[name] = []string{}
		}
	}
	docSnap := make(map[string]string, len(c.authDocIDs))
	for k, v := range c.authDocIDs {
		docSnap[k] = v
	}
	pvSnap := make(map[string][]string, len(c.authProvidedVars))
	for k, v := range c.authProvidedVars {
		pvSnap[k] = append([]string{}, v...)
	}
	c.rateMu.Unlock()
	saveDocIDCache(docSnap, pvSnap)
}

func (c *Client) ensureAuthSession(ctx context.Context, username string) (int64, error) {
	return c.ensureAuthSessionFor(ctx, username, "", "")
}

func (c *Client) ensureAuthSessionFor(ctx context.Context, username, subPath, wantedQuery string) (int64, error) {
	if !c.IsAuthenticated() {
		return 0, rverrors.New(rverrors.CatAuthRequired, "authenticated session required", nil)
	}
	path := "/"
	if username != "" {
		path = "/" + url.PathEscape(username) + "/"
		if subPath != "" {
			path += strings.Trim(subPath, "/") + "/"
		}
	}
	var htmlStr string
	err := c.retry(ctx, func(int) error {
		if err := c.waitRateLimit(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
		if err != nil {
			return err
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
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if rverrors.IsRestriction(err) {
				return err
			}
			return rverrors.New(rverrors.CatTransient, "network error opening "+path, err)
		}
		defer resp.Body.Close()
		if resp.Request != nil && resp.Request.URL != nil {
			rp := strings.ToLower(resp.Request.URL.Path)
			if strings.Contains(rp, "/accounts/login") {
				return rverrors.New(rverrors.CatAuthRequired, "Instagram asked for a login. Attach a fresh cookies.txt", nil)
			}
			if strings.Contains(rp, "/challenge") || strings.Contains(rp, "/checkpoint") {
				return rverrors.New(rverrors.CatBlocked, "Instagram requires a browser verification challenge", nil)
			}
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		if err != nil {
			return rverrors.New(rverrors.CatTransient, "read "+path, err)
		}
		if resp.StatusCode >= 400 {
			return rverrors.NewHTTP(resp.StatusCode, summarizeErrorBody(raw))
		}
		htmlStr = string(raw)
		return nil
	})
	if err != nil {
		return 0, err
	}
	pid := c.extractAuthTokens(htmlStr)
	c.discoverAuthDocIDs(ctx, htmlStr, wantedQuery)
	return pid, nil
}

// PostAuthGraphQL sends an authenticated Polaris GraphQL POST using fb_dtsg, lsd, session cookies,
// and any dynamically discovered Relay providedVariables for friendlyName.
func (c *Client) PostAuthGraphQL(ctx context.Context, friendlyName, referer string, variables map[string]any) (map[string]any, error) {
	if !c.IsAuthenticated() {
		return nil, rverrors.New(rverrors.CatAuthRequired, "authenticated GraphQL requires cookies.txt", nil)
	}
	c.rateMu.Lock()
	c.initAuthCacheLocked()
	docID := c.authDocIDs[friendlyName]
	lsd := c.authLSD
	dtsg := c.authFBDTSG
	pvars := append([]string(nil), c.authProvidedVars[friendlyName]...)
	if len(pvars) == 0 && friendlyName == authQueryRepostsMore {
		pvars = append([]string(nil), c.authProvidedVars[authQueryReposts]...)
	}
	var cookieHdr, csrf string
	if c.cookies != nil {
		cookieHdr = c.cookies.CookieHeader()
		csrf = c.cookies.CSRFToken()
	}
	c.rateMu.Unlock()
	if docID == "" {
		return nil, rverrors.New(rverrors.CatNotFound, "doc_id not discovered for "+friendlyName, nil)
	}

	mergedVars := make(map[string]any, len(variables)+len(pvars))
	for k, v := range variables {
		mergedVars[k] = v
	}
	for _, pv := range pvars {
		if _, exists := mergedVars[pv]; !exists {
			mergedVars[pv] = strings.Contains(pv, "RepostsConsumptionEnabled") || strings.Contains(pv, "ShortDramaEnabled")
		}
	}

	varsBytes, err := json.Marshal(mergedVars)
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
	err = c.retry(ctx, func(attempt int) error {
		if err := c.waitRateLimit(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/graphql", strings.NewReader(form.Encode()))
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
		if apiErr := inspectGraphQLErrors(doc); apiErr != nil {
			return apiErr
		}
		out = doc
		return nil
	})
	return out, err
}

// inspectGraphQLErrors reports an answer that carries errors instead of data. Without this check an
// error page looks like an empty one and the section would end early.
func inspectGraphQLErrors(doc map[string]any) error {
	for _, v := range asMap(doc["data"]) {
		if v != nil {
			return nil
		}
	}
	errs := asSlice(doc["errors"])
	if len(errs) == 0 {
		return nil
	}
	first := asMap(errs[0])
	msg := firstNonEmpty(asString(first["message"]), asString(first["summary"]), "Instagram GraphQL returned an error")
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "missing_required_variable") || strings.Contains(lower, "noncoercible") ||
		strings.Contains(lower, "document with id") {
		return rverrors.New(rverrors.CatNotFound, "Instagram changed this query: "+msg, nil)
	}
	cat := rverrors.ClassifyMessage(msg)
	if cat == rverrors.CatError {
		cat = rverrors.CatTransient
	}
	return rverrors.New(cat, msg, nil)
}

// authQuery runs one logged-in query, looking up its doc_id first when needed. Instagram replaces
// doc_ids without notice, so a query that stops working is looked up again once per run.
func (c *Client) authQuery(ctx context.Context, name, username, subPath, referer string, vars map[string]any) (map[string]any, error) {
	if !c.hasAuthQuery(name) {
		if _, err := c.ensureAuthSessionFor(ctx, username, subPath, name); err != nil {
			return nil, err
		}
	}
	doc, err := c.PostAuthGraphQL(ctx, name, referer, vars)
	if err == nil || ctx.Err() != nil || rverrors.IsRestriction(err) ||
		rverrors.CategoryOf(err) == rverrors.CatRateLimited {
		return doc, err
	}
	old, first := c.forgetAuthQuery(name)
	if !first {
		return doc, err
	}
	// The ID may be fine and the server briefly broken: without a replacement, keep using it.
	defer c.restoreAuthQuery(name, old)
	if _, sErr := c.ensureAuthSessionFor(ctx, username, subPath, name); sErr != nil || !c.hasAuthQuery(name) {
		return nil, err
	}
	return c.PostAuthGraphQL(ctx, name, referer, vars)
}

// forgetAuthQuery drops a doc_id that stopped working and returns it. It reports false when that
// already happened in this run.
func (c *Client) forgetAuthQuery(name string) (bundleQueries, bool) {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if c.authRefreshed[name] {
		return bundleQueries{}, false
	}
	if c.authRefreshed == nil {
		c.authRefreshed = make(map[string]bool)
	}
	c.authRefreshed[name] = true
	old := bundleQueries{docIDs: map[string]string{name: c.authDocIDs[name]}}
	if vars, known := c.authProvidedVars[name]; known {
		old.providedVars = map[string][]string{name: vars}
	}
	delete(c.authDocIDs, name)
	delete(c.authProvidedVars, name)
	return old, true
}

// restoreAuthQuery puts a dropped doc_id back unless a current one was found.
func (c *Client) restoreAuthQuery(name string, old bundleQueries) {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if c.authDocIDs[name] != "" || old.docIDs[name] == "" {
		return
	}
	c.authDocIDs[name] = old.docIDs[name]
	if vars, known := old.providedVars[name]; known {
		c.authProvidedVars[name] = vars
	}
}

func (c *Client) hasAuthQuery(name string) bool {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	c.initAuthCacheLocked()
	return c.authDocIDs[name] != "" && c.authLSD != ""
}

// FetchAuthProfile resolves an authenticated profile using logged-in HTML + PolarisProfilePageContentQuery.
func (c *Client) FetchAuthProfile(ctx context.Context, username string) (*ProfileInfo, []MediaItem, string, bool, error) {
	pid, err := c.ensureAuthSessionFor(ctx, username, "", authQueryProfile)
	if err != nil {
		return nil, nil, "", false, err
	}
	if pid <= 0 {
		return nil, nil, "", false, rverrors.New(rverrors.CatNotFound, "could not find profile_id for @"+username, nil)
	}
	vars := map[string]any{
		"enable_integrity_filters": true,
		"id":                       fmt.Sprintf("%d", pid),
	}
	doc, err := c.authQuery(ctx, authQueryProfile, username, "", c.baseURL+"/"+url.PathEscape(username)+"/", vars)
	if err != nil {
		return nil, nil, "", false, err
	}
	prof, items, cursor, hasNext := ParseProfileFromWebInfo(doc)
	if prof == nil {
		return nil, nil, "", false, rverrors.New(rverrors.CatNotFound, "profile response had no user for @"+username, nil)
	}
	if prof.ID == 0 {
		prof.ID = pid
	}
	if prof.Username == "" {
		prof.Username = strings.ToLower(username)
	}
	return prof, items, cursor, hasNext, nil
}

// FetchAuthPolarisPostsPage fetches one authenticated page of profile posts via dynamic GraphQL.
func (c *Client) FetchAuthPolarisPostsPage(ctx context.Context, username, cursor string) (map[string]any, error) {
	vars := map[string]any{
		"data": map[string]any{
			"count":                             12,
			"include_reel_media_seen_timestamp": true,
			"include_relationship_info":         true,
			"latest_besties_reel_media":         true,
			"latest_reel_media":                 true,
		},
		"username": username,
	}
	if cursor != "" {
		vars["after"] = cursor
		vars["first"] = 12
	}
	return c.authQuery(ctx, authQueryPosts, username, "", c.baseURL+"/"+url.PathEscape(username)+"/", vars)
}

// FetchAuthPolarisReelsPage fetches one authenticated page of profile Reels via dynamic GraphQL.
func (c *Client) FetchAuthPolarisReelsPage(ctx context.Context, userID int64, username, cursor string) (map[string]any, error) {
	vars := map[string]any{
		"data": map[string]any{
			"include_feed_video": true,
			"page_size":          12,
			"target_user_id":     fmt.Sprintf("%d", userID),
		},
		"user_id": fmt.Sprintf("%d", userID),
		"first":   12,
	}
	if cursor != "" {
		vars["after"] = cursor
	}
	return c.authQuery(ctx, authQueryReels, username, "reels", c.baseURL+"/"+url.PathEscape(username)+"/reels/", vars)
}

// FetchAuthHighlightsTray fetches a profile's highlights tray via authenticated Polaris GraphQL.
func (c *Client) FetchAuthHighlightsTray(ctx context.Context, userID int64, username string) (map[string]any, error) {
	vars := map[string]any{
		"user_id": fmt.Sprintf("%d", userID),
	}
	return c.authQuery(ctx, authQueryHighlightsTray, username, "", c.baseURL+"/"+url.PathEscape(username)+"/", vars)
}

// FetchAuthStoriesGraphQL fetches active 24h stories via authenticated Polaris GraphQL when REST returns 404/500.
func (c *Client) FetchAuthStoriesGraphQL(ctx context.Context, userID int64, username string) (map[string]any, error) {
	vars := map[string]any{
		"reel_ids_arr": []string{fmt.Sprintf("%d", userID)},
		"media_id":     nil,
		"is_highlight": false,
	}
	return c.authQuery(ctx, authQueryStories, username, "", c.baseURL+"/stories/"+url.PathEscape(username)+"/", vars)
}

// FetchAuthHighlightGraphQL fetches the frames of one or more highlight albums in one request.
func (c *Client) FetchAuthHighlightGraphQL(ctx context.Context, highlightIDs []string, username string) (map[string]any, error) {
	vars := map[string]any{
		"reel_ids_arr": highlightIDs,
		"media_id":     nil,
		"is_highlight": true,
	}
	referer := c.baseURL + "/"
	if username != "" {
		referer = c.baseURL + "/" + url.PathEscape(username) + "/"
	}
	return c.authQuery(ctx, authQueryHighlight, username, "", referer, vars)
}

// FetchAuthRepostsPage fetches one page of a profile's Reposts tab via authenticated Polaris GraphQL.
func (c *Client) FetchAuthRepostsPage(ctx context.Context, userID int64, username, cursor string) (map[string]any, error) {
	queryName := authQueryReposts
	if cursor != "" {
		queryName = authQueryRepostsMore
	}
	vars := map[string]any{}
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
	return c.authQuery(ctx, queryName, username, "reposts", referer, vars)
}

// FetchAuthTaggedPage fetches one page of a profile's Tagged tab via authenticated Polaris GraphQL.
func (c *Client) FetchAuthTaggedPage(ctx context.Context, userID int64, username, cursor string) (map[string]any, error) {
	vars := map[string]any{
		"user_id": fmt.Sprintf("%d", userID),
		"count":   12,
	}
	if cursor != "" {
		vars["after"] = cursor
	}
	referer := c.baseURL + "/"
	if username != "" {
		referer = c.baseURL + "/" + url.PathEscape(username) + "/tagged/"
	}
	return c.authQuery(ctx, authQueryTagged, username, "tagged", referer, vars)
}
