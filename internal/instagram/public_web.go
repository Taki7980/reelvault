package instagram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	rverrors "github.com/Taki7980/reelvault/internal/errors"
)

const (
	queryPostsTab   = "PolarisLoggedOutDesktopWWWProfilePostsTabContentQuery"
	queryReelsTab   = "PolarisLoggedOutDesktopWWWProfileReelsTabContentQuery"
	queryPostDetail = "PolarisLoggedOutDesktopWWWPostRootContentQuery"
)

var (
	reLSDToken   = regexp.MustCompile(`"LSD",\[\],\{"token":"([^"]+)"`)
	reQueryID    = regexp.MustCompile(`"queryID":"(\d+)","variables":\{[^}]*\},"queryName":"([^"]+)"`)
	reScriptJSON = regexp.MustCompile(`(?is)<script[^>]*type="application/json"[^>]*>(.*?)</script>`)
	reOGDesc       = regexp.MustCompile(`(?i)property="og:description"\s+content="([^"]*)"`)
	rePostsCount   = regexp.MustCompile(`(?i)([\d,]+)\s+Posts?\b`)
	reEmbedJSON    = regexp.MustCompile(`(?is)gql_data\s*:\s*(\{.*?\})\s*[,}]|window\.__additionalDataLoaded\([^,]+,\s*(\{.*?\})\s*\)`)
	reEmbedContext = regexp.MustCompile(`(?is)"contextJSON"\s*:\s*"((?:\\.|[^"\\])*)"`)
)

// fetchPublicHTML performs a browser-like navigation GET and stores bootstrap Set-Cookie values
// (csrftoken, datr, ig_did) plus dynamically extracted LSD/queryID tokens in memory.
func (c *Client) fetchPublicHTML(ctx context.Context, pathAndQuery string) (string, error) {
	if err := c.waitRateLimit(ctx); err != nil {
		return "", err
	}
	fullURL := c.baseURL + pathAndQuery
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return "", rverrors.New(rverrors.CatValidation, fmt.Sprintf("build request %s: %v", pathAndQuery, err), err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Sec-Fetch-Site", "none")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")

	c.rateMu.Lock()
	cookieHdr := c.guestCookieHeaderLocked()
	c.rateMu.Unlock()
	if cookieHdr != "" {
		req.Header.Set("Cookie", cookieHdr)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if rverrors.IsRestriction(err) {
			return "", err
		}
		return "", rverrors.New(rverrors.CatTransient, fmt.Sprintf("network error requesting %s", pathAndQuery), err)
	}
	defer resp.Body.Close()

	c.captureWebSession(resp.Cookies())

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return "", rverrors.New(rverrors.CatTransient, "read HTML response body", err)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", rverrors.NewHTTP(resp.StatusCode, "Instagram rate limited (HTTP 429) — please wait before retrying")
	}
	if resp.StatusCode >= 400 {
		return "", rverrors.NewHTTP(resp.StatusCode, summarizeErrorBody(raw))
	}
	body := string(raw)
	c.extractWebTokens(body)
	return body, nil
}

func (c *Client) captureWebSession(cs []*http.Cookie) {
	if len(cs) == 0 {
		return
	}
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if c.webCookies == nil {
		c.webCookies = make(map[string]string)
	}
	for _, ck := range cs {
		if ck.Name == "" || ck.Value == "" {
			continue
		}
		c.webCookies[ck.Name] = ck.Value
		if ck.Name == "csrftoken" {
			c.webCSRF = ck.Value
		}
	}
}

// guestCookieHeaderLocked returns only bootstrap guest cookies (never logged-in session cookies),
// because Instagram's PolarisLoggedOutDesktopWWW* SSR and GraphQL endpoints require a logged-out session.
func (c *Client) guestCookieHeaderLocked() string {
	if len(c.webCookies) == 0 {
		return ""
	}
	parts := make([]string, 0, len(c.webCookies))
	for k, v := range c.webCookies {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, "; ")
}

func (c *Client) extractWebTokens(pageHTML string) {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	if m := reLSDToken.FindStringSubmatch(pageHTML); len(m) == 2 && m[1] != "" {
		c.webLSD = m[1]
	}
	for _, m := range reQueryID.FindAllStringSubmatch(pageHTML, -1) {
		if len(m) != 3 {
			continue
		}
		id, name := m[1], m[2]
		switch name {
		case queryPostsTab:
			c.postsDocID = id
		case queryReelsTab:
			c.reelsDocID = id
		case queryPostDetail:
			c.postDetailDocID = id
		}
	}
}

