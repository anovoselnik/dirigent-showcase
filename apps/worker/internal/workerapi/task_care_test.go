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

type taskCareExecutor struct {
	head   string
	writes int
	lose   bool
	before func()
}

func (e *taskCareExecutor) RecheckMaintenance(ctx context.Context, _ ResourceTarget, p Maintenance, a EffectAuthorization) error {
	if e.before != nil {
		e.before()
		e.before = nil
	}
	if err := a.Check(ctx); err != nil {
		return err
	}
	if p.ExpectedHead != e.head {
		return errors.New("head advanced")
	}
	return nil
}
func (e *taskCareExecutor) ApplyMaintenance(ctx context.Context, t ResourceTarget, p Maintenance, _ string, a EffectAuthorization) (string, error) {
	if err := e.RecheckMaintenance(ctx, t, p, a); err != nil {
		return "", err
	}
	e.writes++
	e.head = p.HeadSHA
	if e.lose {
		return "", errors.New("accepted push, lost response")
	}
	return "github-commit:" + p.HeadSHA, nil
}
func (e *taskCareExecutor) InspectMaintenance(_ context.Context, _ ResourceTarget, p Maintenance, _ string, a EffectAuthorization) (string, bool, error) {
	if a.Permission != "repair:read" {
		return "", false, errors.New("incorrect inspection permission")
	}
	return "github-commit:" + p.HeadSHA, e.head == p.HeadSHA, nil
}

