package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/google/uuid"
)

func TestPublicationConflictWaitsOnItsIssueWithoutFailingObservation(t *testing.T) {
	base, closedHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{}}
	ready := []map[string]string{{"name": "dirigent:ready"}}
	var reports []workerv1.WorkerTaskReport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch path := r.URL.Path; {
		case path == "/worker/v1/sessions":
			w.WriteHeader(201)
			response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate}
		case strings.HasSuffix(path, "/tasks"):
			response = policy
		case strings.HasSuffix(path, "/task-reports"):
			var report workerv1.WorkerTaskReport
			json.NewDecoder(r.Body).Decode(&report)
			reports = append(reports, report)
			response = workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: report.Number, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3}
		case path == "/repos/owner/repo/issues":
			response = []any{map[string]any{"number": 48, "state": "open", "labels": ready}}
		case path == "/repos/owner/repo/issues/48":
			response = map[string]any{"number": 48, "state": "open", "title": "Implement", "labels": ready}
		case strings.HasSuffix(path, "/dependencies/blocked_by"):
			response = []any{}
		case path == "/repos/owner/repo":
			response = map[string]any{"default_branch": "main"}
		case path == "/repos/owner/repo/commits/main":
			response = map[string]any{"sha": base}
		case path == "/repos/owner/repo/git/ref/heads/dirigent/issue-48":
			// Someone's work may still be on the closed PR's branch.
			response = map[string]any{"object": map[string]any{"sha": closedHead}}
		case path == "/repos/owner/repo/pulls":
			response = []any{map[string]any{"number": 76, "state": "closed", "head": map[string]any{"ref": "dirigent/issue-48", "sha": closedHead, "repo": map[string]any{"full_name": "owner/repo"}}, "base": map[string]any{"ref": "main"}}}
		default:
			t.Errorf("unexpected request %s", path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	client, _ := workerapi.NewClient(server.URL, "fixture")
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	provider, _ := githubapi.NewIssueProvider(server.URL, "read")
	loop := &issueLoop{provider: provider, repository: "owner/repo"}
	attempt, err := loop.Next(context.Background(), session)
	if err != nil || attempt != nil {
		t.Fatalf("one conflicting issue failed observation: %v %v", attempt, err)
	}
	var waited *workerv1.WorkerTaskReport
	for i := range reports {
		if reports[i].Number == 48 && reports[i].Status == "deferred" {
			waited = &reports[i]
		}
	}
	if waited == nil || waited.Summary != "Branch dirigent/issue-48 still points at closed pull request #76; reopen #76 or delete the branch to implement the issue again" || waited.FailureCode != nil {
		t.Fatalf("conflicting issue did not wait with its reason: %+v", reports)
	}
}

func TestLabelRemovalAfterManualAttemptSettlesIssue(t *testing.T) {
	for _, status := range []workerv1.WorkerTaskStateStatus{"completed", "interrupted"} {
		t.Run(string(status), func(t *testing.T) {
			// Rails reports a task as automatic once its manual attempt has
			// finished; the unlabel event wakes the issue for observation.
			base, number := strings.Repeat("a", 40), int64(137)
			task := workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: number, Status: status, RetryLimit: 3, Manual: false}
			events := []workerv1.RepositoryEventHint{{ResourceKind: "issue", Number: &number, Cursor: 9}}
			policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{task}, Events: &events}
			var reports []workerv1.WorkerTaskReport
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var response any
				switch path := r.URL.Path; {
				case path == "/worker/v1/sessions":
					w.WriteHeader(201)
					response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate}
				case strings.HasSuffix(path, "/tasks"):
					response = policy
				case strings.HasSuffix(path, "/task-reports"):
					var report workerv1.WorkerTaskReport
					json.NewDecoder(r.Body).Decode(&report)
					reports = append(reports, report)
					response = workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: task.TaskId, Number: report.Number, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3}
				case path == "/repos/owner/repo/issues":
					response = []any{}
				case path == "/repos/owner/repo/issues/137":
					response = map[string]any{"number": 137, "state": "open", "title": "Split into slices", "labels": []any{}}
				case path == "/repos/owner/repo":
					response = map[string]any{"default_branch": "main"}
				case path == "/repos/owner/repo/commits/main":
					response = map[string]any{"sha": base}
				default:
					t.Errorf("unexpected request %s", path)
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			client, _ := workerapi.NewClient(server.URL, "fixture")
			session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
			if err != nil {
				t.Fatal(err)
			}
			provider, _ := githubapi.NewIssueProvider(server.URL, "read")
			loop := &issueLoop{provider: provider, repository: "owner/repo"}
			attempt, err := loop.Next(context.Background(), session)
			if err != nil || attempt != nil {
				t.Fatalf("label removal after a manual attempt retried the issue: %v %v", attempt, err)
			}
			if len(reports) == 0 {
				t.Fatal("issue was neither settled nor reported")
			}
			last := reports[len(reports)-1]
			if last.Number != 137 || last.EventCursor == nil || *last.EventCursor != 9 || last.Status != "completed" || last.Selected == nil || *last.Selected {
				t.Fatalf("issue was not settled as ineligible: %+v", reports)
			}
		})
	}
}

