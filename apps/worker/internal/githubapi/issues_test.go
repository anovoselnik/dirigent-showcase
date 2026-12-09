package githubapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestIssueDiscoveryPriorityAndContentFreshness(t *testing.T) {
	updated, body := "2026-09-21T10:00:00Z", "Implement the feature"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var value any
		switch r.URL.Path {
		case "/repos/owner/repo/issues":
			if r.URL.Query().Get("labels") != "dirigent:ready" || r.URL.Query().Get("per_page") != "100" {
				t.Error("issue inventory lost selection or pagination bounds")
			}
			value = []any{
				map[string]any{"number": 20, "labels": []any{map[string]string{"name": "priority:2"}}},
				map[string]any{"number": 30, "labels": []any{map[string]string{"name": "priority:1"}}},
				map[string]any{"number": 1, "pull_request": map[string]any{}},
			}
		case "/repos/owner/repo/issues/30":
			value = map[string]any{"number": 30, "title": "Feature", "body": body, "state": "open", "updated_at": updated}
		case "/repos/owner/repo":
			value = map[string]string{"default_branch": "main"}
		case "/repos/owner/repo/commits/main":
			value = map[string]string{"sha": strings.Repeat("a", 40)}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(value)
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "read-token")
	issues, err := provider.DiscoverIssues(context.Background(), "owner/repo")
	if err != nil || len(issues) != 2 || issues[0].Number != 30 || issues[1].Number != 20 {
		t.Fatalf("priority/PR filtering: %+v %v", issues, err)
	}
	number := int64(30)
	target := workerapi.ResourceTarget{Repository: "owner/repo", Kind: "issue", Number: &number}
	initial, err := provider.ObserveIssueTarget(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	updated = "2026-09-22T10:00:00Z"
	metadata, err := provider.ObserveIssueTarget(context.Background(), target)
	if err != nil || initial.Baseline != metadata.Baseline {
		t.Fatalf("metadata invalidated specification: %v", err)
	}
	body = "Changed requirement"
	changed, err := provider.ObserveIssueTarget(context.Background(), target)
	if err != nil || initial.Baseline == changed.Baseline {
		t.Fatalf("changed specification retained its identity: %v", err)
	}
}

func TestConfiguredPRPrerequisiteRequiresCurrentHeadCare(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/pulls/") {
			json.NewEncoder(w).Encode(map[string]any{"number": 2, "state": "open", "draft": false, "mergeable": true, "mergeable_state": "clean", "head": map[string]string{"sha": strings.Repeat("a", 40)}})
		} else {
			json.NewEncoder(w).Encode([]any{})
		}
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "read-token")
	number, prerequisite := int64(1), int64(2)
	target := workerapi.ResourceTarget{Repository: "owner/repo", Kind: "issue", Number: &number}
	control := &workerv1.TaskControl{Dependencies: []workerv1.IssueDependency{{Prerequisite: workerv1.ControlResource{Kind: "pull_request", Number: &prerequisite}, Dependent: workerv1.ControlResource{Kind: "issue", Number: &number}, Policy: "ready"}}}
	for _, head := range []string{"", strings.Repeat("b", 40), strings.Repeat("a", 40)} {
		control.Tasks = []workerv1.WorkerTaskState{{ResourceKind: "pull_request", Number: 2, Status: "completed", ObservedHead: &head, Outcome: &workerv1.TaskOutcome{Care: &workerv1.CareOutcome{Outcome: "ready"}}}}
		err := provider.CheckPrerequisites(context.Background(), target, "", control)
		if (err == nil) != (head == strings.Repeat("a", 40)) {
			t.Fatalf("head %q prerequisite: %v", head, err)
		}
	}
	for _, policy := range []workerv1.IssueDependencyPolicy{"succeeded", "ready"} {
		control.Dependencies[0].Policy = policy
		for _, scenario := range []string{"blocked_task", "blocked_care", "handoff", "running", "deferred_ready"} {
			report := &control.Tasks[0]
			report.Status = "completed"
			report.Outcome.Care.Outcome = "ready"
			report.Outcome.Handoff = nil
			switch scenario {
			case "blocked_task":
				report.Status = "blocked"
			case "blocked_care":
				report.Outcome.Care.Outcome = "blocked"
			case "handoff":
				text := "Needs your input"
				report.Outcome.Handoff = &workerv1.OutcomeHandoff{UnresolvedAction: &text}
			case "running":
				report.Status = "running"
			case "deferred_ready":
				report.Status = "deferred"
			}
			err := provider.CheckPrerequisites(context.Background(), target, "", control)
			if (err == nil) != (scenario == "deferred_ready") {
				t.Fatalf("%s/%s: %v", policy, scenario, err)
			}
		}
	}

}
