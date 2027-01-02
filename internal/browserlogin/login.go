package browserlogin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Taki7980/reelvault/internal/cookies"
	"github.com/Taki7980/reelvault/internal/instagram"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

const (
	homeURL  = "https://www.instagram.com/"
	loginURL = "https://www.instagram.com/accounts/login/"
)

// ErrWindowClosed means the user closed the window before the login was finished.
var ErrWindowClosed = errors.New("the browser window was closed before the login was finished")

// Options configures an interactive, user-driven browser login session.
type Options struct {
	Timeout time.Duration // Maximum wait time for the user to finish (default 10 min).
	Browser string        // Optional explicit Chromium/Edge/Brave binary path.
	Status  func(string)  // Optional status line callback.
	// Saved is the login in use. Its device cookies are kept, so Instagram does not see a new device.
	Saved *cookies.Jar
	// Resume opens Instagram with the saved login itself, so that the user can finish a step Instagram
	// asks for without typing the password again.
	Resume bool
	// Check asks Instagram whether a login works before the window closes.
	Check func(context.Context, *cookies.Jar) instagram.SessionStatus
}

// Result is a finished login.
type Result struct {
	Jar    *cookies.Jar
	Status instagram.SessionStatus
}

// InteractiveLogin opens a visible browser window in which the user logs in on Instagram's own page,
// including two-factor codes and any step Instagram adds. It returns the cookies once Instagram
// accepts them. The password never leaves the browser.
func InteractiveLogin(ctx context.Context, opts Options) (Result, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Minute
	}
	emit := func(msg string) {
		if opts.Status != nil {
			opts.Status(msg)
		}
	}

	// A profile of its own, so that the user's normal browser is not involved.
	profile, err := os.MkdirTemp("", "reelvault-login-*")
	if err != nil {
		return Result{}, fmt.Errorf("prepare browser: %w", err)
	}
	// The profile holds the login too, so it must not stay on disk. Windows can keep files locked for
	// a moment after the browser is gone.
	defer func() {
		for range 10 {
			if os.RemoveAll(profile) == nil {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()

	// Leakless is a helper program that closes the browser if this process dies. Windows Defender
	// blocks it as unwanted software, and then no window opens at all.
	l := launcher.New().Headless(false).Leakless(false).UserDataDir(profile)
	binPath := strings.TrimSpace(opts.Browser)
	if binPath == "" {
		binPath = findBrowser()
	}
	if binPath != "" {
		l = l.Bin(binPath)
	}
	emit("Opening a browser window for Instagram...")
	controlURL, err := l.Launch()
	if err != nil {
		return Result{}, fmt.Errorf("could not open a browser: %w (install Chrome, Edge or Brave, or choose a cookies.txt instead)", err)
	}
	browser := rod.New().ControlURL(controlURL)
	if err := browser.Connect(); err != nil {
		l.Kill()
		l.Cleanup()
		return Result{}, fmt.Errorf("connect to browser: %w", err)
	}
	defer func() {
		if browser.Close() != nil {
			l.Kill()
		}
		l.Cleanup()
	}()

	start := loginURL
	if opts.Resume && opts.Saved.IsAuthenticated() {
		start = homeURL
	}
	if params := startCookies(opts.Saved, start == homeURL); len(params) > 0 {
		if err := browser.SetCookies(params); err != nil {
			return Result{}, fmt.Errorf("prepare browser: %w", err)
		}
	}
	page, err := browser.Page(proto.TargetCreateTarget{URL: start})
	if err != nil {
		return Result{}, fmt.Errorf("open Instagram: %w", err)
	}
	if start == homeURL {
		emit("Finish the step Instagram shows in the browser window. ReelVault continues by itself.")
	} else {
		emit("Sign in to Instagram in the browser window. ReelVault continues by itself.")
	}

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	var w watcher
	var seen *cookies.Jar // the newest login in the window
	lost := 0
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return Result{}, fmt.Errorf("the login was not finished within %s. Please try again", opts.Timeout)
			}
			return Result{}, ctx.Err()
		case <-ticker.C:
		}
		urls, jar, err := look(browser)
		if err == nil && jar.IsAuthenticated() && jar.DSUserID() != "" {
			seen = jar
		}
		if err != nil || len(urls) == 0 {
			if lost++; lost < 2 {
				continue
			}
			// Closing the window after signing in is a normal way to finish.
			if seen == nil {
				return Result{}, ErrWindowClosed
			}
			emit("Checking the login with Instagram...")
			status := opts.check(ctx, seen)
			if !status.Usable() {
				return Result{}, fmt.Errorf("%w. %s", ErrWindowClosed, strings.TrimSuffix(status.Message, "."))
			}
			return Result{Jar: seen, Status: status}, nil
		}
		lost = 0
		if !w.ready(time.Now(), urls, jar) {
			continue
		}
		emit("Checking the login with Instagram...")
		status := w.judge(opts.check(ctx, jar), jar)
		if status.Usable() {
			return Result{Jar: jar, Status: status}, nil
		}
		emit(status.Message)
		if status.State == instagram.SessionNeedsAction && status.ActionURL != "" {
			_ = page.Navigate(status.ActionURL)
		}
	}
}