func TestMarkdownBlockedByListIsWarnedBeforeTheAttemptStarts(t *testing.T) {
	base := strings.Repeat("a", 40)
	policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{}}
	ready := []map[string]string{{"name": "dirigent:ready"}}
	body := "## What to build\n\nThe slice.\n\n## Blocked by\n\n- #229 (needs the schema)\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch path := r.URL.Path; {
		case path == "/worker/v1/sessions":
			w.WriteHeader(201)
			response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate}
		case strings.HasSuffix(path, "/tasks"):
			response = policy
		case strings.HasSuffix(path, "/task-reports"):
			var report workerv1.WorkerTaskReport
			json.NewDecoder(r.Body).Decode(&report)
			response = workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: report.Number, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3}
		case path == "/repos/owner/repo/issues":
			response = []any{map[string]any{"number": 232, "state": "open", "labels": ready}}
		case path == "/repos/owner/repo/issues/232":
			response = map[string]any{"number": 232, "state": "open", "title": "Implement", "body": body, "labels": ready}
		case path == "/repos/owner/repo/issues/232/timeline":
			response = []any{}
		case strings.HasSuffix(path, "/dependencies/blocked_by"):
			response = []any{}
		case path == "/repos/owner/repo":
			response = map[string]any{"default_branch": "main"}
		case path == "/repos/owner/repo/commits/main":
			response = map[string]any{"sha": base}
		case path == "/repos/owner/repo/git/ref/heads/dirigent/issue-232":
			w.WriteHeader(404)
			response = map[string]any{"message": "Not Found"}
		case path == "/repos/owner/repo/pulls":
			response = []any{}
		default:
			t.Errorf("unexpected request %s", path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	client, _ := workerapi.NewClient(server.URL, "fixture")
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	provider, _ := githubapi.NewIssueProvider(server.URL, "read")
	var warnings []string
	loop := &issueLoop{provider: provider, repository: "owner/repo", warn: func(attempt *workerapi.TaskAttempt, message string) {
		if attempt == nil || *attempt.Target().Number != 232 {
			t.Errorf("warning attached to the wrong attempt: %v", attempt)
		}
		warnings = append(warnings, message)
	}}
	attempt, err := loop.Next(context.Background(), session)
	if err != nil || attempt == nil {
		t.Fatalf("markdown blocked-by list must not block the attempt: %v %v", attempt, err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "#229") || !strings.Contains(warnings[0], "Depends on: issue:N") {
		t.Fatalf("unsupported blocked-by list was not journaled before starting: %q", warnings)
	}
	if err := attempt.CheckCurrent(context.Background()); err != nil || len(warnings) != 1 {
		t.Fatalf("revalidation repeated the warning: %q %v", warnings, err)
	}
}

func TestReadyParentSpecWaitsWithItsReasonInsteadOfStarting(t *testing.T) {
	base := strings.Repeat("a", 40)
	policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{}}
	ready := []map[string]string{{"name": "dirigent:ready"}}
	var reports []workerv1.WorkerTaskReport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch path := r.URL.Path; {
		case path == "/worker/v1/sessions":
			w.WriteHeader(201)
			response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate}
		case strings.HasSuffix(path, "/tasks"):
			response = policy
		case strings.HasSuffix(path, "/task-reports"):
			var report workerv1.WorkerTaskReport
			json.NewDecoder(r.Body).Decode(&report)
			reports = append(reports, report)
			response = workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: report.Number, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3}
		case path == "/repos/owner/repo/issues":
			response = []any{map[string]any{"number": 268, "state": "open", "labels": ready}}
		case path == "/repos/owner/repo/issues/268":
			response = map[string]any{"number": 268, "state": "open", "title": "PRD", "body": "56 user stories", "labels": ready, "sub_issues_summary": map[string]int{"total": 0}}
		case path == "/repos/owner/repo/issues/268/timeline":
			slice := map[string]any{"number": 269, "body": "## Parent\n\n#268\n", "repository_url": "https://api.github.com/repos/owner/repo"}
			response = []any{map[string]any{"event": "cross-referenced", "source": map[string]any{"type": "issue", "issue": slice}}}
		case path == "/repos/owner/repo":
			response = map[string]any{"default_branch": "main"}
		case path == "/repos/owner/repo/commits/main":
			response = map[string]any{"sha": base}
		case path == "/repos/owner/repo/git/ref/heads/dirigent/issue-268":
			w.WriteHeader(404)
			response = map[string]any{"message": "Not Found"}
		case path == "/repos/owner/repo/pulls":
			response = []any{}
		default:
			t.Errorf("unexpected request %s", path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	client, _ := workerapi.NewClient(server.URL, "fixture")
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	provider, _ := githubapi.NewIssueProvider(server.URL, "read")
	loop := &issueLoop{provider: provider, repository: "owner/repo"}
	attempt, err := loop.Next(context.Background(), session)
	if err != nil || attempt != nil {
		t.Fatalf("parent spec was claimed for implementation: %v %v", attempt, err)
	}
	last := reports[len(reports)-1]
	if last.Number != 268 || last.Status != "deferred" || last.FailureCode != nil || !strings.Contains(last.Summary, "parent spec with 1 child issue (#269)") || !strings.Contains(last.Summary, "Remove dirigent:ready from #268") {
		t.Fatalf("parent spec was not skipped with its reason: %+v", reports)
	}
}

