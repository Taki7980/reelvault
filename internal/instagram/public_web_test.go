package instagram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Taki7980/reelvault/internal/cookies"
)

func TestSummarizeErrorBodyStripsHTML(t *testing.T) {
	raw := []byte(`<!DOCTYPE html>
<html lang="None" class="no-js not-logged-in ">
<head><title>Instagram</title></head>
<body>Something</body></html>`)
	got := summarizeErrorBody(raw)
	if strings.Contains(strings.ToLower(got), "<html") || strings.Contains(strings.ToLower(got), "doctype") {
		t.Fatalf("expected HTML to be stripped, got %q", got)
	}
	if got == "" {
		t.Fatalf("expected non-empty summary")
	}

	jsonRaw := []byte(`{"message":"checkpoint_required","status":"fail"}`)
	if got := summarizeErrorBody(jsonRaw); !NeedsAccountAction(got) {
		t.Fatalf("expected the account step in plain words, got %q", got)
	}
}

func TestImageAndVideoQualityScoringWithoutDimensions(t *testing.T) {
	imgNode := map[string]any{
		"image_versions2": map[string]any{
			"candidates": []any{
				map[string]any{"url": "https://cdn.example/a.jpg?stp=c512.0.3072.3072a_dst-jpg_e35_s1080x1080_tt6"},
				map[string]any{"url": "https://cdn.example/a.jpg?stp=dst-jpg_e35_s640x640_tt6"},
				map[string]any{"url": "https://cdn.example/a.jpg?stp=dst-jpg_e35_tt6"},
				map[string]any{"url": "https://cdn.example/a.jpg?stp=dst-jpg_e35_s1080x1080_tt6"},
			},
		},
	}
	best := bestImageVariant(imgNode)
	if !strings.Contains(best.URL, "stp=dst-jpg_e35_tt6") {
		t.Fatalf("expected uncropped full-res candidate, got %s", best.URL)
	}

	vidNode := map[string]any{
		"video_versions": []any{
			map[string]any{"type": 103, "url": "https://cdn.example/v103.mp4"},
			map[string]any{"type": 101, "url": "https://cdn.example/v101.mp4"},
			map[string]any{"type": 102, "url": "https://cdn.example/v102.mp4"},
		},
	}
	bestV := bestVideoVariant(vidNode)
	if !strings.Contains(bestV.URL, "v101.mp4") {
		t.Fatalf("expected type=101 progressive video, got %s", bestV.URL)
	}
}

func TestPublicWebSSRAndDynamicGraphQL(t *testing.T) {
	var gotDocID, gotLSD string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/demo/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "tok123"})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head>
