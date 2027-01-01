package instagram

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
	rverrors "github.com/Taki7980/reelvault/internal/errors"
	"github.com/Taki7980/reelvault/internal/store"
	"github.com/Taki7980/reelvault/internal/target"
)

type sliceSink struct {
	mu     sync.Mutex
	events []ProgressEvent
}

func (s *sliceSink) OnProgress(ev ProgressEvent) {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
}

func TestSyncProfileEndToEnd(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("LocalAppData", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	var srv *httptest.Server
	var clipHits int32
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-IG-App-ID") != "" && r.URL.Path != "/media/avatar.jpg" && !strings.HasPrefix(r.URL.Path, "/media/") {
			if r.Header.Get("X-IG-App-ID") != IGWebAppID {
				http.Error(w, "missing app id", http.StatusBadRequest)
				return
			}
		}
		switch {
		case r.URL.Path == "/api/v1/users/web_profile_info/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"user": map[string]any{
						"id":                 "555001",
						"username":           "vault_creator",
						"full_name":          "Vault Creator",
						"biography":          "Testing ReelVault Go",
						"is_private":         false,
						"is_verified":        true,
						"profile_pic_url_hd": srv.URL + "/media/avatar.jpg",
						"edge_followed_by":   map[string]any{"count": 1200},
						"edge_follow":        map[string]any{"count": 42},
						"edge_owner_to_timeline_media": map[string]any{
							"count":     2,
							"page_info": map[string]any{"has_next_page": false},
							"edges": []any{
								map[string]any{"node": map[string]any{
									"id":                 "1001",
									"shortcode":          "POST1",
									"__typename":         "GraphImage",
									"taken_at_timestamp": 1700000000,
									"display_url":        srv.URL + "/media/post1.jpg",
								}},
							},
						},
					},
				},
			})
		case r.URL.Path == "/api/v1/feed/user/555001/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"more_available": false,
				"items": []any{
					map[string]any{
						"pk":         "1002",
						"code":       "CARO2",
						"media_type": 8,
						"taken_at":   1700000100,
						"carousel_media": []any{
							map[string]any{"pk": "10021", "media_type": 1, "image_versions2": map[string]any{"candidates": []any{map[string]any{"url": srv.URL + "/media/c1.jpg", "width": 1080, "height": 1080}}}},
							map[string]any{"pk": "10022", "media_type": 2, "video_versions": []any{map[string]any{"url": srv.URL + "/media/c2.mp4", "width": 1080, "height": 1920}}, "image_versions2": map[string]any{"candidates": []any{map[string]any{"url": srv.URL + "/media/c2_thumb.jpg", "width": 1080, "height": 1920}}}},
						},
					},
				},
			})
		case r.URL.Path == "/api/v1/clips/user/":
			atomic.AddInt32(&clipHits, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{"media": map[string]any{
						"pk":              "2001",
						"code":            "REEL1",
						"media_type":      2,
						"taken_at":        1700000200,
						"video_versions":  []any{map[string]any{"url": srv.URL + "/media/reel1.mp4", "width": 1080, "height": 1920}},
						"image_versions2": map[string]any{"candidates": []any{map[string]any{"url": srv.URL + "/media/reel1_thumb.jpg", "width": 1080, "height": 1920}}},
					}},
				},
				"paging_info": map[string]any{"more_available": false},
			})
		case r.URL.Path == "/api/v1/feed/reels_media/":
			if r.URL.Query().Get("reel_ids") == "555001" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"reels_media": []any{map[string]any{
						"id": "555001",
						"items": []any{map[string]any{
							"pk": "3001", "media_type": 1, "taken_at": 1700000300,
							"image_versions2": map[string]any{"candidates": []any{map[string]any{"url": srv.URL + "/media/story1.jpg", "width": 1080, "height": 1920}}},
						}},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"reels_media": []any{map[string]any{
					"id": "highlight:99",
					"items": []any{map[string]any{
						"pk": "4001", "media_type": 1, "taken_at": 1700000400,
						"image_versions2": map[string]any{"candidates": []any{map[string]any{"url": srv.URL + "/media/hl1.jpg", "width": 1080, "height": 1920}}},
					}},
				}},
			})
		case r.URL.Path == "/api/v1/highlights/555001/highlights_tray/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tray": []any{map[string]any{
					"id":          "highlight:99",
					"title":       "Trips",
					"media_count": 1,
					"cover_media": map[string]any{"cropped_image_version": map[string]any{"url": srv.URL + "/media/hl_cover.jpg"}},
				}},
			})
		case strings.HasPrefix(r.URL.Path, "/media/"):
			payload := []byte("FAKE_MEDIA_BYTES_" + r.URL.Path)
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	jar := &cookies.Jar{
		SourceKind: cookies.SourceFile,
		Cookies: []cookies.Cookie{
			{Domain: ".instagram.com", Name: "sessionid", Value: "secret-test-val", Expires: time.Now().Add(time.Hour).Unix()},
			{Domain: ".instagram.com", Name: "csrftoken", Value: "csrf-val"},
			{Domain: ".instagram.com", Name: "ds_user_id", Value: "999999"},
		},
	}

	client := NewClient(ClientOptions{
		BaseURL:      srv.URL,
		Cookies:      jar,
		MaxRetries:   1,
		RetryWait:    10 * time.Millisecond,
		DelaySeconds: 0,
	})

	tgt, err := target.ParseTarget("@vault_creator")
	if err != nil {
		t.Fatalf("parse target: %v", err)
	}
	outDir := t.TempDir()
	sink := &sliceSink{}
	res, err := client.SyncTarget(context.Background(), tgt, SyncOptions{
		OutputDir:     outDir,
		Sections:      []string{"profile", "posts", "reels", "stories", "highlights"},
		WriteManifest: true,
		MaxWorkers:    3,
	}, sink)
	if err != nil {
		t.Fatalf("SyncTarget failed: %v", err)
	}
	if !res.Complete {
		t.Fatalf("expected complete run, got errors=%v reason=%s", res.SectionErrors, res.StoppedReason)
	}
	if atomic.LoadInt32(&clipHits) == 0 {
		t.Fatal("expected clips endpoint to be called")
	}
	if res.Downloaded < 7 {
		t.Fatalf("expected at least 7 downloaded files, got %d", res.Downloaded)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) != 2 || res.ZipPath != "" {
		t.Fatalf("expected only folder and requested manifest: %v %v", entries, err)
	}
	paths, err := store.IndexPaths(outDir)
	if err != nil || len(paths) != 1 || paths[0] != res.DBPath {
		t.Fatalf("missing search index: %v %v", paths, err)
	}
	if _, err := os.Stat(res.ManifestPath); err != nil {
		t.Fatalf("manifest file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.ArchiveDir, "INDEX.md")); err != nil {
		t.Fatalf("INDEX.md missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.ArchiveDir, "00_profile", "profile_info.txt")); err != nil {
		t.Fatalf("profile_info.txt missing: %v", err)
	}
	zipRoot := t.TempDir()
	res, err = client.SyncTarget(t.Context(), tgt, SyncOptions{OutputDir: zipRoot, ZipOnly: true, Sections: []string{"posts", "reels"}}, nil)
	entries, readErr := os.ReadDir(zipRoot)
	if err != nil || readErr != nil || !res.Complete || len(entries) != 1 || res.ArchiveDir != "" || res.GalleryPath != "" || res.DBPath != "" {
		t.Fatalf("ZIP only: %v %v %v %v", err, readErr, res.SectionErrors, entries)
	}
	z, err := zip.OpenReader(res.ZipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var slides, reels int
	for _, f := range z.File {
		if strings.Contains(f.Name, "sqlite") || strings.Contains(f.Name, ".state.json") {
			t.Fatal(f.Name)
		}
		if strings.Contains(f.Name, "1002") && (strings.HasSuffix(f.Name, "01.jpg") || strings.HasSuffix(f.Name, "02.mp4")) {
			slides++
		}
		if strings.Contains(f.Name, "02_reels") && strings.HasSuffix(f.Name, ".mp4") {
			reels++
		}
	}
	if slides != 2 || reels != 1 {
		for _, f := range z.File {
			t.Log(f.Name)
		}
		t.Fatalf("slides=%d reels=%d", slides, reels)
	}
	if len(sink.events) == 0 {
		t.Fatal("expected progress events emitted")
	}
}

func TestDownloadFileHTTPRangeResume(t *testing.T) {
	fullPayload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	var sawRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		sawRange = rng
		if strings.HasPrefix(rng, "bytes=") {
			startStr := strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-")
			start, _ := strconv.Atoi(startStr)
			part := fullPayload[start:]
			w.Header().Set("Content-Length", strconv.Itoa(len(part)))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(fullPayload)-1, len(fullPayload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(part)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(fullPayload)))
		_, _ = w.Write(fullPayload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(dest+".part", fullPayload[:10], 0o644); err != nil {
		t.Fatalf("seed part: %v", err)
	}

	c := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 1, RetryWait: 5 * time.Millisecond})
	dr, err := c.DownloadFile(context.Background(), srv.URL+"/video.mp4", dest, nil)
	if err != nil {
		t.Fatalf("DownloadFile failed: %v", err)
	}
	if !dr.Resumed || sawRange != "bytes=10-" {
		t.Fatalf("expected Range resume from byte 10, resumed=%v sawRange=%q", dr.Resumed, sawRange)
	}
	got, _ := os.ReadFile(dest)
	if string(got) != string(fullPayload) {
		t.Fatalf("content mismatch: got %q want %q", got, fullPayload)
	}
	if dr.SHA256 == "" {
		t.Fatal("expected SHA-256 hash populated")
	}
}

func TestRestrictionAndRateLimitHandling(t *testing.T) {
	var hits429 int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/challenge":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "fail", "message": "challenge_required"})
		case "/login":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"require_login": true})
		case "/retry429":
			if atomic.AddInt32(&hits429, 1) < 2 {
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Please wait a few minutes"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 2, RetryWait: 5 * time.Millisecond})

	if _, err := c.GetJSON(context.Background(), "/challenge"); rverrors.CategoryOf(err) != rverrors.CatBlocked {
		t.Fatalf("expected CatBlocked, got %v", err)
	}
	if _, err := c.GetJSON(context.Background(), "/login"); rverrors.CategoryOf(err) != rverrors.CatAuthRequired {
		t.Fatalf("expected CatAuthRequired, got %v", err)
	}
	doc, err := c.GetJSON(context.Background(), "/retry429")
	if err != nil || doc["ok"] != true || atomic.LoadInt32(&hits429) != 2 {
		t.Fatalf("expected 429 retry to succeed on attempt 2: err=%v hits=%d", err, hits429)
	}
}

