package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestGitHubRequestFailuresReportDistinctActionableOutcomes(t *testing.T) {
	endpoint := "repos/{owner}/{repo}/check-runs/{id}/annotations"
	for _, fixture := range []struct {
		failure  githubapi.HTTPFailure
		category workerapi.FailureCategory
		code     string
		action   string
	}{
		{githubapi.HTTPFailure{Status: 401, Message: "Bad credentials"}, workerapi.FailurePermissionDenied, "github_authentication_failed", "credential"},
		{githubapi.HTTPFailure{Status: 403, Message: "Resource not accessible by integration", Permission: "checks=read"}, workerapi.FailurePermissionDenied, "github_permission_denied", "Grant the GitHub App the checks=read permission"},
		{githubapi.HTTPFailure{Status: 403, Message: "Resource not accessible by integration"}, workerapi.FailurePermissionDenied, "github_permission_denied", "installation access"},
		{githubapi.HTTPFailure{Status: 404, Message: "Not Found"}, workerapi.FailurePermissionDenied, "github_resource_not_found", "still exists"},
		{githubapi.HTTPFailure{Status: 422, Message: "Validation Failed"}, workerapi.FailureSafetyCheckFailed, "github_request_rejected", "Resolve the rejection"},
		{githubapi.HTTPFailure{Status: 429, Transient: true, Message: "API rate limit exceeded"}, workerapi.FailureGitHub, "github_rate_limited", "retries automatically"},
		{githubapi.HTTPFailure{Status: 403, Transient: true, Message: "You have exceeded a secondary rate limit"}, workerapi.FailureGitHub, "github_rate_limited", "retries automatically"},
		{githubapi.HTTPFailure{Status: 409, Message: "Conflict"}, workerapi.FailurePermissionDenied, "github_request_failed", "Resolve the GitHub response"},
	} {
		fixture.failure.Method, fixture.failure.Endpoint = "GET", endpoint
		t.Run(fmt.Sprintf("%d %s", fixture.failure.Status, fixture.code), func(t *testing.T) {
			wrapped := fmt.Errorf("read CI context: %w", &fixture.failure)
			want := fmt.Sprintf("GET %s returned HTTP %d: %s", endpoint, fixture.failure.Status, fixture.failure.Message)
			for name, mapped := range map[string]error{
				"care":        careFailure(wrapped),
				"maintenance": maintenanceFailure(wrapped),
				"observation": observationFailure(wrapped, "Resource verification failed"),
				"issue":       automaticIssueFailure(wrapped, "snapshot"),
			} {
				var execution *scheduler.ExecutionFailure
				if !errors.As(mapped, &execution) {
					t.Fatalf("%s: unclassified %v", name, mapped)
				}
				failure := execution.Failure
				if failure.Category != fixture.category || failure.Code != fixture.code || !strings.Contains(failure.Message, want) || !strings.Contains(failure.Action, fixture.action) || !errors.Is(execution.Cause, wrapped) {
					t.Fatalf("%s: failure = %+v cause = %v", name, failure, execution.Cause)
				}
			}
			implementation := implementationFailure(wrapped, "Implementation failed")
			if implementation.Category != fixture.category || implementation.Code != fixture.code || !strings.Contains(implementation.Action, fixture.action) {
				t.Fatalf("implementation: failure = %+v", implementation)
			}
		})
	}
}

func TestGitHubPermissionFailureNamesThePermissionInTheReportedSummary(t *testing.T) {
	failure, ok := githubRequestFailure(&githubapi.HTTPFailure{Status: 403, Method: "GET", Endpoint: "repos/{owner}/{repo}/check-runs/{id}/annotations", Message: "Resource not accessible by integration", Permission: "checks=read"})
	if !ok {
		t.Fatal("permission failure was not classified")
	}
	summary := failure.Message + ": " + failure.Action
	for _, part := range []string{"HTTP 403", "GET repos/{owner}/{repo}/check-runs/{id}/annotations", "Resource not accessible by integration", "checks=read"} {
		if !strings.Contains(summary, part) {
			t.Fatalf("summary %q lacks %q", summary, part)
		}
	}
	if _, ok := githubRequestFailure(&githubapi.HTTPFailure{Status: 503, Transient: true}); ok {
		t.Fatal("transient server failure became terminal")
	}
}

func TestTransientGitHubFailureDefersPRCareWithoutLocalCause(t *testing.T) {
	for _, status := range []int{500, 502, 408} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			wrapped := fmt.Errorf("observe checks: %w", &githubapi.HTTPFailure{Status: status, Transient: true, Method: "GET", Endpoint: "repos/{owner}/{repo}/commits/{sha}/check-runs"})
			for name, mapped := range map[string]error{"maintenance": maintenanceFailure(wrapped), "pull request": pullRequestFailure(wrapped)} {
				var execution *scheduler.ExecutionFailure
				if !errors.As(mapped, &execution) {
					t.Fatalf("%s: unclassified %v", name, mapped)
				}
				failure := execution.Failure
				if failure.Category != workerapi.FailureGitHub || failure.Code != "github_unavailable" || !strings.Contains(failure.Message, "GitHub was temporarily unavailable") || !strings.Contains(failure.Message, "commits/{sha}/check-runs") || strings.Contains(failure.Action, "local") {
					t.Fatalf("%s: failure = %+v", name, failure)
				}
				if until := time.Until(execution.AvailableAt); until <= 0 || until > 2*time.Minute {
					t.Fatalf("%s: outage did not defer to a short recheck: %v", name, execution.AvailableAt)
				}
			}
		})
	}
	rateLimited := maintenanceFailure(&githubapi.HTTPFailure{Status: 429, Transient: true})
	var execution *scheduler.ExecutionFailure
	if !errors.As(rateLimited, &execution) || execution.Failure.Code != "github_rate_limited" || execution.AvailableAt.IsZero() {
		t.Fatalf("rate limit did not defer: %+v", rateLimited)
	}
}

func TestQuotaWaitOutcomeNamesRateLimitRemainingAndReset(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "7")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		fmt.Fprint(w, `[]`)
	}))
	defer server.Close()
	observer, _ := githubapi.NewObserver(server.URL, "read-only")
	_, err := observer.DiscoverPullRequests(context.Background(), "acme/repo")
	var execution *scheduler.ExecutionFailure
	if !errors.As(pullRequestFailure(err), &execution) {
		t.Fatalf("quota wait unclassified: %v", err)
	}
	failure := execution.Failure
	if failure.Code != "github_rate_limited" || strings.Contains(failure.Message, "temporarily unavailable") {
		t.Fatalf("failure = %+v", failure)
	}
	for _, part := range []string{"GitHub rate limit", "7 requests remaining", "resets at " + reset.UTC().Format(time.RFC3339)} {
		if !strings.Contains(failure.Message, part) || !strings.Contains(execution.Cause.Error(), part) {
			t.Fatalf("outcome %q / cause %q lacks %q", failure.Message, execution.Cause.Error(), part)
		}
	}
	if execution.AvailableAt.Before(reset.Add(-time.Second)) {
		t.Fatalf("quota wait ended before reset: %v", execution.AvailableAt)
	}
}
