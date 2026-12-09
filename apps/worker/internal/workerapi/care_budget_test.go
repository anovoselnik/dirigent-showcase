package workerapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

func TestUsageLimitedAttemptKeepsCareBudgetsAndRetryCount(t *testing.T) {
	ctx := context.Background()
	control := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, Tasks: []workerv1.WorkerTaskState{}, CarePolicy: testCarePolicy()}
	var reports []workerv1.WorkerTaskReport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/task-reports") {
			t.Errorf("unexpected coordinator endpoint %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var report workerv1.WorkerTaskReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, report)
		json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryCount: report.RetryCount, RetryLimit: report.RetryLimit, NextCheckAt: report.NextCheckAt, FailureCode: report.FailureCode, CareBudgets: report.CareBudgets})
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-token")
	session := &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	n := int64(61)
	head := strings.Repeat("a", 40)
	earlier := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	previous := &workerv1.WorkerTaskState{RetryCount: 1, RetryLimit: 3, CareBudgets: &[]workerv1.CareBudget{{Key: "conflicts:base", HeadSha: head, Limit: 2, Used: 1, Deadline: &earlier}}}
	task, err := session.StartTask(ctx, ResourceTarget{Repository: control.Repository, Kind: "pull_request", Number: &n}, &control, previous)
	if err != nil {
		t.Fatal(err)
	}
	// A fresh key disappears again; an existing key keeps its count and deadline.
	for _, key := range []string{"conflicts:base", "conflicts:next"} {
		restore := task.CareBudgetCheckpoint(key, head)
		if _, err := task.CareDeadline(ctx, key, head, 2, 2*time.Hour); err != nil {
			t.Fatal(err)
		}
		if err := task.ReserveCareBudget(ctx, key, head, 2); err != nil {
			t.Fatal(err)
		}
		if err := restore(ctx); err != nil {
			t.Fatal(err)
		}
	}
	budgets := *reports[len(reports)-1].CareBudgets
	if len(budgets) != 1 || budgets[0].Used != 1 || budgets[0].Deadline == nil || !budgets[0].Deadline.Equal(earlier) {
		t.Fatalf("usage-limited attempt changed care budgets: %+v", budgets)
	}
	until := time.Now().Add(26 * time.Hour).UTC().Truncate(time.Second)
	disposition, err := task.Unavailable(ctx, Failure{Category: FailureProvider, Code: "provider_usage_limited", Message: "codex usage limit reached (resets tomorrow)", Stage: "agent"}, until)
	if err != nil {
		t.Fatal(err)
	}
	last := reports[len(reports)-1]
	if disposition.Status != "waiting" || last.Status != "deferred" || last.RetryCount != 1 || last.NextCheckAt == nil || !last.NextCheckAt.Equal(until) || *last.FailureCode != "provider_usage_limited" || last.Summary != "codex usage limit reached (resets tomorrow)" {
		t.Fatalf("usage limit was not an availability wait: %+v %+v", disposition, last)
	}
}

