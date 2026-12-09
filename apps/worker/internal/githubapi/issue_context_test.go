package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestIssueContextResolvesPrivateParentAndPlanningWithControllerReads(t *testing.T) {
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer controller-read-secret" {
			t.Error("specification must use authorized controller reads")
		}
		var response any
		switch r.URL.Path {
		case "/repos/acme/repo/issues/30":
			response = map[string]any{"number": 30, "title": "Private parent PRD", "body": "Parent constraints. Incidental child #99.\nPlanning: https://github.com/acme/plans/issues/29", "state": "closed"}
		case "/repos/acme/plans/issues/29":
			response = map[string]any{"number": 29, "title": "Private plan", "body": "Required plan constraints", "state": "open"}
		default:
			t.Errorf("unexpected spec read: %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "unused")
	provider.TokenSource = testReadTokenSource{token: func(context.Context) (string, error) { return "controller-read-secret", nil }}
	number := int64(48)
	resolved, err := provider.IssueContext(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "acme/repo"}, IssueSnapshot{Number: 48, Title: "Child slice", Body: "Implement only this slice.\nParent PRD: #30\nPlanning: https://github.com/acme/plans/issues/29"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Child slice", "Parent constraints", "Required plan constraints", "spec:https://github.com/acme/repo/issues/48", "spec:https://github.com/acme/repo/issues/30", "spec:https://github.com/acme/plans/issues/29"} {
		if !strings.Contains(resolved.Text, want) {
			t.Errorf("missing %q from context: %s", want, resolved.Text)
		}
	}
	if reads != 2 || len(resolved.References) != 3 || strings.Contains(resolved.Text, "controller-read-secret") {
		t.Fatalf("reads=%d context=%+v", reads, resolved)
	}
}

func TestIssueContextPreservesLargeSourcesWithinBundleBudget(t *testing.T) {
	// A real parent PRD was roughly 44 KB: larger than the old per-source
	// allowance, but still within the complete serialized context budget.
	body := strings.Repeat("Requirement. ", 3600) + "Final requirement must survive."
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !linked || r.URL.Path != "/repos/acme/repo/issues/30" {
					t.Errorf("unexpected specification read: %s", r.URL.Path)
				}
				json.NewEncoder(w).Encode(map[string]any{"number": 30, "title": "Large parent", "body": body, "state": "open"})
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "controller-read")
			number := int64(48)
			childBody := body
			if linked {
				childBody = "Implement the child slice.\nParent: #30"
			}
			result, err := provider.IssueContext(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "acme/repo"}, IssueSnapshot{Number: 48, Body: childBody})
			if err != nil {
				t.Fatal(err)
			}
			var payload struct {
				Issue  specIssue   `json:"issue"`
				Issues []specIssue `json:"resolved_issues"`
			}
			if err := json.Unmarshal([]byte(result.Text), &payload); err != nil {
				t.Fatal(err)
			}
			actual := payload.Issue.Body
			if linked {
				if len(payload.Issues) != 1 {
					t.Fatal("parent context missing")
				}
				actual = payload.Issues[0].Body
			}
			if actual != body || len(result.Text) > 48<<10 {
				t.Fatal("source truncated or serialized bundle exceeded its existing budget")
			}
		})
	}
}