func TestLarge64BitPKPreserved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"pk":3456789012345678901,"code":"BIGPK","media_type":1,"image_versions2":{"candidates":[{"url":"https://cdn.example.com/a.jpg","width":1080,"height":1080}]}}]}`))
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	doc, err := c.GetJSON(context.Background(), "/big")
	if err != nil {
		t.Fatalf("GetJSON failed: %v", err)
	}
	items, _, _ := ParseFeedResponse(doc, "posts")
	if len(items) != 1 || items[0].PostID != "3456789012345678901" {
		t.Fatalf("64-bit pk corrupted: got %+v", items)
	}
}

func TestFailedDownloadMarksIncompleteAndSkipsZip(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/users/web_profile_info/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"user": map[string]any{
					"id": "111", "username": "fail_user",
					"edge_owner_to_timeline_media": map[string]any{
						"count":     1,
						"page_info": map[string]any{"has_next_page": false},
						"edges": []any{map[string]any{"node": map[string]any{
							"id": "9001", "shortcode": "FAIL1", "__typename": "GraphImage",
							"taken_at_timestamp": 1700000000, "display_url": srv.URL + "/media/gone.jpg",
						}}},
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	tgt, _ := target.ParseTarget("@fail_user")
	res, err := c.SyncTarget(context.Background(), tgt, SyncOptions{
		OutputDir: t.TempDir(), ZipOnly: true,
		Sections: []string{"posts"},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected fatal err: %v", err)
	}
	if res.Complete || res.Failed != 1 || res.ZipPath != "" {
		t.Fatalf("expected incomplete result with 1 failure and no ZIP, got complete=%v failed=%d zip=%q", res.Complete, res.Failed, res.ZipPath)
	}
}

func TestPagedReelsContinuePastDuplicatePages(t *testing.T) {
	calls := 0
	items, err := new(Client).collectPagedSection(t.Context(), "reels", nil, "", SyncOptions{}, nil, nil, func(cursor string) (map[string]any, error) {
		if calls > 0 && cursor != strconv.Itoa(calls) {
			t.Fatalf("cursor %q", cursor)
		}
		calls++
		id := "1"
		if calls == 5 {
			id = "2"
		}
		return map[string]any{"data": map[string]any{
			"items":       []any{map[string]any{"media": map[string]any{"pk": id, "video_url": "https://example.org/file.mp4"}}, map[string]any{"is_repost": true, "media": map[string]any{"pk": "3", "display_url": "x.jpg"}}},
			"paging_info": map[string]any{"next_max_id": strconv.Itoa(calls), "more_available": calls < 5},
		}}, nil
	}, nil)
	if err != nil || calls != 5 || len(items) != 2 || items[1].PostID != "2" {
		t.Fatalf("calls=%d items=%d err=%v", calls, len(items), err)
	}
}

func TestUnresolvedCarouselNeedsDetail(t *testing.T) {
	it, ok := ParseMediaNode(map[string]any{"pk": "1", "media_type": 8, "carousel_media": []any{
		map[string]any{"pk": "2", "display_url": "photo.jpg"},
		map[string]any{"pk": "3", "media_type": 2, "display_url": "preview.jpg"},
	}}, "posts")
	if !ok || !it.NeedsDetail || len(it.Slides) != 1 {
		t.Fatalf("incomplete carousel accepted: %+v", it)
	}
}

func TestZipFailurePreservesFiles(t *testing.T) {
	root := t.TempDir()
	opts := SyncOptions{ZipOnly: true, OutputDir: root}
	dir, err := opts.archiveFolder("demo")
	if err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(media, []byte("photo"), 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "demo.zip")
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	res := SyncResult{Complete: true, ArchiveDir: dir, SectionErrors: map[string]string{}}
	res.finishZip(t.Context(), dest, nil)
	if res.Complete || res.SectionErrors["zip"] == "" || res.ZipPath != "" {
		t.Fatalf("ZIP failure lost: %+v", res)
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownFeedIsIncomplete(t *testing.T) {
	_, err := new(Client).collectPagedSection(t.Context(), "reels", nil, "", SyncOptions{}, nil, nil, func(string) (map[string]any, error) {
		return map[string]any{"data": nil}, nil
	}, nil)
	if err == nil {
		t.Fatal("unrecognized page treated as a completed scan")
	}
}

func TestHydrationFailureKeepsDownloadablePhotoAndSkipsVideoStub(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stub_user/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body>
<script type="application/json">{"result":{"data":{"xig_user_by_username":{"pk":"77","username":"stub_user","all_media_count":2,"polaris_ordered_timeline_connection":{"edges":[
{"node":{"pk":"5001","code":"IMG1","media_type":1,"display_uri":"` + srv.URL + `/media/img1.jpg"}},
{"node":{"pk":"5002","code":"VID1","media_type":2,"display_uri":"` + srv.URL + `/media/vid1_thumb.jpg"}}
],"page_info":{"end_cursor":"","has_next_page":false}}}}}}</script></body></html>`))
		case "/media/img1.jpg":
			_, _ = w.Write([]byte("PHOTO_BYTES"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	tgt, _ := target.ParseTarget("@stub_user")
	res, err := cl.SyncTarget(context.Background(), tgt, SyncOptions{
		OutputDir: t.TempDir(),
		Sections:  []string{"posts"},
		NoResume:  true,
		NoGallery: true,
	}, nil)
	if err != nil {
		t.Fatalf("SyncTarget error: %v", err)
	}
	if res.Downloaded != 1 {
		t.Fatalf("expected photo stub to still download (Downloaded=1), got %d (errors=%v)", res.Downloaded, res.SectionErrors)
	}
	if res.Complete {
		t.Fatal("expected incomplete result when hydration failed for stubs")
	}
	if res.SectionErrors["posts"] == "" {
		t.Fatal("expected partial hydration warning in SectionErrors[posts]")
	}
}

func TestAuthGraphQLFallbackSticksAcrossPages(t *testing.T) {
	var restHits, gqlHits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/feed/user/42/":
			atomic.AddInt32(&restHits, 1)
			http.Error(w, "temporary rest error", http.StatusInternalServerError)
		case "/api/graphql":
			hit := atomic.AddInt32(&gqlHits, 1)
			_ = r.ParseForm()
			vars := r.FormValue("variables")
			if hit == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"xdt_api__v1__feed__user_timeline_graphql_connection": map[string]any{
							"edges": []any{
								map[string]any{"node": map[string]any{
									"pk": "6001", "code": "P1", "media_type": 1,
									"image_versions2": map[string]any{"candidates": []any{map[string]any{"url": "https://cdn.example/1.jpg", "width": 1080, "height": 1080}}},
								}},
							},
							"page_info": map[string]any{"end_cursor": "GQL_CUR_2", "has_next_page": true},
						},
					},
				})
				return
			}
			if !strings.Contains(vars, "GQL_CUR_2") {
				t.Errorf("expected GraphQL cursor GQL_CUR_2 on page 2, got vars=%s", vars)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"xdt_api__v1__feed__user_timeline_graphql_connection": map[string]any{
						"edges": []any{
							map[string]any{"node": map[string]any{
								"pk": "6002", "code": "P2", "media_type": 1,
								"image_versions2": map[string]any{"candidates": []any{map[string]any{"url": "https://cdn.example/2.jpg", "width": 1080, "height": 1080}}},
							}},
						},
						"page_info": map[string]any{"end_cursor": "", "has_next_page": false},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	jar, err := cookies.ParseNetscape(strings.NewReader(".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\ts\n.instagram.com\tTRUE\t/\tTRUE\t2147483647\tcsrftoken\tc\n"), "test")
	if err != nil {
		t.Fatal(err)
	}
	cl := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: jar, MaxRetries: 0})
	cl.authDocIDs = map[string]string{authQueryPosts: "999999999999"}
	cl.authLSD = "lsd_tok"

	items, err := cl.collectPosts(context.Background(), 42, "demo", false, nil, "", true, SyncOptions{}, nil, nil, nil)
	if err != nil {
		t.Fatalf("collectPosts failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 posts across sticky GraphQL fallback, got %d", len(items))
	}
	if items[0].PostID != "6001" || items[1].PostID != "6002" {
		t.Fatalf("wrong posts: %s, %s", items[0].PostID, items[1].PostID)
	}
}

