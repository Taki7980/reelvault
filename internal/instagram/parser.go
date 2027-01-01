package instagram

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	reStpSize = regexp.MustCompile(`(?:^|[_&])s(\d+)x(\d+)`)
	reStpCrop = regexp.MustCompile(`(?:^|[_&])c\d+\.\d+\.\d+\.\d+`)
)

// ParseProfileFromWebInfo parses /api/v1/users/web_profile_info/?username=... JSON
// and returns the profile plus any embedded initial timeline/clips items.
func ParseProfileFromWebInfo(doc map[string]any) (*ProfileInfo, []MediaItem, string, bool) {
	user := nestedMap(doc, "data", "user")
	if user == nil {
		user = nestedMap(doc, "data", "xig_user_by_username")
	}
	if user == nil {
		user = nestedMap(doc, "user")
	}
	if user == nil {
		return nil, nil, "", false
	}

	p := &ProfileInfo{
		ID:             asInt64(user["pk"], user["id"]),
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
		MediaCount:     firstNonZero(asInt64(nestedVal(user, "edge_owner_to_timeline_media", "count")), asInt64(user["media_count"]), asInt64(user["all_media_count"])),
		ClipsCount:     firstNonZero(asInt64(user["total_clips_count"]), asInt64(user["clips_count"])),
		HasClips:       asBool(user["has_clips"]) || asBool(user["has_any_clips"]),
		ProfilePicURL:  bestProfilePicURL(user),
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
	items, nextCursor, moreAvailable, _ = parseFeedPage(doc, section)
	return
}

func parseFeedPage(doc map[string]any, section string) (items []MediaItem, nextCursor string, moreAvailable, valid bool) {
	if section == "reposts" {
		if tl := nestedMap(doc, "data", "fetch__XDTUserDict", "user_reposts_timeline"); tl != nil {
			valid = true
			nextCursor = asString(tl["repost_next_max_id"])
			if tl["repost_more_available"] != nil {
				moreAvailable = asBool(tl["repost_more_available"])
			} else {
				moreAvailable = nextCursor != ""
			}
			for _, candidate := range [][]any{asSlice(tl["repost_grid_items"]), asSlice(tl["items"]), asSlice(tl["edges"])} {
				for _, entry := range candidate {
					m := asMap(entry)
					if m == nil {
						continue
					}
					if node := nestedMap(m, "node", "media"); node != nil {
						m = node
					} else if inner := nestedMap(m, "media"); inner != nil {
						m = inner
					} else if node := nestedMap(m, "node"); node != nil {
						m = node
					}
					if item, ok := ParseMediaNode(m, section); ok {
						items = append(items, item)
					}
				}
			}
			return items, nextCursor, moreAvailable, valid
		}
	}

	// REST v1 items array (posts, usertags, saved, clips)
	rawItems := asSlice(doc["items"])
	if len(rawItems) == 0 {
		// Some GraphQL/saved endpoints nest under "data" or "media"
		if data := nestedMap(doc, "data"); data != nil && data["items"] != nil {
			doc = data
			rawItems = asSlice(doc["items"])
		}
	}
	_, valid = doc["items"].([]any)
	for _, entry := range rawItems {
		m := asMap(entry)
		if m == nil {
			continue
		}
		// /clips/user/ wraps items in {"media": {...}}
		if section != "reposts" && (asBool(m["is_repost"]) || asBool(m["is_reshare"])) {
			continue
		}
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
		if c := firstNonEmpty(asString(pi["next_max_id"]), asString(pi["max_id"])); c != "" {
			nextCursor = c
		}
		if pi["more_available"] != nil {
			moreAvailable = asBool(pi["more_available"])
		}
	}
	if doc["more_available"] == nil && nestedVal(doc, "paging_info", "more_available") == nil && nextCursor != "" {
		moreAvailable = true
	}

	// GraphQL fallback (edge_owner_to_timeline_media / polaris_ordered_timeline_connection)
	if len(items) == 0 {
		for _, path := range [][]string{
			{"data", "user", "edge_owner_to_timeline_media"},
			{"data", "user", "edge_felix_video_timeline"},
			{"data", "user", "edge_media_collections"},
			{"data", "xig_user_by_username", "polaris_ordered_timeline_connection"},
			{"data", "xig_user_by_username", "polaris_clips_connection"},
			{"data", "xdt_api__v1__feed__user_timeline_graphql_connection"},
			{"data", "xdt_api__v1__clips__user__connection_v2"},
			{"data", "fetch__XDTUserDict", "clips_connection"},
			{"data", "xdt_api__v1__usertags__user_id__feed_connection"},
		} {
			key := path[len(path)-1]
			if section == "reels" && !strings.Contains(key, "clips") && key != "edge_felix_video_timeline" {
				continue
			}
			if section == "posts" && (strings.Contains(key, "clips") || key == "edge_felix_video_timeline" || key == "edge_media_collections") {
				continue
			}
			conn := nestedMap(doc, path...)
			if conn == nil {
				continue
			}
			if _, ok := conn["edges"].([]any); !ok {
				continue
			}
			valid = true
			for _, edge := range asSlice(conn["edges"]) {
				node := nestedMap(asMap(edge), "node")
				if node == nil {
					continue
				}
				if section != "reposts" && (asBool(node["is_repost"]) || asBool(node["is_reshare"])) {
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

	return items, nextCursor, moreAvailable, valid
}

// ParseHighlightsTray parses /api/v1/highlights/{user_id}/highlights_tray/ or Polaris GraphQL highlights tray.
func ParseHighlightsTray(doc map[string]any) []HighlightTray {
	tray := asSlice(doc["tray"])
	if len(tray) == 0 {
		if edges := asSlice(nestedVal(doc, "data", "highlights", "edges")); len(edges) > 0 {
			tray = make([]any, 0, len(edges))
			for _, e := range edges {
				if node := nestedMap(asMap(e), "node"); node != nil {
					tray = append(tray, node)
				}
			}
		}
	}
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

// ParseReelsMedia parses /api/v1/feed/reels_media/?reel_ids=... or Polaris GraphQL stories payloads into normalized MediaItems.
func ParseReelsMedia(doc map[string]any, section, highlightID string) []MediaItem {
	var reels []any
	if r := asSlice(doc["reels_media"]); len(r) > 0 {
		reels = r
	} else if r := asSlice(nestedVal(doc, "data", "xdt_api__v1__feed__reels_media", "reels_media")); len(r) > 0 {
		reels = r
	} else if rm := asMap(doc["reels"]); rm != nil {
		for _, v := range rm {
			reels = append(reels, v)
		}
	} else if rm := nestedMap(doc, "data", "xdt_api__v1__feed__reels_media", "reels"); rm != nil {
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
	if m == nil || (section != "reposts" && (asBool(m["is_repost"]) || asBool(m["is_reshare"]))) {
		return MediaItem{}, false
	}
	postID := firstNonEmpty(idString(m["pk"]), idString(m["id"]))
	postID = strings.TrimPrefix(postID, "POLARIS_")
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

	isTrial := asBool(m["is_trial"]) || asBool(m["is_active_trial"]) ||
		len(asMap(m["trial_params"])) > 0 ||
		len(asMap(m["trial_clips_info"])) > 0 ||
		len(nestedMap(m, "clips_metadata", "trial_params")) > 0

	item := MediaItem{
		Section:     section,
		PostID:      postID,
		MediaID:     postID,
		Shortcode:   shortcode,
		OwnerUser:   strings.ToLower(asString(owner["username"])),
		OwnerID:     asInt64(owner["pk"], owner["id"]),
		Caption:     caption,
		TakenAt:     takenAt,
		IsPinned:    isPinned,
		IsTrial:     isTrial,
		ProductType: strings.ToLower(asString(m["product_type"])),
		LikeCount:   firstNonZero(asInt64(m["like_count"]), asInt64(nestedVal(m, "edge_liked_by", "count")), asInt64(nestedVal(m, "edge_media_preview_like", "count"))),
		CommentCnt:  firstNonZero(asInt64(m["comment_count"]), asInt64(nestedVal(m, "edge_media_to_comment", "count"))),
		ViewCount:   firstNonZero(asInt64(m["view_count"]), asInt64(m["video_view_count"])),
		PlayCount:   asInt64(m["play_count"]),
		Location:    location,
		Raw:         m,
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

	children := max(len(asSlice(m["carousel_media"])), len(asSlice(nestedVal(m, "edge_sidecar_to_children", "edges"))))
	if children > 0 && len(item.Slides) > 0 {
		item.NeedsDetail = len(item.Slides) < children || int64(len(item.Slides)) < asInt64(m["carousel_media_count"])
		return item, true
	}
	if len(item.Slides) == 0 {
		// Polaris grid stubs only expose display_uri + pk + code + media_type; mark NeedsDetail so
		// the archiver hydrates full-res image_versions2 / carousel_media / video_versions.
		if disp := stripSEParam(asString(m["display_uri"])); disp != "" {
			mt := asInt64(m["media_type"])
			tn := asString(m["__typename"])
			isVid := mt == 2 || strings.Contains(tn, "Video") || asString(m["product_type"]) == "clips"
			item.IsVideo = isVid
			item.NeedsDetail = true
			item.Slides = []Slide{{
				Index:     1,
				MediaID:   postID,
				IsVideo:   isVid,
				Primary:   MediaVariant{URL: disp, Ext: inferExt(disp, ".jpg"), IsVideo: false},
				Thumbnail: MediaVariant{URL: disp, Ext: inferExt(disp, ".jpg"), IsVideo: false},
			}}
			return item, true
		}
		if shortcode != "" || asInt64(m["media_type"]) != 0 {
			item.NeedsDetail = true
			item.IsVideo = asInt64(m["media_type"]) == 2 || asBool(m["is_video"])
			return item, true
		}
		return MediaItem{}, false
	}
	// If a Polaris stub had media_type=8 (carousel) or video without full media arrays, hydrate it.
	mt := asInt64(m["media_type"])
	hasVideoURLs := len(asSlice(m["video_versions"])) > 0 || asString(m["video_url"]) != ""
	hasFullImages := nestedMap(m, "image_versions2") != nil || asString(m["display_url"]) != ""
	if mt == 8 || asString(m["__typename"]) == "GraphSidecar" || asInt64(m["carousel_media_count"]) > 1 {
		item.NeedsDetail = true
	} else if (mt == 2 || asBool(m["is_video"]) || asString(m["__typename"]) == "GraphVideo") && !hasVideoURLs {
		item.IsVideo = true
		item.NeedsDetail = true
	} else if !hasFullImages && !hasVideoURLs {
		item.NeedsDetail = true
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
		// A thumbnail cannot stand in for missing video media.
		return slide
	}
	slide.Primary = thumb
	return slide
}

func bestVideoVariant(m map[string]any) MediaVariant {
	var best MediaVariant
	bestType := 0
	for _, entry := range asSlice(m["video_versions"]) {
		vm := asMap(entry)
		if vm == nil {
			continue
		}
		rawURL := asString(vm["url"])
		if rawURL == "" {
			continue
		}
		vType := int(asInt64(vm["type"]))
		cand := MediaVariant{
			URL:     rawURL,
			Width:   int(asInt64(vm["width"])),
			Height:  int(asInt64(vm["height"])),
			Bitrate: firstNonZero(asInt64(vm["bitrate"]), asInt64(vm["bandwidth"])),
			Ext:     inferExt(rawURL, ".mp4"),
			IsVideo: true,
		}
		if best.URL == "" {
			best = cand
			bestType = vType
			continue
		}
		areaA := int64(cand.Width) * int64(cand.Height)
		areaB := int64(best.Width) * int64(best.Height)
		if areaA != areaB {
			if areaA > areaB {
				best = cand
				bestType = vType
			}
			continue
		}
		if cand.Bitrate != best.Bitrate {
			if cand.Bitrate > best.Bitrate {
				best = cand
				bestType = vType
			}
			continue
		}
		// In Polaris video_versions where width/height are omitted, type=101 is the highest-quality MP4.
		if vType == 101 && bestType != 101 {
			best = cand
			bestType = vType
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
	bestScore := -1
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
			score := imageQualityScore(cand)
			if best.URL == "" || score > bestScore {
				best = cand
				bestScore = score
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

// imageQualityScore ranks image candidates so full-resolution uncropped originals always win
// even when Polaris GraphQL omits explicit width/height fields.
func imageQualityScore(v MediaVariant) int {
	lower := strings.ToLower(v.URL)
	// Strongly penalize square-cropped thumbnails (e.g. stp=c512.0.3072.3072a_...)
	cropPenalty := 0
	if stpIdx := strings.Index(lower, "stp="); stpIdx >= 0 {
		stp := lower[stpIdx+4:]
		if amp := strings.IndexByte(stp, '&'); amp >= 0 {
			stp = stp[:amp]
		}
		if reStpCrop.MatchString(stp) {
			cropPenalty = 100_000_000
		}
	}
	if v.Width > 0 && v.Height > 0 {
		return v.Width*v.Height - cropPenalty
	}
	if stpIdx := strings.Index(lower, "stp="); stpIdx >= 0 {
		stp := lower[stpIdx+4:]
		if amp := strings.IndexByte(stp, '&'); amp >= 0 {
			stp = stp[:amp]
		}
		if m := reStpSize.FindStringSubmatch(stp); len(m) == 3 {
			w, _ := strconv.Atoi(m[1])
			h, _ := strconv.Atoi(m[2])
			return w*h - cropPenalty
		}
		// No sWxH cap in stp (e.g. dst-jpg_e35_tt6) = full original resolution (up to 4K)!
		return 50_000_000 - cropPenalty
	}
	return 60_000_000 - cropPenalty
}

func bestProfilePicURL(user map[string]any) string {
	var bestURL string
	var bestArea int64
	if hd := nestedMap(user, "hd_profile_pic_url_info"); hd != nil {
		if u := stripSEParam(asString(hd["url"])); u != "" {
			bestURL = u
			bestArea = asInt64(hd["width"]) * asInt64(hd["height"])
		}
	}
	for _, entry := range asSlice(user["hd_profile_pic_versions"]) {
		m := asMap(entry)
		if m == nil {
			continue
		}
		u := stripSEParam(asString(m["url"]))
		if u == "" {
			continue
		}
		area := asInt64(m["width"]) * asInt64(m["height"])
		if bestURL == "" || area > bestArea {
			bestURL = u
			bestArea = area
		}
	}
	if bestURL != "" {
		return bestURL
	}
	return stripSEParam(firstNonEmpty(asString(user["profile_pic_url_hd"]), asString(user["profile_pic_url"])))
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
