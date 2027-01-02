package errors

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"
)

// Category classifies ReelVault errors for retry and reporting decisions.
type Category string

const (
	CatBlocked      Category = "blocked"
	CatAuthRequired Category = "auth_required"
	CatPrivate      Category = "private"
	CatNotFound     Category = "not_found"
	CatValidation   Category = "validation"
	CatRateLimited  Category = "rate_limited"
	CatTransient    Category = "transient"
	CatError        Category = "error"
)

// ActionNeededText is how a step that Instagram wants the account owner to finish is described.
const ActionNeededText = "Instagram needs you to confirm something on your account"

// MaxBoundedRetries is the hard upper bound for RetryWithBackoff attempts.
const MaxBoundedRetries = 5

// ClassifiedError attaches a Category and optional HTTP status code to an error.
type ClassifiedError struct {
	Category   Category
	StatusCode int
	Message    string
	Cause      error
	ActionURL  string // page where the user can fix the problem, if there is one
}

// Error implements the error interface.
func (e *ClassifiedError) Error() string {
	if e == nil {
		return ""
	}
	if e.StatusCode > 0 {
		if e.Message != "" {
			return fmt.Sprintf("%s (HTTP %d): %s", e.Category, e.StatusCode, e.Message)
		}
		if e.Cause != nil {
			return fmt.Sprintf("%s (HTTP %d): %v", e.Category, e.StatusCode, e.Cause)
		}
		return fmt.Sprintf("%s (HTTP %d)", e.Category, e.StatusCode)
	}
	if e.Message != "" {
		if e.Cause != nil {
			return fmt.Sprintf("%s: %s: %v", e.Category, e.Message, e.Cause)
		}
		return fmt.Sprintf("%s: %s", e.Category, e.Message)
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Category, e.Cause)
	}
	return string(e.Category)
}

// Unwrap returns the underlying cause.
func (e *ClassifiedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// New constructs a ClassifiedError with the given category, message, and optional cause.
func New(cat Category, msg string, cause error) *ClassifiedError {
	return &ClassifiedError{
		Category: cat,
		Message:  msg,
		Cause:    cause,
	}
}

// NewHTTP constructs a ClassifiedError from an HTTP status code and optional body snippet.
func NewHTTP(status int, bodySnippet string) *ClassifiedError {
	return &ClassifiedError{
		Category:   ClassifyHTTP(status, bodySnippet),
		StatusCode: status,
		Message:    strings.TrimSpace(bodySnippet),
	}
}

// ClassifyHTTP maps an HTTP status code and response body snippet to a Category.
func ClassifyHTTP(status int, body string) Category {
	if strings.Contains(body, ActionNeededText) {
		return CatBlocked
	}
	switch status {
	case 404:
		lower := strings.ToLower(body)
		if containsAny(lower, "challenge", "checkpoint") {
			return CatBlocked
		}
		if containsAny(lower, "login_required", "require_login", "not logged in", "html login page", "redirect to login") {
			return CatAuthRequired
		}
		return CatNotFound
	case 429:
		return CatRateLimited
	case 401, 403:
		lower := strings.ToLower(body)
		// Instagram also answers 401/403 when it only wants callers to slow down.
		if containsAny(lower, "wait a few minutes", "try again later", "rate limit") {
			return CatRateLimited
		}
		if containsAny(lower, "login", "session", "credential") {
			return CatAuthRequired
		}
		return CatBlocked
	}
	if status >= 500 {
		return CatTransient
	}
	if body != "" {
		return ClassifyMessage(body)
	}
	return CatError
}

// ClassifyMessage maps a free-form error message to a Category using ReelVault rules.
func ClassifyMessage(msg string) Category {
	lower := strings.ToLower(msg)
	if containsAny(lower,
		strings.ToLower(ActionNeededText),
		"checkpoint",
		"challenge",
		"feedback_required",
		"suspended",
		"disabled",
		"account has been",
		"blocked",
		"restricted",
		"redirect to challenge",
		"redirect to home",
		"403 forbidden",
	) {
		return CatBlocked
	}
	if containsAny(lower,
		"429",
		"too many requests",
		"rate limit",
		"ratelimit",
		"please wait a few minutes",
	) {
		return CatRateLimited
	}
	if containsAny(lower,
		"login required",
		"login_required",
		"redirect to login",
		"not logged in",
		"expired",
		"authentication",
		"authrequired",
		"cookies",
	) {
		return CatAuthRequired
	}
	if containsAny(lower,
		"does not exist",
		"not found",
		"no profile found",
	) {
		return CatNotFound
	}
	if strings.Contains(lower, "private") {
		return CatPrivate
	}
	if containsAny(lower,
		"timed out",
		"timeout",
		"connection",
		"temporarily unavailable",
		"500",
		"502",
		"503",
		"504",
		"reset by peer",
		"incomplete pagination",
	) {
		return CatTransient
	}
	return CatError
}

// CategoryOf returns the Category of err, inspecting ClassifiedError first and
// falling back to ClassifyMessage.
func CategoryOf(err error) Category {
	if err == nil {
		return ""
	}
	var ce *ClassifiedError
	if errors.As(err, &ce) && ce.Category != "" {
		return ce.Category
	}
	return ClassifyMessage(err.Error())
}

// IsRetryable reports whether err is safe to retry (only transient and rate-limited errors).
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	switch CategoryOf(err) {
	case CatTransient, CatRateLimited:
		return true
	default:
		return false
	}
}

// IsRestriction reports whether err indicates an account/access restriction that must not be retried.
func IsRestriction(err error) bool {
	if err == nil {
		return false
	}
	switch CategoryOf(err) {
	case CatBlocked, CatAuthRequired, CatPrivate:
		return true
	default:
		return false
	}
}

// maxTransientBaseWait caps the first wait after an error that is not a rate limit.
const maxTransientBaseWait = 3 * time.Second

// RetryWithBackoff executes fn up to 1+maxRetries times (clamped to 0..MaxBoundedRetries).
// It applies exponential backoff with +/-10% jitter between attempts, stops immediately
// on non-retryable or restriction errors, and respects ctx cancellation.
func RetryWithBackoff(
	ctx context.Context,
	maxRetries int,
	baseWait time.Duration,
	fn func(attempt int) error,
	onRetry func(attempt int, wait time.Duration, err error),
) error {
	if maxRetries < 0 {
		maxRetries = 0
	} else if maxRetries > MaxBoundedRetries {
		maxRetries = MaxBoundedRetries
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		err := fn(attempt)
		if err == nil {
			return nil
		}
		lastErr = err

		if IsRestriction(err) || !IsRetryable(err) || attempt == maxRetries {
			return err
		}

		// Only a rate limit needs the full wait. A dropped connection or a server hiccup is
		// usually over within seconds.
		base := baseWait
		if CategoryOf(err) != CatRateLimited {
			base = min(base, maxTransientBaseWait)
		}
		wait := computeBackoff(base, attempt)
		if onRetry != nil {
			onRetry(attempt, wait, err)
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func computeBackoff(baseWait time.Duration, attempt int) time.Duration {
	if baseWait <= 0 {
		return 0
	}
	exp := float64(baseWait) * math.Pow(2, float64(attempt))
	// Apply +/-10% jitter: multiplier in [0.9, 1.1).
	jitter := 0.9 + rand.Float64()*0.2
	return time.Duration(exp * jitter)
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}
