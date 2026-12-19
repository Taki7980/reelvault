package companions

import (
	"context"
	"testing"
)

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