func (o Options) check(ctx context.Context, jar *cookies.Jar) instagram.SessionStatus {
	if o.Check == nil {
		return instagram.SessionStatus{State: instagram.SessionUnknown}
	}
	return o.Check(ctx, jar)
}

// findBrowser returns an installed Chrome, Edge or Brave. Without one, rod downloads Chromium.
func findBrowser() string {
	if found, ok := launcher.LookPath(); ok {
		return found
	}
	brave := []string{"brave-browser", "brave"}
	switch runtime.GOOS {
	case "windows":
		brave = nil
		for _, base := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if dir := os.Getenv(base); dir != "" {
				brave = append(brave, filepath.Join(dir, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"))
			}
		}
	case "darwin":
		brave = []string{"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"}
	}
	for _, path := range brave {
		if found, err := exec.LookPath(path); err == nil {
			return found
		}
	}
	return ""
}

// look reads the addresses of the open tabs and Instagram's cookies.
func look(browser *rod.Browser) ([]string, *cookies.Jar, error) {
	pages, err := browser.Pages()
	if err != nil {
		return nil, nil, err
	}
	var urls []string
	for _, p := range pages {
		if info, err := p.Info(); err == nil {
			urls = append(urls, info.URL)
		}
	}
	all, err := browser.GetCookies()
	if err != nil {
		return nil, nil, err
	}
	return urls, jarOf(all), nil
}

func jarOf(all []*proto.NetworkCookie) *cookies.Jar {
	jar := &cookies.Jar{Source: "browser sign-in", SourceKind: cookies.SourceFile}
	for _, ck := range all {
		domain := strings.ToLower(ck.Domain)
		if strings.TrimPrefix(domain, ".") != "instagram.com" && !strings.HasSuffix(domain, ".instagram.com") {
			continue
		}
		jar.Cookies = append(jar.Cookies, cookies.Cookie{
			Domain: ck.Domain, IncludeSubdomains: strings.HasPrefix(ck.Domain, "."), Path: ck.Path,
			Name: ck.Name, Value: ck.Value, Secure: ck.Secure, HttpOnly: ck.HTTPOnly,
			Expires: max(int64(ck.Expires), 0),
		})
	}
	return jar
}

// deviceCookies identify the browser, not the account.
var deviceCookies = []string{"mid", "ig_did", "datr"}

// startCookies returns what the window starts with: the whole login, or only the device cookies.
func startCookies(saved *cookies.Jar, whole bool) []*proto.NetworkCookieParam {
	if saved == nil {
		return nil
	}
	var out []*proto.NetworkCookieParam
	for _, c := range saved.Cookies {
		if !whole && !slices.Contains(deviceCookies, c.Name) {
			continue
		}
		p := &proto.NetworkCookieParam{
			Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path, Secure: c.Secure, HTTPOnly: c.HttpOnly,
		}
		if c.Expires > 0 {
			p.Expires = proto.TimeSinceEpoch(c.Expires)
		}
		out = append(out, p)
	}
	return out
}

const (
	settleTime    = 20 * time.Second
	checkInterval = 6 * time.Second
	recheckAfter  = 15 * time.Second
)

// watcher decides when a login is worth checking. Instagram sets the login cookies before it asks
// for an extra step, so cookies alone do not mean the user is done.
type watcher struct {
	checked   string // login and addresses of the last check
	checkedAt time.Time
	waiting   string // login seen while a page still waited for the user
	since     time.Time
	rejected  string // login that Instagram called signed out while the window still used it
}

// judge corrects a check that disagrees with the window. Instagram deletes a dead login from the
// browser as soon as a page loads, so one that is still there on the second check does work.
func (w *watcher) judge(status instagram.SessionStatus, jar *cookies.Jar) instagram.SessionStatus {
	if status.State != instagram.SessionSignedOut {
		return status
	}
	if w.rejected != jar.SessionID() {
		w.rejected = jar.SessionID()
		return status
	}
	return instagram.SessionStatus{State: instagram.SessionUnknown, Message: "You are signed in, but ReelVault could not confirm the login."}
}

func (w *watcher) ready(now time.Time, urls []string, jar *cookies.Jar) bool {
	if !jar.IsAuthenticated() || jar.DSUserID() == "" {
		return false
	}
	session := jar.SessionID()
	if slices.ContainsFunc(urls, instagram.PageNeedsUser) {
		// Instagram can leave the login form on screen after a successful login. Check anyway after a while.
		stuckOnLogin := !slices.ContainsFunc(urls, instagram.PageIsAccountStep)
		if w.waiting != session {
			w.waiting, w.since = session, now
		}
		if !stuckOnLogin || now.Sub(w.since) < settleTime {
			w.checked = "" // the page after this step may have the address of one checked before it
			return false
		}
	}
	key := session + " " + strings.Join(urls, " ")
	wait := checkInterval
	if key == w.checked {
		wait = recheckAfter
	}
	if now.Sub(w.checkedAt) < wait {
		return false
	}
	w.checked, w.checkedAt = key, now
	return true
}
