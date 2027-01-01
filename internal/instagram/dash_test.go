package instagram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const sampleMPD = `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
  <Period>
    <AdaptationSet mimeType="video/mp4" contentType="video">
      <Representation id="v1" width="720" height="1280" bandwidth="1500000">
        <BaseURL>https://cdn.example/v720.mp4?a=1&amp;b=2</BaseURL>
      </Representation>
      <Representation id="v2" width="1080" height="1920" bandwidth="4200000">
        <BaseURL>https://cdn.example/v1080.mp4?a=1&amp;b=2</BaseURL>
      </Representation>
    </AdaptationSet>
    <AdaptationSet mimeType="audio/mp4" contentType="audio">
      <Representation id="a1" codecs="mp4a.40.5" bandwidth="64000">
        <BaseURL>https://cdn.example/a64.m4a</BaseURL>
      </Representation>
      <Representation id="a2" codecs="mp4a.40.2" bandwidth="128000">
        <BaseURL>https://cdn.example/a128.m4a</BaseURL>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`

func TestParseAndSelectBestDASHStreams(t *testing.T) {
	v, a, ok := BestDASHStreams(sampleMPD)
	if !ok {
		t.Fatal("expected BestDASHStreams ok=true")
	}
	if v.Width != 1080 || v.Height != 1920 || !strings.Contains(v.URL, "v1080.mp4?a=1&b=2") {
		t.Fatalf("unexpected best video stream: %+v", v)
	}
	if a.Bandwidth != 128000 || !strings.Contains(a.URL, "a128.m4a") {
		t.Fatalf("unexpected best audio stream: %+v", a)
	}
}

func TestShouldPreferDASH(t *testing.T) {
	sl := Slide{
		IsVideo:      true,
		Primary:      MediaVariant{URL: "https://cdn.example/prog720.mp4", Width: 720, Height: 1280, IsVideo: true},
		DashManifest: sampleMPD,
	}
	// Pure-Go mp4mux handles DASH without FFmpeg.
	if v, a, ok := shouldPreferDASH(sl, ""); !ok || v.Height != 1920 || a.Bandwidth != 128000 {
		t.Fatalf("expected DASH 1080p preferred without ffmpeg, got ok=%v v=%+v a=%+v", ok, v, a)
	}
	if v, a, ok := shouldPreferDASH(sl, "ffmpeg"); !ok || v.Height != 1920 || a.Bandwidth != 128000 {
		t.Fatalf("expected DASH 1080p preferred over progressive 720p, got ok=%v v=%+v a=%+v", ok, v, a)
	}
	sl.Primary.Width = 1080
	sl.Primary.Height = 1920
	if _, _, ok := shouldPreferDASH(sl, ""); ok {
		t.Fatal("must keep progressive MP4 when resolution matches")
	}
}

func TestDownloadAndMuxDASHNeverSilentlyDropsAudio(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v.mp4":
			_, _ = w.Write([]byte("video-bytes"))
		case "/a.m4a":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := NewClient(ClientOptions{BaseURL: srv.URL, MaxRetries: 0})
	dest := filepath.Join(t.TempDir(), "out.mp4")
	_, err := cl.downloadAndMuxDASH(
		context.Background(),
		"",
		DASHStream{URL: srv.URL + "/v.mp4", IsVideo: true},
		DASHStream{URL: srv.URL + "/a.m4a", IsAudio: true},
		dest,
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "audio") {
		t.Fatalf("expected audio download error instead of silent video, got %v", err)
	}
}
