package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestRevalidatorFetchesCurrentPullRequestState(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/repos/acme/widget/pulls/63" {
			t.Errorf("path = %q", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer github-token" {
			t.Error("missing GitHub bearer token")
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"number":63,"state":"open","updated_at":"2026-09-04T09:02:00Z","head":{"ref":"dirigent/issue-63","sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}`))
	}))
	defer server.Close()

	revalidator, err := NewRevalidator(server.URL, "github-token")
	if err != nil {
		t.Fatal(err)
	}
	target := workerapi.ResourceTarget{
		Repository:       "acme/widget",
		Kind:             "pull_request",
		Number:           pointer(int64(63)),
		ObservedBaseline: "pull_request:63:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	if err := revalidator.Revalidate(context.Background(), target); err != nil {
		t.Fatal(err)
	}

	target.ObservedBaseline = "pull_request:63:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := revalidator.Revalidate(context.Background(), target); !errors.Is(err, ErrStaleResource) {
		t.Fatalf("stale result = %v", err)
	}
}

func TestRevalidatorNormalizesClosedAndReadyIssueState(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/acme/widget/pulls/64":
			_, _ = response.Write([]byte(`{"number":64,"state":"closed","updated_at":"2026-09-04T09:02:00Z","head":{"ref":"dirigent/issue-64","sha":"cccccccccccccccccccccccccccccccccccccccc"}}`))
		case "/repos/acme/widget/issues/65":
			_, _ = response.Write([]byte(`{"number":65,"state":"open","title":"Implement","body":"Bounded spec","updated_at":"2026-09-04T09:03:00Z","labels":[{"name":"dirigent:ready"}]}`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	revalidator, err := NewRevalidator(server.URL, "github-token")
	if err != nil {
		t.Fatal(err)
	}

	for _, target := range []workerapi.ResourceTarget{
		{Repository: "acme/widget", Kind: "pull_request", Number: pointer(int64(64)), ObservedBaseline: "pull_request:64:closed_or_unselected"},
		{Repository: "acme/widget", Kind: "issue", Number: pointer(int64(65)), ObservedBaseline: "issue:65:a2fa096cd7ce7c3204700dbaa70417b49fd935f33daf642199ea7aa6a959b01e"},
	} {
		if err := revalidator.Revalidate(context.Background(), target); err != nil {
			t.Errorf("revalidate %#v: %v", target, err)
		}
	}
}

func TestRevalidatorChecksRepositoryHeadAndRefetchesStartupTriggers(t *testing.T) {
	requests := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests = append(requests, request.URL.Path)
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/acme/widget":
			_, _ = response.Write([]byte(`{"default_branch":"main"}`))
		case "/repos/acme/widget/commits/main":
			_, _ = response.Write([]byte(`{"sha":"dddddddddddddddddddddddddddddddddddddddd"}`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	revalidator, err := NewRevalidator(server.URL, "github-token")
	if err != nil {
		t.Fatal(err)
	}

	current := workerapi.ResourceTarget{
		Repository:       "acme/widget",
		DefaultBranch:    "main",
		Kind:             "repository",
		ObservedBaseline: "repository:dddddddddddddddddddddddddddddddddddddddd",
	}
	if err := revalidator.Revalidate(context.Background(), current); err != nil {
		t.Fatal(err)
	}
	current.ObservedBaseline = "repository:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	if err := revalidator.Revalidate(context.Background(), current); !errors.Is(err, ErrStaleResource) {
		t.Fatalf("stale repository result = %v", err)
	}
	startup := current
	startup.ObservedBaseline = "startup:2026-09-04T09:00:00.000000Z"
	if err := revalidator.Revalidate(context.Background(), startup); err != nil {
		t.Fatal(err)
	}
	if requests[len(requests)-1] != "/repos/acme/widget" {
		t.Fatalf("startup requests = %#v", requests)
	}
}

func pointer[T any](value T) *T {
	return &value
}

// A comment, label, bot review or check run moves updated_at without changing
// anything an attempt used. Only the head, the specification, or losing
// eligibility makes the attempt stale.
func TestUnrelatedActivityDoesNotMakeAnAttemptStale(t *testing.T) {
	head, moved := strings.Repeat("a", 40), strings.Repeat("b", 40)
	pull := map[string]any{"number": 63, "state": "open", "updated_at": "2026-09-04T09:02:00Z", "labels": []any{}, "head": map[string]any{"ref": "dirigent/issue-63", "sha": head}}
	issue := map[string]any{"number": 65, "state": "open", "title": "Implement", "body": "Bounded spec", "updated_at": "2026-09-04T09:03:00Z", "labels": []any{map[string]any{"name": "dirigent:ready"}}}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/acme/widget/pulls/63":
			json.NewEncoder(response).Encode(pull)
		case "/repos/acme/widget/issues/65":
			json.NewEncoder(response).Encode(issue)
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	revalidator, err := NewRevalidator(server.URL, "github-token")
	if err != nil {
		t.Fatal(err)
	}
	pullTarget := workerapi.ResourceTarget{Repository: "acme/widget", Kind: "pull_request", Number: pointer(int64(63)), ObservedBaseline: "pull_request:63:" + head}
	issueTarget := workerapi.ResourceTarget{Repository: "acme/widget", Kind: "issue", Number: pointer(int64(65)), ObservedBaseline: issueBaseline(65, "Implement", "Bounded spec")}
	check := func(name string, target workerapi.ResourceTarget, stale bool) {
		t.Helper()
		if err := revalidator.Revalidate(context.Background(), target); errors.Is(err, ErrStaleResource) != stale || err != nil && !stale {
			t.Fatalf("%s: stale=%v, got %v", name, stale, err)
		}
	}
	// A bot comment, a label and a later check run touch both resources.
	pull["updated_at"], pull["labels"] = "2026-09-04T10:30:00Z", []any{map[string]any{"name": "needs-review"}}
	issue["updated_at"] = "2026-09-04T10:30:00Z"
	issue["labels"] = []any{map[string]any{"name": "dirigent:ready"}, map[string]any{"name": "backend"}}
	check("PR with unrelated activity", pullTarget, false)
	check("issue with unrelated activity", issueTarget, false)

	pull["head"].(map[string]any)["sha"] = moved
	check("PR head moved", pullTarget, true)
	pull["head"].(map[string]any)["sha"], pull["state"] = head, "closed"
	check("PR closed", pullTarget, true)

	issue["body"] = "A different spec"
	check("issue body edited", issueTarget, true)
	issue["body"], issue["title"] = "Bounded spec", "Implement differently"
	check("issue title edited", issueTarget, true)
	issue["title"], issue["labels"] = "Implement", []any{map[string]any{"name": "backend"}}
	check("issue no longer ready", issueTarget, true)
	issue["labels"], issue["state"] = []any{map[string]any{"name": "dirigent:ready"}}, "closed"
	check("issue closed", issueTarget, true)
}
