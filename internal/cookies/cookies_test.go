package cookies

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestParseNetscapeAndJarMethods(t *testing.T) {
	future := time.Now().Add(24 * time.Hour).Unix()
	content := fmt.Sprintf(`# Netscape HTTP Cookie File
# Comment line

#HttpOnly_.instagram.com	TRUE	/	TRUE	%d	sessionid	secret_session_val_123
.instagram.com	TRUE	/	TRUE	%d	csrftoken	csrf_secret_456
.instagram.com	TRUE	/	TRUE	%d	ds_user_id	987654321
.example.com	TRUE	/	FALSE	%d	other	ignored_val
`, future, future, future, future)

	jar, err := ParseNetscape(strings.NewReader(content), "test-cookies.txt")
	if err != nil {
		t.Fatalf("ParseNetscape failed: %v", err)
	}
	if len(jar.Cookies) != 3 {
		t.Fatalf("expected 3 instagram cookies, got %d", len(jar.Cookies))
	}
	if !jar.HasSessionID() {
		t.Error("expected HasSessionID() == true")
	}
	if !jar.IsAuthenticated() {
		t.Error("expected IsAuthenticated() == true")
	}
	if got := jar.CSRFToken(); got != "csrf_secret_456" {
		t.Errorf("CSRFToken() = %q, want csrf_secret_456", got)
	}
	if got := jar.DSUserID(); got != "987654321" {
		t.Errorf("DSUserID() = %q, want 987654321", got)
	}
	if !jar.Cookies[0].HttpOnly {
		t.Error("expected sessionid cookie to have HttpOnly=true")
	}

	hdr := jar.CookieHeader()
	if !strings.Contains(hdr, "sessionid=secret_session_val_123") || !strings.Contains(hdr, "csrftoken=csrf_secret_456") {
		t.Errorf("unexpected CookieHeader: %q", hdr)
	}

	httpJar := jar.HTTPJar()
	u, _ := url.Parse("https://www.instagram.com")
	if got := httpJar.Cookies(u); len(got) != 3 {
		t.Errorf("expected 3 cookies in HTTPJar for www.instagram.com, got %d", len(got))
	}

	sum := jar.Summary(time.Now())
	if sum.CookieCount != 3 || !sum.HasSessionID || !sum.HasCSRF || !sum.HasUserID || sum.Expired {
		t.Errorf("unexpected Summary: %+v", sum)
	}

	// Security: String() must never leak secret values.
	if strings.Contains(jar.String(), "secret_session_val_123") || strings.Contains(jar.String(), "csrf_secret_456") {
		t.Errorf("Jar.String() leaked cookie value: %s", jar.String())
	}
	if strings.Contains(jar.Cookies[0].String(), "secret_session_val_123") {
		t.Errorf("Cookie.String() leaked cookie value: %s", jar.Cookies[0].String())
	}
}

func TestParseNetscapeRedactsErrors(t *testing.T) {
	badLine := ".instagram.com\tTRUE\t/\tNOTABOOL\t9999999999\tsessionid\tSUPER_SECRET_TOKEN_XYZ\n"
	_, err := ParseNetscape(strings.NewReader(badLine), "bad.txt")
	if err == nil {
		t.Fatal("expected error for malformed line, got nil")
	}
	if strings.Contains(err.Error(), "SUPER_SECRET_TOKEN_XYZ") {
		t.Fatalf("error leaked secret value: %v", err)
	}
	if !strings.Contains(err.Error(), "details redacted to protect credentials") {
		t.Errorf("expected redaction notice in error, got: %v", err)
	}
}

func TestLoadFileTrimsQuotes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cookies.txt")
	future := time.Now().Add(time.Hour).Unix()
	data := fmt.Sprintf(".instagram.com\tTRUE\t/\tTRUE\t%d\tsessionid\tabc123\n", future)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	jar, err := LoadFile(`"` + path + `"`)
	if err != nil {
		t.Fatalf("LoadFile with quotes failed: %v", err)
	}
	if jar.SourceKind != SourceFile || !jar.HasSessionID() {
		t.Errorf("unexpected jar: %+v", jar.Summary(time.Now()))
	}
}

