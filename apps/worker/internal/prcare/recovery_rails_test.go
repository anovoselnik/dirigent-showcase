package prcare_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// Kill the process after GitHub accepted a write, before the controller can
// acknowledge it. Rails and the external provider survive the process.
func TestCareExternalWritesRecoverAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_V1_GUIDANCE_TEST") == "" {
		t.Skip("requires real Rails fixture")
	}
	ctx := context.Background()
	project, _ := strconv.ParseInt(os.Getenv("WORKER_V1_PROJECT_ID"), 10, 64)
	client, err := workerapi.NewClient(os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	if err != nil {
		t.Fatal(err)
	}
	open := func(t *testing.T, identity *workerv1.ExecutionIdentity) *workerapi.Session {
		t.Helper()
		session, err := client.OpenSession(ctx, workerapi.SessionOptions{Execution: identity, ProjectID: project, ClientName: "care-recovery", ClientVersion: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	mode := os.Getenv("CARE_RECOVERY_CHILD")
	if mode != "" {
		var identity workerv1.ExecutionIdentity
		if err := json.Unmarshal([]byte(os.Getenv("CARE_RECOVERY_OWNER")), &identity); err != nil {
			t.Fatal(err)
		}
		session := open(t, &identity)
		control, err := session.TaskControl(ctx)
		if err != nil {
			t.Fatal(err)
		}
		number := int64(67)
		if mode == "feedback" {
			number = 68
		}
		target := workerapi.ResourceTarget{Kind: "pull_request", Repository: session.RepositoryFullName(), Number: &number, DefaultBranch: "main"}
		task, err := session.StartTask(ctx, target, control, previousCareTask(control, number))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := task.CareDeadline(ctx, "conflicts:"+base, head, 1, time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := task.ReserveCareBudget(ctx, "conflicts:"+base, head, 1); err != nil {
			t.Fatal(err)
		}
		if mode == "ci" {
			policy := controlroot.MaintenancePolicy{ShadowEvidenceSHA: strings.Repeat("d", 64)}
			provider := &githubapi.MaintenanceProvider{Root: os.Getenv("CARE_RECOVERY_PROVIDER"), Policy: policy, AllowedPullRequests: []int64{67}}
			_, err = task.ExecuteMaintenance(ctx, workerapi.Maintenance{WorkflowRunID: "123", RunAttempt: "1", HeadSHA: head, ExpectedHead: head, BaseSHA: base, Branch: "dirigent/issue-67", Body: "Transient runner failure", ShadowEvidenceSHA: policy.ShadowEvidenceSHA}, provider)
			var throttled *workerapi.RetryableProviderError
			if !errors.As(err, &throttled) {
				t.Fatalf("expected definite throttle before accepted write: %v", err)
			}
			_, err = task.ExecuteMaintenance(ctx, workerapi.Maintenance{WorkflowRunID: "123", RunAttempt: "1", HeadSHA: head, ExpectedHead: head, BaseSHA: base, Branch: "dirigent/issue-67", Body: "Transient runner failure", ShadowEvidenceSHA: policy.ShadowEvidenceSHA}, provider)
		} else {
			observer, _ := githubapi.NewObserver(os.Getenv("CARE_RECOVERY_PROVIDER"), "read")
			feedback, readErr := observer.FeedbackContext(ctx, target, nil)
			if readErr != nil {
				t.Fatal(readErr)
			}
			comments, _ := githubapi.NewCommentExecutor(os.Getenv("CARE_RECOVERY_PROVIDER"))
			_, err = task.ExecuteFeedback(ctx, workerapi.FeedbackReply{Target: feedback.Items[0].Target, Kind: "reply", Body: "Declined: this behavior is required by the specification.", HeadSHA: head, BaseSHA: base}, &githubapi.FeedbackProvider{CommentExecutor: comments})
		}
		t.Fatalf("write should remain blocked until process kill: %v", err)
	}
	for _, mode := range []string{"ci", "feedback"} {
		t.Run(mode, func(t *testing.T) {
			number := int64(67)
			if mode == "feedback" {
				number = 68
			}
			identity := workerapi.NewExecution("interrupted care")
			encoded, _ := json.Marshal(identity)
			// Discover the binding without keeping the execution slot owned.
			session := open(t, identity)
			repository := session.RepositoryFullName()
			originalSession := session
			t.Cleanup(func() { _ = originalSession.Release(ctx) })
			var writes atomic.Int32
			var rejected atomic.Bool
			var visible atomic.Bool
			accepted := make(chan struct{}, 1)
			fixture := &testenv.FeedbackServer{}
			fixture.Add("comments", "feedback", "Please remove required behavior", "reviewer", "User", "", false)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" && r.URL.Path != "/graphql" {
					if mode == "ci" && !rejected.Swap(true) {
						w.WriteHeader(429)
						return
					}
					writes.Add(1)
					if mode == "feedback" {
						fixture.ServeHTTP(httptest.NewRecorder(), r)
					}
					accepted <- struct{}{}
					<-r.Context().Done()
					return
				}
				if r.URL.Path == "/graphql" {
					fixture.ServeHTTP(w, r)
					return
				}
				if strings.Contains(r.URL.Path, "/actions/runs/") {
					attempt := 1
					if visible.Load() {
						attempt = 2
					}
					json.NewEncoder(w).Encode(map[string]any{"id": 123, "run_attempt": attempt, "head_sha": head, "head_branch": "dirigent/issue-67", "event": "pull_request", "status": "completed", "conclusion": "failure", "repository": map[string]string{"full_name": repository}, "head_repository": map[string]string{"full_name": repository}})
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"number": number, "state": "open", "updated_at": "2026-09-04T09:01:00Z", "head": map[string]any{"sha": head, "ref": "dirigent/issue-67", "repo": map[string]string{"full_name": repository}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": repository}}})
			}))
			defer server.Close()
			child := exec.Command(os.Args[0], "-test.run=^TestCareExternalWritesRecoverAgainstRealRails$", "-test.v")
			child.Env = append(os.Environ(), "CARE_RECOVERY_CHILD="+mode, "CARE_RECOVERY_OWNER="+string(encoded), "CARE_RECOVERY_PROVIDER="+server.URL)
			var output strings.Builder
			child.Stdout = &output
			child.Stderr = &output
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- child.Wait() }()
			select {
			case <-accepted:
				child.Process.Kill()
				<-exited
			case err := <-exited:
				t.Fatalf("child exited before accepted write: %v %s", err, output.String())
			case <-time.After(20 * time.Second):
				child.Process.Kill()
				<-exited
				t.Fatalf("write not accepted: %s", output.String())
			}
			if err := session.Release(ctx); err != nil {
				t.Fatal(err)
			}
			replacement := workerapi.NewExecution("fresh care")
			replacement.EngineId = identity.EngineId
			session = open(t, replacement)
			defer session.Release(ctx)
			control, err := session.TaskControl(ctx)
			if err != nil {
				t.Fatal(err)
			}
			previous := previousCareTask(control, number)
			if previous == nil || previous.Status != "interrupted" || previous.CareBudgets == nil {
				t.Fatal("lost interrupted history or budget")
			}
			target := workerapi.ResourceTarget{Kind: "pull_request", Repository: repository, Number: &number, DefaultBranch: "main"}
			task, err := session.StartTask(ctx, target, control, previous)
			if err != nil {
				t.Fatal(err)
			}
			originalDeadline := (*previous.CareBudgets)[0].Deadline
			if originalDeadline == nil {
				t.Fatal("lost original deadline")
			}
			window, err := task.CareDeadline(ctx, "conflicts:"+base, head, 1, time.Hour)
			if err != nil || !window.Deadline.Equal(*originalDeadline) || window.Fresh {
				t.Fatal("restart replenished conflict time budget", err)
			}
			var exhausted *workerapi.CareBudgetExhausted
			if err := task.ReserveCareBudget(ctx, "conflicts:"+base, head, 1); !errors.As(err, &exhausted) {
				t.Fatalf("restart replenished conflict budget: %v", err)
			}
			if mode == "ci" {
				policy := controlroot.MaintenancePolicy{ShadowEvidenceSHA: strings.Repeat("d", 64)}
				provider := &githubapi.MaintenanceProvider{Root: server.URL, Policy: policy, AllowedPullRequests: []int64{67}}
				mutation := workerapi.Maintenance{WorkflowRunID: "123", RunAttempt: "1", HeadSHA: head, ExpectedHead: head, BaseSHA: base, Branch: "dirigent/issue-67", Body: "Fresh diagnosis wording", ShadowEvidenceSHA: policy.ShadowEvidenceSHA}
				if _, err := task.ExecuteMaintenance(ctx, mutation, provider); !errors.Is(err, workerapi.ErrCIRetryPending) {
					t.Fatalf("ambiguous rerun did not wait: %v", err)
				}
				if err := task.ReserveCareBudget(ctx, mutation.Key(), head, 1); !errors.As(err, &exhausted) {
					t.Fatalf("restart replenished CI budget: %v", err)
				}
				visible.Store(true)
				if _, err := task.ExecuteMaintenance(ctx, mutation, provider); err != nil {
					t.Fatal(err)
				}
			} else {
				observer, _ := githubapi.NewObserver(server.URL, "read")
				feedback, err := observer.FeedbackContext(ctx, target, nil)
				if err != nil {
					t.Fatal(err)
				}
				comments, _ := githubapi.NewCommentExecutor(server.URL)
				if _, err := task.ExecuteFeedback(ctx, workerapi.FeedbackReply{Target: feedback.Items[0].Target, Kind: "reply", Body: "Different wording after restart", HeadSHA: head, BaseSHA: base}, &githubapi.FeedbackProvider{CommentExecutor: comments}); err != nil {
					t.Fatal(err)
				}
			}
			if writes.Load() != 1 {
				t.Fatalf("repeated accepted write: %d", writes.Load())
			}
			if _, err := task.Wait(ctx, "Waiting for current-head CI and review", time.Now().Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			control, err = session.TaskControl(ctx)
			if err != nil {
				t.Fatal(err)
			}
			state := previousCareTask(control, number)
			if state.Status != "deferred" || state.NextCheckAt == nil || state.RetryCount != 0 {
				t.Fatal("waiting lost its next check or consumed repair budget")
			}
		})
	}
}
