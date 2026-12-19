package errors

import (
	"context"
	stderrors "errors"
	"testing"
	"time"
)

func TestClassifyHTTP(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   Category
	}{
		{name: "404 not found", status: 404, body: "", want: CatNotFound},
		{name: "404 html login page", status: 404, body: "Instagram returned an HTML login page", want: CatAuthRequired},
		{name: "404 challenge", status: 404, body: "checkpoint_required", want: CatBlocked},
		{name: "429 rate limited", status: 429, body: "", want: CatRateLimited},
		{name: "401 login", status: 401, body: "login required", want: CatAuthRequired},
		{name: "403 session", status: 403, body: "invalid session", want: CatAuthRequired},
		{name: "403 credential", status: 403, body: "bad credential", want: CatAuthRequired},
		{name: "403 generic blocked", status: 403, body: "forbidden", want: CatBlocked},
		{name: "502 transient", status: 502, body: "bad gateway", want: CatTransient},
		{name: "200 ok fallback", status: 200, body: "ok", want: CatError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyHTTP(tc.status, tc.body); got != tc.want {
				t.Fatalf("ClassifyHTTP(%d, %q) = %s, want %s", tc.status, tc.body, got, tc.want)
			}
		})
	}
}

func TestClassifyMessage(t *testing.T) {
	tests := []struct {
		msg  string
		want Category
	}{
		{"checkpoint_required", CatBlocked},
		{"403 Forbidden", CatBlocked},
		{"Too many requests, please wait a few minutes", CatRateLimited},
		{"login_required", CatAuthRequired},
		{"cookies expired", CatAuthRequired},
		{"User does not exist", CatNotFound},
		{"This account is private", CatPrivate},
		{"connection reset by peer", CatTransient},
		{"unexpected EOF", CatError},
	}

	for _, tc := range tests {
		if got := ClassifyMessage(tc.msg); got != tc.want {
			t.Fatalf("ClassifyMessage(%q) = %s, want %s", tc.msg, got, tc.want)
		}
	}
}

func TestRetryWithBackoff(t *testing.T) {
	t.Run("retries transient until success", func(t *testing.T) {
		attempts := 0
		retries := 0
		err := RetryWithBackoff(context.Background(), 3, time.Millisecond, func(attempt int) error {
			attempts++
			if attempt < 2 {
				return New(CatTransient, "timeout", nil)
			}
			return nil
		}, func(attempt int, wait time.Duration, err error) {
			retries++
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if attempts != 3 || retries != 2 {
			t.Fatalf("attempts=%d retries=%d, want 3 and 2", attempts, retries)
		}
	})

	t.Run("never retries restriction", func(t *testing.T) {
		attempts := 0
		err := RetryWithBackoff(context.Background(), 5, time.Millisecond, func(attempt int) error {
			attempts++
			return New(CatBlocked, "challenge", nil)
		}, nil)
		if err == nil {
			t.Fatal("expected error")
		}
		if attempts != 1 {
			t.Fatalf("attempts=%d, want 1", attempts)
		}
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempts := 0
		err := RetryWithBackoff(ctx, 5, 50*time.Millisecond, func(attempt int) error {
			attempts++
			cancel()
			return New(CatRateLimited, "429", nil)
		}, nil)
		if !stderrors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
	})
}