func TestParseNetscapeAllDomainsWithEmptyValueAndBadOtherLine(t *testing.T) {
	future := time.Now().Add(24 * time.Hour).Unix()
	content := fmt.Sprintf(`# Netscape HTTP Cookie File
.other.example	TRUE	/	FALSE	%d	emptyval	
malformed_non_ig_line_without_tabs
.instagram.com	TRUE	/	TRUE	%d	sessionid	sess_val_ok
.instagram.com	TRUE	/	TRUE	%d	csrftoken	csrf_val_ok
.instagram.com	TRUE	/	TRUE	%d	ds_user_id	123456
`, future, future, future, future)

	jar, err := ParseNetscape(strings.NewReader(content), "all-domains.txt")
	if err != nil {
		t.Fatalf("ParseNetscape failed on all-domains export: %v", err)
	}
	if len(jar.Cookies) != 3 || !jar.IsAuthenticated() {
		t.Fatalf("expected 3 authenticated IG cookies, got %+v", jar.Summary(time.Now()))
	}
}

func TestLoadFromFirefoxProfiles(t *testing.T) {
	root := t.TempDir()
	oldProf := filepath.Join(root, "old.default")
	newProf := filepath.Join(root, "new.default-release")
	if err := os.MkdirAll(oldProf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(newProf, 0o755); err != nil {
		t.Fatal(err)
	}

	future := time.Now().Add(48 * time.Hour).Unix()
	createFirefoxDB(t, filepath.Join(oldProf, "cookies.sqlite"), []struct {
		host, name, value, path string
		isSecure                int
		expiry                  int64
	}{
		{".instagram.com", "sessionid", "old_session", "/", 1, future},
	})
	createFirefoxDB(t, filepath.Join(newProf, "cookies.sqlite"), []struct {
		host, name, value, path string
		isSecure                int
		expiry                  int64
	}{
		{".instagram.com", "sessionid", "new_session", "/", 1, future},
		{".instagram.com", "csrftoken", "new_csrf", "/", 1, future},
	})

	// Ensure oldProf has older mtime than newProf.
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(oldProf, "cookies.sqlite"), past, past); err != nil {
		t.Fatal(err)
	}

	jar, err := LoadFromFirefoxProfiles(root)
	if err != nil {
		t.Fatalf("LoadFromFirefoxProfiles failed: %v", err)
	}
	if jar.SourceKind != SourceFirefox {
		t.Errorf("SourceKind = %q, want %q", jar.SourceKind, SourceFirefox)
	}
	if jar.CSRFToken() != "new_csrf" {
		t.Errorf("expected newer profile cookies, got csrf=%q", jar.CSRFToken())
	}
}

func createFirefoxDB(t *testing.T, dbPath string, rows []struct {
	host, name, value, path string
	isSecure                int
	expiry                  int64
}) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`CREATE TABLE moz_cookies (
		id INTEGER PRIMARY KEY,
		host TEXT,
		name TEXT,
		value TEXT,
		path TEXT,
		isSecure INTEGER,
		expiry INTEGER
	)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO moz_cookies (host, name, value, path, isSecure, expiry) VALUES (?, ?, ?, ?, ?, ?)`,
			r.host, r.name, r.value, r.path, r.isSecure, r.expiry); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolvePriorityAndExpiredEnvFallback(t *testing.T) {
	dir := t.TempDir()
	expiredPath := filepath.Join(dir, "expired.txt")
	past := time.Now().Add(-1 * time.Hour).Unix()
	if err := os.WriteFile(expiredPath, []byte(fmt.Sprintf(".instagram.com\tTRUE\t/\tTRUE\t%d\tsessionid\told\n", past)), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("REELVAULT_COOKIES_FILE", expiredPath)

	// Expired env cookie falls back cleanly to empty public jar.
	jar, err := Resolve("", "", false)
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if jar.SourceKind != SourceNone || jar.HasSessionID() {
		t.Errorf("expected empty public jar on expired env cookies, got %+v", jar.Summary(time.Now()))
	}

	// noCookies=true ignores env.
	validPath := filepath.Join(dir, "valid.txt")
	future := time.Now().Add(time.Hour).Unix()
	if err := os.WriteFile(validPath, []byte(fmt.Sprintf(".instagram.com\tTRUE\t/\tTRUE\t%d\tsessionid\tfresh\n", future)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REELVAULT_COOKIES_FILE", validPath)

	jarNo, err := Resolve("", "", true)
	if err != nil {
		t.Fatalf("Resolve(noCookies=true) failed: %v", err)
	}
	if jarNo.SourceKind != SourceNone {
		t.Errorf("expected SourceNone with noCookies=true, got %q", jarNo.SourceKind)
	}

	jarEnv, err := Resolve("", "", false)
	if err != nil {
		t.Fatalf("Resolve(env) failed: %v", err)
	}
	if jarEnv.SourceKind != SourceEnv || !jarEnv.IsAuthenticated() {
		t.Errorf("expected authenticated env jar, got %+v", jarEnv.Summary(time.Now()))
	}
}
