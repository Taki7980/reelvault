package instagram

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Taki7980/reelvault/internal/cookies"
	rverrors "github.com/Taki7980/reelvault/internal/errors"
)

// ActionNeededText starts every error caused by a step Instagram wants the account owner to finish.
// The screens, the command line and the Android app look for it to offer the right next step.
const ActionNeededText = rverrors.ActionNeededText

const (
	actionNeededMessage = ActionNeededText + ". Open Instagram, finish the step it shows, then run again"
	loginEndedMessage   = "Your Instagram login has ended. Sign in again"
	loginNeededMessage  = "Instagram only shows this to signed-in visitors. Sign in first"
)

// NeedsAccountAction reports whether an error text was caused by such a step.
func NeedsAccountAction(text string) bool { return strings.Contains(text, ActionNeededText) }

func isLoginPath(path string) bool {
	return strings.Contains(strings.ToLower(path), "/accounts/login")
}

// isAccountStepPath reports whether a page is a step that blocks the account until its owner finishes
// it, such as confirming an email address. Instagram keeps adding new ones under /accounts/, so every
// page there counts except the few that are part of normal use.
func isAccountStepPath(path string) bool {
	parts := strings.Split(strings.Trim(strings.ToLower(path), "/"), "/")
	if parts[0] == "accounts" {
		if len(parts) < 2 {
			return false
		}
		switch parts[1] {
		case "login", "onetap", "edit", "logout", "emailsignup":
			return false
		}
		return true
	}
	if parts[0] == "consent" || parts[0] == "auth_platform" {
		return true
	}
	for _, p := range parts {
		if p == "challenge" || p == "checkpoint" {
			return true
		}
	}
	return false
}

// isAccountStepCode recognises the same steps in the short codes Instagram's data answers use.
func isAccountStepCode(msg string) bool {
	switch strings.ToLower(strings.TrimSpace(msg)) {
	case "checkpoint_required", "challenge_required", "consent_required":
		return true
	}
	return false
}

// PageNeedsUser reports whether an Instagram page waits for the user: a login form or an account step.
func PageNeedsUser(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && (isLoginPath(u.Path) || isAccountStepPath(u.Path))
}

// PageIsAccountStep reports whether an Instagram page is a step the account owner has to finish.
func PageIsAccountStep(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && isAccountStepPath(u.Path)
}

// refusedPage returns the reason a page Instagram sent us to cannot be used. It is nil for normal pages.
func refusedPage(u *url.URL, signedIn bool) error {
	switch {
	case isLoginPath(u.Path):
		// Instagram adds this flag when it sends a visitor without a login away for asking too often.
		// The profile itself is still public.
		if u.Query().Has("is_from_rle") && !signedIn {
			return rverrors.New(rverrors.CatRateLimited, "Instagram is limiting logged-out visits from your connection for now. Try again in a few hours", nil)
		}
		if signedIn {
			return rverrors.New(rverrors.CatAuthRequired, loginEndedMessage, nil)
		}
		return rverrors.New(rverrors.CatAuthRequired, loginNeededMessage, nil)
	case isAccountStepPath(u.Path):
		refusal := rverrors.New(rverrors.CatBlocked, actionNeededMessage, nil)
		refusal.ActionURL = DefaultBaseURL + u.EscapedPath()
		return refusal
	}
	return nil
}

// endsLogin reports whether a redirect deletes the login and asks for the same page again. That is how
// Instagram answers a login it no longer knows.
func endsLogin(next, prev *http.Request) bool {
	if next.Response == nil || !sentLogin(prev) || next.URL.Path != prev.URL.Path {
		return false
	}
	for _, c := range next.Response.Cookies() {
		if c.Name == "sessionid" && c.MaxAge < 0 {
			return true
		}
	}
	return false
}

func sentLogin(req *http.Request) bool {
	return strings.Contains(req.Header.Get("Cookie"), "sessionid=")
}

// SessionState is what Instagram itself says about a login.
type SessionState string

const (
	SessionOK          SessionState = "ok"
	SessionNeedsAction SessionState = "needs_action"
	SessionSignedOut   SessionState = "signed_out"
	SessionLimited     SessionState = "limited"
	SessionUnknown     SessionState = "unknown"
)

