package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunHealthyAndFormatReport(t *testing.T) {
	outDir := t.TempDir()
	fakeFFmpeg := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(fakeFFmpeg, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	checks := Run(Options{
		Version:        "1.2.3",
		OutputDir:      outDir,
		CookiesSummary: "3 cookies",
		HasSessionID:   true,
		AuthSource:     "file",
		FFmpegPath:     fakeFFmpeg,
		IsTTY:          true,
		ColorEnabled:   true,
		Drives:         []string{"C:\\", "D:\\"},
	})

	if !Healthy(checks) {
		t.Fatalf("expected Healthy(checks) == true, report:\n%s", FormatReport(checks))
	}

	report := FormatReport(checks)
	for _, want := range []string{
		"1.2.3",
		"modernc.org/sqlite",
		"sessionid=present",
		"source=file",
		"C:\\, D:\\",
		fakeFFmpeg,
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %q:\n%s", want, report)
		}
	}
}

func TestHealthyReturnsFalseOnFail(t *testing.T) {
	checks := []Check{
		{Name: "A", Status: StatusOK, Detail: "good"},
		{Name: "B", Status: StatusWarn, Detail: "warn"},
		{Name: "C", Status: StatusFail, Detail: "broken"},
	}
	if Healthy(checks) {
		t.Error("expected Healthy == false when StatusFail is present")
	}
}

func TestMissingFFmpegIsInfo(t *testing.T) {
	c := checkFFmpeg(filepath.Join(t.TempDir(), "does-not-exist-ffmpeg"))
	if c.Status != StatusInfo {
		t.Errorf("expected StatusInfo for missing optional ffmpeg, got %q (%s)", c.Status, c.Detail)
	}
}
