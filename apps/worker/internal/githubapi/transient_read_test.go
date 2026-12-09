package githubapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReadsRetryTransientGitHubFailuresWithinBounds(t *testing.T) {
	for _, fixture := range []struct {
		name     string
		status   int
		header   map[string]string
		failures int
		requests int
		ok       bool
	}{
		{name: "server error recovers", status: 500, failures: 2, requests: 3, ok: true},
		{name: "timeout recovers", status: 408, failures: 1, requests: 2, ok: true},
		{name: "secondary rate limit recovers", status: 403, header: map[string]string{"X-Body": "secondary"}, failures: 1, requests: 2, ok: true},
		{name: "persistent outage exhausts", status: 502, failures: 100, requests: 3},
		{name: "long provider reset is not polled", status: 429, header: map[string]string{"Retry-After": "120"}, failures: 100, requests: 1},
		{name: "definite failure is not retried", status: 404, failures: 100, requests: 1},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodGet {
					t.Errorf("read used %s", r.Method)
				}
				if requests <= fixture.failures {
					for key, value := range fixture.header {
						if key != "X-Body" {
							w.Header().Set(key, value)
						}
					}
					w.WriteHeader(fixture.status)
					if fixture.header["X-Body"] == "secondary" {
						w.Write([]byte(`{"message":"You have exceeded a secondary rate limit"}`))
					}
					return
				}
				w.Write([]byte(`{"check_runs":[]}`))
			}))
			defer server.Close()
			revalidator, err := NewRevalidator(server.URL, "read-only")
			if err != nil {
				t.Fatal(err)
			}
			var payload checkRunsResponse
			err = revalidator.getWithQuery(context.Background(), []string{"repos", "acme", "repo", "commits", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "check-runs"}, nil, &payload)
			if requests != fixture.requests {
				t.Fatalf("requests = %d, want %d (%v)", requests, fixture.requests, err)
			}
			if fixture.ok != (err == nil) {
				t.Fatalf("err = %v", err)
			}
			var failure *HTTPFailure
			if !fixture.ok && (!errors.As(err, &failure) || failure.Status != fixture.status) {
				t.Fatalf("failure lost its cause: %v", err)
			}
		})
	}
}

func TestTransientReadRetryStopsWhenCancelled(t *testing.T) {
	previous := TransientReadBackoff
	TransientReadBackoff = []time.Duration{time.Hour}
	defer func() { TransientReadBackoff = previous }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}))
	defer server.Close()
	revalidator, _ := NewRevalidator(server.URL, "read-only")
	time.AfterFunc(50*time.Millisecond, cancel)
	started := time.Now()
	var payload checkRunsResponse
	err := revalidator.get(ctx, []string{"repos", "acme", "repo", "pulls", "61"}, &payload)
	var failure *HTTPFailure
	if !errors.As(err, &failure) || failure.Status != 503 || time.Since(started) > 10*time.Second {
		t.Fatalf("cancelled retry lost its cause or kept waiting: %v", err)
	}
}

func TestIssueProviderRetriesOnlyReads(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if requests == 1 {
					w.WriteHeader(500)
					return
				}
				w.Write([]byte(`{}`))
			}))
			defer server.Close()
			provider, err := NewIssueProvider(server.URL, "token")
			if err != nil {
				t.Fatal(err)
			}
			var result struct{}
			_, err = provider.request(context.Background(), method, "/repos/acme/repo/issues/7", "token", nil, &result)
			if method == http.MethodGet && (err != nil || requests != 2) {
				t.Fatalf("read did not retry: %v requests=%d", err, requests)
			}
			if method == http.MethodPost && (err == nil || requests != 1) {
				t.Fatalf("mutation retried: %v requests=%d", err, requests)
			}
		})
	}
}