// completionFixture serves one published issue whose PR merged into the
// default branch unless it is still open, applying each accepted report to the
// task Rails returns.
type completionFixture struct {
	t        *testing.T
	policy   workerv1.TaskControl
	issue    string
	prOpen   bool
	starts   []workerv1.WorkerTaskReport
	reports  []workerv1.WorkerTaskReport
	consumed []int64
	reads    int
}

func newCompletionFixture(t *testing.T, publication workerv1.IssuePublicationIssueCompletionState, lastAttempt time.Time) *completionFixture {
	pr := int64(90)
	next := lastAttempt.Add(5 * time.Minute)
	task := workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: 48, Status: "completed", RetryLimit: 3, LastAttemptAt: &lastAttempt, NextCheckAt: &next,
		Publication: &workerv1.IssuePublication{Id: uuid.New(), Marker: "marker", Branch: "dirigent/issue-48", BaseRef: "main", HeadSha: strings.Repeat("a", 40), State: "published", PullRequestNumber: &pr, IssueCompletionState: publication}}
	return &completionFixture{t: t, issue: "closed", policy: workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{task}}}
}

func (f *completionFixture) hint(cursor int64) {
	number := int64(48)
	f.policy.Events = &[]workerv1.RepositoryEventHint{{ResourceKind: "issue", Number: &number, Cursor: cursor}}
}