// postPublicGraphQL executes a dynamic Polaris GraphQL POST using the tokens extracted from HTML.
func (c *Client) postPublicGraphQL(ctx context.Context, friendlyName, docID, referer string, variables map[string]any) (map[string]any, error) {
	if docID == "" {
		return nil, rverrors.New(rverrors.CatTransient, "missing dynamic GraphQL doc_id for "+friendlyName, nil)
	}
	varsBytes, err := json.Marshal(variables)
	if err != nil {
		return nil, err
	}

	var out map[string]any
	err = rverrors.RetryWithBackoff(ctx, c.maxRetries, c.retryWait, func(attempt int) error {
		if err := c.waitRateLimit(ctx); err != nil {
			return err
		}
		c.rateMu.Lock()
		lsd := c.webLSD
		csrf := c.webCSRF
		cookieHdr := c.guestCookieHeaderLocked()
		c.rateMu.Unlock()

		form := url.Values{}
		form.Set("variables", string(varsBytes))
		form.Set("doc_id", docID)
		if lsd != "" {
			form.Set("lsd", lsd)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/graphql", strings.NewReader(form.Encode()))
		if err != nil {
			return rverrors.New(rverrors.CatValidation, "build graphql request", err)
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-IG-App-ID", IGWebAppID)
		req.Header.Set("X-FB-Friendly-Name", friendlyName)
		req.Header.Set("Referer", referer)
		req.Header.Set("Origin", c.baseURL)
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
			return rverrors.New(rverrors.CatTransient, "network error calling Instagram GraphQL", err)
		}
		defer resp.Body.Close()

		c.captureWebSession(resp.Cookies())

		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		if err != nil {
			return rverrors.New(rverrors.CatTransient, "read GraphQL response", err)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			return rverrors.NewHTTP(resp.StatusCode, "Instagram rate limited (HTTP 429) — please wait before retrying")
		}
		if resp.StatusCode >= 400 {
			return rverrors.NewHTTP(resp.StatusCode, summarizeErrorBody(raw))
		}

		var doc map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return rverrors.New(rverrors.CatTransient, "Instagram GraphQL returned non-JSON response", err)
		}
		if apiErr := inspectInstagramStatus(doc); apiErr != nil {
			return apiErr
		}
		if errs := asSlice(doc["errors"]); len(errs) > 0 && nestedMap(doc, "data") == nil {
			msg := asString(asMap(errs[0])["message"])
			if msg == "" {
				msg = "Instagram GraphQL returned an error"
			}
			return rverrors.New(rverrors.ClassifyMessage(msg), msg, nil)
		}
		out = doc
		return nil
	}, c.notifyRetry)
	return out, err
}

// FetchPublicProfilePage fetches /{username}/ HTML and extracts the SSR profile, initial posts,
// pagination cursor, and dynamic GraphQL tokens without requiring authentication or hardcoded doc_ids.
func (c *Client) FetchPublicProfilePage(ctx context.Context, username string) (*ProfileInfo, []MediaItem, string, bool, error) {
	pageHTML, err := c.fetchPublicHTML(ctx, "/"+url.PathEscape(username)+"/")
	if err != nil {
		return nil, nil, "", false, err
	}

	var prof *ProfileInfo
	var items []MediaItem
	var endCursor string
	var hasNext bool

	for _, doc := range extractEmbeddedResultDocs(pageHTML) {
		user := nestedMap(doc, "data", "xig_user_by_username")
		if user == nil {
			continue
		}
		if prof == nil && asString(user["username"]) != "" {
			prof, _, _, _ = ParseProfileFromWebInfo(doc)
		}
		if conn := nestedMap(user, "polaris_ordered_timeline_connection"); conn != nil {
			batch, nc, more := ParseFeedResponse(doc, "posts")
			if len(batch) > 0 {
				items = batch
				endCursor = nc
				hasNext = more
			}
		}
	}

	if prof == nil {
		return nil, nil, "", false, rverrors.New(
			rverrors.CatNotFound,
			fmt.Sprintf("profile @%s was not found (or is unavailable without login)", username),
			nil,
		)
	}

	// Fill MediaCount from og:description when Polaris omits all_media_count (e.g. "55 Posts").
	if prof.MediaCount == 0 {
		if m := reOGDesc.FindStringSubmatch(pageHTML); len(m) == 2 {
			desc := html.UnescapeString(m[1])
			if pm := rePostsCount.FindStringSubmatch(desc); len(pm) == 2 {
				num := strings.ReplaceAll(pm[1], ",", "")
				if n, err := strconv.ParseInt(num, 10, 64); err == nil && n > 0 {
					prof.MediaCount = n
				}
			}
		}
	}
	return prof, items, endCursor, hasNext, nil
}

