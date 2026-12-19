package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStoreCRUDAndBatch(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), ".reelvault.sqlite3")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	// MarkEntry & HasEntry
	if err := st.MarkEntry(ctx, "instagramposts_100_200"); err != nil {
		t.Fatalf("MarkEntry failed: %v", err)
	}
	ok, err := st.HasEntry(ctx, "instagramposts_100_200")
	if err != nil || !ok {
		t.Fatalf("HasEntry = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = st.HasEntry(ctx, "missing")
	if err != nil || ok {
		t.Fatalf("HasEntry(missing) = (%v, %v), want (false, nil)", ok, err)
	}

	// RecordMedia & RecordMediaBatch
	rec1 := MediaRecord{
		Entry:     ArchiveKey("posts", "101", "201", false),
		Section:   "posts",
		PostID:    "101",
		MediaID:   "201",
		Shortcode: "ABC1",
		RelPath:   "posts/101_201.jpg",
		SHA256:    "deadbeef",
		SizeBytes: 1234,
		MediaType: "image",
		TakenAt:   1700000001,
	}
	if err := st.RecordMedia(ctx, rec1); err != nil {
		t.Fatalf("RecordMedia failed: %v", err)
	}

	batch := []MediaRecord{
		{
			Entry:     ArchiveKey("reels", "102", "202", true),
			Section:   "reels",
			PostID:    "102",
			MediaID:   "202",
			Shortcode: "ABC2",
			RelPath:   "reels/102_202.mp4",
			SizeBytes: 5678,
			MediaType: "video",
			TakenAt:   1700000002,
		},
		{
			Entry:     ArchiveKey("posts", "103", "203", false),
			Section:   "posts",
			PostID:    "103",
			MediaID:   "203",
			Shortcode: "ABC3",
			RelPath:   "posts/103_203.jpg",
			SizeBytes: 4321,
			MediaType: "image",
			TakenAt:   1700000003,
		},
	}
	if err := st.RecordMediaBatch(ctx, batch); err != nil {
		t.Fatalf("RecordMediaBatch failed: %v", err)
	}

	cnt, err := st.CountMedia(ctx)
	if err != nil || cnt != 3 {
		t.Fatalf("CountMedia = (%d, %v), want (3, nil)", cnt, err)
	}

	posts, err := st.ListMediaBySection(ctx, "posts")
	if err != nil || len(posts) != 2 {
		t.Fatalf("ListMediaBySection(posts) = (%d, %v), want (2, nil)", len(posts), err)
	}

	prefixed, err := st.ListEntriesByPrefix(ctx, "instagramposts_")
	if err != nil || len(prefixed) != 3 {
		t.Fatalf("ListEntriesByPrefix = (%v, %v), want 3 entries", prefixed, err)
	}

	entrySet, err := st.LoadEntrySet(ctx)
	if err != nil || len(entrySet) != 4 {
		t.Fatalf("LoadEntrySet = (%d, %v), want 4 entries", len(entrySet), err)
	}
	if _, ok := entrySet["instagramposts_100_200"]; !ok {
		t.Error("expected instagramposts_100_200 in LoadEntrySet")
	}

	// ReconcileSection
	valid := map[string]bool{rec1.Entry: true}
	pruned, err := st.ReconcileSection(ctx, "posts", valid)
	if err != nil || pruned != 1 {
		t.Fatalf("ReconcileSection = (%d, %v), want (1, nil)", pruned, err)
	}
	ok, _ = st.HasEntry(ctx, ArchiveKey("posts", "103", "203", false))
	if ok {
		t.Error("expected pruned entry to be deleted from archive")
	}

	// DeleteEntries
	if err := st.DeleteEntries(ctx, []string{rec1.Entry}); err != nil {
		t.Fatalf("DeleteEntries failed: %v", err)
	}
	cnt, _ = st.CountMedia(ctx)
	if cnt != 1 {
		t.Fatalf("expected 1 media remaining, got %d", cnt)
	}
}

func TestStoreCursorsAndArchiveKey(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "cursors.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if got, err := st.GetCursor(ctx, "posts"); err != nil || got != "" {
		t.Fatalf("GetCursor(empty) = (%q, %v)", got, err)
	}
	if err := st.SetCursor(ctx, "posts", "cursor_abc"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetCursor(ctx, "posts"); err != nil || got != "cursor_abc" {
		t.Fatalf("GetCursor = (%q, %v), want cursor_abc", got, err)
	}
	if err := st.ClearCursors(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetCursor(ctx, "posts"); got != "" {
		t.Fatalf("expected empty cursor after clear, got %q", got)
	}

	if got := ArchiveKey("reels", "11", "22", true); got != "instagram11_22" {
		t.Errorf("ArchiveKey(dedupe=true) = %q", got)
	}
	if got := ArchiveKey("reels", "11", "22", false); got != "instagramreels_11_22" {
		t.Errorf("ArchiveKey(dedupe=false) = %q", got)
	}
}

func TestAtomicStateJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")

	// Missing file returns empty state without error.
	st, err := LoadState(path)
	if err != nil || len(st.Cursors) != 0 {
		t.Fatalf("LoadState(missing) = (%+v, %v)", st, err)
	}

	st.Cursors["posts"] = "page2"
	if err := SaveState(path, st); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}

	loaded, err := LoadState(path)
	if err != nil || loaded.Cursors["posts"] != "page2" {
		t.Fatalf("LoadState = (%+v, %v)", loaded, err)
	}

	if err := ClearState(path); err != nil {
		t.Fatalf("ClearState failed: %v", err)
	}
	if err := ClearState(path); err != nil {
		t.Fatalf("ClearState(missing) failed: %v", err)
	}
}