func (f *completionFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var response any
	switch path := r.URL.Path; {
	case path == "/worker/v1/sessions":
		w.WriteHeader(201)
		response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": f.policy.Publication, "branch_update": f.policy.CarePolicy.BranchUpdate}
	case strings.HasSuffix(path, "/tasks"):
		response = f.policy
	case strings.HasSuffix(path, "/events"):
		var consumption workerv1.RepositoryEventConsumption
		json.NewDecoder(r.Body).Decode(&consumption)
		for _, event := range consumption.Events {
			f.consumed = append(f.consumed, event.Cursor)
		}
		f.policy.Events = nil
		w.WriteHeader(204)
		return
	case strings.HasSuffix(path, "/task-reports"):
		var report workerv1.WorkerTaskReport
		json.NewDecoder(r.Body).Decode(&report)
		f.reports = append(f.reports, report)
		task := &f.policy.Tasks[0]
		if report.Sequence == 1 {
			f.starts = append(f.starts, report)
			now := time.Now()
			task.LastAttemptAt = &now
		}
		task.Status, task.NextCheckAt, task.Publication = workerv1.WorkerTaskStateStatus(report.Status), report.NextCheckAt, report.Publication
		if report.Status != "running" && report.EventCursor != nil {
			f.consumed = append(f.consumed, *report.EventCursor)
			f.policy.Events = nil
		}
		response = *task
	case path == "/repos/owner/repo/issues":
		response = []any{}
	case path == "/repos/owner/repo/pulls/90":
		f.reads++
		response = map[string]any{"merged": !f.prOpen, "state": map[bool]string{true: "open", false: "closed"}[f.prOpen], "base": map[string]any{"ref": "main"}}
	case path == "/repos/owner/repo/issues/48":
		response = map[string]any{"number": 48, "state": f.issue, "state_reason": map[string]string{"closed": "completed", "open": "reopened"}[f.issue], "labels": []any{}}
	default:
		f.t.Errorf("unexpected request %s", path)
		w.WriteHeader(404)
		return
	}
	json.NewEncoder(w).Encode(response)
}

func (f *completionFixture) loop(t *testing.T) (*issueLoop, *workerapi.Session) {
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	client, _ := workerapi.NewClient(server.URL, "fixture")
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	provider, _ := githubapi.NewIssueProvider(server.URL, "read")
	return &issueLoop{provider: provider, repository: "owner/repo"}, session
}

func cycle(t *testing.T, loop *issueLoop, session *workerapi.Session, times int) {
	t.Helper()
	for i := 0; i < times; i++ {
		if attempt, err := loop.Next(context.Background(), session); err != nil || attempt != nil {
			t.Fatalf("cycle %d: %v %v", i, attempt, err)
		}
	}
}

func TestIssueCompletionIsRecordedOnceAndReopenObservedOnce(t *testing.T) {
	fixture := newCompletionFixture(t, "awaiting_merge", time.Now().Add(-time.Hour))
	loop, session := fixture.loop(t)
	cycle(t, loop, session, 10)
	if len(fixture.starts) != 1 {
		t.Fatalf("completion was attempted %d times across ten cycles: %+v", len(fixture.starts), fixture.reports)
	}
	last := fixture.reports[len(fixture.reports)-1]
	if last.Status != "completed" || last.Publication.IssueCompletionState != "completed" || last.NextCheckAt != nil {
		t.Fatalf("completion was not recorded as terminal: %+v", last)
	}

	fixture.issue = "open"
	fixture.hint(7)
	cycle(t, loop, session, 1)
	if len(fixture.starts) != 2 || fixture.starts[1].EventCursor == nil || *fixture.starts[1].EventCursor != 7 {
		t.Fatalf("reopen did not produce exactly one observation for its hint: %+v", fixture.starts)
	}
	last = fixture.reports[len(fixture.reports)-1]
	if last.Publication.IssueCompletionState != "recovery_required" || len(fixture.consumed) == 0 || fixture.policy.Events != nil {
		t.Fatalf("reopened issue was not handled as recovery: %+v consumed %v", last, fixture.consumed)
	}
	cycle(t, loop, session, 5)
	if len(fixture.starts) != 2 {
		t.Fatalf("reopened issue was re-attempted without a hint: %+v", fixture.starts)
	}
}

// On 2026-11-13 an issue's merge-ready PR was rechecked every five minutes
// overnight until the issue reached its automatic attempt bound. The merge wait
// now rechecks slowly; closing the PR or issue sends a hint that wakes it.
func TestMergeWaitRechecksSlowlyAndWakesOnHint(t *testing.T) {
	fixture := newCompletionFixture(t, "awaiting_merge", time.Now().Add(-time.Hour))
	fixture.prOpen = true
	loop, session := fixture.loop(t)
	cycle(t, loop, session, 5)
	if len(fixture.starts) != 1 {
		t.Fatalf("merge wait was observed %d times across five cycles: %+v", len(fixture.starts), fixture.reports)
	}
	last := fixture.reports[len(fixture.reports)-1]
	if last.Publication.IssueCompletionState != "awaiting_merge" || last.NextCheckAt == nil || time.Until(*last.NextCheckAt) < 50*time.Minute {
		t.Fatalf("merge wait did not back off: %+v", last)
	}

	fixture.prOpen = false
	fixture.hint(9)
	cycle(t, loop, session, 1)
	last = fixture.reports[len(fixture.reports)-1]
	if len(fixture.starts) != 2 || last.Publication.IssueCompletionState != "completed" {
		t.Fatalf("hint did not wake the merge wait: %+v", fixture.reports)
	}
}

