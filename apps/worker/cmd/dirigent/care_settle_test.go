package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/google/uuid"
)

// A PR this worker just published waits out GitHub's settle delay. The label,
// mergeability and check-suite changes GitHub applies after creation move
// updated_at but not the head, so they no longer discard the first care pass.
func TestFreshlyPublishedPullRequestIsNotDiscardedWhileGitHubSettlesIt(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	number := int64(61)
	var mu sync.Mutex
	policy := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}, Tasks: []workerv1.WorkerTaskState{{ResourceKind: "issue", TaskId: uuid.New(), Number: 48, Status: "completed", RetryLimit: 3, Publication: &workerv1.IssuePublication{Id: uuid.New(), Marker: "publication", Branch: "dirigent/issue-48", BaseRef: "main", HeadSha: head, State: "published", PullRequestNumber: &number, IssueCompletionState: "awaiting_merge"}}}}
	created := time.Now().UTC()
	labels := []map[string]string{{"name": "dirigent:watch"}}
	updated, mergeable := created.Format(time.RFC3339), "unknown"
	settled := false
	reports := []workerv1.WorkerTaskReport{}
	session := "11111111-1111-4111-8111-111111111111"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		pr := map[string]any{"number": 61, "state": "open", "created_at": created.Format(time.RFC3339), "updated_at": updated, "mergeable_state": mergeable, "body": "Closes #48", "user": map[string]string{"login": "dirigent"}, "labels": labels, "head": map[string]any{"ref": "dirigent/issue-48", "sha": head, "repo": map[string]string{"full_name": "owner/repo"}}, "base": map[string]any{"ref": "main", "sha": base, "repo": map[string]string{"full_name": "owner/repo"}}}
		switch {
		case r.URL.Path == "/worker/v1/sessions":
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"session_id": session, "project_id": 1, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "publication": policy.Publication, "branch_update": policy.CarePolicy.BranchUpdate, "repository": map[string]string{"provider_id": "123", "full_name": "owner/repo", "normalized_full_name": "owner/repo", "default_branch": "main"}})
		case strings.HasSuffix(r.URL.Path, "/release"):
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/heartbeats"):
			json.NewEncoder(w).Encode(map[string]any{"session_id": session, "project_id": 1, "accepted_at": time.Now().UTC()})
		case strings.HasSuffix(r.URL.Path, "/tasks"):
			json.NewEncoder(w).Encode(policy)
		case strings.HasSuffix(r.URL.Path, "/task-reports"):
			var report workerv1.WorkerTaskReport
			json.NewDecoder(r.Body).Decode(&report)
			reports = append(reports, report)
			now := time.Now()
			state := workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryCount: report.RetryCount, RetryLimit: 3, NextCheckAt: report.NextCheckAt, FailureCode: report.FailureCode, ObservedHead: report.ObservedHead, LastAttemptAt: &now}
			tasks := []workerv1.WorkerTaskState{}
			for _, task := range policy.Tasks {
				if task.ResourceKind != "pull_request" {
					tasks = append(tasks, task)
				}
			}
			policy.Tasks = append(tasks, state)
			json.NewEncoder(w).Encode(state)
		case strings.HasSuffix(r.URL.Path, "/pulls"):
			json.NewEncoder(w).Encode([]any{pr})
		case strings.HasSuffix(r.URL.Path, "/pulls/61"):
			json.NewEncoder(w).Encode(pr)
		case strings.HasSuffix(r.URL.Path, "/pulls/61/reviews"):
			json.NewEncoder(w).Encode([]any{})
		case strings.Contains(r.URL.Path, "/git/ref/heads/"):
			json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": base}})
		case strings.Contains(r.URL.Path, "/compare/"):
			json.NewEncoder(w).Encode(map[string]any{"behind_by": 0})
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			// GitHub finishes labelling the new PR, computes mergeability and
			// attaches its check suite once, after the pass captured its baseline.
			if !settled {
				settled = true
				labels = append(labels, map[string]string{"name": "dirigent:published"})
				updated, mergeable = created.Add(20*time.Second).Format(time.RFC3339), "clean"
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "check_runs": []any{}})
		default:
			t.Errorf("unexpected remote request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client, _ := workerapi.NewClient(server.URL, "fixture")
	observer, _ := githubapi.NewObserver(server.URL, "read")
	loop := &careLoop{observer: observer, repository: "owner/repo"}

	opened, err := client.OpenSession(context.Background(), workerapi.SessionOptions{ProjectID: 1, Execution: workerapi.NewExecution("test"), ClientName: "fixture", ClientVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if task, err := loop.Next(context.Background(), opened); task != nil || err != nil || len(reports) != 0 {
		t.Fatalf("care started before the publication settle delay: %v %v %d", task, err, len(reports))
	}
	mu.Lock()
	created = created.Add(-publicationSettleDelay)
	updated = created.Format(time.RFC3339)
	mu.Unlock()

	engine, err := localengine.Open(localengine.Options{Root: testenv.TempDir(t), Repository: "owner/repo"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	execute := prExecution(controlroot.Default(server.URL, 1, "owner/repo"), engine, observer, nil)
	passes := 0
	worker, err := scheduler.New(scheduler.Options{Engine: engine, Client: client, Repository: "owner/repo", Publication: policy.Publication, DevelopmentMode: "automatic", PollInterval: 10 * time.Millisecond, Session: workerapi.SessionOptions{ProjectID: 1, ClientName: "test", ClientVersion: "development"}, NextCare: loop.Next, Execute: func(ctx context.Context, claim *workerapi.TaskAttempt) (scheduler.Result, error) {
		passes++
		if (passes == 1) != claim.SettlingPublication {
			t.Errorf("pass %d settling=%v", passes, claim.SettlingPublication)
		}
		return execute(ctx, claim)
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		finished := []workerv1.WorkerTaskReport{}
		for _, report := range reports {
			if report.Status != "running" {
				finished = append(finished, report)
			}
		}
		mu.Unlock()
		if len(finished) >= 1 {
			mu.Lock()
			changed := settled
			mu.Unlock()
			first := finished[0]
			if !changed {
				t.Fatal("GitHub did not change the PR during the first pass")
			}
			if first.FailureCode != nil || first.Status == "blocked" || first.RetryCount != 0 || first.Summary == publicationSettlingReason || strings.Contains(first.Summary, "changed") {
				t.Fatalf("unrelated PR activity discarded the first pass: %+v", first)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("care passes did not settle: %+v", finished)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLaterCarePassesKeepStaleBaselineFailure(t *testing.T) {
	stale := observationFailure(githubapi.ErrStaleResource, "Resource verification failed")
	var failure *scheduler.ExecutionFailure
	if !errors.As(settlingFailure(&workerapi.TaskAttempt{}, stale), &failure) || failure.Reobserve || failure.Failure.Code != "stale_observed_baseline" {
		t.Fatalf("later pass lost its stale-baseline failure: %+v", failure)
	}
	first := &workerapi.TaskAttempt{SettlingPublication: true}
	for _, err := range []error{stale, careFailure(githubapi.ErrStaleResource), maintenanceFailure(githubapi.ErrStaleResource)} {
		if !errors.As(settlingFailure(first, err), &failure) || !failure.Reobserve {
			t.Fatalf("first pass did not re-observe %v", err)
		}
	}
	other := &githubapi.HTTPFailure{Status: 403}
	if errors.As(settlingFailure(first, careFailure(other)), &failure) && failure.Reobserve {
		t.Fatal("first pass hid an unrelated failure")
	}
}

func TestCareConclusionIsReportedOnlyWhileItsConsideredFeedbackIsCurrent(t *testing.T) {
	item := func(target string) githubapi.Feedback {
		return githubapi.Feedback{Target: target, Source: "comments", CanRespond: true}
	}
	reviewed := githubapi.FeedbackContext{Items: []githubapi.Feedback{item("first")}}
	current := reviewed
	reads := 0
	read := func(context.Context) (githubapi.FeedbackContext, error) { reads++; return current, nil }
	outcome := workerapi.Outcome{ConsideredFeedback: reviewed.Considered()}
	// An unanswerable bot comment arrives during the turn.
	current = githubapi.FeedbackContext{Items: []githubapi.Feedback{item("first"), {Target: "coverage", Source: "comments"}}}
	if err := consideredFeedbackCurrent(context.Background(), outcome, read); err != nil {
		t.Fatalf("unrelated activity discarded the pass: %v", err)
	}
	current = githubapi.FeedbackContext{Items: []githubapi.Feedback{item("first"), item("new review")}}
	if err := consideredFeedbackCurrent(context.Background(), outcome, read); !errors.Is(err, githubapi.ErrStaleResource) {
		t.Fatalf("new actionable feedback was not noticed: %v", err)
	}
	var failure *scheduler.ExecutionFailure
	if !errors.As(observationFailure(githubapi.ErrStaleResource, "changed"), &failure) || failure.Failure.Code != "stale_observed_baseline" {
		t.Fatalf("changed feedback must retry as a stale pass: %+v", failure)
	}
	// The pass's own reply answers a revision; its published head is fenced instead.
	reads = 0
	outcome.EffectApplied = true
	if err := consideredFeedbackCurrent(context.Background(), outcome, read); err != nil || reads != 0 {
		t.Fatalf("own effect treated as foreign feedback: %v reads=%d", err, reads)
	}
	if err := consideredFeedbackCurrent(context.Background(), workerapi.Outcome{}, read); err != nil || reads != 0 {
		t.Fatalf("a pass that read no feedback was checked: %v reads=%d", err, reads)
	}
}
