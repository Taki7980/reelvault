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

	// Fast-path: catalog.json indexing in clean layout.
	cleanDir := filepath.Join(dir, "clean_arch")
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	catalogPayload := `{"schema_version":1,"profile":{"username":"creator"},"items":[{"section":"reels","post_id":"9001","shortcode":"REEL9","taken_at":"2026-06-01T10:00:00Z","caption":"Tokyo neon street photography","location":"Shibuya","files":["reels/2026-06-01_10-00-00_9001.mp4"]}]}`
	if err := os.WriteFile(filepath.Join(cleanDir, "catalog.json"), []byte(catalogPayload), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err = st.RebuildFTSFromArchive(ctx, cleanDir, "fallback")
	if err != nil || n != 1 {
		t.Fatalf("RebuildFTSFromArchive(catalog) got n=%d err=%v", n, err)
	}
	hits, err = st.Search(ctx, "Shibuya", 10)
	if err != nil || len(hits) != 1 || hits[0].Username != "creator" || hits[0].Section != "reels" {
		t.Fatalf("Search(Shibuya) got hits=%+v err=%v", hits, err)
	}

	// Clean layout .meta/metadata/reposts fallback (no catalog.json) and root flat file.
	repostDir := filepath.Join(dir, "clean_reposts")
	repostMeta := filepath.Join(repostDir, ".meta", "metadata", "reposts")
	if err := os.MkdirAll(repostMeta, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repostMeta, "2026-07-01_12-00-00_777.json"), []byte(`{"code":"REP7","caption":{"text":"Reposted architecture shot"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repostDir, ".meta", "internal.json"), []byte(`{"caption":{"text":"shouldbeignored"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repostDir, "2026-07-02_12-00-00_888.json"), []byte(`{"code":"FLAT8","caption":{"text":"Flatroot caption"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err = st.RebuildFTSFromArchive(ctx, repostDir, "bob")
	if err != nil || n != 2 {
		t.Fatalf("RebuildFTSFromArchive(repostDir) got n=%d err=%v", n, err)
	}
	hits, err = st.Search(ctx, "architecture", 10)
	if err != nil || len(hits) != 1 || hits[0].Section != "reposts" {
		t.Fatalf("Search(architecture) got hits=%+v err=%v", hits, err)
	}
	hits, err = st.Search(ctx, "Flatroot", 10)
	if err != nil || len(hits) != 1 || hits[0].Section != "posts" {
		t.Fatalf("Search(Flatroot) got hits=%+v err=%v", hits, err)
	}
}
