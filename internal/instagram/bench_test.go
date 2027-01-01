package instagram

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func buildBenchItems(serverURL string, postCount, slidesPerCarousel int) []MediaItem {
	items := make([]MediaItem, 0, postCount)
	baseTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for p := 0; p < postCount; p++ {
		postID := fmt.Sprintf("90000000000%02d", p)
		slides := make([]Slide, 0, slidesPerCarousel)
		for s := 1; s <= slidesPerCarousel; s++ {
			mid := fmt.Sprintf("91000000000%02d%02d", p, s)
			slides = append(slides, Slide{
				Index:   s,
				MediaID: mid,
				Primary: MediaVariant{
					URL: fmt.Sprintf("%s/media/%s.jpg", serverURL, mid),
					Ext: ".jpg",
				},
			})
		}
		items = append(items, MediaItem{
			PostID:    postID,
			MediaID:   slides[0].MediaID,
			Shortcode: fmt.Sprintf("BENCH%03d", p),
			TakenAt:   baseTime.Add(-time.Duration(p) * time.Minute),
			Slides:    slides,
			Raw: map[string]any{
				"id":      postID,
				"caption": map[string]any{"text": "benchmark caption payload for metadata serialization testing"},
				"user":    map[string]any{"username": "bench_creator", "full_name": "Bench Creator"},
			},
		})
	}
	return items
}

func BenchmarkDownloadCarousels_LatencyBound(b *testing.B) {
	payload := bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0xE0}, 16*1024) // 64 KiB JPEG-like payload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond) // realistic per-object CDN TTFB
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	client := NewClient(ClientOptions{BaseURL: srv.URL, DelaySeconds: 0, MaxRetries: 1})
	// 2 carousels x 8 slides = 16 slides.
	// Without slide fan-out: at most 2 workers active (8 sequential waves * 15ms = ~120ms+).
	// With slide fan-out: all 8 workers active (2 waves * 15ms = ~30ms).
	items := buildBenchItems(srv.URL, 2, 8)
	opts := SyncOptions{
		MaxWorkers:   8,
		NoThumbnails: true,
		NoMetadata:   true,
	}

	noopEmit := func(ProgressPhase, string, int, string, int64, int64, float64, string) {}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dir := b.TempDir()
		var done, dl, sk, fl, tb int64
		_, _, err := client.downloadSectionItems(context.Background(), "posts", oneBatch(items), dir, nil, nil, opts, nil, nil, 1, &done, &dl, &sk, &fl, &tb, noopEmit, nil)
		if err != nil {
			b.Fatal(err)
		}
		if atomic.LoadInt64(&dl) != 16 {
			b.Fatalf("downloaded=%d, want 16", dl)
		}
	}
}

func BenchmarkDownloadIncrementalSkipWithMetadata(b *testing.B) {
	payload := bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0xE0}, 4*1024) // 16 KiB
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	client := NewClient(ClientOptions{BaseURL: srv.URL, DelaySeconds: 0, MaxRetries: 1})
	items := buildBenchItems(srv.URL, 40, 1)
	dir := b.TempDir()
	opts := SyncOptions{
		MaxWorkers:   4,
		NoThumbnails: true,
		NoMetadata:   false,
	}

	// Warm up archive on disk once.
	noopEmit := func(ProgressPhase, string, int, string, int64, int64, float64, string) {}
	var done, dl, sk, fl, tb int64
	if _, _, err := client.downloadSectionItems(context.Background(), "posts", oneBatch(items), dir, nil, nil, opts, nil, nil, 1, &done, &dl, &sk, &fl, &tb, noopEmit, nil); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var d2, dl2, sk2, fl2, tb2 int64
		if _, _, err := client.downloadSectionItems(context.Background(), "posts", oneBatch(items), dir, nil, nil, opts, nil, nil, 1, &d2, &dl2, &sk2, &fl2, &tb2, noopEmit, nil); err != nil {
			b.Fatal(err)
		}
		if sk2 != 40 {
			b.Fatalf("skipped=%d, want 40", sk2)
		}
	}
}