// FetchPublicPostsPage paginates PolarisLoggedOutDesktopWWWProfilePostsTabContentQuery via /api/graphql.
func (c *Client) FetchPublicPostsPage(ctx context.Context, username, cursor string) (map[string]any, error) {
	c.rateMu.Lock()
	docID := c.postsDocID
	c.rateMu.Unlock()
	if docID == "" {
		if _, _, _, _, err := c.FetchPublicProfilePage(ctx, username); err != nil {
			return nil, err
		}
		c.rateMu.Lock()
		docID = c.postsDocID
		c.rateMu.Unlock()
	}
	vars := map[string]any{
		"first":                                           12,
		"username":                                        username,
		"__relay_internal__pv__PolarisSEOIsCrawlerrelayprovider": false,
	}
	if cursor != "" {
		vars["after"] = cursor
	}
	return c.postPublicGraphQL(ctx, queryPostsTab, docID, c.baseURL+"/"+url.PathEscape(username)+"/", vars)
}

// FetchPublicReelsPage fetches /{username}/reels/ on empty cursor (capturing dynamic reels doc_id)
// and paginates via /api/graphql for subsequent pages.
func (c *Client) FetchPublicReelsPage(ctx context.Context, username, cursor string) (map[string]any, error) {
	if cursor == "" {
		pageHTML, err := c.fetchPublicHTML(ctx, "/"+url.PathEscape(username)+"/reels/")
		if err != nil {
			return nil, err
		}
		for _, doc := range extractEmbeddedResultDocs(pageHTML) {
			if nestedMap(doc, "data", "xig_user_by_username", "polaris_clips_connection") != nil {
				return doc, nil
			}
		}
		return map[string]any{}, nil
	}

	c.rateMu.Lock()
	docID := c.reelsDocID
	c.rateMu.Unlock()
	if docID == "" {
		if _, err := c.FetchPublicReelsPage(ctx, username, ""); err != nil {
			return nil, err
		}
		c.rateMu.Lock()
		docID = c.reelsDocID
		c.rateMu.Unlock()
	}
	vars := map[string]any{
		"first":    12,
		"username": username,
		"after":    cursor,
	}
	return c.postPublicGraphQL(ctx, queryReelsTab, docID, c.baseURL+"/"+url.PathEscape(username)+"/reels/", vars)
}

// FetchPublicMediaDetail hydrates a full-resolution post, multi-slide carousel, or Reel
// using PolarisLoggedOutDesktopWWWPostRootContentQuery (with SSR HTML & embed fallbacks).
func (c *Client) FetchPublicMediaDetail(ctx context.Context, mediaID, shortcode, section string) (MediaItem, error) {
	if section == "" {
		section = "posts"
	}
	c.rateMu.Lock()
	docID := c.postDetailDocID
	hasLSD := c.webLSD != ""
	c.rateMu.Unlock()

	ref := c.baseURL + "/"
	if shortcode != "" {
		ref = c.baseURL + "/p/" + url.PathEscape(shortcode) + "/"
	}

	// Fast path: lightweight GraphQL JSON POST when we already learned postDetailDocID + LSD.
	if docID != "" && hasLSD && mediaID != "" {
		doc, err := c.postPublicGraphQL(ctx, queryPostDetail, docID, ref, map[string]any{
			"media_id": mediaID,
		})
		if err == nil {
			if it, ok := parsePolarisMediaDetail(doc, section); ok {
				return it, nil
			}
		}
	}

	// Second path: GET /p/{shortcode}/ (also bootstraps postDetailDocID + LSD for all remaining posts!).
	if shortcode != "" {
		pageHTML, err := c.fetchPublicHTML(ctx, "/p/"+url.PathEscape(shortcode)+"/")
		if err == nil {
			for _, doc := range extractEmbeddedResultDocs(pageHTML) {
				if it, ok := parsePolarisMediaDetail(doc, section); ok {
					return it, nil
				}
			}
		}
		// Retry fast GraphQL path now that /p/{shortcode}/ populated postDetailDocID.
		c.rateMu.Lock()
		docID = c.postDetailDocID
		c.rateMu.Unlock()
		if docID != "" && mediaID != "" {
			doc, err := c.postPublicGraphQL(ctx, queryPostDetail, docID, ref, map[string]any{
				"media_id": mediaID,
			})
			if err == nil {
				if it, ok := parsePolarisMediaDetail(doc, section); ok {
					return it, nil
				}
			}
		}

		// Third path: /p/{shortcode}/embed/captioned/ fallback when GraphQL and SSR both miss.
		if it, ok := c.fetchEmbedMedia(ctx, shortcode, section); ok {
			return it, nil
		}
	}

	return MediaItem{}, rverrors.New(rverrors.CatNotFound, fmt.Sprintf("could not load full-resolution details for media %s", firstNonEmpty(shortcode, mediaID)), nil)
}