// SessionStatus is the answer of CheckSession, with a sentence for the user.
type SessionStatus struct {
	State     SessionState `json:"state"`
	Message   string       `json:"message"`
	ActionURL string       `json:"action_url"`
}

// Usable reports whether a login can be kept. A check that could not decide does not reject it.
func (s SessionStatus) Usable() bool {
	return s.State == SessionOK || s.State == SessionLimited || s.State == SessionUnknown
}

// rePageLoggedOut is how a page says whether its visitor is signed in. The "USER_ID" on the same page is
// a Facebook ID, which is 0 for signed-in visitors too.
var rePageLoggedOut = regexp.MustCompile(`"is_logged_out_user":(true|false)`)

// pageLoggedOut returns "true", "false", or nothing when the page does not say.
func pageLoggedOut(page string) string {
	if m := rePageLoggedOut.FindStringSubmatch(page); m != nil {
		return m[1]
	}
	return ""
}

// CheckSession asks Instagram with one request whether the current login works. A login file alone
// cannot tell: Instagram can end a login, or pause the account, long before the cookies expire.
func (c *Client) CheckSession(ctx context.Context) SessionStatus {
	if !c.IsAuthenticated() {
		return SessionStatus{State: SessionSignedOut, Message: "You are not signed in."}
	}
	page, err := c.loggedInPage(ctx, "/")
	if err != nil {
		return sessionStatusOf(err)
	}
	loggedOut := pageLoggedOut(page)
	switch {
	case loggedOut == "true":
		return SessionStatus{State: SessionSignedOut, Message: loginEndedMessage + "."}
	case loggedOut == "false" || hasFBToken(page): // only signed-in visitors get that token
		return SessionStatus{State: SessionOK, Message: "Instagram accepted this login."}
	}
	return SessionStatus{State: SessionUnknown, Message: "Instagram answered, but did not say whether this login works."}
}

func sessionStatusOf(err error) SessionStatus {
	var ce *rverrors.ClassifiedError
	if errors.As(err, &ce) {
		switch {
		case NeedsAccountAction(ce.Message):
			return SessionStatus{State: SessionNeedsAction, Message: ce.Message + ".", ActionURL: ce.ActionURL}
		case ce.Category == rverrors.CatAuthRequired:
			return SessionStatus{State: SessionSignedOut, Message: loginEndedMessage + "."}
		case ce.Category == rverrors.CatRateLimited:
			return SessionStatus{State: SessionLimited, Message: "Instagram is limiting requests right now, so this login could not be checked."}
		}
	}
	return SessionStatus{State: SessionUnknown, Message: "Could not reach Instagram to check this login."}
}

func hasFBToken(page string) bool {
	m := reFBDTSG.FindStringSubmatch(page)
	return m != nil && firstNonEmpty(m[1:]...) != ""
}

// loggedInPage opens one Instagram page with the login, like a browser would.
func (c *Client) loggedInPage(ctx context.Context, path string) (string, error) {
	if err := c.waitRateLimit(ctx); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Sec-Fetch-Site", "none")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	if hdr := c.Jar().CookieHeader(); hdr != "" {
		req.Header.Set("Cookie", hdr)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if refusal := redirectRefusal(err); refusal != nil {
			return "", refusal
		}
		return "", rverrors.New(rverrors.CatTransient, "network error opening "+path, err)
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		if refusal := refusedPage(resp.Request.URL, true); refusal != nil {
			return "", refusal
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return "", rverrors.New(rverrors.CatTransient, "read "+path, err)
	}
	if resp.StatusCode >= 400 {
		return "", rverrors.NewHTTP(resp.StatusCode, summarizeErrorBody(raw))
	}
	c.keepLoginFresh(resp)
	return string(raw), nil
}

// Jar returns the cookies in use. They can be newer than the ones the client was created with.
func (c *Client) Jar() *cookies.Jar {
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	return c.cookies
}

// keepLoginFresh takes over the cookies Instagram renews while a login is used, as a browser does.
func (c *Client) keepLoginFresh(resp *http.Response) {
	if resp.Request == nil || !sentLogin(resp.Request) {
		return
	}
	c.rateMu.Lock()
	defer c.rateMu.Unlock()
	c.cookies = c.cookies.Renewed(resp.Cookies())
}
