package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeAndCompareVersions(t *testing.T) {
	if got := NormalizeVersion("v1.2.3"); got != "1.2.3" {
		t.Fatalf("NormalizeVersion(v1.2.3)=%q", got)
	}
	if got := NormalizeVersion("1.0.0-go"); got != "1.0.0" {
		t.Fatalf("NormalizeVersion(1.0.0-go)=%q", got)
	}
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"1.0.0", "1.0.1", -1},
		{"1.2.0", "1.10.0", -1},
		{"2.0.0", "1.9.9", 1},
		{"v1.0.2", "1.0.1", 1},
	}
	for _, tc := range cases {
		got, err := CompareVersions(tc.a, tc.b)
		if err != nil {
			t.Fatalf("CompareVersions(%q,%q) err=%v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Fatalf("CompareVersions(%q,%q)=%d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	if _, err := CompareVersions("dev", "1.0.0"); err == nil {
		t.Fatal("expected error for invalid semver")
	}
}

func TestParseChecksum(t *testing.T) {
	valid := strings.Repeat("ab", 32)
	sums := []byte(fmt.Sprintf("%s  reelvault-v1.0.1-linux-amd64\n%s *reelvault-v1.0.1-windows-amd64.exe\n", valid, strings.ToUpper(valid)))
	got, err := ParseChecksum(sums, "reelvault-v1.0.1-windows-amd64.exe")
	if err != nil || got != valid {
		t.Fatalf("ParseChecksum got=%q err=%v want=%q", got, err, valid)
	}
	if _, err := ParseChecksum(sums, "missing.exe"); err == nil {
		t.Fatal("expected error for missing asset")
	}
	if _, err := ParseChecksum([]byte("badhash  reelvault-v1.0.1-linux-amd64\n"), "reelvault-v1.0.1-linux-amd64"); err == nil {
		t.Fatal("expected error for malformed hash")
	}
}

func TestRunCheckAlreadyLatestAndUpgrade(t *testing.T) {
	const goos, goarch = "windows", "amd64"
	const newVer = "1.2.0"
	asset := AssetName(newVer, goos, goarch)
	payload := []byte("new-reelvault-binary-contents")
	sumBytes := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumBytes[:])
	sumsContent := fmt.Sprintf("%s  %s\n", sumHex, asset)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"tag_name":"v%s"}`, newVer)
		case "/dl/v" + newVer + "/SHA256SUMS":
			w.Write([]byte(sumsContent))
		case "/dl/v" + newVer + "/" + asset:
			w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "reelvault.exe")
	if err := os.WriteFile(exe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Check-only detects available update without modifying file
	chk, err := Run(context.Background(), Options{
		CurrentVersion:   "1.0.0",
		ExecutablePath:   exe,
		CheckOnly:        true,
		GOOS:             goos,
		GOARCH:           goarch,
		LatestReleaseURL: srv.URL + "/latest",
		ReleaseBaseURL:   srv.URL + "/dl",
	})
	if err != nil {
		t.Fatalf("check error: %v", err)
	}
	if !chk.UpdateAvail || chk.Updated || chk.LatestVersion != newVer {
		t.Fatalf("unexpected check result: %+v", chk)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old-binary" {
		t.Fatal("check-only modified executable")
	}

	// 2. Already on latest is a no-op
	same, err := Run(context.Background(), Options{
		CurrentVersion:   newVer,
		ExecutablePath:   exe,
		GOOS:             goos,
		GOARCH:           goarch,
		LatestReleaseURL: srv.URL + "/latest",
		ReleaseBaseURL:   srv.URL + "/dl",
	})
	if err != nil {
		t.Fatalf("same-version error: %v", err)
	}
	if same.UpdateAvail || same.Updated {
		t.Fatalf("expected no-op for latest version, got %+v", same)
	}

	// 3. Full update downloads, verifies SHA-256, and atomically replaces exe
	var sawProgress bool
	upd, err := Run(context.Background(), Options{
		CurrentVersion:   "1.0.0",
		ExecutablePath:   exe,
		GOOS:             goos,
		GOARCH:           goarch,
		LatestReleaseURL: srv.URL + "/latest",
		ReleaseBaseURL:   srv.URL + "/dl",
		Progress: func(downloaded, total int64) {
			if downloaded > 0 {
				sawProgress = true
			}
		},
	})
	if err != nil {
		t.Fatalf("update error: %v", err)
	}
	if !upd.Updated || upd.SHA256 != sumHex || upd.BytesWritten != int64(len(payload)) || !sawProgress {
		t.Fatalf("unexpected update result: %+v (progress=%t)", upd, sawProgress)
	}
	got, err := os.ReadFile(exe)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("updated binary mismatch: got=%q err=%v", string(got), err)
	}
	// Verify no leftover temp or .old files remain when unheld
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "reelvault.exe" {
		t.Fatalf("unexpected leftover files in %s: %v", dir, entries)
	}
}

func TestRunRejectsBadSHA256(t *testing.T) {
	const goos, goarch = "linux", "amd64"
	const newVer = "2.0.0"
	asset := AssetName(newVer, goos, goarch)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			fmt.Fprintf(w, `{"tag_name":"v%s"}`, newVer)
		case "/dl/v" + newVer + "/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("0", 64), asset)
		case "/dl/v" + newVer + "/" + asset:
			w.Write([]byte("tampered-payload"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "reelvault")
	if err := os.WriteFile(exe, []byte("original"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), Options{
		CurrentVersion:   "1.0.0",
		ExecutablePath:   exe,
		GOOS:             goos,
		GOARCH:           goarch,
		LatestReleaseURL: srv.URL + "/latest",
		ReleaseBaseURL:   srv.URL + "/dl",
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256 verification failed") {
		t.Fatalf("expected SHA-256 failure, got %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "original" {
		t.Fatal("failed verification modified original executable")
	}
}

func TestRunRateLimitAndMissingReleaseErrors(t *testing.T) {
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv404.Close()

	_, err := Run(context.Background(), Options{
		CurrentVersion:   "1.0.0",
		CheckOnly:        true,
		LatestReleaseURL: srv404.URL + "/latest",
	})
	if err == nil || !strings.Contains(err.Error(), "no GitHub release found") {
		t.Fatalf("expected missing release hint, got %v", err)
	}

	srvRL := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srvRL.Close()

	_, err = Run(context.Background(), Options{
		CurrentVersion:   "1.0.0",
		CheckOnly:        true,
		LatestReleaseURL: srvRL.URL + "/latest",
	})
	if err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("expected rate limit error, got %v", err)
	}
}
