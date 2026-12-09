package scheduler_test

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

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/google/uuid"
)

var reviewReady = workerv1.ProjectPublicationPolicy{Readiness: "ready"}

type taskCoordinator struct {
	mu                                                  sync.Mutex
	reports                                             []workerv1.WorkerTaskReport
	finalUnavailable, heartbeatFails, cancelUnavailable bool
	signedOut                                           bool
	abandoned, released                                 int
	policy                                              workerv1.TaskControl
}

func taskPolicy() workerv1.TaskControl {
	return workerv1.TaskControl{Repository: "acme/widget", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: reviewReady, Dependencies: []workerv1.IssueDependency{}, Tasks: []workerv1.WorkerTaskState{}, CarePolicy: workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}}
}
func (c *taskCoordinator) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	session := "11111111-1111-4111-8111-111111111111"
	if c.signedOut {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "unauthenticated", "message": "Machine login is invalid or was revoked; run `dirigent login`", "request_id": "request-1", "retryable": false}})
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/release"):
		c.released++
		w.WriteHeader(204)
	case r.URL.Path == "/worker/v1/sessions":
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"session_id": session, "project_id": 40, "protocol_version": "2026-12-04.1", "development_mode": c.policy.DevelopmentMode, "branch_update": c.policy.CarePolicy.BranchUpdate, "publication": c.policy.Publication, "repository": map[string]any{"provider_id": "123", "full_name": "acme/widget", "normalized_full_name": "acme/widget", "default_branch": "main"}})
	case strings.HasSuffix(r.URL.Path, "/heartbeats"):
		if c.heartbeatFails {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"session_id": session, "project_id": 40, "accepted_at": time.Now().UTC()})
	case strings.HasSuffix(r.URL.Path, "/tasks"):
		json.NewEncoder(w).Encode(c.policy)
	case strings.HasSuffix(r.URL.Path, "/task-reports"):
		var report workerv1.WorkerTaskReport
		json.NewDecoder(r.Body).Decode(&report)
		if report.Status != "running" && c.finalUnavailable {
			w.WriteHeader(503)
			return
		}
		c.reports = append(c.reports, report)
		json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: workerv1.WorkerTaskStateResourceKind(report.ResourceKind), TaskId: uuid.New(), Number: report.Number, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryCount: report.RetryCount, RetryLimit: report.RetryLimit, NextCheckAt: report.NextCheckAt, Outcome: report.Outcome, FailureCode: report.FailureCode})
	case strings.HasSuffix(r.URL.Path, "/task-requests"):
		if c.cancelUnavailable {
			w.WriteHeader(503)
			return
		}
		var request workerv1.TaskAbandonmentRequest
		json.NewDecoder(r.Body).Decode(&request)
		c.abandoned++
		json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: workerv1.WorkerTaskStateResourceKind(request.ResourceKind), TaskId: uuid.New(), Number: request.Number, Status: "blocked", RetryLimit: 3})
	default:
		http.NotFound(w, r)
	}
}

type fixture struct {
	engine  *localengine.Engine
	remote  *taskCoordinator
	started chan *workerapi.TaskAttempt
	release chan struct{}
	done    chan error
}

func newFixture(t *testing.T, kinds []string, execute func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error), interrupted ...string) *fixture {
	t.Helper()
	return newFixtureWith(t, kinds, execute, nil, interrupted...)
}

