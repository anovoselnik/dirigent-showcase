package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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

func careTaskFixture(t *testing.T, head string) (*localengine.Engine, *workerapi.TaskAttempt, controlroot.Policy) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/sessions") {
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"session_id": uuid.NewString(), "project_id": 65, "protocol_version": "2026-12-04.1", "development_mode": "automatic", "branch_update": map[string]any{"strategy": "manual", "conflicts": "manual", "max_attempts": 0, "timeout_seconds": 0, "owned_pull_requests": []int64{}}, "publication": map[string]string{"readiness": "ready"}})
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/task-reports") {
			t.Errorf("unexpected task API %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: "running", RetryLimit: 3})
	}))
	t.Cleanup(server.Close)
	client, _ := workerapi.NewClient(server.URL, "fixture")
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{Execution: workerapi.NewExecution("test"), ProjectID: 65, ClientName: "fixture", ClientVersion: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	n := int64(61)
	task, err := session.StartTask(context.Background(), workerapi.ResourceTarget{Kind: "pull_request", Number: &n, Repository: "acme/repo", DefaultBranch: "main", ObservedBaseline: "pull_request:61:" + head}, &workerv1.TaskControl{Repository: "acme/repo", DevelopmentMode: "automatic"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := localengine.Open(localengine.Options{Root: testenv.TempDir(t), Repository: "acme/repo"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close() })
	policy := controlroot.Default(server.URL, 65, "acme/repo")
	policy.Care.Mode = "maintenance"
	return engine, task, policy
}

func TestCareWaitsForCurrentCIAndReportsBillingBeforeInvokingAgent(t *testing.T) {
	for _, state := range []string{"pending", "billing", "success"} {
		t.Run(state, func(t *testing.T) {
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/pulls/61"):
					json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "head": map[string]any{"sha": head, "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/repo"}}})
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					status, conclusion := "completed", "success"
					if state == "pending" {
						status = "in_progress"
					}
					if state == "billing" {
						conclusion = "failure"
					}
					json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{map[string]any{"id": 123, "status": status, "conclusion": conclusion}}})
				case strings.HasSuffix(r.URL.Path, "/annotations"):
					json.NewEncoder(w).Encode([]any{map[string]string{"annotation_level": "failure", "message": "The job was not started because recent account payments have failed or your spending limit needs to be increased."}})
				case strings.HasSuffix(r.URL.Path, "/reviews"):
					json.NewEncoder(w).Encode([]any{})
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer github.Close()
			engine, task, policy := careTaskFixture(t, head)
			observer, _ := githubapi.NewObserver(github.URL, "read")
			calls := 0
			execute := prExecution(policy, engine, observer, func(_ context.Context, _ *workerapi.TaskAttempt, snapshot githubapi.PullRequestObservation) (workerapi.Outcome, error) {
				calls++
				return workerapi.Outcome{Summary: "Care observed"}, nil
			})
			result, err := execute(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			if state == "billing" {
				if calls != 0 || result.Outcome.Handoff == nil || !strings.Contains(result.Outcome.Handoff.Summary, "billing") {
					t.Fatalf("billing outcome: %+v calls %d", result, calls)
				}
			} else if result.WaitUntil.IsZero() {
				t.Fatal("ordinary CI/review wait retained task slot")
			}
			if _, err := task.Revalidate(context.Background(), result.Revalidator); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReadinessRefreshRemainsCancellableAndTransientFailuresRetry(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, mode := range []string{"complete", "outage", "stale"} {
		transient := mode == "outage"
		t.Run(mode, func(t *testing.T) {
			graphs := 0
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/pulls/61"):
					json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "mergeable": true, "mergeable_state": "clean", "head": map[string]any{"sha": head, "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/repo"}}})
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{}})
				case strings.HasSuffix(r.URL.Path, "/reviews"), strings.HasSuffix(r.URL.Path, "/rules/branches/main"):
					json.NewEncoder(w).Encode([]any{})
				case r.URL.Path == "/graphql":
					graphs++
					if transient {
						w.WriteHeader(503)
						return
					}
					time.Sleep(20 * time.Millisecond)
					decision := any(nil)
					if mode == "stale" {
						decision = "CHANGES_REQUESTED"
					}
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": head, "baseRefOid": base, "state": "OPEN", "reviewDecision": decision, "mergeStateStatus": "CLEAN", "baseRef": map[string]any{"name": "main", "branchProtectionRule": nil}, "reviewThreads": map[string]any{"nodes": []any{}, "pageInfo": map[string]bool{"hasNextPage": false}}}}}})
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer github.Close()
			engine, task, policy := careTaskFixture(t, head)
			policy.Care.Mode = "disabled"
			previous := githubapi.TransientReadBackoff
			githubapi.TransientReadBackoff = []time.Duration{time.Millisecond}
			defer func() { githubapi.TransientReadBackoff = previous }()
			observer, _ := githubapi.NewObserver(github.URL, "read")
			result, err := prExecution(policy, engine, observer, func(context.Context, *workerapi.TaskAttempt, githubapi.PullRequestObservation) (workerapi.Outcome, error) {
				return workerapi.Outcome{Summary: "Ready", Care: &workerv1.CareOutcome{Outcome: "ready"}, MergeReadiness: &workerapi.MergeReadiness{Decision: workerapi.MergeReady, HeadSHA: head}}, nil
			})(context.Background(), task)
			if transient {
				var failure *scheduler.ExecutionFailure
				if !errors.As(err, &failure) || failure.Failure.Code != "github_unavailable" || failure.AvailableAt.IsZero() || graphs != 2 {
					t.Fatalf("transient read did not retry and defer: %v graphs=%d", err, graphs)
				}
				return
			}
			if err != nil || graphs != 1 {
				t.Fatal(err, graphs)
			}
			if mode == "stale" {
				if result.Outcome.MergeReadiness != nil || !strings.Contains(result.WaitReason, "changed before readiness") || time.Until(result.WaitUntil) > 2*time.Minute {
					t.Fatalf("stale readiness was announced: %+v", result)
				}
				return
			}
			if result.Outcome.MergeReadiness == nil || !strings.HasPrefix(result.WaitReason, "Merge-ready at aaaaaaaaaaaa") || time.Until(result.WaitUntil) < 10*time.Minute {
				t.Fatalf("revalidated readiness did not hand off: %+v", result)
			}
			if _, err := task.Revalidate(context.Background(), result.Revalidator); err != nil {
				t.Fatal(err)
			}
			if graphs != 1 {
				t.Fatal("final task report repeated complete review refresh")
			}
		})
	}
}

