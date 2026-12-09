package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/google/uuid"
)

func TestCareSelectionRechecksCurrentWatchForkBranchAndPolicy(t *testing.T) {
	for _, change := range []string{"watch", "fork", "branch", "base", "closed", "excluded", "policy", "body", "default_branch", "cooldown", "metadata", "ready_wait", "moved_head", "stale_inventory"} {
		t.Run(change, func(t *testing.T) {
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			number := int64(61)
			policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{"repair_pull_request"}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{{ResourceKind: "issue", TaskId: uuid.New(), Number: 48, Status: "completed", RetryLimit: 3, Publication: &workerv1.IssuePublication{Id: uuid.New(), Marker: "publication", Branch: "dirigent/issue-48", BaseRef: "main", HeadSha: head, State: "published", PullRequestNumber: &number, IssueCompletionState: "awaiting_merge"}}}}
			labels := []map[string]string{{"name": "dirigent:watch"}}
			branch, headRepo, baseRef, state, updated := "dirigent/issue-48", "owner/repo", "main", "open", "2026-09-04T09:00:00Z"
			body := "Closes #48"
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				pr := map[string]any{"number": 61, "state": state, "updated_at": updated, "body": body, "user": map[string]string{"login": "maintainer"}, "labels": labels, "head": map[string]any{"ref": branch, "sha": head, "repo": map[string]string{"full_name": headRepo}}, "base": map[string]any{"ref": baseRef, "sha": base, "repo": map[string]string{"full_name": "owner/repo"}}}
				switch {
				case r.URL.Path == "/worker/v1/sessions":
					w.WriteHeader(201)
					json.NewEncoder(w).Encode(map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate})
				case strings.HasSuffix(r.URL.Path, "/tasks"):
					json.NewEncoder(w).Encode(policy)
				case strings.HasSuffix(r.URL.Path, "/task-reports"):
					calls++
					var report workerv1.WorkerTaskReport
					json.NewDecoder(r.Body).Decode(&report)
					json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3})
				case strings.HasSuffix(r.URL.Path, "/pulls"):
					json.NewEncoder(w).Encode([]any{pr})
				case strings.HasSuffix(r.URL.Path, "/pulls/61"):
					json.NewEncoder(w).Encode(pr)
				case strings.Contains(r.URL.Path, "/git/ref/heads/"):
					json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": base}})
				default:
					t.Errorf("unexpected remote request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			client, _ := workerapi.NewClient(server.URL, "fixture")
			session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
			if err != nil {
				t.Fatal(err)
			}
			observer, _ := githubapi.NewObserver(server.URL, "read")
			loop := &careLoop{observer: observer, repository: "owner/repo"}
			task, err := loop.Next(context.Background(), session)
			if err != nil || task == nil {
				t.Fatal("published PR was not selected", err)
			}
			if task.Target().PublicationBranch != "dirigent/issue-48" || *task.Target().OriginatingIssueNumber != 48 || calls != 2 {
				t.Fatal("selection lost durable publication facts")
			}
			if change == "stale_inventory" {
				// A lagging inventory head cannot restart care for a head the
				// last pass already observed.
				loop.candidates[0].Head = strings.Repeat("c", 40)
				until := time.Now().Add(15 * time.Minute)
				observed := head
				policy.Tasks = append(policy.Tasks, workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: "deferred", RetryLimit: 3, NextCheckAt: &until, ObservedHead: &observed})
				for range 2 {
					if next, err := loop.Next(context.Background(), session); next != nil || err != nil {
						t.Fatalf("lagging inventory restarted care: %v %v", next, err)
					}
				}
				if loop.candidates[0].Head != head {
					t.Fatal("inventory head was not refreshed from the current PR")
				}
				return
			}
			if change == "ready_wait" || change == "moved_head" {
				// A merge-ready handoff yields until new activity; a pushed head
				// seen only by inventory still wakes a fresh readiness pass.
				until := time.Now().Add(15 * time.Minute)
				observed := head
				if change == "moved_head" {
					observed = strings.Repeat("c", 40)
				}
				policy.Tasks = append(policy.Tasks, workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: "deferred", RetryLimit: 3, NextCheckAt: &until, ObservedHead: &observed})
				loop.Wake()
				next, err := loop.Next(context.Background(), session)
				if err != nil || (next != nil) != (change == "moved_head") {
					t.Fatalf("%s selection = %v %v", change, next, err)
				}
				return
			}
			if change == "cooldown" {
				until := time.Now().Add(time.Minute)
				policy.Tasks = append(policy.Tasks, workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: "blocked", RetryLimit: 3, NextCheckAt: &until})
				loop.Wake()
				if next, err := loop.Next(context.Background(), session); next != nil || err != nil || calls != 2 {
					t.Fatalf("blocked PR ran during cooldown: %v %v calls=%d", next, err, calls)
				}
				return
			}
			switch change {
			case "watch":
				labels = nil
			case "fork":
				headRepo = "fork/repo"
			case "branch":
				branch = "other"
			case "base":
				baseRef = "release"
			case "closed":
				state = "closed"
			case "excluded":
				labels = append(labels, map[string]string{"name": "excluded"})
				policy.CarePolicy.ExcludedLabels = []string{"excluded"}
			case "policy":
				policy.DevelopmentMode = "observation_only"
			case "body":
				body = "Changed requirements"
			case "default_branch":
				policy.DefaultBranch = branch
			case "metadata":
				updated = "2026-09-04T10:00:00Z"
			}
			err = task.CheckCurrent(context.Background())
			if change == "metadata" {
				if err != nil {
					t.Fatal("unrelated metadata became a generation fence", err)
				}
			} else if err == nil {
				t.Fatalf("%s change escaped current action authority", change)
			}
		})
	}
}