// newFixtureWith lets a test adjust scheduler options before the worker runs.
func newFixtureWith(t *testing.T, kinds []string, execute func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error), configure func(*scheduler.Options), interrupted ...string) *fixture {
	t.Helper()
	f := &fixture{remote: &taskCoordinator{policy: taskPolicy()}, started: make(chan *workerapi.TaskAttempt, 10), release: make(chan struct{}, 10), done: make(chan error, 1)}
	server := httptest.NewServer(http.HandlerFunc(f.remote.serve))
	t.Cleanup(server.Close)
	var err error
	f.engine, err = localengine.Open(localengine.Options{Root: testenv.TempDir(t), Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	client, _ := workerapi.NewClient(server.URL, "project-secret")
	if len(interrupted) > 0 {
		f.remote.policy.Tasks = append(f.remote.policy.Tasks, workerv1.WorkerTaskState{ResourceKind: workerv1.WorkerTaskStateResourceKind(interrupted[0]), TaskId: uuid.New(), Number: 2, Status: "interrupted", RetryLimit: 3})
	}
	selected := make([]bool, len(kinds))
	selector := func(kind string) func(context.Context, *workerapi.Session) (*workerapi.TaskAttempt, error) {
		return func(ctx context.Context, s *workerapi.Session) (*workerapi.TaskAttempt, error) {
			for i, candidate := range kinds {
				if selected[i] || candidate != kind {
					continue
				}
				selected[i] = true
				number := int64(i + 1)
				control, err := s.TaskControl(ctx)
				if err != nil {
					return nil, err
				}
				return s.StartTask(ctx, workerapi.ResourceTarget{Kind: kind, Number: &number, Repository: "acme/widget"}, control, nil)
			}
			return nil, nil
		}
	}
	run := func(ctx context.Context, task *workerapi.TaskAttempt) (scheduler.Result, error) {
		f.started <- task
		if execute != nil {
			return execute(ctx, task)
		}
		select {
		case <-ctx.Done():
			return scheduler.Result{}, ctx.Err()
		case <-f.release:
		}
		return scheduler.Result{Outcome: workerapi.Outcome{Summary: "Observed"}}, nil
	}
	options := scheduler.Options{Engine: f.engine, Client: client, Repository: "acme/widget", Publication: reviewReady, DevelopmentMode: "automatic", PollInterval: 10 * time.Millisecond, Session: workerapi.SessionOptions{ProjectID: 40, ClientName: "test", ClientVersion: "development"}, NextCare: selector("pull_request"), NextIssue: selector("issue"), Execute: run, ExecuteIssue: run}
	if configure != nil {
		configure(&options)
	}
	worker, err := scheduler.New(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { f.done <- worker.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-f.done:
		case <-time.After(5 * time.Second):
			f.engine.Close()
		}
	})
	return f
}
func next(t *testing.T, f *fixture) *workerapi.TaskAttempt {
	t.Helper()
	select {
	case task := <-f.started:
		return task
	case <-time.After(3 * time.Second):
		t.Fatal("task did not start")
		return nil
	}
}
func noTask(t *testing.T, f *fixture) {
	t.Helper()
	select {
	case task := <-f.started:
		t.Fatalf("unexpected concurrent task %s", task.ID())
	case <-time.After(50 * time.Millisecond):
	}
}
func eventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("condition did not settle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIssueAndPullRequestTasksRunSerially(t *testing.T) {
	f := newFixture(t, []string{"issue", "pull_request", "issue"}, nil)
	for i := 0; i < 3; i++ {
		next(t, f)
		noTask(t, f)
		f.release <- struct{}{}
	}
}
func TestPauseFinishesCurrentTaskBeforeResumingPickup(t *testing.T) {
	f := newFixture(t, []string{"pull_request", "issue"}, nil)
	next(t, f)
	if err := f.engine.Control(context.Background(), localengine.Request{Method: "pause"}); err != nil {
		t.Fatal(err)
	}
	f.release <- struct{}{}
	noTask(t, f)
	if err := f.engine.Control(context.Background(), localengine.Request{Method: "resume"}); err != nil {
		t.Fatal(err)
	}
	next(t, f)
	f.release <- struct{}{}
}
func TestCareWaitReportsOutcomeAndAllowsAnotherIssue(t *testing.T) {
	f := newFixture(t, []string{"pull_request", "issue"}, func(_ context.Context, task *workerapi.TaskAttempt) (scheduler.Result, error) {
		if task.Target().Kind == "pull_request" {
			return scheduler.Result{WaitUntil: time.Now().Add(time.Minute), WaitReason: "Waiting for CI", Outcome: workerapi.Outcome{Summary: "Checks pending"}}, nil
		}
		return scheduler.Result{Outcome: workerapi.Outcome{Summary: "Issue implemented"}}, nil
	}, "pull_request")
	next(t, f)
	next(t, f)
	eventually(t, func() bool {
		f.remote.mu.Lock()
		defer f.remote.mu.Unlock()
		for _, r := range f.remote.reports {
			if r.ResourceKind == "pull_request" && r.Status == "deferred" {
				return r.Outcome != nil && r.NextCheckAt != nil && r.RetryCount == 0
			}
		}
		return false
	})
}
func TestSettlingFailureWaitsForAnImmediatePassWithoutRecordingFailure(t *testing.T) {
	for _, stage := range []string{"execution", "final_revalidation"} {
		t.Run(stage, func(t *testing.T) {
			settling := &scheduler.ExecutionFailure{Reobserve: true, Failure: workerapi.Failure{Code: "stale_observed_baseline", Message: "Still settling; observing again now"}}
			f := newFixture(t, []string{"pull_request"}, func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error) {
				if stage == "execution" {
					return scheduler.Result{}, settling
				}
				return scheduler.Result{Outcome: workerapi.Outcome{Summary: "Observed"}, Revalidator: workerapi.RevalidatorFunc(func(context.Context, workerapi.ResourceTarget) error { return settling })}, nil
			})
			started := time.Now()
			next(t, f)
			eventually(t, func() bool {
				f.remote.mu.Lock()
				defer f.remote.mu.Unlock()
				for _, r := range f.remote.reports {
					if r.Status != "running" {
						if r.Status != "deferred" || r.FailureCode != nil || r.RetryCount != 0 || r.Summary != settling.Failure.Message || r.NextCheckAt == nil || r.NextCheckAt.After(time.Now()) || r.NextCheckAt.Before(started) {
							t.Fatalf("settling pass was not an immediate informational wait: %+v", r)
						}
						return true
					}
				}
				return false
			})
		})
	}
}
func TestStopInterruptsTaskAndReleasesOwnerWithoutAbandonment(t *testing.T) {
	f := newFixture(t, []string{"pull_request", "issue"}, nil)
	task := next(t, f)
	if err := f.engine.Control(context.Background(), localengine.Request{Method: "stop"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { f.remote.mu.Lock(); defer f.remote.mu.Unlock(); return f.remote.released == 1 })
	f.remote.mu.Lock()
	defer f.remote.mu.Unlock()
	if f.remote.abandoned != 0 {
		t.Fatal("stop abandoned task")
	}
	found := false
	for _, r := range f.remote.reports {
		found = found || r.AttemptId.String() == task.ID() && r.Status == "interrupted"
	}
	if !found {
		t.Fatal("missing interruption report")
	}
}
func TestFinalReportOutageRetainsSlotAndStopRemainsResponsive(t *testing.T) {
	f := newFixture(t, []string{"pull_request", "issue"}, nil)
	next(t, f)
	f.remote.mu.Lock()
	f.remote.finalUnavailable = true
	f.remote.mu.Unlock()
	f.release <- struct{}{}
	noTask(t, f)
	start := time.Now()
	if err := f.engine.Control(context.Background(), localengine.Request{Method: "stop"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { f.remote.mu.Lock(); defer f.remote.mu.Unlock(); return f.remote.released == 1 })
	if time.Since(start) > 2*time.Second {
		t.Fatal("stop blocked on report outage")
	}
}
func TestCancellationDoesNotWaitBehindFinalReportRetry(t *testing.T) {
	f := newFixture(t, []string{"pull_request"}, nil)
	task := next(t, f)
	f.remote.mu.Lock()
	f.remote.finalUnavailable = true
	f.remote.mu.Unlock()
	f.release <- struct{}{}
	time.Sleep(40 * time.Millisecond)
	if err := f.engine.Control(context.Background(), localengine.Request{Method: "cancel", TaskID: task.ID()}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { f.remote.mu.Lock(); defer f.remote.mu.Unlock(); return f.remote.abandoned == 1 })
}
func TestTypedVerificationFailureReportsBlockerWithoutSpendingConnectivityRetries(t *testing.T) {
	f := newFixture(t, []string{"pull_request"}, func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error) {
		return scheduler.Result{}, &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureNeedsHuman, Code: "verification_failed", Message: "Verification needs a fix", Stage: "verification", Verification: "failed"}, Cause: errors.New("private process failure")}
	})
	next(t, f)
	eventually(t, func() bool {
		f.remote.mu.Lock()
		defer f.remote.mu.Unlock()
		for _, r := range f.remote.reports {
			if r.Status == "blocked" {
				return r.RetryCount == 1 && r.FailureCode != nil && *r.FailureCode == "verification_failed"
			}
		}
		return false
	})
}