func TestSettleCareAnnouncesOnlyCurrentHeads(t *testing.T) {
	ready := func() *workerapi.MergeReadiness {
		return &workerapi.MergeReadiness{Decision: workerapi.MergeReady, HeadSHA: strings.Repeat("a", 40)}
	}
	for _, test := range []struct {
		name        string
		pending     int
		outcome     workerapi.Outcome
		stale, want string
		keep        bool
	}{
		{name: "ready", outcome: workerapi.Outcome{MergeReadiness: ready()}, want: "Merge-ready at aaaaaaaaaaaa", keep: true},
		{name: "blocked", outcome: workerapi.Outcome{MergeReadiness: ready(), Handoff: &workerapi.Handoff{UnresolvedAction: "Answer the question"}}},
		{name: "pending", pending: 1, outcome: workerapi.Outcome{MergeReadiness: ready()}, want: "Waiting for current-head CI checks"},
		{name: "effect", outcome: workerapi.Outcome{MergeReadiness: ready(), EffectApplied: true}, want: "Waiting for current-head CI checks"},
		{name: "stale", outcome: workerapi.Outcome{MergeReadiness: ready()}, stale: "Waiting for PR authority or prerequisites: issue #9 open", want: "Waiting for PR authority or prerequisites"},
		{name: "not-ready", outcome: workerapi.Outcome{}, want: "Waiting for PR checks or human review"},
	} {
		t.Run(test.name, func(t *testing.T) {
			observation := githubapi.PullRequestObservation{}
			observation.Checks.Pending = test.pending
			until, reason := settleCare(observation, &test.outcome, test.stale)
			if (test.outcome.MergeReadiness != nil) != test.keep || !strings.HasPrefix(reason, test.want) || (test.want == "") != until.IsZero() {
				t.Fatalf("until=%v reason=%q readiness=%+v", until, reason, test.outcome.MergeReadiness)
			}
		})
	}
}
