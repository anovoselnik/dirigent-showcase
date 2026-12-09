package prcare_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/google/uuid"
)

func TestGuidanceCrashesAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_V1_GUIDANCE_TEST") == "" {
		t.Skip("requires sequential real Rails fixture")
	}
	ctx := context.Background()
	project, _ := strconv.ParseInt(os.Getenv("WORKER_V1_PROJECT_ID"), 10, 64)
	client, err := workerapi.NewClient(os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.OpenSession(ctx, workerapi.SessionOptions{Execution: workerapi.NewExecution("feedback journey"), ProjectID: project, ClientName: "feedback-seam", ClientVersion: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Release(context.Background()) })
	number := int64(61)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: session.RepositoryFullName(), Number: &number}
	fixture := &testenv.FeedbackServer{RejectNextReply: true, LoseNextReply: true}
	fixture.Add("comments", "human-question", "Which output should this produce?", "reviewer", "User", "", false)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" || strings.HasSuffix(r.URL.Path, "/comments") {
			fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-09-04T09:01:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": target.Repository}}, "base": map[string]any{"sha": base, "repo": map[string]string{"full_name": target.Repository}}})
	}))
	defer provider.Close()
	observer, _ := githubapi.NewObserver(provider.URL, "read-only")
	comments, _ := githubapi.NewCommentExecutor(provider.URL)
	executor := &githubapi.FeedbackProvider{CommentExecutor: comments}
	feedback, err := observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	reply := workerapi.FeedbackReply{Target: feedback.Items[0].Target, Kind: "guidance", Body: "Which empty-value behavior is intended?", HeadSHA: head, BaseSHA: base}
	control, err := session.TaskControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err := session.StartTask(ctx, target, control, previousCareTask(control, number))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.ExecuteFeedback(ctx, reply, executor); err == nil {
		t.Fatal("rejected reply acknowledged")
	}
	if err := task.Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	control, err = session.TaskControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err = session.StartTask(ctx, target, control, previousCareTask(control, number))
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.ExecuteFeedback(ctx, reply, executor)
	if err != nil {
		t.Fatal(err)
	}
	if result.ProviderIdentity != "https://github.com/acme/first/pull/91#reply-1" || fixture.Replies != 1 {
		t.Fatalf("lost response was not recovered: %+v, replies=%d", result, fixture.Replies)
	}
	if err := task.Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	control, err = session.TaskControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err = session.StartTask(ctx, target, control, previousCareTask(control, number))
	if err != nil {
		t.Fatal(err)
	}
	reply.Body = "Reworded question after fresh agent execution"
	result, err = task.ExecuteFeedback(ctx, reply, executor)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.Replies != 1 {
		t.Fatal("fresh wording duplicated guidance")
	}
	outcome := workerapi.Outcome{Summary: "Guidance requested; waiting for a human answer", Handoff: &workerapi.Handoff{Summary: "Guidance is published", UnresolvedAction: "Link the guidance comment in your answer"}}
	if err := task.Complete(ctx, outcome); err != nil {
		t.Fatal(err)
	}
	webhook, _ := json.Marshal(map[string]any{"action": "created", "repository": map[string]string{"full_name": target.Repository}, "issue": map[string]any{"number": 61, "pull_request": map[string]any{}, "updated_at": "2026-09-04T09:01:00Z"}, "comment": map[string]any{"id": 6601, "body": fixture.Bodies()[0], "user": map[string]string{"type": "Bot"}, "performed_via_github_app": map[string]int{"id": 123}}})
	sendGuidanceWebhook(t, webhook)
	sendGuidanceWebhook(t, webhook)
}

func sendGuidanceWebhook(t *testing.T, body []byte) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte("guidance-seam-webhook"))
	mac.Write(body)
	request, err := http.NewRequest(http.MethodPost, os.Getenv("WORKER_V1_BASE_URL")+"/github/webhooks", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", uuid.NewString())
	request.Header.Set("X-GitHub-Event", "issue_comment")
	request.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Fanouts int `json:"fanouts"`
	}
	json.NewDecoder(response.Body).Decode(&result)
	if response.StatusCode != 200 {
		t.Errorf("self webhook status=%d fanouts=%d", response.StatusCode, result.Fanouts)
	}
}
