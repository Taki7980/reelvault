package instagram

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ParseProfileFromWebInfo parses /api/v1/users/web_profile_info/?username=... JSON
// and returns the profile plus any embedded initial timeline/clips items.
func ParseProfileFromWebInfo(doc map[string]any) (*ProfileInfo, []MediaItem, string, bool) {
	user := nestedMap(doc, "data", "user")
	if user == nil {
		user = nestedMap(doc, "user")
	}
	if user == nil {
		return nil, nil, "", false
	}

	p := &ProfileInfo{
		ID:             asInt64(user["id"], user["pk"]),
		Username:       strings.ToLower(asString(user["username"])),
		FullName:       asString(user["full_name"]),
		Biography:      asString(user["biography"]),
		ExternalURL:    asString(user["external_url"]),
		Category:       firstNonEmpty(asString(user["category_name"]), asString(user["category"])),
		IsPrivate:      asBool(user["is_private"]),
		IsVerified:     asBool(user["is_verified"]),
		FollowedByUser: asBool(user["followed_by_viewer"]),
		FollowerCount:  firstNonZero(asInt64(nestedVal(user, "edge_followed_by", "count")), asInt64(user["follower_count"])),
		FollowingCount: firstNonZero(asInt64(nestedVal(user, "edge_follow", "count")), asInt64(user["following_count"])),
		MediaCount:     firstNonZero(asInt64(nestedVal(user, "edge_owner_to_timeline_media", "count")), asInt64(user["media_count"])),
		ClipsCount:     firstNonZero(asInt64(user["total_clips_count"]), asInt64(user["clips_count"])),
		HasClips:       asBool(user["has_clips"]),
		ProfilePicURL:  stripSEParam(firstNonEmpty(asString(user["profile_pic_url_hd"]), asString(user["profile_pic_url"]))),
		Raw:            user,
	}
	if fs := nestedMap(user, "friendship_status"); fs != nil && asBool(fs["following"]) {
		p.FollowedByUser = true
	}

	var items []MediaItem
	var endCursor string
	var hasNext bool
	if tl := nestedMap(user, "edge_owner_to_timeline_media"); tl != nil {
		if edges := asSlice(tl["edges"]); len(edges) > 0 {
			for _, e := range edges {
				node := nestedMap(asMap(e), "node")
				if node == nil {
					continue
				}
				if item, ok := ParseMediaNode(node, "posts"); ok {
					items = append(items, item)
				}
			}
		}
		if pi := nestedMap(tl, "page_info"); pi != nil {
			endCursor = asString(pi["end_cursor"])
			hasNext = asBool(pi["has_next_page"])
		}
	}
	return p, items, endCursor, hasNext
}

// ParseFeedResponse parses REST v1 feed responses (/feed/user/, /usertags/, /feed/saved/posts/, /clips/user/).
func ParseFeedResponse(doc map[string]any, section string) (items []MediaItem, nextCursor string, moreAvailable bool) {
	// REST v1 items array (posts, usertags, saved, clips)
	rawItems := asSlice(doc["items"])
	if len(rawItems) == 0 {
		// Some GraphQL/saved endpoints nest under "data" or "media"
		rawItems = asSlice(nestedVal(doc, "data", "items"))
	}
	for _, entry := range rawItems {
		m := asMap(entry)
		if m == nil {
			continue
		}
		// /clips/user/ wraps items in {"media": {...}}
		if inner := nestedMap(m, "media"); inner != nil {
			m = inner
		}
		if item, ok := ParseMediaNode(m, section); ok {
			items = append(items, item)
		}
	}

	nextCursor = asString(doc["next_max_id"])
	moreAvailable = asBool(doc["more_available"])
	if pi := nestedMap(doc, "paging_info"); pi != nil {
		if c := asString(pi["max_id"]); c != "" {
			nextCursor = c
		}
		if pi["more_available"] != nil {
			moreAvailable = asBool(pi["more_available"])
		}
	}
	if !moreAvailable && nextCursor != "" {
		moreAvailable = true
	}

	// GraphQL fallback (edge_owner_to_timeline_media / polaris_ordered_timeline_connection)
	if len(items) == 0 {
		for _, path := range [][]string{
			{"data", "user", "edge_owner_to_timeline_media"},
			{"data", "user", "edge_felix_video_timeline"},
			{"data", "user", "edge_media_collections"},
			{"data", "xdt_api__v1__feed__user_timeline_graphql_connection"},
			{"data", "xdt_api__v1__clips__user__connection_v2"},
			{"data", "xdt_api__v1__feed__user_reposts_graphql_connection"},
		} {
			conn := nestedMap(doc, path...)
			if conn == nil {
				continue
			}
			for _, edge := range asSlice(conn["edges"]) {
				node := nestedMap(asMap(edge), "node")
				if node == nil {
					continue
				}
				if inner := nestedMap(node, "media"); inner != nil {
					node = inner
				}
				if item, ok := ParseMediaNode(node, section); ok {
					items = append(items, item)
				}
			}
			if pi := nestedMap(conn, "page_info"); pi != nil {
				nextCursor = asString(pi["end_cursor"])
				moreAvailable = asBool(pi["has_next_page"])
			}
			if len(items) > 0 {
				break
			}
		}
	}

	return items, nextCursor, moreAvailable
}

