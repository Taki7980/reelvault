package instagram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	reLSDToken     = regexp.MustCompile(`"LSD",\[\],\{"token":"([^"]+)"`)
	reQueryID      = regexp.MustCompile(`"queryID":"(\d+)","variables":\{[^}]*\},"queryName":"([^"]+)"`)
	reScriptJSON   = regexp.MustCompile(`(?is)<script[^>]*type="application/json"[^>]*>(.*?)</script>`)
	reOGDesc       = regexp.MustCompile(`(?i)property="og:description"\s+content="([^"]*)"`)
	rePostsCount   = regexp.MustCompile(`(?i)([\d,]+)\s+Posts?\b`)
	reEmbedJSON    = regexp.MustCompile(`(?is)gql_data\s*:\s*(\{.*?\})\s*[,}]|window\.__additionalDataLoaded\([^,]+,\s*(\{.*?\})\s*\)`)
	reEmbedContext = regexp.MustCompile(`(?is)"contextJSON"\s*:\s*"((?:\\.|[^"\\])*)"`)
)

// redirectRefusal returns the reason a redirect was not followed (login page, challenge or limit),
// without the long login address net/http puts in front of it. It is nil for plain network errors.
func redirectRefusal(err error) error {
	var refusal *rverrors.ClassifiedError
	if errors.As(err, &refusal) && (rverrors.IsRestriction(refusal) || refusal.Category == rverrors.CatRateLimited) {
		return refusal
	}
	return nil
}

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
		if refusal := redirectRefusal(err); refusal != nil {
			return "", refusal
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
	for name, id := range extractQueryIDPairs(pageHTML) {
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

// extractQueryIDPairs scans HTML/JS/JSON for Polaris queryID <-> queryName pairs
// without breaking on nested braces inside "variables":{...} or alternate key order.
func extractQueryIDPairs(src string) map[string]string {
	out := make(map[string]string)
	for _, m := range reQueryID.FindAllStringSubmatch(src, -1) {
		if len(m) == 3 {
			out[m[2]] = m[1]
		}
	}
	const maxWindow = 4096
	for idx := 0; idx < len(src); {
		pos := strings.Index(src[idx:], `"queryID":"`)
		if pos < 0 {
			break
		}
		idStart := idx + pos + len(`"queryID":"`)
		idEnd := idStart
		for idEnd < len(src) && src[idEnd] >= '0' && src[idEnd] <= '9' {
			idEnd++
		}
		if idEnd > idStart && idEnd < len(src) && src[idEnd] == '"' {
			qid := src[idStart:idEnd]
			limit := min(len(src), idEnd+maxWindow)
			if name := findSiblingJSONString(src[idEnd+1:limit], "queryName", "name"); name != "" {
				out[name] = qid
			} else {
				backStart := max(0, idx+pos-maxWindow)
				if name := findReverseSiblingJSONString(src[backStart:idx+pos], "queryName", "name"); name != "" {
					out[name] = qid
				}
			}
		}
		idx = idEnd + 1
	}
	return out
}

// findSiblingJSONString scans forward at brace depth 0 for `"key":"value"` before exiting the enclosing object.
func findSiblingJSONString(s string, keys ...string) string {
	depth := 0
	inStr := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return ""
			}
			depth--
		case '"':
			if depth == 0 {
				for _, k := range keys {
					prefix := `"` + k + `":"`
					if strings.HasPrefix(s[i:], prefix) {
						vStart := i + len(prefix)
						vEnd := strings.IndexByte(s[vStart:], '"')
						if vEnd > 0 {
							return s[vStart : vStart+vEnd]
						}
					}
				}
			}
			inStr = true
		}
	}
	return ""
}