func TestSyncSingleReelUsesReelDetailPath(t *testing.T) {
	var hitReelPage int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reel/TRIAL1/":
			atomic.AddInt32(&hitReelPage, 1)
			payload := fmt.Sprintf(
				`<html><body><script type="application/json">{"result":{"data":{"xdt_api__v1__media__shortcode__web_info":{"items":[{"pk":"9001","code":"TRIAL1","media_type":2,"product_type":"clips","is_trial":true,"user":{"pk":"77","username":"creator"},"video_versions":[{"url":"%s/media/trial.mp4","width":1080,"height":1920}]}]}}}}</script></body></html>`,
				srv.URL,
			)
			_, _ = w.Write([]byte(payload))
		case "/media/trial.mp4":
			_, _ = w.Write([]byte("mp4-trial-data"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tgt, err := target.ParseTarget("https://www.instagram.com/reel/TRIAL1/")
	if err != nil {
		t.Fatalf("ParseTarget: %v", err)
	}
	cl := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	res, err := cl.SyncTarget(context.Background(), tgt, SyncOptions{
		OutputDir:  t.TempDir(),
		MaxWorkers: 1,
		NoGallery:  true,
		NoMetadata: true,
	}, nil)
	if err != nil {
		t.Fatalf("SyncTarget: %v", err)
	}
	if atomic.LoadInt32(&hitReelPage) != 1 {
		t.Fatalf("expected /reel/TRIAL1/ to be fetched once, got %d", hitReelPage)
	}
	if !res.Complete || res.Downloaded != 1 {
		t.Fatalf("expected complete single-reel download, got complete=%v downloaded=%d errors=%v", res.Complete, res.Downloaded, res.SectionErrors)
	}
}

func TestParseRepostsPageAndTrialMetadata(t *testing.T) {
	doc := map[string]any{
		"data": map[string]any{
			"fetch__XDTUserDict": map[string]any{
				"user_reposts_timeline": map[string]any{
					"repost_next_max_id":    "cur2",
					"repost_more_available": true,
					"items": []any{
						map[string]any{
							"node": map[string]any{
								"media": map[string]any{
									"pk":               "777",
									"code":             "REP1",
									"is_repost":        true,
									"media_type":       2,
									"user":             map[string]any{"username": "orig_author"},
									"trial_clips_info": map[string]any{"enabled": true},
									"video_versions":   []any{map[string]any{"url": "https://cdn.example/r.mp4", "width": 1080, "height": 1920}},
								},
							},
						},
					},
				},
			},
		},
	}
	items, next, more, valid := parseFeedPage(doc, "reposts")
	if !valid || !more || next != "cur2" || len(items) != 1 {
		t.Fatalf("unexpected reposts page: valid=%v more=%v next=%q len=%d", valid, more, next, len(items))
	}
	if !items[0].IsTrial || items[0].OwnerUser != "orig_author" {
		t.Fatalf("expected trial flag and owner, got %+v", items[0])
	}
}

func TestResolveShareURLAndRetryRefresh(t *testing.T) {
	var expiredHits, freshHits int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/share/reel/XYZ/":
			http.Redirect(w, r, "/reel/TRIAL2/", http.StatusFound)
		case "/reel/TRIAL2/":
			urlPath := "/media/old.mp4"
			if atomic.LoadInt32(&expiredHits) > 0 {
				urlPath = "/media/fresh.mp4"
			}
			payload := fmt.Sprintf(
				`<html><body><script type="application/json">{"result":{"data":{"xdt_api__v1__media__shortcode__web_info":{"items":[{"pk":"9002","code":"TRIAL2","media_type":2,"product_type":"clips","is_trial":true,"user":{"pk":"77","username":"creator"},"video_versions":[{"url":"%s%s","width":1080,"height":1920}]}]}}}}</script></body></html>`,
				srv.URL, urlPath,
			)
			_, _ = w.Write([]byte(payload))
		case "/media/old.mp4":
			atomic.AddInt32(&expiredHits, 1)
			http.Error(w, "expired", http.StatusGone)
		case "/media/fresh.mp4":
			atomic.AddInt32(&freshHits, 1)
			_, _ = w.Write([]byte("fresh-mp4-data"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tgt, err := target.ParseTarget("https://www.instagram.com/share/reel/XYZ/")
	if err != nil {
		t.Fatalf("ParseTarget: %v", err)
	}
	sink := &sliceSink{}
	cl := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	res, err := cl.SyncTarget(context.Background(), tgt, SyncOptions{
		OutputDir:  t.TempDir(),
		MaxWorkers: 1,
		MaxRetries: 1,
		RetryWait:  10 * time.Millisecond,
		Layout:     "clean",
		NoGallery:  true,
		NoMetadata: true,
	}, sink)
	if err != nil {
		t.Fatalf("SyncTarget: %v", err)
	}
	if !res.Complete || res.Downloaded != 1 || res.Failed != 0 {
		t.Fatalf("expected retry refresh success, got %+v", res)
	}
	if atomic.LoadInt32(&expiredHits) != 1 || atomic.LoadInt32(&freshHits) != 1 {
		t.Fatalf("expected old=1 fresh=1, got old=%d fresh=%d", expiredHits, freshHits)
	}
	sawWaiting := false
	sink.mu.Lock()
	for _, ev := range sink.events {
		if ev.Phase == PhaseWaiting && ev.Pending == 1 && !ev.WaitUntil.IsZero() {
			sawWaiting = true
		}
	}
	sink.mu.Unlock()
	if !sawWaiting {
		t.Fatal("expected PhaseWaiting progress event with WaitUntil and Pending=1")
	}
}

func TestFetchAuthProfileFallbackOn404AndGraphQLParsers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/users/web_profile_info/":
			http.Error(w, "<html><title>Page Not Found</title></html>", http.StatusNotFound)
		case "/demo/":
			_, _ = w.Write([]byte(`<html><head></head><body><script>{"DTSGInitialData",[],{"token":"dtsg123"}},{"LSD",[],{"token":"lsd123"}},"profile_id":"42"</script></body></html>`))
		case "/api/graphql":
			_ = r.ParseForm()
			if r.FormValue("fb_api_req_friendly_name") != authQueryProfile {
				t.Errorf("unexpected query name %q", r.FormValue("fb_api_req_friendly_name"))
			}
			if !strings.Contains(r.FormValue("variables"), `"__relay_internal__pv__PolarisLegalReportEnabledrelayprovider":false`) {
				t.Errorf("expected injected provided variable, got %s", r.FormValue("variables"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"user": map[string]any{
						"pk":                "42",
						"username":          "demo",
						"full_name":         "Demo User",
						"follower_count":    100,
						"following_count":   10,
						"media_count":       5,
						"total_clips_count": 2,
						"is_private":        false,
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	jar, err := cookies.ParseNetscape(strings.NewReader(".instagram.com\tTRUE\t/\tTRUE\t2147483647\tsessionid\ts\n.instagram.com\tTRUE\t/\tTRUE\t2147483647\tcsrftoken\tc\n"), "test")
	if err != nil {
		t.Fatal(err)
	}
	cl := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: jar, MaxRetries: 0})
	cl.authDocIDs = map[string]string{authQueryProfile: "29442174885450179"}
	cl.authProvidedVars = map[string][]string{
		authQueryProfile: {"__relay_internal__pv__PolarisLegalReportEnabledrelayprovider"},
	}

	prof, _, _, _, usedPublic, err := cl.fetchProfileAuto(context.Background(), "demo")
	if err != nil {
		t.Fatalf("fetchProfileAuto failed: %v", err)
	}
	if usedPublic || prof == nil || prof.ID != 42 || prof.Username != "demo" || prof.MediaCount != 5 || prof.ClipsCount != 2 {
		t.Fatalf("unexpected profile result: usedPublic=%v prof=%+v", usedPublic, prof)
	}

	// Verify GraphQL highlights tray parser
	hl := ParseHighlightsTray(map[string]any{
		"data": map[string]any{
			"highlights": map[string]any{
				"edges": []any{
					map[string]any{"node": map[string]any{"id": "highlight:1", "title": "Trips", "cover_media": map[string]any{"cropped_image_version": map[string]any{"url": "https://cdn.example/c.jpg"}}}},
				},
			},
		},
	})
	if len(hl) != 1 || hl[0].ID != "highlight:1" || hl[0].Title != "Trips" {
		t.Fatalf("unexpected parsed highlights tray: %+v", hl)
	}

	// Verify repost_grid_items and tagged GraphQL connection parsing
	repItems, next, more, valid := parseFeedPage(map[string]any{
		"data": map[string]any{
			"fetch__XDTUserDict": map[string]any{
				"user_reposts_timeline": map[string]any{
					"repost_next_max_id":    "rcur2",
					"repost_more_available": true,
					"repost_grid_items": []any{
						map[string]any{"media": map[string]any{"pk": "88", "code": "RG1", "media_type": 2, "video_versions": []any{map[string]any{"url": "https://cdn.example/rg.mp4", "width": 1080, "height": 1920}}}},
					},
				},
			},
		},
	}, "reposts")
	if !valid || !more || next != "rcur2" || len(repItems) != 1 || repItems[0].PostID != "88" {
		t.Fatalf("unexpected repost_grid_items parse: valid=%v more=%v next=%q items=%+v", valid, more, next, repItems)
	}

	tagItems, tNext, tMore, tValid := parseFeedPage(map[string]any{
		"data": map[string]any{
			"xdt_api__v1__usertags__user_id__feed_connection": map[string]any{
				"edges": []any{
					map[string]any{"node": map[string]any{"pk": "99", "code": "TG1", "media_type": 1, "image_versions2": map[string]any{"candidates": []any{map[string]any{"url": "https://cdn.example/t.jpg", "width": 1080, "height": 1080}}}}},
				},
				"page_info": map[string]any{"end_cursor": "tcur2", "has_next_page": true},
			},
		},
	}, "tagged")
	if !tValid || !tMore || tNext != "tcur2" || len(tagItems) != 1 || tagItems[0].PostID != "99" {
		t.Fatalf("unexpected tagged GraphQL parse: valid=%v more=%v next=%q items=%+v", tValid, tMore, tNext, tagItems)
	}

	reelItems, rNext, rMore, rValid := parseFeedPage(map[string]any{
		"data": map[string]any{
			"fetch__XDTUserDict": map[string]any{
				"clips_connection": map[string]any{
					"edges": []any{
						map[string]any{"node": map[string]any{"media": map[string]any{"pk": "101", "code": "RL1", "media_type": 2, "product_type": "clips", "video_versions": []any{map[string]any{"url": "https://cdn.example/rl.mp4", "width": 1080, "height": 1920}}}}},
					},
					"page_info": map[string]any{"end_cursor": "rcur3", "has_next_page": true},
				},
			},
		},
	}, "reels")
	if !rValid || !rMore || rNext != "rcur3" || len(reelItems) != 1 || reelItems[0].PostID != "101" {
		t.Fatalf("unexpected clips_connection parse: valid=%v more=%v next=%q items=%+v", rValid, rMore, rNext, reelItems)
	}
}