// ParseHighlightsTray parses /api/v1/highlights/{user_id}/highlights_tray/.
func ParseHighlightsTray(doc map[string]any) []HighlightTray {
	tray := asSlice(doc["tray"])
	out := make([]HighlightTray, 0, len(tray))
	for i, raw := range tray {
		m := asMap(raw)
		if m == nil {
			continue
		}
		id := asString(m["id"])
		if id == "" {
			continue
		}
		cover := ""
		if cm := nestedMap(m, "cover_media", "cropped_image_version"); cm != nil {
			cover = stripSEParam(asString(cm["url"]))
		}
		if cover == "" {
			if cm := nestedMap(m, "cover_media", "full_image_version"); cm != nil {
				cover = stripSEParam(asString(cm["url"]))
			}
		}
		out = append(out, HighlightTray{
			ID:       id,
			Title:    asString(m["title"]),
			CoverURL: cover,
			Index:    i + 1,
			Count:    int(asInt64(m["media_count"])),
		})
	}
	return out
}

// ParseReelsMedia parses /api/v1/feed/reels_media/?reel_ids=... into normalized MediaItems.
func ParseReelsMedia(doc map[string]any, section, highlightID string) []MediaItem {
	var reels []any
	if r := asSlice(doc["reels_media"]); len(r) > 0 {
		reels = r
	} else if rm := asMap(doc["reels"]); rm != nil {
		for _, v := range rm {
			reels = append(reels, v)
		}
	}
	var out []MediaItem
	for _, r := range reels {
		rm := asMap(r)
		if rm == nil {
			continue
		}
		hid := highlightID
		if hid == "" {
			hid = asString(rm["id"])
		}
		for _, entry := range asSlice(rm["items"]) {
			m := asMap(entry)
			if m == nil {
				continue
			}
			item, ok := ParseMediaNode(m, section)
			if !ok {
				continue
			}
			if section == "highlights" {
				item.HighlightID = hid
			}
			out = append(out, item)
		}
	}
	return out
}

