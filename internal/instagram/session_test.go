package instagram

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
	rverrors "github.com/Taki7980/reelvault/internal/errors"
	"github.com/Taki7980/reelvault/internal/target"
)

func loginJar() *cookies.Jar {
	exp := time.Now().Add(24 * time.Hour).Unix()
	return &cookies.Jar{SourceKind: cookies.SourceFile, Cookies: []cookies.Cookie{
		{Domain: ".instagram.com", Name: "sessionid", Value: "test-session", Path: "/", Expires: exp},
		{Domain: ".instagram.com", Name: "ds_user_id", Value: "42", Path: "/", Expires: exp},
		{Domain: ".instagram.com", Name: "csrftoken", Value: "old", Path: "/", Expires: exp},
	}}
}

func TestAccountConfirmationIsNotReportedAsAMissingLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/update_risky_contactpoint/" {
			_, _ = w.Write([]byte("<html></html>"))
			return
		}
		http.Redirect(w, r, "/accounts/update_risky_contactpoint/", http.StatusFound)
	}))
	defer srv.Close()
	c := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: loginJar(), RetryWait: time.Millisecond})

	tgt, err := target.ParseTarget("@someone")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.LookupProfile(context.Background(), tgt, false, nil)
	var ce *rverrors.ClassifiedError
	if !errors.As(err, &ce) || ce.Category != rverrors.CatBlocked {
		t.Fatalf("lookup error = %v, want blocked", err)
	}
	if !NeedsAccountAction(err.Error()) || strings.Contains(strings.ToLower(err.Error()), "login") {
		t.Fatalf("lookup error = %q, want the account step named and no talk of a login", err)
	}

	got := c.CheckSession(context.Background())
	if got.State != SessionNeedsAction || !strings.HasSuffix(got.ActionURL, "/accounts/update_risky_contactpoint/") {
		t.Fatalf("session = %+v, want needs_action with the page to open", got)
	}
}

func TestCheckSession(t *testing.T) {
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
	}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    SessionState
	}{
		{"accepted", page(`{"ACCOUNT_ID":"0","USER_ID":"0"},{"is_logged_out_user":false} <a href="/accounts/login/">switch account</a>`), SessionOK},
		{"login no longer known", func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "", MaxAge: -1})
			http.Redirect(w, r, "/", http.StatusFound)
		}, SessionSignedOut},
		{"logged-out page", page(`{"USER_ID":"0","is_logged_out_user":true}`), SessionSignedOut},
		{"sent to the login form", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/accounts/login/", http.StatusFound)
			}
		}, SessionSignedOut},
		{"rate limited", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, SessionLimited},
		{"server error", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, SessionUnknown},
		{"unreadable page", page("<html></html>"), SessionUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			c := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: loginJar()})
			if got := c.CheckSession(context.Background()); got.State != tc.want || got.Message == "" {
				t.Fatalf("session = %+v, want %s with a message", got, tc.want)
			}
		})
	}
	if got := NewClient(ClientOptions{}).CheckSession(context.Background()); got.State != SessionSignedOut {
		t.Fatalf("without a login: %+v", got)
	}
}

func TestPageNeedsUser(t *testing.T) {
	for url, want := range map[string]bool{
		"https://www.instagram.com/":                                    false,
		"https://www.instagram.com/challenge_fan/":                      false,
		"https://www.instagram.com/accounts/edit/":                      false,
		"https://www.instagram.com/accounts/login/":                     true,
		"https://www.instagram.com/challenge/abc/":                      true,
		"https://www.instagram.com/auth_platform/codeentry":             true,
		"https://www.instagram.com/accounts/update_risky_contactpoint/": true,
	} {
		if got := PageNeedsUser(url); got != want {
			t.Errorf("PageNeedsUser(%s) = %t, want %t", url, got, want)
		}
	}
}

func TestRenewedCookiesAreKept(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "new", MaxAge: 3600})
		_, _ = w.Write([]byte(`{"is_logged_out_user":false}`))
	}))
	defer srv.Close()
	before := loginJar()
	c := NewClient(ClientOptions{BaseURL: srv.URL, Cookies: before})
	c.CheckSession(context.Background())
	if got := c.Jar().CookieHeader(); !strings.Contains(got, "csrftoken=new") || !strings.Contains(got, "sessionid=test-session") {
		t.Fatalf("cookies after the visit = %q", got)
	}
	if !strings.Contains(before.CookieHeader(), "csrftoken=old") {
		t.Fatal("the jar other requests may be reading was changed")
	}
}
