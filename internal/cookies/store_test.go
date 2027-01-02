package cookies

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func storedJar() *Jar {
	exp := time.Now().Add(24 * time.Hour).Unix()
	return &Jar{Cookies: []Cookie{
		{Domain: ".instagram.com", IncludeSubdomains: true, Path: "/", Name: "sessionid", Value: "very-secret-session", Secure: true, HttpOnly: true, Expires: exp},
		{Domain: ".instagram.com", IncludeSubdomains: true, Path: "/", Name: "ds_user_id", Value: "42", Secure: true, Expires: exp},
	}}
}

func TestSavedLoginCanBeReadBackButIsNotReadableText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "login.dat")
	if err := SaveLogin(path, storedJar()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if EncryptsLogin && strings.Contains(string(raw), "very-secret-session") {
		t.Fatal("the saved login is readable text")
	}
	if fi, err := os.Stat(path); err != nil || (!EncryptsLogin && fi.Mode().Perm() != 0o600) {
		t.Fatalf("login file mode = %v, %v", fi.Mode(), err)
	}
	back, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !back.IsAuthenticated() || back.CookieHeader() != storedJar().CookieHeader() {
		t.Fatal("the login changed while it was stored")
	}
}

func TestDamagedSavedLoginIsAnError(t *testing.T) {
	for _, body := range []string{"not base64 !", "aGVsbG8="} {
		path := filepath.Join(t.TempDir(), "login.dat")
		if err := os.WriteFile(path, []byte(sealedHeader+"\n"+body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadFile(path); err == nil || !strings.Contains(err.Error(), "Sign in again") {
			t.Fatalf("error = %v, want advice to sign in again", err)
		}
	}
}

func TestRenewed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fresh []*http.Cookie
		want  string // value of sessionid afterwards
	}{
		{"newer session", []*http.Cookie{{Name: "sessionid", Value: "newer", MaxAge: 60}}, "newer"},
		{"deleted by a refusal", []*http.Cookie{{Name: "sessionid", Value: "", MaxAge: -1}}, "very-secret-session"},
		{"expired", []*http.Cookie{{Name: "sessionid", Value: "x", Expires: time.Unix(1, 0)}}, "very-secret-session"},
		{"another account", []*http.Cookie{{Name: "sessionid", Value: "theirs"}, {Name: "ds_user_id", Value: "7"}}, "very-secret-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := storedJar().Renewed(tc.fresh).SessionID(); got != tc.want {
				t.Fatalf("session = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCookiesExportedTwiceAreSentOnce(t *testing.T) {
	line := ".instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\t"
	jar, err := ParseNetscape(strings.NewReader(line+"old\n"+line+"new\n"), "export")
	if err != nil {
		t.Fatal(err)
	}
	if got := jar.CookieHeader(); got != "sessionid=new" {
		t.Fatalf("cookie header = %q, want the last copy only", got)
	}
}