// ParseMediaNode normalizes either a REST v1 or GraphQL media node into a MediaItem.
func ParseMediaNode(m map[string]any, section string) (MediaItem, bool) {
	if m == nil {
		return MediaItem{}, false
	}
	postID := firstNonEmpty(idString(m["pk"]), idString(m["id"]))
	if idx := strings.Index(postID, "_"); idx > 0 {
		postID = postID[:idx]
	}
	if postID == "" {
		return MediaItem{}, false
	}
	shortcode := firstNonEmpty(asString(m["code"]), asString(m["shortcode"]))

	takenUnix := firstNonZero(asInt64(m["taken_at"]), asInt64(m["taken_at_timestamp"]), asInt64(m["device_timestamp"]))
	// Guard against microsecond timestamps
	if takenUnix > 1_000_000_000_000 {
		takenUnix /= 1_000_000
	}
	var takenAt time.Time
	if takenUnix > 0 {
		takenAt = time.Unix(takenUnix, 0).UTC()
	}

	caption := ""
	if capMap := nestedMap(m, "caption"); capMap != nil {
		caption = asString(capMap["text"])
	} else if capEdges := asSlice(nestedVal(m, "edge_media_to_caption", "edges")); len(capEdges) > 0 {
		caption = asString(nestedVal(asMap(capEdges[0]), "node", "text"))
	}

	owner := nestedMap(m, "user")
	if owner == nil {
		owner = nestedMap(m, "owner")
	}

	location := ""
	if loc := nestedMap(m, "location"); loc != nil {
		location = asString(loc["name"])
	}

	isPinned := false
	if pinned := asSlice(m["timeline_pinned_user_ids"]); len(pinned) > 0 {
		isPinned = true
	}
	if pinned := asSlice(m["clips_tab_pinned_user_ids"]); len(pinned) > 0 {
		isPinned = true
	}
	if asBool(m["is_pinned"]) {
		isPinned = true
	}

	item := MediaItem{
		Section:    section,
		PostID:     postID,
		MediaID:    postID,
		Shortcode:  shortcode,
		OwnerUser:  strings.ToLower(asString(owner["username"])),
		OwnerID:    asInt64(owner["pk"], owner["id"]),
		Caption:    caption,
		TakenAt:    takenAt,
		IsPinned:   isPinned,
		LikeCount:  firstNonZero(asInt64(m["like_count"]), asInt64(nestedVal(m, "edge_liked_by", "count")), asInt64(nestedVal(m, "edge_media_preview_like", "count"))),
		CommentCnt: firstNonZero(asInt64(m["comment_count"]), asInt64(nestedVal(m, "edge_media_to_comment", "count"))),
		ViewCount:  firstNonZero(asInt64(m["view_count"]), asInt64(m["video_view_count"])),
		PlayCount:  asInt64(m["play_count"]),
		Location:   location,
		Raw:        m,
	}

	// Carousels: REST carousel_media or GraphQL edge_sidecar_to_children
	if children := asSlice(m["carousel_media"]); len(children) > 0 {
		item.Slides = make([]Slide, 0, len(children))
		for i, ch := range children {
			cm := asMap(ch)
			if cm == nil {
				continue
			}
			slide := parseSingleSlide(cm, i+1)
			if slide.Primary.URL != "" {
				item.Slides = append(item.Slides, slide)
				if slide.IsVideo {
					item.IsVideo = true
				}
			}
		}
	} else if edges := asSlice(nestedVal(m, "edge_sidecar_to_children", "edges")); len(edges) > 0 {
		item.Slides = make([]Slide, 0, len(edges))
		for i, e := range edges {
			node := nestedMap(asMap(e), "node")
			if node == nil {
				continue
			}
			slide := parseSingleSlide(node, i+1)
			if slide.Primary.URL != "" {
				item.Slides = append(item.Slides, slide)
				if slide.IsVideo {
					item.IsVideo = true
				}
			}
		}
	} else {
		slide := parseSingleSlide(m, 1)
		if slide.Primary.URL != "" {
			item.Slides = []Slide{slide}
			item.IsVideo = slide.IsVideo
		}
	}

	if len(item.Slides) == 0 {
		return MediaItem{}, false
	}
	return item, true
}

func parseSingleSlide(m map[string]any, idx int) Slide {
	mid := firstNonEmpty(idString(m["pk"]), idString(m["id"]))
	if cut := strings.Index(mid, "_"); cut > 0 {
		mid = mid[:cut]
	}

	typename := asString(m["__typename"])
	mediaType := asInt64(m["media_type"])
	isVideo := asBool(m["is_video"]) || typename == "GraphVideo" || mediaType == 2 || len(asSlice(m["video_versions"])) > 0 || asString(m["video_url"]) != ""

	thumb := bestImageVariant(m)
	slide := Slide{
		Index:        idx,
		MediaID:      mid,
		IsVideo:      isVideo,
		Thumbnail:    thumb,
		DashManifest: asString(m["video_dash_manifest"]),
	}

	if isVideo {
		vid := bestVideoVariant(m)
		if vid.URL != "" {
			slide.Primary = vid
			return slide
		}
		// Fallback to thumbnail if no video URL present (rare/restricted)
		slide.IsVideo = false
	}
	slide.Primary = thumb
	return slide
}