func TestInterruptedCareAttemptKeepsRetryAndCareBudgets(t *testing.T) {
	ctx := context.Background()
	control := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, Tasks: []workerv1.WorkerTaskState{}, CarePolicy: testCarePolicy()}
	var reports []workerv1.WorkerTaskReport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/task-reports") {
			t.Errorf("unexpected coordinator endpoint %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var report workerv1.WorkerTaskReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, report)
		json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryCount: report.RetryCount, RetryLimit: report.RetryLimit, NextCheckAt: report.NextCheckAt, FailureCode: report.FailureCode, CareBudgets: report.CareBudgets})
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-token")
	session := &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	n := int64(61)
	head := strings.Repeat("a", 40)
	target := ResourceTarget{Repository: control.Repository, Kind: "pull_request", Number: &n}
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	ci := workerv1.TaskAction{Id: uuid.New(), Kind: "retry_ci", Key: "ci:1/1", HeadSha: head, Branch: "dirigent/issue-61", ExpectedHead: head, State: workerv1.TaskActionStatePending}
	start := []workerv1.CareBudget{{Key: "conflicts:base", HeadSha: head, Limit: 2, Used: 1, Deadline: &later}}
	previous := &workerv1.WorkerTaskState{RetryCount: 1, RetryLimit: 3, Actions: &[]workerv1.TaskAction{ci}, CareBudgets: &start}
	for _, phase := range []string{"rebasing", "verifying"} {
		t.Run(phase, func(t *testing.T) {
			task, err := session.StartTask(ctx, target, &control, previous)
			if err != nil {
				t.Fatal(err)
			}
			// The stopped pass started a fresh time limit, spent a conflict attempt
			// and reserved a CI retry whose provider action may already exist.
			if _, err := task.CareDeadline(ctx, "conflicts:next", head, 2, 5*time.Minute); err != nil {
				t.Fatal(err)
			}
			if err := task.ReserveCareBudget(ctx, "conflicts:base", head, 2); err != nil {
				t.Fatal(err)
			}
			if err := task.ReserveCareBudget(ctx, "ci:1/1", head, 1); err != nil {
				t.Fatal(err)
			}
			if err := task.Progress(ctx, phase); err != nil {
				t.Fatal(err)
			}
			if err := task.Interrupt(ctx); err != nil {
				t.Fatal(err)
			}
			last := reports[len(reports)-1]
			if last.Status != "interrupted" || last.RetryCount != 1 || last.RetryLimit != 3 || last.NextCheckAt != nil || last.FailureCode != nil {
				t.Fatalf("interruption was not a prompt retry: %+v", last)
			}
			budgets := *last.CareBudgets
			if len(budgets) != 2 || budgets[0].Key != "conflicts:base" || budgets[0].Used != 1 || budgets[0].Deadline == nil || !budgets[0].Deadline.Equal(later) || budgets[1].Key != "ci:1/1" || budgets[1].Used != 1 {
				t.Fatalf("interruption changed care budgets: %+v", budgets)
			}
			// The next start retries with the untouched budget and a full time limit.
			retry, err := session.StartTask(ctx, target, &control, &workerv1.WorkerTaskState{RetryCount: last.RetryCount, RetryLimit: last.RetryLimit, Actions: &[]workerv1.TaskAction{ci}, CareBudgets: last.CareBudgets})
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			window, err := retry.CareDeadline(ctx, "conflicts:next", head, 2, 5*time.Minute)
			if err != nil || !window.Fresh || window.Deadline.Before(began.Add(5*time.Minute)) {
				t.Fatalf("retry inherited the interrupted time limit: %+v %v", window, err)
			}
			if err := retry.ReserveCareBudget(ctx, "conflicts:base", head, 2); err != nil {
				t.Fatalf("retry lost the interrupted conflict attempt: %v", err)
			}
		})
	}
}