func TestSettledCompletionWithManyAttemptsIsObservedWithoutANewAttempt(t *testing.T) {
	for name, last := range map[string]time.Time{"recent": time.Now().Add(-10 * time.Minute), "stale": time.Now().Add(-48 * time.Hour)} {
		t.Run(name, func(t *testing.T) {
			fixture := newCompletionFixture(t, "completed", last)
			loop, session := fixture.loop(t)
			cycle(t, loop, session, 3)
			if len(fixture.reports) != 0 {
				t.Fatalf("settled completion started an attempt: %+v", fixture.reports)
			}
			if name == "recent" && fixture.reads != 0 || name == "stale" && fixture.reads != 1 {
				t.Fatalf("settled completion observed GitHub %d times", fixture.reads)
			}
			// A hint for an unchanged completion is acknowledged without an attempt.
			fixture.hint(3)
			cycle(t, loop, session, 2)
			if len(fixture.reports) != 0 || len(fixture.consumed) == 0 || fixture.consumed[0] != 3 {
				t.Fatalf("hint on a settled completion was not consumed without an attempt: %+v %v", fixture.reports, fixture.consumed)
			}
		})
	}
}

// On 2026-10-25 an attempt started for an issue, the poll deadline expired
// while its prerequisites were read, and its wait report could not be sent.
// The coordinator kept that task running, so it refused every other attempt.
func TestUnsentReportStaysPendingAndASettledOrRefusedOneIsReleased(t *testing.T) {
	for _, outcome := range []string{"accepted", "refused"} {
		t.Run(outcome, func(t *testing.T) {
			base := strings.Repeat("a", 40)
			policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{}}
			ready := []map[string]string{{"name": "dirigent:ready"}}
			var mu sync.Mutex
			var reports []workerv1.WorkerTaskReport
			started, stall, refuse := false, make(chan struct{}), false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var response any
				switch path := r.URL.Path; {
				case path == "/worker/v1/sessions":
					w.WriteHeader(201)
					response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate}
				case strings.HasSuffix(path, "/tasks"):
					response = policy
				case strings.HasSuffix(path, "/task-reports"):
					var report workerv1.WorkerTaskReport
					json.NewDecoder(r.Body).Decode(&report)
					mu.Lock()
					refused := refuse && report.Status != "running"
					if !refused {
						reports = append(reports, report)
						started = true
					}
					mu.Unlock()
					if refused {
						w.WriteHeader(409)
						response = map[string]any{"error": map[string]any{"code": "task_report_conflict", "message": "Attempt already finished", "request_id": "request-1", "retryable": false}}
						break
					}
					response = workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: report.Number, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3}
				case path == "/repos/owner/repo/issues":
					response = []any{map[string]any{"number": 400, "state": "open", "labels": ready}}
				case path == "/repos/owner/repo/issues/400":
					mu.Lock()
					wait := started
					mu.Unlock()
					if wait {
						// The read made after the attempt started outlasts the poll.
						select {
						case <-stall:
						case <-r.Context().Done():
						}
					}
					response = map[string]any{"number": 400, "state": "open", "title": "Implement", "labels": ready}
				case strings.HasSuffix(path, "/dependencies/blocked_by"):
					response = []any{}
				case path == "/repos/owner/repo":
					response = map[string]any{"default_branch": "main"}
				case path == "/repos/owner/repo/commits/main":
					response = map[string]any{"sha": base}
				case path == "/repos/owner/repo/git/ref/heads/dirigent/issue-400":
					w.WriteHeader(404)
					response = map[string]any{"message": "Not Found"}
				case path == "/repos/owner/repo/pulls":
					response = []any{}
				default:
					t.Errorf("unexpected request %s", path)
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			client, _ := workerapi.NewClient(server.URL, "fixture")
			session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
			if err != nil {
				t.Fatal(err)
			}
			provider, _ := githubapi.NewIssueProvider(server.URL, "read")
			loop := &issueLoop{provider: provider, repository: "owner/repo"}
			poll, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			attempt, err := loop.Next(poll, session)
			cancel()
			close(stall)
			mu.Lock()
			sent := len(reports)
			refuse = outcome == "refused"
			mu.Unlock()
			if err == nil || attempt != nil || !loop.Pending() || sent != 1 || reports[0].Status != "running" {
				t.Fatalf("attempt whose wait could not be reported was not retained: attempt=%v err=%v pending=%v reports=%+v", attempt, err, loop.Pending(), reports)
			}
			attempt, err = loop.Next(context.Background(), session)
			if loop.Pending() || attempt != nil {
				t.Fatalf("%s report still pending: attempt=%v err=%v", outcome, attempt, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if outcome == "accepted" && (err != nil || len(reports) != 2 || reports[1].AttemptId != reports[0].AttemptId || reports[1].Status != "deferred") {
				t.Fatalf("pending wait was not replayed: %v %+v", err, reports)
			}
			if outcome == "refused" && !workerapi.ReportRefused(err) {
				t.Fatalf("refused report must surface once before it is dropped: %v", err)
			}
		})
	}
}