// findReverseSiblingJSONString scans backward from a key inside the same JSON object for a preceding sibling key.
func findReverseSiblingJSONString(s string, keys ...string) string {
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case '}', ']':
			depth++
		case '{', '[':
			if depth == 0 {
				return findSiblingJSONString(s[i+1:], keys...)
			}
			depth--
		}
	}
	return ""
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
	err = c.retry(ctx, func(attempt int) error {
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
			if refusal := redirectRefusal(err); refusal != nil {
				return refusal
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
	})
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
	seen := make(map[string]int)
	var endCursor string
	var hasNext bool

	for _, doc := range extractEmbeddedResultDocs(pageHTML) {
		user := nestedMap(doc, "data", "xig_user_by_username")
		if user != nil && prof == nil && asString(user["username"]) != "" {
			prof, _, _, _ = ParseProfileFromWebInfo(doc)
		}
		hasPostsConn := nestedMap(user, "polaris_ordered_timeline_connection") != nil ||
			nestedMap(doc, "data", "xdt_api__v1__feed__user_timeline_graphql_connection") != nil
		if hasPostsConn {
			batch, nc, more := ParseFeedResponse(doc, "posts")
			for _, it := range batch {
				if idx, ok := seen[it.PostID]; ok {
					if items[idx].NeedsDetail && !it.NeedsDetail {
						items[idx] = it
					}
					continue
				}
				seen[it.PostID] = len(items)
				items = append(items, it)
			}
			if nc != "" {
				endCursor = nc
			}
			if more {
				hasNext = true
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
		"first":    12,
		"username": username,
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
			if nestedMap(doc, "data", "xig_user_by_username", "polaris_clips_connection") != nil ||
				nestedMap(doc, "data", "xdt_api__v1__clips__user__connection_v2") != nil {
				return doc, nil
			}
		}
		// Fallback: if SSR HTML omitted the clips payload but exposed reelsDocID, query GraphQL directly.
		c.rateMu.Lock()
		docID := c.reelsDocID
		c.rateMu.Unlock()
		if docID != "" {
			vars := map[string]any{
				"first":    12,
				"username": username,
			}
			return c.postPublicGraphQL(ctx, queryReelsTab, docID, c.baseURL+"/"+url.PathEscape(username)+"/reels/", vars)
		}
		return nil, fmt.Errorf("Instagram did not return a Reels feed")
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
	}
	if cursor != "" {
		vars["after"] = cursor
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

	pathPrefix := "/p/"
	if section == "reels" {
		pathPrefix = "/reel/"
	}
	ref := c.baseURL + "/"
	if shortcode != "" {
		ref = c.baseURL + pathPrefix + url.PathEscape(shortcode) + "/"
	}

	var bestPartial MediaItem
	keepBest := func(cand MediaItem) {
		if len(cand.Slides) > len(bestPartial.Slides) {
			bestPartial = cand
		}
	}

	// Fast path: lightweight GraphQL JSON POST when we already learned postDetailDocID + LSD.
	if docID != "" && hasLSD && mediaID != "" {
		doc, err := c.postPublicGraphQL(ctx, queryPostDetail, docID, ref, map[string]any{
			"media_id": mediaID,
		})
		if err == nil {
			if it, complete := parsePolarisMediaDetail(doc, section); complete {
				return it, nil
			} else if len(it.Slides) > 0 {
				keepBest(it)
			}
		}
	}

	// Second path: GET /p/{shortcode}/ (or /reel/{shortcode}/ for reels), also bootstrapping postDetailDocID + LSD.
	if shortcode != "" {
		paths := []string{"/p/" + url.PathEscape(shortcode) + "/"}
		if section == "reels" {
			paths = []string{"/reel/" + url.PathEscape(shortcode) + "/", "/p/" + url.PathEscape(shortcode) + "/"}
		}
		for _, p := range paths {
			pageHTML, err := c.fetchPublicHTML(ctx, p)
			if err != nil {
				continue
			}
			for _, doc := range extractEmbeddedResultDocs(pageHTML) {
				if it, complete := parsePolarisMediaDetail(doc, section); complete {
					return it, nil
				} else if len(it.Slides) > 0 {
					keepBest(it)
				}
			}
			c.rateMu.Lock()
			gotDocID := c.postDetailDocID != ""
			c.rateMu.Unlock()
			if gotDocID || len(bestPartial.Slides) > 0 {
				break
			}
		}
		// Retry fast GraphQL path now that SSR HTML populated postDetailDocID.
		c.rateMu.Lock()
		docID = c.postDetailDocID
		c.rateMu.Unlock()
		if docID != "" && mediaID != "" {
			doc, err := c.postPublicGraphQL(ctx, queryPostDetail, docID, ref, map[string]any{
				"media_id": mediaID,
			})
			if err == nil {
				if it, complete := parsePolarisMediaDetail(doc, section); complete {
					return it, nil
				} else if len(it.Slides) > 0 {
					keepBest(it)
				}
			}
		}

		// Third path: /p/{shortcode}/embed/captioned/ (and /reel/ fallback) when GraphQL and SSR both miss.
		if it, ok := c.fetchEmbedMedia(ctx, shortcode, section); ok {
			return it, nil
		}
	}

	if len(bestPartial.Slides) > 0 {
		return bestPartial, nil
	}
	return MediaItem{}, rverrors.New(rverrors.CatNotFound, fmt.Sprintf("could not load full-resolution details for media %s", firstNonEmpty(shortcode, mediaID)), nil)
}

func (c *Client) fetchEmbedMedia(ctx context.Context, shortcode, section string) (MediaItem, bool) {
	paths := []string{"/p/" + url.PathEscape(shortcode) + "/embed/captioned/"}
	if section == "reels" {
		paths = append([]string{"/reel/" + url.PathEscape(shortcode) + "/embed/captioned/"}, paths...)
	}
	for _, p := range paths {
		pageHTML, err := c.fetchPublicHTML(ctx, p)
		if err != nil {
			continue
		}
		if it, ok := parseEmbedHTML(pageHTML, section); ok {
			return it, true
		}
	}
	return MediaItem{}, false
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
					if it, ok := ParseMediaNode(g, section); ok && !it.NeedsDetail {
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
			if it, ok := ParseMediaNode(g, section); ok && !it.NeedsDetail {
				return it, true
			}
		}
		if g := nestedMap(doc, "gql_data", "shortcode_media"); g != nil {
			if it, ok := ParseMediaNode(g, section); ok && !it.NeedsDetail {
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
		if items := asSlice(nestedVal(doc, "data", "xdt_api__v1__media__shortcode__web_info", "items")); len(items) > 0 {
			node = asMap(items[0])
		}
	}
	if node == nil {
		return MediaItem{}, false
	}
	it, ok := ParseMediaNode(node, section)
	if !ok {
		return MediaItem{}, false
	}
	return it, !it.NeedsDetail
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
		if !strings.Contains(raw, "xig_user_by_username") &&
			!strings.Contains(raw, "xig_polaris_media") &&
			!strings.Contains(raw, "xdt_api__v1__feed__user_timeline_graphql_connection") &&
			!strings.Contains(raw, "xdt_api__v1__clips__user__connection_v2") &&
			!strings.Contains(raw, "xdt_api__v1__media__shortcode__web_info") {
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
				if data["xig_user_by_username"] != nil ||
					data["xig_polaris_media"] != nil ||
					data["xdt_api__v1__feed__user_timeline_graphql_connection"] != nil ||
					data["xdt_api__v1__clips__user__connection_v2"] != nil ||
					data["xdt_api__v1__media__shortcode__web_info"] != nil {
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
