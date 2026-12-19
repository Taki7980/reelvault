package gallery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanAndGenerateStatic(t *testing.T) {
	dir := t.TempDir()
	postsDir := filepath.Join(dir, "01_posts", "photos")
	metaDir := filepath.Join(dir, "01_posts", "metadata")
	if err := os.MkdirAll(postsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(postsDir, "2026-01-02_12345.jpg"), []byte("fakejpgdata"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "2026-01-02_12345.json"), []byte(`{"code":"ABC123","taken_at":1767312000,"caption":{"text":"Sunset over Tokyo"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Temp file should be ignored
	if err := os.WriteFile(filepath.Join(postsDir, "2026-01-02_999.jpg.part"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	data, err := ScanArchive(dir)
	if err != nil {
		t.Fatalf("ScanArchive error: %v", err)
	}
	if len(data.Items) != 1 {
		t.Fatalf("expected 1 media item, got %d", len(data.Items))
	}
	if data.Items[0].Caption != "Sunset over Tokyo" || data.Items[0].Shortcode != "ABC123" {
		t.Fatalf("unexpected metadata: %+v", data.Items[0])
	}

	htmlPath, err := GenerateStatic(dir)
	if err != nil {
		t.Fatalf("GenerateStatic error: %v", err)
	}
	raw, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "Sunset over Tokyo") || !strings.Contains(content, "ABC123") {
		t.Fatalf("gallery.html missing expected embedded metadata")
	}
}

func TestGenerateStaticEscapesScriptTagAndNoInnerHTMLMeta(t *testing.T) {
	dir := t.TempDir()
	postsDir := filepath.Join(dir, "01_posts", "photos")
	metaDir := filepath.Join(dir, "01_posts", "metadata")
	_ = os.MkdirAll(postsDir, 0o755)
	_ = os.MkdirAll(metaDir, 0o755)
	_ = os.WriteFile(filepath.Join(postsDir, "2026-01-02_777.jpg"), []byte("img"), 0o644)
	_ = os.WriteFile(filepath.Join(metaDir, "2026-01-02_777.json"), []byte(`{"code":"XSS1","caption":{"text":"</script><img src=x onerror=alert(1)>"}}`), 0o644)

	htmlPath, err := GenerateStatic(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if strings.Contains(content, `"</script>`) {
		t.Fatal("unescaped </script> leaked into gallery.html JSON payload")
	}
	if strings.Contains(content, "lbMeta').innerHTML") {
		t.Fatal("lbMeta should use safe textContent DOM nodes, not innerHTML")
	}
}