func (c *Client) fetchEmbedMedia(ctx context.Context, shortcode, section string) (MediaItem, bool) {
	pageHTML, err := c.fetchPublicHTML(ctx, "/p/"+url.PathEscape(shortcode)+"/embed/captioned/")
	if err != nil {
		return MediaItem{}, false
	}
	return parseEmbedHTML(pageHTML, section)
}

func parseEmbedHTML(pageHTML, section string) (MediaItem, bool) {
	// Primary embed format: escaped JSON inside "contextJSON":"{...}"
	if m := reEmbedContext.FindStringSubmatch(pageHTML); len(m) == 2 {
		if unescaped, err := strconv.Unquote(`"` + m[1] + `"`); err == nil {
			var doc map[string]any
			dec := json.NewDecoder(strings.NewReader(unescaped))
			dec.UseNumber()
			if dec.Decode(&doc) == nil {
				if g := nestedMap(doc, "gql_data", "shortcode_media"); g != nil {
					if it, ok := ParseMediaNode(g, section); ok {
						it.NeedsDetail = false
						return it, true
					}
				}
			}
		}
	}
	// Fallback embed format: inline window.__additionalDataLoaded(..., {...}) or gql_data: {...}
	for _, m := range reEmbedJSON.FindAllStringSubmatch(pageHTML, -1) {
		raw := firstNonEmpty(m[1], m[2])
		if raw == "" {
			continue
		}
		var doc map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if dec.Decode(&doc) != nil {
			continue
		}
		if g := nestedMap(doc, "shortcode_media"); g != nil {
			if it, ok := ParseMediaNode(g, section); ok {
				it.NeedsDetail = false
				return it, true
			}
		}
		if g := nestedMap(doc, "gql_data", "shortcode_media"); g != nil {
			if it, ok := ParseMediaNode(g, section); ok {
				it.NeedsDetail = false
				return it, true
			}
		}
	}
	return MediaItem{}, false
}

func parsePolarisMediaDetail(doc map[string]any, section string) (MediaItem, bool) {
	node := nestedMap(doc, "data", "xig_polaris_media", "if_not_gated_logged_out")
	if node == nil {
		node = nestedMap(doc, "data", "xig_polaris_media")
	}
	if node == nil {
		return MediaItem{}, false
	}
	it, ok := ParseMediaNode(node, section)
	if !ok {
		return MediaItem{}, false
	}
	it.NeedsDetail = false
	return it, true
}

// extractEmbeddedResultDocs walks <script type="application/json"> tags and returns every
// RelayPrefetchedStreamCache result object (decoded with json.Number for exact 64-bit IDs).
func extractEmbeddedResultDocs(pageHTML string) []map[string]any {
	matches := reScriptJSON.FindAllStringSubmatch(pageHTML, -1)
	if len(matches) == 0 {
		return nil
	}
	var results []map[string]any
	for _, m := range matches {
		raw := m[1]
		if !strings.Contains(raw, "xig_user_by_username") && !strings.Contains(raw, "xig_polaris_media") {
			continue
		}
		var root any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&root); err != nil {
			continue
		}
		collectResultMaps(root, &results)
	}
	return results
}

func collectResultMaps(v any, out *[]map[string]any) {
	switch cur := v.(type) {
	case map[string]any:
		if res := nestedMap(cur, "result"); res != nil {
			if data := nestedMap(res, "data"); data != nil {
				if data["xig_user_by_username"] != nil || data["xig_polaris_media"] != nil {
					*out = append(*out, res)
				}
			}
		}
		for _, child := range cur {
			collectResultMaps(child, out)
		}
	case []any:
		for _, child := range cur {
			collectResultMaps(child, out)
		}
	}
}
