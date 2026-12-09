package githubapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestObserverCapturesOneBoundedTargetedPullRequestSnapshot(t *testing.T) {
	requests := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests = append(requests, request.URL.RequestURI())
		if request.Header.Get("Authorization") != "Bearer read-only-token" {
			t.Error("missing GitHub bearer token")
		}
		if request.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Error("missing GitHub API version")
		}
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/acme/widget/pulls/36":
			_, _ = response.Write([]byte(`{
				"number":36,"title":"Targeted observation","html_url":"https://github.com/acme/widget/pull/36",
				"state":"open","updated_at":"2026-09-04T09:02:00Z","draft":false,
				"mergeable":true,"mergeable_state":"clean",
				"head":{"ref":"dirigent/issue-36","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repo":{"full_name":"acme/fork"}},
				"base":{"ref":"main","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","repo":{"full_name":"acme/widget"}}
			}`))
		case "/repos/acme/widget/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/check-runs":
			_, _ = response.Write([]byte(`{"check_runs":[
				{"status":"completed","conclusion":"success"},
				{"status":"completed","conclusion":"failure"},
				{"status":"in_progress","conclusion":null},
				{"status":"completed","conclusion":"skipped"}
			]}`))
		case "/repos/acme/widget/pulls/36/reviews":
			_, _ = response.Write([]byte(`[
				{"state":"APPROVED"},{"state":"CHANGES_REQUESTED"},
				{"state":"COMMENTED"},{"state":"DISMISSED"}
			]`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()

	observer, err := NewObserver(server.URL, "read-only-token")
	if err != nil {
		t.Fatal(err)
	}
	startedAt := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	completedAt := startedAt.Add(125 * time.Millisecond)
	times := []time.Time{startedAt, completedAt}
	observer.now = func() time.Time {
		value := times[0]
		times = times[1:]
		return value
	}
	target := workerapi.ResourceTarget{
		Repository:       "acme/widget",
		Kind:             "pull_request",
		Number:           pointer(int64(36)),
		ObservedBaseline: "pull_request:36:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}

	observation, err := observer.Observe(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if observation.Number != 36 || observation.HeadSHA != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ||
		observation.BaseSHA != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || observation.BaseRef != "main" ||
		observation.Draft || !observation.Fork || observation.Mergeable == nil || !*observation.Mergeable || observation.MergeState != "clean" {
		t.Fatalf("observation = %#v", observation)
	}
	if observation.Checks != (CheckSummary{Total: 4, Successful: 1, Failed: 1, Pending: 1, Skipped: 1}) {
		t.Fatalf("checks = %#v", observation.Checks)
	}
	if observation.Reviews != (ReviewSummary{Total: 4, Approved: 1, ChangesRequested: 1, Commented: 1, Dismissed: 1}) {
		t.Fatalf("reviews = %#v", observation.Reviews)
	}
	if !observation.StartedAt.Equal(startedAt) || !observation.CompletedAt.Equal(completedAt) {
		t.Fatalf("timing = %s to %s", observation.StartedAt, observation.CompletedAt)
	}
	wantRequests := []string{
		"/repos/acme/widget/pulls/36",
		"/repos/acme/widget/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/check-runs?page=1&per_page=100",
		"/repos/acme/widget/pulls/36/reviews?page=1&per_page=100",
	}
	if !reflect.DeepEqual(requests, wantRequests) {
		t.Fatalf("requests = %#v", requests)
	}
}

func TestObserverRejectsAStaleClaimBeforeFetchingRelatedState(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests++
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{
			"number":36,"state":"open","updated_at":"2026-09-04T09:03:00Z",
			"head":{"ref":"dirigent/issue-36","sha":"cccccccccccccccccccccccccccccccccccccccc"},
			"base":{"ref":"main","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
		}`))
	}))
	defer server.Close()
	observer, err := NewObserver(server.URL, "read-only-token")
	if err != nil {
		t.Fatal(err)
	}
	target := workerapi.ResourceTarget{
		Repository:       "acme/widget",
		Kind:             "pull_request",
		Number:           pointer(int64(36)),
		ObservedBaseline: "pull_request:36:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	_, err = observer.Observe(context.Background(), target)
	if !errors.Is(err, ErrStaleResource) || requests != 1 {
		t.Fatalf("error = %v, requests = %d", err, requests)
	}
}

func BenchmarkObserverCapturesTargetedSnapshot(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/acme/widget/pulls/36":
			_, _ = response.Write([]byte(`{
				"number":36,"title":"Targeted observation","html_url":"https://github.com/acme/widget/pull/36",
				"state":"open","updated_at":"2026-09-04T09:02:00Z","draft":false,
				"mergeable":true,"mergeable_state":"clean",
				"head":{"ref":"dirigent/issue-36","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repo":{"full_name":"acme/widget"}},
				"base":{"ref":"main","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","repo":{"full_name":"acme/widget"}}
			}`))
		case "/repos/acme/widget/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/check-runs":
			_, _ = response.Write([]byte(`{"check_runs":[{"status":"completed","conclusion":"success"}]}`))
		case "/repos/acme/widget/pulls/36/reviews":
			_, _ = response.Write([]byte(`[{"state":"APPROVED"}]`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	observer, err := NewObserver(server.URL, "read-only-token")
	if err != nil {
		b.Fatal(err)
	}
	target := workerapi.ResourceTarget{
		Repository:       "acme/widget",
		Kind:             "pull_request",
		Number:           pointer(int64(36)),
		ObservedBaseline: "pull_request:36:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := observer.Observe(context.Background(), target); err != nil {
			b.Fatal(err)
		}
	}
}
