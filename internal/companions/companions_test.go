package companions

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
)

// TestMain lets the test binary stand in for yt-dlp: it records the cookies file it was given.
func TestMain(m *testing.M) {
	if report := os.Getenv("FAKE_YTDLP_REPORT"); report != "" {
		at := slices.Index(os.Args, "--cookies")
		data, err := os.ReadFile(os.Args[at+1])
		if err == nil {
			err = os.WriteFile(report, append([]byte(os.Args[at+1]+"\n"), data...), 0o600)
		}
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestYTDLPGetsATemporaryReadableLogin(t *testing.T) {
	dir := t.TempDir()
	saved, report := filepath.Join(dir, "login.dat"), filepath.Join(dir, "report")
	err := cookies.SaveLogin(saved, &cookies.Jar{Cookies: []cookies.Cookie{{
		Domain: ".instagram.com", Path: "/", Name: "sessionid", Value: "test", Expires: time.Now().Add(time.Hour).Unix(),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_YTDLP_REPORT", report)
	if _, _, err := FallbackYTDLP(context.Background(), os.Args[0], "https://www.instagram.com/p/abc/", saved, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	given, text, _ := strings.Cut(string(got), "\n")
	if !strings.Contains(text, "sessionid\ttest") {
		t.Fatal("yt-dlp could not read the login")
	}
	if _, err := os.Stat(given); !os.IsNotExist(err) {
		t.Fatalf("the readable copy was left behind: %v", err)
	}
}

func TestDetectAndEmptyPathErrors(t *testing.T) {
	_ = Detect()
	ctx := context.Background()
	if err := ExtractAudio(ctx, "", "in.mp4", "out.m4a"); err == nil {
		t.Fatal("expected error when ffmpeg path is empty")
	}
	if err := EmbedMetadata(ctx, "", "in.jpg", MetadataFields{Caption: "hi"}); err == nil {
		t.Fatal("expected error when exiftool path is empty")
	}
	if _, err := Transcribe(ctx, "", "in.mp4", t.TempDir()); err == nil {
		t.Fatal("expected error when whisper path is empty")
	}
	if _, _, err := FallbackYTDLP(ctx, "", "https://www.instagram.com/p/abc/", "", t.TempDir()); err == nil {
		t.Fatal("expected error when yt-dlp path is empty")
	}
}
