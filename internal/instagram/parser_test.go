package instagram

import (
	"testing"
)

func TestParseProfileFromWebInfo(t *testing.T) {
	doc := map[string]any{
		"data": map[string]any{
			"user": map[string]any{
				"id":                "64127858890",
				"username":          "DemoCreator",
				"full_name":         "Demo Creator",
				"biography":         "Bio text",
				"external_url":      "https://example.com",
				"category_name":     "Creator",
				"is_private":        false,
				"is_verified":       true,
				"profile_pic_url_hd": "https://cdn.example.com/avatar.jpg?se=7&foo=1",
				"edge_followed_by":  map[string]any{"count": float64(142800)},
				"edge_follow":       map[string]any{"count": float64(318)},
				"edge_owner_to_timeline_media": map[string]any{
					"count": float64(284),
					"page_info": map[string]any{
						"has_next_page": true,
						"end_cursor":    "CURSOR_1",
					},
					"edges": []any{
						map[string]any{
							"node": map[string]any{
								"__typename":         "GraphImage",
								"id":                 "1234567890",
								"shortcode":          "ABCDE",
								"taken_at_timestamp": float64(1700000000),
								"display_url":        "https://cdn.example.com/p1.jpg?se=8",
								"dimensions":         map[string]any{"width": float64(1080), "height": float64(1350)},
								"edge_media_to_caption": map[string]any{
									"edges": []any{map[string]any{"node": map[string]any{"text": "Hello world"}}},
								},
							},
						},
					},
				},
			},
		},
	}

	prof, items, cursor, hasNext := ParseProfileFromWebInfo(doc)
	if prof == nil {
		t.Fatal("expected non-nil profile")
	}
	if prof.ID != 64127858890 || prof.Username != "democreator" || !prof.IsVerified {
		t.Fatalf("unexpected profile: %+v", prof)
	}
	if prof.FollowerCount != 142800 || prof.FollowingCount != 318 || prof.MediaCount != 284 {
		t.Fatalf("unexpected counts: %+v", prof)
	}
	if prof.ProfilePicURL != "https://cdn.example.com/avatar.jpg?foo=1" {
		t.Fatalf("expected se param stripped, got %q", prof.ProfilePicURL)
	}
	if !hasNext || cursor != "CURSOR_1" || len(items) != 1 {
		t.Fatalf("unexpected pagination/items: hasNext=%v cursor=%q items=%d", hasNext, cursor, len(items))
	}
	if items[0].Caption != "Hello world" || items[0].Slides[0].Primary.URL != "https://cdn.example.com/p1.jpg" {
		t.Fatalf("unexpected first item: %+v", items[0])
	}
}

func TestParseFeedCarouselAndBestVideo(t *testing.T) {
	doc := map[string]any{
		"more_available": true,
		"next_max_id":    "NEXT_99",
		"items": []any{
			map[string]any{
				"pk":         "999001",
				"code":       "C_CAROUSEL",
				"media_type": float64(8),
				"taken_at":   float64(1700001000),
				"caption":    map[string]any{"text": "Multi-slide"},
				"carousel_media": []any{
					map[string]any{
						"pk":         "9990011",
						"media_type": float64(1),
						"image_versions2": map[string]any{
							"candidates": []any{
								map[string]any{"url": "https://cdn.example.com/small.jpg", "width": float64(640), "height": float64(640)},
								map[string]any{"url": "https://cdn.example.com/big.jpg?se=5", "width": float64(1080), "height": float64(1080)},
							},
						},
					},
					map[string]any{
						"pk":         "9990012",
						"media_type": float64(2),
						"video_versions": []any{
							map[string]any{"url": "https://cdn.example.com/low.mp4", "width": float64(480), "height": float64(854), "bitrate": float64(500)},
							map[string]any{"url": "https://cdn.example.com/hd.mp4", "width": float64(1080), "height": float64(1920), "bitrate": float64(3000)},
						},
						"image_versions2": map[string]any{
							"candidates": []any{
								map[string]any{"url": "https://cdn.example.com/thumb.jpg", "width": float64(1080), "height": float64(1920)},
							},
						},
					},
				},
			},
		},
	}

	items, next, more := ParseFeedResponse(doc, "posts")
	if !more || next != "NEXT_99" || len(items) != 1 {
		t.Fatalf("unexpected feed response: more=%v next=%q count=%d", more, next, len(items))
	}
	if len(items[0].Slides) != 2 {
		t.Fatalf("expected 2 slides, got %d", len(items[0].Slides))
	}
	if items[0].Slides[0].Primary.URL != "https://cdn.example.com/big.jpg" {
		t.Fatalf("expected best image with se stripped, got %q", items[0].Slides[0].Primary.URL)
	}
	if !items[0].Slides[1].IsVideo || items[0].Slides[1].Primary.URL != "https://cdn.example.com/hd.mp4" {
		t.Fatalf("expected best video slide, got %+v", items[0].Slides[1])
	}
	if !items[0].IsVideo {
		t.Fatal("expected carousel item with video slide to have IsVideo=true")
	}
}

func TestParseHighlightsAndReelsMedia(t *testing.T) {
	trayDoc := map[string]any{
		"tray": []any{
			map[string]any{
				"id":          "highlight:17890",
				"title":       "Travel",
				"media_count": float64(5),
				"cover_media": map[string]any{
					"cropped_image_version": map[string]any{"url": "https://cdn.example.com/cover.jpg?se=9"},
				},
			},
		},
	}
	trays := ParseHighlightsTray(trayDoc)
	if len(trays) != 1 || trays[0].Title != "Travel" || trays[0].CoverURL != "https://cdn.example.com/cover.jpg" {
		t.Fatalf("unexpected trays: %+v", trays)
	}

	rmDoc := map[string]any{
		"reels_media": []any{
			map[string]any{
				"id": "highlight:17890",
				"items": []any{
					map[string]any{
						"pk":             "777111",
						"media_type":     float64(2),
						"taken_at":       float64(1700002000),
						"video_versions": []any{map[string]any{"url": "https://cdn.example.com/story.mp4", "width": float64(720), "height": float64(1280)}},
					},
				},
			},
		},
	}
	items := ParseReelsMedia(rmDoc, "highlights", "")
	if len(items) != 1 || items[0].HighlightID != "highlight:17890" || items[0].Slides[0].Primary.URL != "https://cdn.example.com/story.mp4" {
		t.Fatalf("unexpected highlight items: %+v", items)
	}
}

func TestParseMalformedInputsNeverPanic(t *testing.T) {
	if p, items, cursor, hasNext := ParseProfileFromWebInfo(nil); p != nil || items != nil || cursor != "" || hasNext {
		t.Fatal("expected zero values for nil doc")
	}
	if _, ok := ParseMediaNode(map[string]any{"pk": "123"}, "posts"); ok {
		t.Fatal("expected item with no media variants to be rejected")
	}
	if items, next, more := ParseFeedResponse(map[string]any{"items": "not-a-slice"}, "posts"); len(items) != 0 || next != "" || more {
		t.Fatal("expected empty result for malformed feed")
	}
}