func TestCareActionsUseOwnerPolicyAndFreshRemoteState(t *testing.T) {
	for _, scenario := range []string{"sequence", "lost_before", "lost_after", "policy_changed", "selection_changed", "head_changed", "blocked", "verification_failed", "invalid_conclusion", "permanent"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			control := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, Tasks: []workerv1.WorkerTaskState{}, CarePolicy: testCarePolicy()}
			control.CarePolicy.AllowedKinds = []string{"repair_pull_request"}
			state := workerv1.WorkerTaskState{ResourceKind: "pull_request", TaskId: uuid.New(), Number: 61, Status: "running", RetryLimit: 3}
			credentials := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/tasks"):
					json.NewEncoder(w).Encode(control)
				case strings.HasSuffix(r.URL.Path, "/controller-authorization"):
					credentials++
					json.NewEncoder(w).Encode(map[string]any{"token": "owner-token", "repository": "owner/repo", "expires_at": time.Now().Add(time.Minute)})
				case strings.HasSuffix(r.URL.Path, "/task-reports"):
					var report workerv1.WorkerTaskReport
					if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
						t.Fatal(err)
					}
					state.NextCheckAt, state.RetryCount, state.FailureCode = report.NextCheckAt, report.RetryCount, report.FailureCode
					state.Actions, state.ObservedHead, state.Status = report.Actions, report.ObservedHead, workerv1.WorkerTaskStateStatus(report.Status)
					json.NewEncoder(w).Encode(state)
				default:
					t.Errorf("unexpected coordinator endpoint %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			client, _ := NewClient(server.URL, "project-token")
			session := &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
			n := int64(61)
			target := ResourceTarget{Repository: control.Repository, Kind: "pull_request", Number: &n}
			task, err := session.StartTask(ctx, target, &control, nil)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "invalid_conclusion" {
				if _, err := task.Fail(ctx, Failure{Category: FailureSafetyCheckFailed, Code: "invalid_conclusion", Message: "Care conclusion was invalid"}); err != nil {
					t.Fatal(err)
				}
				if state.Status != "blocked" || !AwaitsHuman(&state) || state.NextCheckAt == nil || state.NextCheckAt.Before(time.Now().Add(HumanWaitRecheck-time.Minute)) {
					t.Fatalf("invalid conclusion must wait for a human signal: %+v", state)
				}
				return
			}
			if scenario == "permanent" {
				// A retryable category with budget left would otherwise defer and run again.
				disposition, err := task.Fail(ctx, Failure{Category: FailureProvider, Code: "provider_request_invalid", Message: "codex rejected the request as invalid", Permanent: true})
				if err != nil {
					t.Fatal(err)
				}
				if disposition.Status != "failed" || state.Status != "blocked" || state.RetryCount != state.RetryLimit || state.NextCheckAt != nil || AwaitsHuman(&state) {
					t.Fatalf("permanent failure stayed retryable: %+v %+v", disposition, state)
				}
				return
			}
			if scenario == "blocked" || scenario == "verification_failed" {
				outcome := Outcome{Summary: "Care blocked", Handoff: &Handoff{Summary: "Needs input", UnresolvedAction: "Fix current blocker"}}
				if scenario == "verification_failed" {
					outcome.Evidence = []Evidence{{Kind: EvidenceTest, Result: EvidenceFailed, Summary: "Configured verification failed"}}
				}
				if err := task.Complete(ctx, outcome); err != nil {
					t.Fatal(err)
				}
				wantRetries := 0
				if scenario == "verification_failed" {
					wantRetries = 1
				}
				if state.Status != "blocked" || !AwaitsHuman(&state) || state.NextCheckAt == nil || state.NextCheckAt.Before(time.Now().Add(HumanWaitRecheck-time.Minute)) || state.RetryCount != wantRetries {
					t.Fatalf("blocked budget/wait lost: %+v", state)
				}
				return
			}
			first, second, third := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			executor := &taskCareExecutor{head: first, lose: scenario == "lost_after"}
			p := Maintenance{BaseSHA: first, ExpectedHead: first, HeadSHA: second, Branch: "feature", Body: "Scoped repair"}
			if scenario == "policy_changed" {
				executor.before = func() { control.DevelopmentMode = "observation_only" }
			}
			if scenario == "selection_changed" {
				executor.before = func() { task.CheckCurrent = func(context.Context) error { return errors.New("PR no longer watched") } }
			}
			if scenario == "head_changed" {
				executor.before = func() { executor.head = third }
			}
			if scenario == "lost_before" {
				action := workerv1.TaskAction{Id: uuid.New(), Key: p.Key(), Kind: p.Kind(), Branch: p.Branch, ExpectedHead: first, HeadSha: second, State: "pending"}
				if err := task.recordAction(ctx, action); err != nil {
					t.Fatal(err)
				}
			} else {
				_, err = task.ExecuteMaintenance(ctx, p, executor)
			}
			switch scenario {
			case "policy_changed", "selection_changed", "head_changed":
				if err == nil || executor.writes != 0 {
					t.Fatalf("stale action escaped: %v writes=%d", err, executor.writes)
				}
				return
			case "sequence":
				if err != nil {
					t.Fatal(err)
				}
				p.ExpectedHead, p.HeadSHA = second, third
				if _, err := task.ExecuteMaintenance(ctx, p, executor); err != nil {
					t.Fatal(err)
				}
				if executor.writes != 2 || credentials != 2 || len(*state.Actions) != 2 {
					t.Fatal("bounded sequence required a new generation", state, credentials, executor.writes)
				}
				return
			case "lost_after":
				if err == nil {
					t.Fatal("expected ambiguous result")
				}
			}
			if err := task.Interrupt(ctx); err != nil {
				t.Fatal(err)
			}
			restarted, err := session.StartTask(ctx, target, &control, &state)
			if err != nil {
				t.Fatal(err)
			}
			if err := restarted.ObserveCare(ctx, executor.head, false); err != nil {
				t.Fatal(err)
			}
			expected := "absent"
			if scenario == "lost_after" {
				expected = "applied"
			}
			if len(*state.Actions) != 1 || string((*state.Actions)[0].State) != expected {
				t.Fatalf("lost push not recognized from current remote: %+v", *state.Actions)
			}
			if scenario == "lost_before" && executor.writes != 0 || scenario == "lost_after" && executor.writes != 1 {
				t.Fatal("replayed a prepared repair")
			}
		})
	}
}
