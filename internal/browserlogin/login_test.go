package browserlogin

import (
	"testing"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/instagram"
)

func signedIn(session string) *cookies.Jar {
	return &cookies.Jar{Cookies: []cookies.Cookie{
		{Domain: ".instagram.com", Name: "sessionid", Value: session},
		{Domain: ".instagram.com", Name: "ds_user_id", Value: "42"},
	}}
}

func TestLoginIsCheckedOnlyWhenTheUserIsDone(t *testing.T) {
	const (
		home    = "https://www.instagram.com/"
		form    = "https://www.instagram.com/accounts/login/"
		confirm = "https://www.instagram.com/accounts/update_risky_contactpoint/"
	)
	start := time.Now()
	in, out := signedIn("a"), &cookies.Jar{}
	type step struct {
		after time.Duration
		url   string
		jar   *cookies.Jar
		want  bool
	}
	for name, steps := range map[string][]step{
		"plain login":                {{0, form, out, false}, {5 * time.Second, home, in, true}},
		"same page is asked again":   {{0, home, in, true}, {8 * time.Second, home, in, false}, {20 * time.Second, home, in, true}},
		"extra step takes long":      {{0, confirm, in, false}, {5 * time.Minute, confirm, in, false}, {6 * time.Minute, home, in, true}},
		"home, extra step, home":     {{0, home, in, true}, {time.Minute, confirm, in, false}, {2 * time.Minute, home, in, true}},
		"form stays after the login": {{0, form, in, false}, {30 * time.Second, form, in, true}},
		"new login, same page":       {{0, home, in, true}, {time.Minute, home, signedIn("b"), true}},
	} {
		t.Run(name, func(t *testing.T) {
			var w watcher
			for i, s := range steps {
				if got := w.ready(start.Add(s.after), []string{s.url}, s.jar); got != s.want {
					t.Fatalf("step %d: ready = %t, want %t", i+1, got, s.want)
				}
			}
		})
	}
}

func TestAWorkingWindowIsNotRejectedForever(t *testing.T) {
	var w watcher
	out := instagram.SessionStatus{State: instagram.SessionSignedOut}
	if w.judge(out, signedIn("a")).Usable() {
		t.Fatal("a login was accepted although Instagram called it signed out")
	}
	if w.judge(out, signedIn("b")).Usable() {
		t.Fatal("another login was accepted on its first check")
	}
	if !w.judge(out, signedIn("b")).Usable() {
		t.Fatal("the window would wait forever for a login it already has")
	}
	step := instagram.SessionStatus{State: instagram.SessionNeedsAction}
	if w.judge(step, signedIn("b")).Usable() {
		t.Fatal("an unfinished account step was skipped")
	}
}

func TestNewLoginStartsWithoutTheOldSession(t *testing.T) {
	saved := signedIn("a")
	saved.Cookies = append(saved.Cookies, cookies.Cookie{Domain: ".instagram.com", Name: "mid", Value: "device"})
	if got := startCookies(saved, false); len(got) != 1 || got[0].Name != "mid" {
		t.Fatalf("a new login starts with %d cookies, want only the device one", len(got))
	}
	if got := startCookies(saved, true); len(got) != 3 {
		t.Fatalf("finishing a step starts with %d cookies, want the whole login", len(got))
	}
}