// prerequisiteFixture serves issue #362, which depends on issue #361, and keeps
// the dependent's task as Rails would from each accepted report.
type prerequisiteFixture struct {
	t        *testing.T
	policy   workerv1.TaskControl
	closed   bool
	starts   int
	reports  []workerv1.WorkerTaskReport
	sessions int
}

func newPrerequisiteFixture(t *testing.T) *prerequisiteFixture {
	return &prerequisiteFixture{t: t, policy: workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{}}}
}

func (f *prerequisiteFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	ready := []map[string]string{{"name": "dirigent:ready"}}
	var response any
	switch path := r.URL.Path; {
	case path == "/worker/v1/sessions":
		f.sessions++
		w.WriteHeader(201)
		response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": f.policy.Publication, "branch_update": f.policy.CarePolicy.BranchUpdate}
	case strings.HasSuffix(path, "/tasks"):
		response = f.policy
	case strings.HasSuffix(path, "/task-reports"):
		var report workerv1.WorkerTaskReport
		json.NewDecoder(r.Body).Decode(&report)
		f.reports = append(f.reports, report)
		if len(f.policy.Tasks) == 0 {
			f.policy.Tasks = []workerv1.WorkerTaskState{{ResourceKind: "issue", TaskId: uuid.New(), Number: report.Number, RetryLimit: 3}}
		}
		task := &f.policy.Tasks[0]
		if report.Sequence == 1 {
			f.starts++
			now := time.Now()
			task.LastAttemptAt = &now
		}
		summary := report.Summary
		task.Status, task.NextCheckAt, task.Summary = workerv1.WorkerTaskStateStatus(report.Status), report.NextCheckAt, &summary
		response = *task
	case path == "/repos/owner/repo/issues":
		response = []any{map[string]any{"number": 362, "state": "open", "labels": ready}}
	case path == "/repos/owner/repo/issues/362":
		response = map[string]any{"number": 362, "state": "open", "title": "Dependent slice", "body": "Depends on: issue:361", "labels": ready}
	case path == "/repos/owner/repo/issues/361":
		if f.closed {
			response = map[string]any{"number": 361, "state": "closed", "state_reason": "completed"}
		} else {
			response = map[string]any{"number": 361, "state": "open"}
		}
	case path == "/repos/owner/repo/issues/362/timeline", strings.HasSuffix(path, "/dependencies/blocked_by"), path == "/repos/owner/repo/pulls":
		response = []any{}
	case path == "/repos/owner/repo":
		response = map[string]any{"default_branch": "main"}
	case path == "/repos/owner/repo/commits/main":
		response = map[string]any{"sha": strings.Repeat("a", 40)}
	case path == "/repos/owner/repo/git/ref/heads/dirigent/issue-362":
		w.WriteHeader(404)
		response = map[string]any{"message": "Not Found"}
	default:
		f.t.Errorf("unexpected request %s", path)
		w.WriteHeader(404)
		return
	}
	json.NewEncoder(w).Encode(response)
}