func TestInterruptedPRRetryPrecedesUnrelatedReadyIssue(t *testing.T) {
	f := newFixture(t, []string{"issue", "pull_request"}, nil, "pull_request")
	if next(t, f).Target().Kind != "pull_request" {
		t.Fatal("ready issue bypassed interrupted PR")
	}
	f.release <- struct{}{}
	if next(t, f).Target().Kind != "issue" {
		t.Fatal("issue did not continue after retry")
	}
	f.release <- struct{}{}
}

func TestMergeReadyWaitReportsReadinessAndReadyStage(t *testing.T) {
	head := strings.Repeat("a", 40)
	f := newFixture(t, []string{"pull_request"}, func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error) {
		readiness := &workerapi.MergeReadiness{Decision: workerapi.MergeReady, HeadSHA: head, WorkflowFingerprint: "workflow", EvidenceVersion: "evidence", PullRequest: workerapi.MergeReadyPullRequest{Number: 1, Title: "Ready", URL: "https://github.com/acme/widget/pull/1"}, ChecksSummary: "Checks passed", ReviewEvidence: "Reviewed", ResolvedSpecEvidence: []string{"Spec verified"}}
		return scheduler.Result{WaitUntil: time.Now().Add(15 * time.Minute), WaitReason: "Merge-ready at aaaaaaaaaaaa; waiting for a human merge decision", Outcome: workerapi.Outcome{Summary: "Ready", MergeReadiness: readiness}}, nil
	})
	task := next(t, f)
	eventually(t, func() bool {
		f.remote.mu.Lock()
		defer f.remote.mu.Unlock()
		last := f.remote.reports[len(f.remote.reports)-1]
		return last.Status == "deferred" && last.Outcome != nil && last.Outcome.MergeReadiness != nil && last.Outcome.MergeReadiness.HeadSha == head
	})
	eventually(t, func() bool { return f.engine.Snapshot().Tasks[task.ID()].LifecycleLabel() == "Ready for human merge" })
}

