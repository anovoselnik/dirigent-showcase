package workerapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

func TestIssueInventoryPaginationPreservesCompleteHistory(t *testing.T) {
	for _, scenario := range []string{"complete", "unavailable", "policy_changed", "cursor_repeated"} {
		t.Run(scenario, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.Header().Set("Content-Type", "application/json")
				page := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, CarePolicy: testCarePolicy()}
				if r.URL.Query().Get("after") == "" {
					for n := int64(1); n <= 1000; n++ {
						page.Tasks = append(page.Tasks, workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: n, Status: "completed", RetryLimit: 3})
					}
					cursor := int64(1000)
					page.NextAfter = &cursor
				} else {
					if r.URL.Query().Get("after") != "1000" {
						t.Error("wrong inventory cursor")
					}
					if scenario == "unavailable" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					if scenario == "policy_changed" {
						page.DevelopmentMode = "supervised"
					}
					if scenario == "cursor_repeated" {
						cursor := int64(1000)
						page.NextAfter = &cursor
					}
					pr := int64(2001)
					page.Tasks = []workerv1.WorkerTaskState{
						{ResourceKind: "issue", TaskId: uuid.New(), Number: 1001, Status: "completed", RetryLimit: 3},
						{ResourceKind: "issue", TaskId: uuid.New(), Number: 1002, Status: "interrupted", RetryLimit: 3, Manual: true},
						{ResourceKind: "issue", TaskId: uuid.New(), Number: 1003, Status: "completed", RetryLimit: 3, Publication: &workerv1.IssuePublication{Id: uuid.New(), Marker: "marker", Branch: "dirigent/issue-1003", BaseRef: "main", HeadSha: strings.Repeat("a", 40), ExpectedHead: "", State: "published", PullRequestNumber: &pr, IssueCompletionState: "awaiting_merge"}},
					}
				}
				json.NewEncoder(w).Encode(page)
			}))
			defer server.Close()
			client, _ := NewClient(server.URL, "credential")
			session := &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
			control, err := session.TaskControl(context.Background())
			if scenario != "complete" {
				if err == nil || control != nil {
					t.Fatalf("partial or inconsistent inventory exposed to selection: %v %v", control, err)
				}
				return
			}
			if err != nil || requests != 2 || len(control.Tasks) != 1003 || control.NextAfter != nil || control.Tasks[1000].Status != "completed" || !control.Tasks[1001].Manual || control.Tasks[1002].Publication == nil || *control.Tasks[1002].Publication.PullRequestNumber != 2001 {
				t.Fatalf("tail task/publication facts lost: %+v %v", control, err)
			}
		})
	}
}

func TestRejectedIssueStartDoesNotOccupyPendingReportSlot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":{"code":"task_report_conflict","message":"Another task is executing","request_id":"busy","retryable":false}}`)
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-credential")
	session := &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New(), ProjectId: 1}}
	number := int64(187)
	attempt, err := session.StartTask(context.Background(), ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"}, &workerv1.TaskControl{Repository: "owner/repo"}, nil)
	if err == nil || attempt != nil {
		t.Fatalf("definite rejection became an uncertain active report: %v %v", attempt, err)
	}
}

func TestInvalidRestoredIssueAbandonmentIsRepairable(t *testing.T) {
	attemptID := uuid.New()
	for _, number := range []*int64{nil, new(int64)} {
		intent := CancellationIntent{TaskAttemptID: attemptID, Target: ResourceTarget{Kind: "issue", Number: number}}
		if err := (&Client{}).CancelPending(context.Background(), intent, &Session{}); err == nil || !strings.Contains(err.Error(), "repair the private cancellation recovery file") {
			t.Fatalf("malformed receipt was not rejected before transport: %v", err)
		}
	}
}

func TestIssueAbandonmentReplaysOriginalAttemptUnderCurrentRun(t *testing.T) {
	oldRun, currentRun, attemptID, taskID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, currentRun.String()) {
			t.Error("abandonment reused the stopped run")
		}
		var body workerv1.TaskAbandonmentRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.AttemptId != attemptID || body.Action != "abandon" {
			t.Errorf("lost original operator intent: %+v %v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: taskID, Number: 187, Status: "blocked", RetryCount: 1, RetryLimit: 3, Manual: true})
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "project-credential")
	if err != nil {
		t.Fatal(err)
	}
	number := int64(187)
	old := &Session{client: client, response: workerv1.SessionResponse{SessionId: oldRun, ProjectId: 1}}
	a := &TaskAttempt{session: old, target: ResourceTarget{Kind: "issue", Number: &number, Repository: "owner/repo"}, report: workerv1.WorkerTaskReport{AttemptId: attemptID}}
	// The scheduler stores this exact private receipt before stopping execution.
	data, err := json.Marshal(a.CancellationIntent())
	if err != nil {
		t.Fatal(err)
	}
	var restored CancellationIntent
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	current := &Session{client: client, response: workerv1.SessionResponse{SessionId: currentRun, ProjectId: 1}}
	if err := client.CancelPending(context.Background(), restored, current); err == nil {
		t.Fatal("unavailable Rails acknowledged abandonment")
	}
	if err := client.CancelPending(context.Background(), restored, current); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 {
		t.Fatal("abandonment was not replayed")
	}
}

func testCarePolicy() workerv1.CarePolicy {
	return workerv1.CarePolicy{ExcludedAuthors: []string{}, ExcludedLabels: []string{}, AllowedKinds: []string{}, PullRequests: []int64{}, Authors: []string{}, Labels: []string{}, Branches: []string{}, BotLogins: []string{}, BranchUpdate: workerv1.ProjectBranchUpdatePolicy{Strategy: "manual", Conflicts: "manual", OwnedPullRequests: []int64{}}}
}