// start opens a fresh engine's view: a new session and an issue loop holding
// no memory of earlier observations.
func (f *prerequisiteFixture) start(t *testing.T, url string) (*issueLoop, *workerapi.Session) {
	client, _ := workerapi.NewClient(url, "fixture")
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	provider, _ := githubapi.NewIssueProvider(url, "read")
	return &issueLoop{provider: provider, repository: "owner/repo"}, session
}

// elapse stands in for the dependent's recheck coming due.
func (f *prerequisiteFixture) elapse() {
	past := time.Now().Add(-time.Second)
	f.policy.Tasks[0].NextCheckAt = &past
}

func (f *prerequisiteFixture) waitWhileOpen(t *testing.T, loop *issueLoop, session *workerapi.Session) {
	t.Helper()
	for i := 0; i < 3; i++ {
		if len(f.policy.Tasks) > 0 {
			f.elapse()
		}
		attempt, err := loop.Next(context.Background(), session)
		if err != nil || attempt != nil {
			t.Fatalf("dependent started while its prerequisite was open: %v %v", attempt, err)
		}
		last := f.reports[len(f.reports)-1]
		if last.Number != 362 || last.Status != "deferred" || last.Summary != "Waiting for GitHub prerequisite issues #361" || last.NextCheckAt == nil || time.Until(*last.NextCheckAt) > time.Minute {
			t.Fatalf("dependent did not wait for its prerequisite with a short recheck: %+v", last)
		}
	}
	if f.starts != 3 {
		t.Fatalf("dependent was observed %d times across three due rechecks", f.starts)
	}
}