<meta property="og:description" content="10K Followers, 100 Following, 2 Posts - See Instagram photos" />
</head><body>
<script>var x = ["LSD",[],{"token":"lsd_abc"}]; var q = {"queryID":"999111","variables":{"first":12},"queryName":"PolarisLoggedOutDesktopWWWProfilePostsTabContentQuery"};</script>
<script type="application/json">{"require":[["RelayPrefetchedStreamCache","next",[],["p1",{"__bbox":{"result":{"data":{"xig_user_by_username":{"pk":"42","username":"demo","full_name":"Demo User","profile_pic_url":"https://cdn.example/pic.jpg","is_private":false,"has_any_clips":true,"all_media_count":null}}}}}]]]}</script>
<script type="application/json">{"require":[["RelayPrefetchedStreamCache","next",[],["p2",{"__bbox":{"result":{"data":{"xig_user_by_username":{"pk":"42","polaris_ordered_timeline_connection":{"edges":[{"node":{"pk":"1001","code":"AAA","media_type":8,"carousel_media_count":2,"display_uri":"https://cdn.example/thumb.jpg","id":"POLARIS_1001"}}],"page_info":{"end_cursor":"CUR1","has_next_page":true}}}}}}}]]]}</script>
</body></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/graphql":
			_ = r.ParseForm()
			gotDocID = r.FormValue("doc_id")
			gotLSD = r.FormValue("lsd")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"xig_user_by_username": map[string]any{
						"pk": "42",
						"polaris_ordered_timeline_connection": map[string]any{
							"edges": []any{
								map[string]any{"node": map[string]any{
									"pk": "1002", "code": "BBB", "media_type": 1, "display_uri": "https://cdn.example/b.jpg",
								}},
							},
							"page_info": map[string]any{"end_cursor": "", "has_next_page": false},
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/p/AAA/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body>
<script>var q = {"queryID":"888222","variables":{"media_id":"1001"},"queryName":"PolarisLoggedOutDesktopWWWPostRootContentQuery"};</script>
<script type="application/json">{"result":{"data":{"xig_polaris_media":{"if_not_gated_logged_out":{"pk":"1001","code":"AAA","media_type":8,"taken_at":1700000000,"carousel_media":[
{"pk":"10011","media_type":1,"image_versions2":{"candidates":[{"url":"https://cdn.example/s1.jpg?stp=dst-jpg_e35_tt6"}]}},
{"pk":"10012","media_type":1,"image_versions2":{"candidates":[{"url":"https://cdn.example/s2.jpg?stp=dst-jpg_e35_tt6"}]}}
]}}}}} </script></body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	prof, initial, cur, more, err := cl.FetchPublicProfilePage(context.Background(), "demo")
	if err != nil {
		t.Fatalf("FetchPublicProfilePage: %v", err)
	}
	if prof.Username != "demo" || prof.ID != 42 || prof.MediaCount != 2 {
		t.Fatalf("unexpected profile: %+v", prof)
	}
	if len(initial) != 1 || !initial[0].NeedsDetail || cur != "CUR1" || !more {
		t.Fatalf("unexpected initial posts: len=%d cur=%q more=%v", len(initial), cur, more)
	}

	page, err := cl.FetchPublicPostsPage(context.Background(), "demo", cur)
	if err != nil {
		t.Fatalf("FetchPublicPostsPage: %v", err)
	}
	if gotDocID != "999111" || gotLSD != "lsd_abc" {
		t.Fatalf("expected dynamic doc_id=999111 lsd=lsd_abc, got %q %q", gotDocID, gotLSD)
	}
	nextItems, _, nextMore := ParseFeedResponse(page, "posts")
	if len(nextItems) != 1 || nextItems[0].PostID != "1002" || nextMore {
		t.Fatalf("unexpected page 2: %+v more=%v", nextItems, nextMore)
	}

	full, err := cl.FetchPublicMediaDetail(context.Background(), "1001", "AAA", "posts")
	if err != nil {
		t.Fatalf("FetchPublicMediaDetail: %v", err)
	}
	if full.NeedsDetail || len(full.Slides) != 2 {
		t.Fatalf("expected hydrated 2-slide carousel, got needs=%v slides=%d", full.NeedsDetail, len(full.Slides))
	}
}

func TestSummarizeErrorBodyPageNotFoundNotMislabeledAsLogin(t *testing.T) {
	raw := []byte(`<!DOCTYPE html><html><head><title>Page Not Found &bull; Instagram</title></head><body><script>var x="login";</script></body></html>`)
	got := summarizeErrorBody(raw)
	if !strings.Contains(strings.ToLower(got), "page not found") {
		t.Fatalf("expected Page Not Found summary, got %q", got)
	}
	if strings.Contains(strings.ToLower(got), "html login page") {
		t.Fatalf("must not mislabel 404 page as login page, got %q", got)
	}
}

func TestPublicWebIsolatesGuestCookiesFromAuthSession(t *testing.T) {
	var sawAuthCookie bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "sessionid=secret") {
			sawAuthCookie = true
		}
		if r.URL.Path == "/demo/" {
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "guest_csrf"})
			_, _ = w.Write([]byte(`<html><body>
<script>var x = ["LSD",[],{"token":"guest_lsd"}]; var q = {"queryID":"555","variables":{},"queryName":"PolarisLoggedOutDesktopWWWProfilePostsTabContentQuery"};</script>
<script type="application/json">{"result":{"data":{"xig_user_by_username":{"pk":"7","username":"demo","full_name":"Demo"}}}}</script>
</body></html>`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
	}))
	defer srv.Close()

	jar, err := cookies.ParseNetscape(strings.NewReader(".instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tsecret\n.instagram.com\tTRUE\t/\tTRUE\t0\tcsrftoken\tauth_csrf\n"), "test")
	if err != nil {
		t.Fatalf("ParseNetscape: %v", err)
	}
	cl := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: jar, MaxRetries: 0})
	if _, _, _, _, err := cl.FetchPublicProfilePage(context.Background(), "demo"); err != nil {
		t.Fatalf("FetchPublicProfilePage: %v", err)
	}
	if _, err := cl.FetchPublicPostsPage(context.Background(), "demo", "CUR"); err != nil {
		t.Fatalf("FetchPublicPostsPage: %v", err)
	}
	if sawAuthCookie {
		t.Fatal("authenticated sessionid cookie leaked into logged-out Polaris SSR/GraphQL request")
	}
}

