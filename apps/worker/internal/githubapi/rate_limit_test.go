package githubapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInventoriesPreserveProviderRetryTiming(t *testing.T) {
	for _, status := range []int{200, 403, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			reset := time.Now().Add(30 * time.Minute)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("observation attempted %s", r.Method)
				}
				w.Header().Set("X-RateLimit-Remaining", "10")
				w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
				w.Header().Set("Retry-After", "1200")
				w.WriteHeader(status)
				fmt.Fprint(w, `[]`)
			}))
			defer server.Close()
			issues, _ := NewIssueProvider(server.URL, "read-only")
			prs, _ := NewObserver(server.URL, "read-only")
			_, issueErr := issues.DiscoverIssues(context.Background(), "acme/repo")
			_, prErr := prs.DiscoverPullRequests(context.Background(), "acme/repo")
			for _, err := range []error{issueErr, prErr} {
				var retry interface{ RetryAt() time.Time }
				if !errors.As(err, &retry) || retry.RetryAt().Before(reset.Add(-time.Second)) || retry.RetryAt().After(time.Now().Add(time.Hour)) {
					t.Fatalf("provider reset lost: %v", err)
				}
			}
		})
	}
}

func TestServerErrorUnderLowQuotaRetriesAsTransientFailure(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "10")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"message":"Service Unavailable"}`)
	}))
	defer server.Close()
	issues, _ := NewIssueProvider(server.URL, "read-only")
	prs, _ := NewObserver(server.URL, "read-only")
	revalidator, _ := NewRevalidator(server.URL, "read-only")
	_, issueErr := issues.DiscoverIssues(context.Background(), "acme/repo")
	_, prErr := prs.DiscoverPullRequests(context.Background(), "acme/repo")
	var pull struct{}
	revalidateErr := revalidator.get(context.Background(), []string{"repos", "acme", "repo", "pulls", "398"}, &pull)
	for name, err := range map[string]error{"issues": issueErr, "pull requests": prErr, "revalidator": revalidateErr} {
		var failure *HTTPFailure
		if !errors.As(err, &failure) || failure.Status != http.StatusServiceUnavailable || !failure.Transient {
			t.Fatalf("%s: 503 not a transient failure: %v", name, err)
		}
		var wait *RateLimitWait
		if errors.As(err, &wait) {
			t.Fatalf("%s: 503 under low quota became a quota wait until %s", name, wait.RetryAt())
		}
	}
}

func TestServerErrorWithRetryAfterWaitsOnlyForRetryAfter(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "10")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	revalidator, _ := NewRevalidator(server.URL, "read-only")
	var pull struct{}
	err := revalidator.get(context.Background(), []string{"repos", "acme", "repo", "pulls", "398"}, &pull)
	var wait *RateLimitWait
	if !errors.As(err, &wait) || wait.QuotaWait() {
		t.Fatalf("Retry-After on 503 not honoured: %v", err)
	}
	if until := time.Until(wait.RetryAt()); until < time.Minute || until > 3*time.Minute {
		t.Fatalf("503 waited for quota reset instead of Retry-After: %v", wait.RetryAt())
	}
}

func TestQuotaWaitSummaryNamesRemainingAndReset(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "42")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	revalidator, _ := NewRevalidator(server.URL, "read-only")
	var pull struct{}
	err := revalidator.get(context.Background(), []string{"repos", "acme", "repo", "pulls", "398"}, &pull)
	var wait *RateLimitWait
	if !errors.As(err, &wait) || !wait.QuotaWait() {
		t.Fatalf("low quota did not wait: %v", err)
	}
	summary := wait.Summary()
	for _, part := range []string{"GitHub rate limit", "42 requests remaining", "resets at " + reset.UTC().Format(time.RFC3339)} {
		if !strings.Contains(summary, part) {
			t.Fatalf("summary %q lacks %q", summary, part)
		}
	}
	if strings.Contains(summary, "temporarily unavailable") || err.Error() != summary {
		t.Fatalf("quota wait reports conflicting causes: %q / %q", err.Error(), summary)
	}
}