// On 2026-11-26 issues stayed idle after the issue they depend on closed until
// an operator reconciled them. Once the prerequisite closes, the dependent's
// next due recheck starts it without operator action.
func TestDependentStartsAfterItsPrerequisiteClosesWithoutReconcile(t *testing.T) {
	fixture := newPrerequisiteFixture(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	loop, session := fixture.start(t, server.URL)
	fixture.waitWhileOpen(t, loop, session)

	fixture.closed = true
	fixture.elapse()
	attempt, err := loop.Next(context.Background(), session)
	if err != nil || attempt == nil || *attempt.Target().Number != 362 {
		t.Fatalf("closing the prerequisite did not start the dependent: %v %v", attempt, err)
	}
}

func TestDependentStartsWhenThePrerequisiteClosedWhileTheEngineWasStopped(t *testing.T) {
	fixture := newPrerequisiteFixture(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	loop, session := fixture.start(t, server.URL)
	fixture.waitWhileOpen(t, loop, session)

	// The engine stops, the prerequisite closes, and the dependent's recheck
	// falls due before a new engine with no in-memory schedule starts.
	fixture.closed = true
	fixture.elapse()
	loop, session = fixture.start(t, server.URL)
	attempt, err := loop.Next(context.Background(), session)
	if err != nil || attempt == nil || *attempt.Target().Number != 362 {
		t.Fatalf("restarted engine did not start the dependent: %v %v", attempt, err)
	}
	if fixture.sessions != 2 {
		t.Fatalf("expected a fresh session after the restart, opened %d", fixture.sessions)
	}
}

func TestOpenPullRequestLimitHoldsOnlyNewAutomaticIssues(t *testing.T) {
	base, closedHead, now := strings.Repeat("a", 40), strings.Repeat("c", 40), time.Now()
	later := now.Add(time.Hour)
	published := func(number int64, state workerv1.IssuePublicationIssueCompletionState) workerv1.WorkerTaskState {
		pr := number + 100
		return workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: number, Status: "completed", RetryLimit: 3, NextCheckAt: &later, LastAttemptAt: &now,
			Publication: &workerv1.IssuePublication{Id: uuid.New(), Marker: "marker", Branch: fmt.Sprintf("dirigent/issue-%d", number), BaseRef: "main", HeadSha: base, State: "published", IssueCompletionState: state, PullRequestNumber: &pr}}
	}
	request := uuid.New()
	for _, tc := range []struct {
		name  string
		limit int
		tasks []workerv1.WorkerTaskState
		held  bool
	}{
		{"at the limit", 2, []workerv1.WorkerTaskState{published(1, "awaiting_merge"), published(2, "awaiting_merge")}, true},
		{"below the limit", 3, []workerv1.WorkerTaskState{published(1, "awaiting_merge"), published(2, "awaiting_merge")}, false},
		{"no limit", 0, []workerv1.WorkerTaskState{published(1, "awaiting_merge"), published(2, "awaiting_merge")}, false},
		{"settled pull requests do not count", 2, []workerv1.WorkerTaskState{published(1, "awaiting_merge"), published(2, "closed_unmerged"), published(3, "completed")}, false},
		{"an explicit request is never held", 1, []workerv1.WorkerTaskState{published(1, "awaiting_merge"), {ResourceKind: "issue", TaskId: uuid.New(), Number: 48, Status: "deferred", RetryLimit: 3, RequestId: &request}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: tc.tasks}
			ready := []map[string]string{{"name": "dirigent:ready"}}
			var reports []workerv1.WorkerTaskReport
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var response any
				switch path := r.URL.Path; {
				case path == "/worker/v1/sessions":
					w.WriteHeader(201)
					response = map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate}
				case strings.HasSuffix(path, "/tasks"):
					response = policy
				case strings.HasSuffix(path, "/task-reports"):
					var report workerv1.WorkerTaskReport
					json.NewDecoder(r.Body).Decode(&report)
					reports = append(reports, report)
					response = workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: report.Number, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3}
				case path == "/repos/owner/repo/issues":
					response = []any{map[string]any{"number": 48, "state": "open", "labels": ready}}
				case path == "/repos/owner/repo/issues/48":
					response = map[string]any{"number": 48, "state": "open", "title": "Implement", "labels": ready}
				case strings.HasSuffix(path, "/dependencies/blocked_by"):
					response = []any{}
				case path == "/repos/owner/repo":
					response = map[string]any{"default_branch": "main"}
				case path == "/repos/owner/repo/commits/main":
					response = map[string]any{"sha": base}
				case path == "/repos/owner/repo/git/ref/heads/dirigent/issue-48":
					// The conflict stops a started issue before any agent runs.
					response = map[string]any{"object": map[string]any{"sha": closedHead}}
				case path == "/repos/owner/repo/pulls":
					response = []any{map[string]any{"number": 76, "state": "closed", "head": map[string]any{"ref": "dirigent/issue-48", "sha": closedHead, "repo": map[string]any{"full_name": "owner/repo"}}, "base": map[string]any{"ref": "main"}}}
				default:
					t.Errorf("unexpected request %s", path)
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			client, _ := workerapi.NewClient(server.URL, "fixture")
			session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
			if err != nil {
				t.Fatal(err)
			}
			provider, _ := githubapi.NewIssueProvider(server.URL, "read")
			var notices []bool
			loop := &issueLoop{provider: provider, repository: "owner/repo", maxOpenPullRequests: tc.limit, intake: func(held bool, open, limit int) {
				if held && open != 2 || !held && open != 1 || limit != tc.limit {
					t.Errorf("notice reported %d of %d", open, limit)
				}
				notices = append(notices, held)
			}}
			for range 2 {
				if attempt, err := loop.Next(context.Background(), session); err != nil || attempt != nil {
					t.Fatalf("observation failed: %v %v", attempt, err)
				}
			}
			started := false
			for _, report := range reports {
				started = started || report.Number == 48
			}
			if started == tc.held {
				t.Fatalf("issue 48 started=%v with held=%v: %+v", started, tc.held, reports)
			}
			if tc.held && (len(notices) != 1 || !notices[0]) || !tc.held && len(notices) != 0 {
				t.Fatalf("intake notices %v, want one hold only when held", notices)
			}
			if tc.held {
				// Once a pull request settles, intake resumes and says so.
				policy.Tasks[1].Publication.IssueCompletionState = "completed"
				if _, err := loop.Next(context.Background(), session); err != nil {
					t.Fatal(err)
				}
				if len(notices) != 2 || notices[1] || len(reports) == 0 {
					t.Fatalf("intake did not resume: %v %+v", notices, reports)
				}
			}
		})
	}
}