func TestCareLeavesPullRequestsWaitingOnAHumanUntilASignal(t *testing.T) {
	verification, conclusion, execution := "verification_failed", "invalid_conclusion", "execution_failed"
	for name, code := range map[string]*string{"needs_input": nil, verification: &verification, conclusion: &conclusion, execution: &execution} {
		for _, signal := range []string{"comment", "push", "recheck"} {
			t.Run(name+"/"+signal, func(t *testing.T) {
				head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
				until := time.Now().Add(workerapi.HumanWaitRecheck)
				observed := head
				parked := workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: "blocked", RetryCount: 3, RetryLimit: 3, FailureCode: code, NextCheckAt: &until, ObservedHead: &observed}
				policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{"repair_pull_request"}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{parked}}
				reports := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					pr := map[string]any{"number": 61, "state": "open", "updated_at": "2026-10-09T09:00:00Z", "body": "", "user": map[string]string{"login": "maintainer"}, "labels": []map[string]string{{"name": "dirigent:watch"}}, "head": map[string]any{"ref": "feature", "sha": head, "repo": map[string]string{"full_name": "owner/repo"}}, "base": map[string]any{"ref": "main", "sha": base, "repo": map[string]string{"full_name": "owner/repo"}}}
					switch {
					case r.URL.Path == "/worker/v1/sessions":
						w.WriteHeader(201)
						json.NewEncoder(w).Encode(map[string]any{"session_id": uuid.NewString(), "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate})
					case strings.HasSuffix(r.URL.Path, "/tasks"):
						json.NewEncoder(w).Encode(policy)
					case strings.HasSuffix(r.URL.Path, "/task-reports"):
						reports++
						var report workerv1.WorkerTaskReport
						json.NewDecoder(r.Body).Decode(&report)
						json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: parked.TaskId, Number: 61, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryCount: report.RetryCount, RetryLimit: report.RetryLimit})
					case strings.HasSuffix(r.URL.Path, "/pulls"):
						json.NewEncoder(w).Encode([]any{pr})
					case strings.HasSuffix(r.URL.Path, "/pulls/61"):
						json.NewEncoder(w).Encode(pr)
					case strings.Contains(r.URL.Path, "/git/ref/heads/"):
						json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": base}})
					default:
						t.Errorf("unexpected remote request %s", r.URL.Path)
						w.WriteHeader(404)
					}
				}))
				defer server.Close()
				client, _ := workerapi.NewClient(server.URL, "fixture")
				session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
				if err != nil {
					t.Fatal(err)
				}
				observer, _ := githubapi.NewObserver(server.URL, "read")
				loop := &careLoop{observer: observer, repository: "owner/repo"}
				// Each idle cycle re-reads inventory and the PR as if its
				// eligibility window had elapsed, the worst case for re-polling.
				cycle := func() *workerapi.TaskAttempt {
					t.Helper()
					loop.eligibilityAt = nil
					loop.Wake()
					attempt, err := loop.Next(context.Background(), session)
					if err != nil {
						t.Fatal(err)
					}
					return attempt
				}
				for i := range 10 {
					if attempt := cycle(); attempt != nil || reports != 0 {
						t.Fatalf("idle cycle %d re-attempted a PR waiting on a human (reports=%d)", i, reports)
					}
				}
				switch signal {
				case "comment":
					number := int64(61)
					policy.Events = &[]workerv1.RepositoryEventHint{{Cursor: 7, ResourceKind: "pull_request", Number: &number}}
				case "push":
					head = strings.Repeat("c", 40)
				case "recheck":
					elapsed := time.Now().Add(-time.Second)
					policy.Tasks[0].NextCheckAt = &elapsed
				}
				if attempt := cycle(); attempt == nil || reports == 0 {
					t.Fatalf("%s did not wake the waiting PR on the next cycle", signal)
				}
			})
		}
	}
}

func TestHumanWaitSafetyRecheckIsAtLeastSixHours(t *testing.T) {
	if workerapi.HumanWaitRecheck < 6*time.Hour {
		t.Fatalf("safety recheck %s is shorter than six hours", workerapi.HumanWaitRecheck)
	}
}