func TestEmbedCaptionedFallbackAndParallelHydrationCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p/EMB1/embed/captioned/":
			_, _ = w.Write([]byte(`<html><body><script>window.__additionalDataLoaded('extra',{"shortcode_media":{"id":"2001","shortcode":"EMB1","__typename":"GraphImage","display_url":"https://cdn.example/emb1.jpg"}});</script></body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	it, err := cl.FetchPublicMediaDetail(context.Background(), "2001", "EMB1", "posts")
	if err != nil {
		t.Fatalf("expected embed fallback success, got %v", err)
	}
	if it.PostID != "2001" || len(it.Slides) != 1 || !strings.Contains(it.Slides[0].Primary.URL, "emb1.jpg") {
		t.Fatalf("unexpected embed item: %+v", it)
	}

	items := []MediaItem{
		{MediaID: "2001", Shortcode: "EMB1", NeedsDetail: true},
		{MediaID: "9999", Shortcode: "MISS", NeedsDetail: true},
	}
	failed := cl.hydrateMediaDetails(context.Background(), "posts", items, 1, 3, nil).failed
	if failed != 1 {
		t.Fatalf("expected failed=1, got %d", failed)
	}
	if items[0].NeedsDetail {
		t.Fatal("expected first item to be hydrated")
	}
	if !items[1].NeedsDetail {
		t.Fatal("expected second item to remain NeedsDetail on failure")
	}
}

func TestExtractQueryIDPairsNestedVariablesAndReversedOrder(t *testing.T) {
	html := `<script>
var a = {"queryID":"111222333","variables":{"data":{"count":12,"nested":{"x":1}},"username":"demo"},"queryName":"PolarisLoggedOutDesktopWWWProfilePostsTabContentQuery"};
var b = {"queryName":"PolarisLoggedOutDesktopWWWProfileReelsTabContentQuery","variables":{"filter":{"all":true}},"queryID":"444555666"};
var c = {"queryID":"777888999","name":"PolarisLoggedOutDesktopWWWPostRootContentQuery"};
</script>`

	cl := NewClient(ClientOptions{})
	cl.extractWebTokens(html)
	if cl.postsDocID != "111222333" {
		t.Fatalf("postsDocID = %q, want 111222333", cl.postsDocID)
	}
	if cl.reelsDocID != "444555666" {
		t.Fatalf("reelsDocID = %q, want 444555666", cl.reelsDocID)
	}
	if cl.postDetailDocID != "777888999" {
		t.Fatalf("postDetailDocID = %q, want 777888999", cl.postDetailDocID)
	}
}

func TestPublicReelsFallbackToGraphQLWhenSSROmitsClips(t *testing.T) {
	var gqlHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/demo/reels/":
			_, _ = w.Write([]byte(`<html><body><script>var x=["LSD",[],{"token":"lsd1"}]; var q={"queryID":"555666","variables":{"data":{"page_size":12}},"queryName":"PolarisLoggedOutDesktopWWWProfileReelsTabContentQuery"};</script></body></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/graphql":
			gqlHits++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"xig_user_by_username": map[string]any{
						"polaris_clips_connection": map[string]any{
							"edges": []any{
								map[string]any{"node": map[string]any{
									"pk": "3001", "code": "RL1", "media_type": 2,
									"video_versions": []any{map[string]any{"type": 101, "url": "https://cdn.example/rl1.mp4"}},
								}},
							},
							"page_info": map[string]any{"end_cursor": "", "has_next_page": false},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	doc, err := cl.FetchPublicReelsPage(context.Background(), "demo", "")
	if err != nil {
		t.Fatalf("FetchPublicReelsPage failed: %v", err)
	}
	items, _, _ := ParseFeedResponse(doc, "reels")
	if gqlHits != 1 || len(items) != 1 || items[0].PostID != "3001" {
		t.Fatalf("expected 1 reel via GraphQL fallback, gqlHits=%d items=%+v", gqlHits, items)
	}
}
