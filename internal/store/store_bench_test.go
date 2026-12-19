package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

func seedBenchStore(b *testing.B, count int) (*Store, []string) {
	b.Helper()
	st, err := Open(filepath.Join(b.TempDir(), "bench.sqlite3"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })

	recs := make([]MediaRecord, count)
	keys := make([]string, count)
	for i := 0; i < count; i++ {
		k := ArchiveKey("posts", fmt.Sprintf("100000%d", i), fmt.Sprintf("200000%d", i), false)
		keys[i] = k
		recs[i] = MediaRecord{
			Entry:     k,
			Section:   "posts",
			PostID:    fmt.Sprintf("100000%d", i),
			MediaID:   fmt.Sprintf("200000%d", i),
			MediaType: "image",
			SizeBytes: 102400,
		}
	}
	if err := st.RecordMediaBatch(context.Background(), recs); err != nil {
		b.Fatal(err)
	}
	return st, keys
}

func BenchmarkHasEntry1000NPlusOne(b *testing.B) {
	st, keys := seedBenchStore(b, 1000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, k := range keys {
			ok, err := st.HasEntry(ctx, k)
			if err != nil || !ok {
				b.Fatalf("HasEntry failed: ok=%t err=%v", ok, err)
			}
		}
	}
}

func BenchmarkLoadEntrySet1000(b *testing.B) {
	st, keys := seedBenchStore(b, 1000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		set, err := st.LoadEntrySet(ctx)
		if err != nil {
			b.Fatalf("LoadEntrySet failed: %v", err)
		}
		for _, k := range keys {
			if _, ok := set[k]; !ok {
				b.Fatalf("missing key %s", k)
			}
		}
	}
}