func bestVideoVariant(m map[string]any) MediaVariant {
	var best MediaVariant
	for _, entry := range asSlice(m["video_versions"]) {
		vm := asMap(entry)
		if vm == nil {
			continue
		}
		rawURL := asString(vm["url"])
		if rawURL == "" {
			continue
		}
		cand := MediaVariant{
			URL:     rawURL,
			Width:   int(asInt64(vm["width"])),
			Height:  int(asInt64(vm["height"])),
			Bitrate: firstNonZero(asInt64(vm["bitrate"]), asInt64(vm["bandwidth"])),
			Ext:     inferExt(rawURL, ".mp4"),
			IsVideo: true,
		}
		if betterVariant(cand, best) {
			best = cand
		}
	}
	if best.URL == "" {
		if rawURL := asString(m["video_url"]); rawURL != "" {
			dims := nestedMap(m, "dimensions")
			best = MediaVariant{
				URL:     rawURL,
				Width:   int(asInt64(dims["width"])),
				Height:  int(asInt64(dims["height"])),
				Ext:     inferExt(rawURL, ".mp4"),
				IsVideo: true,
			}
		}
	}
	return best
}

func bestImageVariant(m map[string]any) MediaVariant {
	var best MediaVariant
	if iv := nestedMap(m, "image_versions2"); iv != nil {
		for _, entry := range asSlice(iv["candidates"]) {
			cm := asMap(entry)
			if cm == nil {
				continue
			}
			rawURL := stripSEParam(asString(cm["url"]))
			if rawURL == "" {
				continue
			}
			cand := MediaVariant{
				URL:     rawURL,
				Width:   int(asInt64(cm["width"])),
				Height:  int(asInt64(cm["height"])),
				Ext:     inferExt(rawURL, ".jpg"),
				IsVideo: false,
			}
			if betterVariant(cand, best) {
				best = cand
			}
		}
	}
	if best.URL == "" {
		rawURL := stripSEParam(firstNonEmpty(asString(m["display_url"]), asString(m["thumbnail_src"])))
		if rawURL != "" {
			dims := nestedMap(m, "dimensions")
			best = MediaVariant{
				URL:     rawURL,
				Width:   int(asInt64(dims["width"])),
				Height:  int(asInt64(dims["height"])),
				Ext:     inferExt(rawURL, ".jpg"),
				IsVideo: false,
			}
		}
	}
	return best
}

func betterVariant(a, b MediaVariant) bool {
	if b.URL == "" {
		return a.URL != ""
	}
	areaA := int64(a.Width) * int64(a.Height)
	areaB := int64(b.Width) * int64(b.Height)
	if areaA != areaB {
		return areaA > areaB
	}
	return a.Bitrate > b.Bitrate
}

// stripSEParam removes Instagram's `se` quality-cap query parameter when present.
func stripSEParam(raw string) string {
	if raw == "" || !strings.Contains(raw, "se=") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	if !q.Has("se") {
		return raw
	}
	q.Del("se")
	u.RawQuery = q.Encode()
	return u.String()
}

func inferExt(rawURL, fallback string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fallback
	}
	p := strings.ToLower(u.Path)
	for _, ext := range []string{".mp4", ".mov", ".webm", ".jpg", ".jpeg", ".png", ".webp", ".heic", ".m4a"} {
		if strings.HasSuffix(p, ext) {
			if ext == ".jpeg" {
				return ".jpg"
			}
			return ext
		}
	}
	return fallback
}

// JSON traversal helpers — strictly nil-safe, never panic on unexpected Instagram payload shapes.
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		return ""
	}
}

func idString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return strings.TrimSpace(x.String())
	case float64:
		return fmt.Sprintf("%.0f", x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		return ""
	}
}

func asInt64(vals ...any) int64 {
	for _, v := range vals {
		switch x := v.(type) {
		case json.Number:
			if n, err := x.Int64(); err == nil && n != 0 {
				return n
			}
		case float64:
			if x != 0 {
				return int64(x)
			}
		case int64:
			if x != 0 {
				return x
			}
		case int:
			if x != 0 {
				return int64(x)
			}
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil && n != 0 {
				return n
			}
		}
	}
	return 0
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func nestedVal(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		cm, ok := cur.(map[string]any)
		if !ok || cm == nil {
			return nil
		}
		cur = cm[k]
	}
	return cur
}

func nestedMap(m map[string]any, keys ...string) map[string]any {
	return asMap(nestedVal(m, keys...))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstNonZero(vals ...int64) int64 {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}
