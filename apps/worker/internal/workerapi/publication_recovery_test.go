package workerapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

type closedPublicationExecutor struct {
	calls     int
	recovered int64
}

func (*closedPublicationExecutor) Recheck(context.Context, ResourceTarget, Publication, EffectAuthorization) error {
	return nil
}
func (*closedPublicationExecutor) Publish(context.Context, ResourceTarget, Publication, string, EffectAuthorization) (string, error) {
	return "", nil
}
func (e *closedPublicationExecutor) RecoverPublication(_ context.Context, _ ResourceTarget, identity workerv1.IssuePublication, _ EffectAuthorization) (int64, error) {
	e.calls++
	if identity.PullRequestNumber == nil || *identity.PullRequestNumber != 91 {
		return 0, nil
	}
	return e.recovered, nil
}

func TestOnlyARequestReinspectsAPublishedPullRequest(t *testing.T) {
	for _, test := range []struct {
		name      string
		requested bool
		recovered int64
		calls     int
		state     string
	}{
		{name: "unrequested attempt keeps the publication", recovered: 0, state: "published"},
		{name: "requested attempt retires a closed publication", requested: true, recovered: 0, calls: 1, state: "not_published"},
		{name: "requested attempt keeps a reopened publication", requested: true, recovered: 91, calls: 1, state: "published"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			control := workerv1.TaskControl{Repository: "owner/repo", DefaultBranch: "main", DevelopmentMode: "automatic", Publication: workerv1.ProjectPublicationPolicy{Readiness: "ready"}, Dependencies: []workerv1.IssueDependency{}, Tasks: []workerv1.WorkerTaskState{}, CarePolicy: testCarePolicy()}
			var reported *workerv1.IssuePublication
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/tasks"):
					json.NewEncoder(w).Encode(control)
				case strings.HasSuffix(r.URL.Path, "/controller-authorization"):
					json.NewEncoder(w).Encode(map[string]any{"token": "owner-token", "repository": "owner/repo", "expires_at": time.Now().Add(time.Minute)})
				case strings.HasSuffix(r.URL.Path, "/task-reports"):
					var report workerv1.WorkerTaskReport
					json.NewDecoder(r.Body).Decode(&report)
					reported = report.Publication
					json.NewEncoder(w).Encode(workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: 48, Status: workerv1.WorkerTaskStateStatus(report.Status), RetryLimit: 3, Publication: report.Publication})
				default:
					t.Errorf("unexpected coordinator endpoint %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			client, _ := NewClient(server.URL, "project-token")
			session := &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
			number, published := int64(48), int64(91)
			previous := workerv1.WorkerTaskState{ResourceKind: "issue", TaskId: uuid.New(), Number: 48, Status: "completed", RetryLimit: 3, Publication: &workerv1.IssuePublication{Id: uuid.New(), Marker: "marker", Branch: "dirigent/issue-48", BaseRef: "main", HeadSha: strings.Repeat("a", 40), State: "published", PullRequestNumber: &published, IssueCompletionState: "closed_unmerged"}}
			if test.requested {
				request := uuid.New()
				previous.RequestId = &request
			}
			attempt, err := session.StartTask(ctx, ResourceTarget{Repository: "owner/repo", Kind: "issue", Number: &number}, &control, &previous)
			if err != nil {
				t.Fatal(err)
			}
			executor := &closedPublicationExecutor{recovered: test.recovered}
			recovered, err := attempt.RecoverPublication(ctx, executor)
			if err != nil {
				t.Fatal(err)
			}
			if executor.calls != test.calls || reported == nil || string(reported.State) != test.state {
				t.Fatalf("calls=%d publication=%+v", executor.calls, reported)
			}
			if test.state == "not_published" && (recovered != 0 || reported.PullRequestNumber != nil) {
				t.Fatalf("retired publication kept its PR: %d %+v", recovered, reported)
			}
			if test.state == "published" && recovered != 91 {
				t.Fatalf("published PR lost: %d", recovered)
			}
		})
	}
}