func TestIssueContextFailsClosedWithBoundedSourceIdentity(t *testing.T) {
	for _, fixture := range []struct {
		name, body, parentBody, reason string
		status, reads                  int
	}{
		{name: "missing", body: "Parent: #30", status: 404, reads: 1, reason: "HTTP 404"},
		{name: "unauthorized", body: "Parent: #30", status: 401, reads: 1, reason: "HTTP 401"},
		{name: "forbidden", body: "Parent: #30", status: 403, reads: 1, reason: "HTTP 403"},
		{name: "unsupported", body: "Planning: https://example.com/private-plan", reason: "unsupported"},
		{name: "mixed relative link", body: "Planning: #30 and [required design](docs/design.md)", reason: "unsupported"},
		{name: "mixed unsupported scheme", body: "Planning: #30 and ftp://example.com/plan", reason: "unsupported"},
		{name: "missing declaration", body: "Parent PRD:", reason: "missing declared"},
		{name: "unsupported nested", body: "Parent: #30", parentBody: "Planning: [plan](docs/plan.md)", reads: 1, reason: "unsupported"},
		{name: "cycle to child", body: "Parent: #30", parentBody: "Parent: #48", reads: 1, reason: "cyclic"},
		{name: "cycle to self", body: "Parent: #30", parentBody: "Parent: #30", reads: 1, reason: "cyclic"},
		{name: "oversized child", body: strings.Repeat("x", 49<<10), reason: "size bound"},
		{name: "oversized parent", body: "Parent: #30", parentBody: strings.Repeat("x", 49<<10), reads: 1, reason: "size bound"},
		{name: "oversized response", body: "Parent: #30", parentBody: strings.Repeat("x", 4<<20), reads: 1, reason: "response size bound"},
		{name: "oversized bundle", body: strings.Repeat("x", 25<<10) + "\nParent: #30", parentBody: strings.Repeat("x", 25<<10), reads: 1, reason: "48 KiB"},
		{name: "encoded size", body: strings.Repeat("<", 9000), reason: "48 KiB"},
		{name: "encoded parent size", body: "Parent: #30", parentBody: strings.Repeat("<", 9000), reads: 1, reason: "48 KiB"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				if r.Method != "GET" || r.URL.Path != "/repos/acme/repo/issues/30" {
					t.Errorf("unexpected read %s %s", r.Method, r.URL.Path)
				}
				if fixture.status != 0 {
					w.WriteHeader(fixture.status)
					fmt.Fprint(w, "controller-read-secret")
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"number": 30, "title": "Parent", "body": fixture.parentBody, "state": "open"})
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "controller-read-secret")
			number := int64(48)
			result, err := provider.IssueContext(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "acme/repo"}, IssueSnapshot{Number: 48, Body: fixture.body})
			if !errors.Is(err, ErrIncompleteSpec) || !strings.Contains(err.Error(), fixture.reason) || !strings.Contains(err.Error(), "https://github.com/acme/repo/issues/") || len(err.Error()) > 400 || strings.Contains(err.Error(), "controller-read-secret") || result.Text != "" || len(result.References) != 0 || reads != fixture.reads {
				t.Fatalf("context=%+v err=%v reads=%d", result, err, reads)
			}
		})
	}
}

func TestIssueContextBoundsReferenceDepthAndCount(t *testing.T) {
	for _, fixture := range []struct {
		name, body, reason string
		chain              bool
		reads              int
	}{
		{name: "depth", body: "Parent: #1", chain: true, reason: "depth exceeds 4", reads: 4},
		{name: "count", body: "Planning: #1 #2 #3 #4 #5 #6 #7 #8 #9", reason: "more than 8", reads: 8},
		{name: "at count limit", body: "Planning: #1 #2 #3 #4 #5 #6 #7 #8", reads: 8},
		{name: "plan prose", body: "## Plan\n1. Add the resolver\n2. Add tests", reads: 0},
		{name: "spec prose", body: "## Spec\nThe child must expose the existing constraints.", reads: 0},
		{name: "plan link", body: "## Plan\n#1", reads: 1},
		{name: "incidental", body: "Human prerequisites #99. Refs #100.", reads: 0},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				number, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/repos/acme/repo/issues/"))
				body := "Parent requirements"
				if fixture.chain {
					body = fmt.Sprintf("Parent: #%d", number+1)
				}
				json.NewEncoder(w).Encode(map[string]any{"number": number, "title": "Spec", "body": body, "state": "open"})
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "controller-read")
			number := int64(48)
			result, err := provider.IssueContext(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "acme/repo"}, IssueSnapshot{Number: 48, Body: fixture.body})
			if fixture.reason != "" {
				if !errors.Is(err, ErrIncompleteSpec) || !strings.Contains(err.Error(), fixture.reason) || result.Text != "" {
					t.Fatalf("context=%+v err=%v", result, err)
				}
			} else if err != nil || len(result.References) != reads+1 {
				t.Fatalf("context=%+v err=%v", result, err)
			}
			if reads != fixture.reads {
				t.Fatalf("reads=%d want=%d", reads, fixture.reads)
			}
		})
	}
}

func TestIssueContextPreservesTransientProviderFailures(t *testing.T) {
	for _, status := range []int{408, 429, 500, 503, 403} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if status == 403 {
					w.Header().Set("X-RateLimit-Remaining", "0")
				}
				w.WriteHeader(status)
				fmt.Fprint(w, "controller-read-secret")
			}))
			defer server.Close()
			provider, _ := NewIssueProvider(server.URL, "controller-read-secret")
			number := int64(48)
			result, err := provider.IssueContext(context.Background(), workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "acme/repo"}, IssueSnapshot{Number: 48, Body: "Parent: #30"})
			var failure *HTTPFailure
			if !errors.As(err, &failure) || !failure.Transient || failure.Status != status || errors.Is(err, ErrIncompleteSpec) || strings.Contains(err.Error(), "controller-read-secret") || result.Text != "" {
				t.Fatalf("context=%+v err=%v", result, err)
			}
		})
	}
}