func TestEachCareAttemptHasItsOwnTimeLimit(t *testing.T) {
	ctx := context.Background()
	control := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, Tasks: []workerv1.WorkerTaskState{}, CarePolicy: testCarePolicy()}
	var reports []workerv1.WorkerTaskReport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var report workerv1.WorkerTaskReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, report)
		json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryCount: report.RetryCount, RetryLimit: report.RetryLimit, CareBudgets: report.CareBudgets})
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-token")
	session := &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	n := int64(61)
	head := strings.Repeat("a", 40)
	key := "conflicts:" + strings.Repeat("b", 40)
	target := ResourceTarget{Repository: control.Repository, Kind: "pull_request", Number: &n}
	start := func(budgets []workerv1.CareBudget, outcome *workerv1.TaskOutcome) *TaskAttempt {
		t.Helper()
		task, err := session.StartTask(ctx, target, &control, &workerv1.WorkerTaskState{RetryLimit: 3, CareBudgets: &budgets, Outcome: outcome})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	recorded := func() workerv1.CareBudget {
		t.Helper()
		budgets := *reports[len(reports)-1].CareBudgets
		if len(budgets) != 1 || budgets[0].Deadline == nil {
			t.Fatalf("unexpected budgets: %+v", budgets)
		}
		return budgets[0]
	}

	// Attempt 1 ran out its limit; attempt 2 gets a full fresh one.
	expired := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	task := start([]workerv1.CareBudget{{Key: key, HeadSha: head, Limit: 3, Used: 1, Deadline: &expired}}, nil)
	began := time.Now()
	window, err := task.CareDeadline(ctx, key, head, 3, 10*time.Minute)
	if err != nil || !window.Fresh || window.Used != 1 || window.Deadline.Before(began.Add(10*time.Minute)) {
		t.Fatalf("attempt 2 did not get a fresh time limit: %+v %v", window, err)
	}
	// The first attempt of a pass keeps the limit the pass started.
	first, err := task.ReserveCareAttempt(ctx, key, head, 3, 0)
	if err != nil || first.Used != 2 || !first.Deadline.Equal(window.Deadline) {
		t.Fatalf("first attempt of the pass moved its limit: %+v %v", first, err)
	}
	// A later attempt of the same pass starts its own limit when reserved.
	time.Sleep(10 * time.Millisecond)
	began = time.Now()
	second, err := task.ReserveCareAttempt(ctx, key, head, 3, 10*time.Minute)
	if err != nil || second.Used != 3 || second.Deadline.Before(began.Add(10*time.Minute)) || !second.Deadline.After(first.Deadline) {
		t.Fatalf("later attempt shared the earlier limit: %+v %v", second, err)
	}

	// A restart continues against the interrupted attempt's recorded deadline.
	budget := recorded()
	restarted := start(*reports[len(reports)-1].CareBudgets, nil)
	window, err = restarted.CareDeadline(ctx, key, head, 3, time.Hour)
	if err != nil || window.Fresh || window.Used != 3 || !window.Deadline.Equal(*budget.Deadline) {
		t.Fatalf("restart replaced the attempt's deadline: %+v %v", window, err)
	}
	// After the last attempt's limit ends, no pass starts another one.
	var exhausted *CareBudgetExhausted
	spent := start([]workerv1.CareBudget{{Key: key, HeadSha: head, Limit: 3, Used: 3, Deadline: &expired}}, nil)
	if _, err := spent.CareDeadline(ctx, key, head, 3, time.Hour); !errors.As(err, &exhausted) {
		t.Fatalf("exhausted attempts started another time limit: %v", err)
	}
	if _, err := spent.ReserveCareAttempt(ctx, key, head, 3, time.Hour); !errors.As(err, &exhausted) {
		t.Fatalf("exhausted attempts reserved another: %v", err)
	}

	// Earlier attempt stops survive in the previous outcome's evidence.
	reference, other := key+"@"+head+"#1", "elsewhere"
	outcome := &workerv1.TaskOutcome{Evidence: []workerv1.OutcomeEvidence{
		{Kind: "observation", Result: "informational", Summary: "Branch update attempt 1/3: time limit reached during verification", Reference: &reference},
		{Kind: "test", Result: "failed", Summary: "Unrelated", Reference: &other},
	}}
	evidence := start([]workerv1.CareBudget{}, outcome).PreviousEvidence(key + "@" + head + "#")
	if len(evidence) != 1 || evidence[0].Reference != reference || evidence[0].Summary != "Branch update attempt 1/3: time limit reached during verification" {
		t.Fatalf("previous attempt stops not returned: %+v", evidence)
	}

	// The merge readiness the previous report announced is returned for an
	// unchanged PR to keep without a new care pass.
	if start([]workerv1.CareBudget{}, outcome).PreviousMergeReadiness() != nil {
		t.Fatal("an outcome without readiness returned one")
	}
	mention := "<@1>"
	outcome.MergeReadiness = &workerv1.MergeReadiness{Decision: "ready", HeadSha: head, WorkflowFingerprint: "workflow", EvidenceVersion: "evidence", ChecksSummary: "checks", ReviewEvidence: "review", ResolvedSpecEvidence: []string{"spec"}, Mention: &mention, PullRequest: workerv1.MergeReadyPullRequest{Number: 61, Title: "Ready", Url: "https://github.com/acme/repo/pull/61"}}
	readiness := start([]workerv1.CareBudget{}, outcome).PreviousMergeReadiness()
	if readiness == nil || readiness.Decision != MergeReady || readiness.HeadSHA != head || readiness.WorkflowFingerprint != "workflow" || readiness.EvidenceVersion != "evidence" || readiness.Mention != mention || readiness.PullRequest.URL != "https://github.com/acme/repo/pull/61" || len(readiness.ResolvedSpecEvidence) != 1 {
		t.Fatalf("previous readiness not returned: %+v", readiness)
	}
	// The risk tier the report carried is kept with the readiness it belongs to.
	for _, tier := range []RiskTier{
		{Tier: "docs", ChangedLines: 401, MaxChangedLines: 400, OverLimit: true, ChangesPolicy: true, MapCommit: head},
		{Reason: "map_invalid", Detail: "the map is not valid TOML", ChangedLines: 2, MapCommit: head},
	} {
		outcome.MergeReadiness.RiskTier = riskTierReport(tier)
		kept := start([]workerv1.CareBudget{}, outcome).PreviousMergeReadiness()
		if kept.RiskTier == nil || *kept.RiskTier != tier {
			t.Fatalf("previous risk tier = %+v, want %+v", kept.RiskTier, tier)
		}
	}
}
