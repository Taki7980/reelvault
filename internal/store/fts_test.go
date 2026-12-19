package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFTSIndexSearchAndRebuild(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "vault.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	err = st.IndexDocs(ctx, []SearchDoc{
		{
			Entry:      "p1",
			Username:   "heymemo_",
			Section:    "01_posts",
			Shortcode:  "SC1",
			Location:   "Kyoto",
			TakenAt:    "2026-01-01",
			Caption:    "Morning ramen and golden temples #travel",
			Transcript: "welcome to kyoto",
			RelPath:    "01_posts/metadata/p1.json",
		},
	})
	if err != nil {
		t.Fatalf("IndexDocs failed: %v", err)
	}
	hits, err := st.Search(ctx, "ramen", 10)
	if err != nil || len(hits) != 1 || hits[0].Shortcode != "SC1" {
		t.Fatalf("Search(ramen) got hits=%+v err=%v", hits, err)
	}
	// Special FTS characters should gracefully fall back to quoted literal query.
	if _, err := st.Search(ctx, `"unclosed (query`, 10); err != nil {
		t.Fatalf("Search fallback should not error on syntax chars: %v", err)
	}

	archDir := filepath.Join(dir, "arch")
	metaDir := filepath.Join(archDir, "01_posts", "metadata")
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "item1.json"), []byte(`{"code":"XYZ9","caption":{"text":"Alpine sunrise hike"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "item1.txt"), []byte("whisper transcript mountains"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := st.RebuildFTSFromArchive(ctx, archDir, "alice")
	if err != nil || n != 1 {
		t.Fatalf("RebuildFTSFromArchive got n=%d err=%v", n, err)
	}
	hits, err = st.Search(ctx, "mountains", 10)
	if err != nil || len(hits) != 1 || hits[0].Username != "alice" {
		t.Fatalf("Search(mountains) got hits=%+v err=%v", hits, err)
	}
}
