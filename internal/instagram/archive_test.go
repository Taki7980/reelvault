package instagram

import (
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
							"page_info": map[string]any{"has_next_page": true, "end_cursor": "CUR1"},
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
						"pk":             "2001",
						"code":           "REEL1",
						"media_type":     2,
						"taken_at":       1700000200,
						"video_versions": []any{map[string]any{"url": srv.URL + "/media/reel1.mp4", "width": 1080, "height": 1920}},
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
	if res.ZipPath == "" {
		t.Fatal("expected ZIP archive to be created")
	}
	if _, err := os.Stat(res.ZipPath); err != nil {
		t.Fatalf("zip file missing: %v", err)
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
		OutputDir: t.TempDir(),
		Sections:  []string{"posts"},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected fatal err: %v", err)
	}
	if res.Complete || res.Failed != 1 || res.ZipPath != "" {
		t.Fatalf("expected incomplete result with 1 failure and no ZIP, got complete=%v failed=%d zip=%q", res.Complete, res.Failed, res.ZipPath)
	}
}
