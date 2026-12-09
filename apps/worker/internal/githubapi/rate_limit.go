package githubapi

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// lowQuotaRemaining is the remaining request count at or below which a
// successful response holds further observation until the quota resets.
const lowQuotaRemaining = 100

// RateLimitWait defers a GitHub request until the provider says to retry: the
// quota is low or exhausted, GitHub rate limited the request, or a server error
// carried Retry-After.
type RateLimitWait struct {
	until time.Time
	// Remaining is GitHub's X-RateLimit-Remaining, or -1 when absent.
	Remaining int64
	// Reset is GitHub's X-RateLimit-Reset, or zero when absent.
	Reset   time.Time
	failure *HTTPFailure
}

func (e *RateLimitWait) Error() string      { return e.Summary() }
func (e *RateLimitWait) Unwrap() error      { return e.failure }
func (e *RateLimitWait) RetryAt() time.Time { return e.until }

// QuotaWait reports a wait for GitHub's request quota, as opposed to a server
// error that asked for a later retry through Retry-After.
func (e *RateLimitWait) QuotaWait() bool { return e.failure.Status < http.StatusInternalServerError }

// Summary names the wait, the remaining quota and its reset for task outcomes.
func (e *RateLimitWait) Summary() string {
	quota := "remaining quota unknown"
	if e.Remaining >= 0 {
		quota = fmt.Sprintf("%d requests remaining", e.Remaining)
	}
	if !e.Reset.IsZero() {
		quota += ", resets at " + e.Reset.UTC().Format(time.RFC3339)
	}
	retry := e.until.UTC().Format(time.RFC3339)
	if e.QuotaWait() {
		return fmt.Sprintf("GitHub rate limit (%s); waiting until %s after %s", quota, retry, e.failure.Cause())
	}
	return fmt.Sprintf("GitHub asked to retry after %s (%s); waiting until %s", e.failure.Cause(), quota, retry)
}

// responseRateLimit holds back on a low quota after a successful response, on
// a real rate-limit response (429, or 403 with rate-limit headers), and on a
// server error only when it carries Retry-After. Other responses, including
// server errors under a low quota, are classified by their status.
func responseRateLimit(root *url.URL, response *http.Response) error {
	now := time.Now()
	remaining, remainingErr := strconv.ParseInt(response.Header.Get("X-RateLimit-Remaining"), 10, 64)
	if remainingErr != nil {
		remaining = -1
	}
	var reset time.Time
	if seconds, err := strconv.ParseInt(response.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		reset = time.Unix(seconds, 0)
	}
	retryAfter := time.Duration(0)
	if seconds, err := strconv.ParseInt(response.Header.Get("Retry-After"), 10, 64); err == nil && seconds > 0 {
		retryAfter = time.Duration(min(seconds, 3600)) * time.Second
	}
	hasRetryAfter := response.Header.Get("Retry-After") != ""
	exhausted := response.Header.Get("X-RateLimit-Remaining") == "0"
	status := response.StatusCode
	var failure *HTTPFailure
	waitForReset := false
	switch {
	case status >= http.StatusOK && status < http.StatusMultipleChoices:
		low := remaining >= 0 && remaining <= lowQuotaRemaining && reset.After(now)
		if !low && !exhausted && !hasRetryAfter {
			return nil
		}
		failure = newHTTPFailure(root, response)
		waitForReset = true
	case status == http.StatusTooManyRequests || status == http.StatusForbidden && (exhausted || hasRetryAfter):
		failure = newHTTPFailure(root, response)
		waitForReset = true
	case status >= http.StatusInternalServerError:
		if !hasRetryAfter {
			return nil
		}
		failure = newHTTPFailure(root, response)
	default:
		return nil
	}
	until := now.Add(time.Minute)
	if retryAfter > 0 {
		until = now.Add(retryAfter)
	}
	if waitForReset && reset.After(until) {
		until = reset
	}
	if until.After(now.Add(time.Hour)) {
		until = now.Add(time.Hour)
	}
	failure.Transient = true
	return &RateLimitWait{until: until, Remaining: remaining, Reset: reset, failure: failure}
}