// The interrupted PR makes care the first selector. Before the pending report
// took precedence, care's refusal ended every poll and the issue selector that
// held the report was never called again.
func TestPendingReportSettlesBeforeTheOtherSelectorCanBeRefused(t *testing.T) {
	var mu sync.Mutex
	var order []string
	pending := true
	conflict := &workerapi.APIError{Code: workerv1.TaskReportConflict, Message: "Another task is executing", RequestID: "request-1"}
	f := newFixtureWith(t, nil, nil, func(options *scheduler.Options) {
		options.IssuePending = func() bool { mu.Lock(); defer mu.Unlock(); return pending }
		options.NextIssue = func(context.Context, *workerapi.Session) (*workerapi.TaskAttempt, error) {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, "issue")
			pending = false
			return nil, nil
		}
		options.NextCare = func(context.Context, *workerapi.Session) (*workerapi.TaskAttempt, error) {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, "care")
			if pending {
				return nil, conflict
			}
			return nil, nil
		}
	}, "pull_request")
	eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(order) >= 3 })
	mu.Lock()
	defer mu.Unlock()
	if order[0] != "issue" || order[2] != "care" {
		t.Fatalf("pending issue report did not settle first: %v", order)
	}
	if status := f.engine.Status(); status.State == "degraded" {
		t.Fatalf("settled report still left the worker degraded: %s", status.Detail)
	}
}

func TestTaskReportConflictIsShownAsARefusalNotACoordinatorOutage(t *testing.T) {
	f := newFixtureWith(t, nil, nil, func(options *scheduler.Options) {
		options.NextCare = func(context.Context, *workerapi.Session) (*workerapi.TaskAttempt, error) {
			return nil, &workerapi.APIError{Code: workerv1.TaskReportConflict, Message: "Another task is executing", RequestID: "request-1"}
		}
	}, "pull_request")
	eventually(t, func() bool {
		status := f.engine.Status()
		return status.State == "degraded" && strings.HasPrefix(status.Detail, "Coordinator refused a task report: Another task is executing; checking again ") && status.Health.Coordinator == "connected"
	})
	if detail := f.engine.Status().Detail; strings.Contains(detail, "unavailable") {
		t.Fatalf("task conflict reported as an outage: %s", detail)
	}
}

// A revoked machine login stops the engine at its next request and shows as
// signed out, not as a coordinator outage. A new login resumes it.
func TestRevokedMachineLoginShowsSignedOutUntilANewLogin(t *testing.T) {
	f := newFixture(t, nil, nil)
	eventually(t, func() bool { return f.engine.Status().Health.Coordinator == "connected" })
	f.remote.mu.Lock()
	f.remote.signedOut = true
	f.remote.mu.Unlock()
	eventually(t, func() bool {
		status := f.engine.Status()
		return status.State == "degraded" && strings.HasPrefix(status.Detail, scheduler.SignedOutDetail) && status.Health.Coordinator == "signed_out"
	})
	if detail := f.engine.Status().Detail; strings.Contains(detail, "unavailable") {
		t.Fatalf("signed out reported as an outage: %s", detail)
	}
	f.remote.mu.Lock()
	f.remote.signedOut = false
	f.remote.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for f.engine.Status().Health.Coordinator != "connected" {
		if time.Now().After(deadline) {
			t.Fatalf("engine did not resume after a new login: %+v", f.engine.Status())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A cancellation that cannot be confirmed because the login was revoked keeps
// telling the operator to sign in again.
func TestPendingCancellationWithRevokedLoginShowsSignInGuidance(t *testing.T) {
	f := newFixture(t, []string{"pull_request"}, nil)
	task := next(t, f)
	f.remote.mu.Lock()
	f.remote.signedOut = true
	f.remote.mu.Unlock()
	_ = f.engine.Control(context.Background(), localengine.Request{Method: "cancel", TaskID: task.ID()})
	eventually(t, func() bool {
		status := f.engine.Status()
		return status.Health.Coordinator == "signed_out" && strings.Contains(status.Detail, "Rails confirmation pending") && strings.Contains(status.Detail, scheduler.SignedOutDetail)
	})
	f.remote.mu.Lock()
	f.remote.signedOut = false
	f.remote.mu.Unlock()
	eventually(t, func() bool { f.remote.mu.Lock(); defer f.remote.mu.Unlock(); return f.remote.abandoned == 1 })
}

func TestGitHubRejectionIsShownAsGitHubsAnswerNotACoordinatorOutage(t *testing.T) {
	reason := "GitHub rejected the request (HTTP 422): The permissions requested are not granted to this installation."
	f := newFixtureWith(t, nil, nil, func(options *scheduler.Options) {
		options.Observe = func(context.Context, *workerapi.Session, *workerv1.TaskControl) error {
			return &workerapi.APIError{Code: workerv1.GithubRejected, Message: reason, RequestID: "request-1"}
		}
	})
	eventually(t, func() bool {
		status := f.engine.Status()
		return status.State == "degraded" && strings.HasPrefix(status.Detail, reason+"; checking again ") && status.Health.Coordinator == "connected"
	})
	if detail := f.engine.Status().Detail; strings.Contains(detail, "unavailable") {
		t.Fatalf("permanent GitHub rejection reported as an outage: %s", detail)
	}
}

func TestUsageLimitedTaskWaitsForResetWithoutSpendingRetryBudget(t *testing.T) {
	reset := time.Now().Add(26 * time.Hour).Truncate(time.Second)
	f := newFixture(t, []string{"pull_request", "issue"}, func(_ context.Context, task *workerapi.TaskAttempt) (scheduler.Result, error) {
		return scheduler.Result{}, &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureProvider, Code: "provider_usage_limited", Message: "codex usage limit reached (resets tomorrow)", Stage: "agent"}, AvailableAt: reset}
	})
	for i := 0; i < 2; i++ {
		task := next(t, f)
		eventually(t, func() bool {
			current := f.engine.Snapshot().Tasks[task.ID()]
			return current.State == "waiting" && current.FailureCode == "provider_usage_limited" && current.NextCheck == reset.UTC().Format(time.RFC3339)
		})
	}
	f.remote.mu.Lock()
	defer f.remote.mu.Unlock()
	final := 0
	for _, r := range f.remote.reports {
		if r.Status == "running" {
			continue
		}
		final++
		if r.Status != "deferred" || r.RetryCount != 0 || r.NextCheckAt == nil || !r.NextCheckAt.Equal(reset) || r.FailureCode == nil || *r.FailureCode != "provider_usage_limited" || !strings.Contains(r.Summary, "usage limit reached") {
			t.Fatalf("usage limit spent a retry or lost its reset: %+v", r)
		}
	}
	if final != 2 {
		t.Fatalf("final reports=%d", final)
	}
}

func TestFailedProviderLoginPausesTurnsUntilProbeSucceedsThenResumes(t *testing.T) {
	var mu sync.Mutex
	loggedIn, completed := false, false
	runs, probes := 0, 0
	execute := func(_ context.Context, task *workerapi.TaskAttempt) (scheduler.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		runs++
		if !loggedIn {
			return scheduler.Result{}, &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureProvider, Code: scheduler.ProviderUnauthenticated, Message: "claude authentication expired or missing", Stage: "agent"}, AvailableAt: time.Now().Add(time.Minute), Unauthenticated: "claude"}
		}
		completed = true
		return scheduler.Result{Outcome: workerapi.Outcome{Summary: "Observed"}}, nil
	}
	f := newFixtureWith(t, nil, execute, func(options *scheduler.Options) {
		options.AuthenticationRetry = 20 * time.Millisecond
		options.ProbeAuthentication = func(_ context.Context, provider string) error {
			mu.Lock()
			defer mu.Unlock()
			probes++
			if provider != "claude" || !loggedIn {
				return errors.New("still logged out")
			}
			return nil
		}
		// The same watched PR stays due until a turn completes for it.
		options.NextIssue = nil
		options.NextCare = func(ctx context.Context, session *workerapi.Session) (*workerapi.TaskAttempt, error) {
			mu.Lock()
			done := completed
			mu.Unlock()
			if done {
				return nil, nil
			}
			number := int64(1)
			control, err := session.TaskControl(ctx)
			if err != nil {
				return nil, err
			}
			return session.StartTask(ctx, workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/widget"}, control, nil)
		}
	})
	first := next(t, f)
	eventually(t, func() bool {
		current := f.engine.Snapshot().Tasks[first.ID()]
		return current.State == "waiting" && current.FailureCode == scheduler.ProviderUnauthenticated
	})
	// The worker reports the failed login by name and keeps probing with
	// backoff instead of starting another turn.
	eventually(t, func() bool {
		snapshot := f.engine.Snapshot()
		mu.Lock()
		defer mu.Unlock()
		return snapshot.State == "degraded" && strings.Contains(snapshot.Detail, "claude authentication expired or missing") && probes >= 2
	})
	noTask(t, f)
	mu.Lock()
	if runs != 1 {
		mu.Unlock()
		t.Fatalf("provider turns started while unauthenticated: %d", runs)
	}
	loggedIn = true
	mu.Unlock()
	resumed := next(t, f)
	eventually(t, func() bool {
		snapshot := f.engine.Snapshot()
		return snapshot.Tasks[resumed.ID()].State == "completed" && snapshot.State != "degraded"
	})
	f.remote.mu.Lock()
	defer f.remote.mu.Unlock()
	failed := 0
	for _, r := range f.remote.reports {
		if r.FailureCode != nil && *r.FailureCode == scheduler.ProviderUnauthenticated {
			failed++
			if r.Status != "deferred" || r.RetryCount != 0 || r.NextCheckAt == nil {
				t.Fatalf("failed login spent a retry or was not a wait: %+v", r)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("failed login recorded %d times", failed)
	}
}
