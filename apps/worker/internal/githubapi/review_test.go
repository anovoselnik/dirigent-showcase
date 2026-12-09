package githubapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestReviewPublishesInlineFindingThreadsAndIsRecognizedByItsMarker(t *testing.T) {
	fixture := &testenv.FeedbackServer{LoseNextReview: true}
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" || strings.HasSuffix(r.URL.Path, "/reviews") {
			fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 91, "state": "open", "updated_at": "2026-09-22T00:00:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": "acme/first"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/first"}}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	comments, _ := NewCommentExecutor(server.URL)
	provider := &FeedbackProvider{CommentExecutor: comments}
	n := int64(91)
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: &n}
	ctx := context.Background()
	review := workerapi.ReviewPublication{Round: 1, Change: strings.Repeat("c", 64), HeadSHA: head, BaseSHA: base, Summary: "Reviewed the importer change against the spec", Findings: []workerapi.ReviewFinding{
		{ID: "r1-a", Path: "importer.go", Line: 12, Severity: workerapi.FindingBlocking, Category: "correctness", Body: "An empty file panics"},
		{ID: "r1-b", Path: "importer_test.go", Line: 3, Severity: workerapi.FindingSuggestion, Category: "tests", Body: "Name the case after the behaviour"},
		{ID: "r1-c", Severity: workerapi.FindingBlocking, Category: "spec", Body: "The import summary required by the spec is missing"},
	}}
	auth := workerapi.EffectAuthorization{Token: "controller", Repository: target.Repository, Permission: "review:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	identity, err := provider.PublishReview(ctx, target, review, "<!-- dirigent-effect:recorded -->", auth)
	if err != nil {
		t.Fatal(err)
	}
	reviews := fixture.PublishedReviews()
	if identity == "" || len(reviews) != 1 || reviews[0].Event != "COMMENT" || reviews[0].Commit != head {
		t.Fatalf("lost review response was not recognized: %q %+v", identity, reviews)
	}
	published := reviews[0]
	if len(published.Threads) != 2 || published.Threads[0].Path != "importer.go" || published.Threads[0].Line != 12 || !strings.Contains(published.Threads[0].Body, "An empty file panics") {
		t.Fatalf("inline findings: %+v", published.Threads)
	}
	if !strings.Contains(published.Body, "import summary required by the spec") || strings.Contains(published.Body, "An empty file panics") {
		t.Fatalf("review body: %q", published.Body)
	}

	// The next pass sees one marked review and two open finding threads.
	auth.Permission = "review:read"
	again, found, err := provider.InspectReview(ctx, target, review, "<!-- dirigent-effect:other -->", auth)
	if err != nil || !found || again != identity {
		t.Fatalf("review not recognized by its round marker: %q %v %v", again, found, err)
	}
	feedback, err := observer.FeedbackContext(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	round, change, _, ok := feedback.LatestReview()
	if !ok || round != 1 || change != review.Change {
		t.Fatalf("latest review: %d %s %v", round, change, ok)
	}
	findings := map[string]string{}
	for _, item := range feedback.Items {
		if item.Finding != "" {
			findings[item.Finding] = item.Severity
			if !item.CanRespond || item.Responded {
				t.Fatalf("published finding is not answerable: %+v", item)
			}
		}
	}
	if len(findings) != 2 || findings["r1-a"] != workerapi.FindingBlocking || findings["r1-b"] != workerapi.FindingSuggestion || feedback.OpenFindings() != 2 {
		t.Fatalf("finding threads: %v", findings)
	}
	auth.Permission = "review:write"
	if err := provider.RecheckReview(ctx, target, review, auth); err != ErrStaleResource {
		t.Fatalf("a published round was not rechecked as stale: %v", err)
	}
	if fixture.Reviews != 1 {
		t.Fatalf("reviews=%d", fixture.Reviews)
	}
}

func TestReviewRoundsAreCountedFromThePullRequestAndCappedAtTheBudget(t *testing.T) {
	fixture := &testenv.FeedbackServer{}
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" || strings.HasSuffix(r.URL.Path, "/reviews") {
			fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 91, "state": "open", "updated_at": "2026-09-22T00:00:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": "acme/first"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/first"}}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	comments, _ := NewCommentExecutor(server.URL)
	provider := &FeedbackProvider{CommentExecutor: comments}
	n := int64(91)
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: &n}
	ctx := context.Background()
	auth := workerapi.EffectAuthorization{Token: "controller", Repository: target.Repository, Permission: "review:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	slots := []string{}
	for round := 1; round <= workerapi.ReviewRoundBudget+1; round++ {
		review := workerapi.ReviewPublication{Round: round, Change: strings.Repeat(string(rune('b'+round)), 64), HeadSHA: head, BaseSHA: base, Summary: "Reviewed"}
		_, err := provider.PublishReview(ctx, target, review, "<!-- dirigent-effect:round -->", auth)
		if round > workerapi.ReviewRoundBudget {
			if err != ErrStaleResource {
				t.Fatalf("a round over the budget was published: %v", err)
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		feedback, err := observer.FeedbackContext(ctx, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if feedback.ReviewRounds() != round || feedback.Unanswered() {
			t.Fatalf("round %d counted as %d", round, feedback.ReviewRounds())
		}
		if slot := feedback.BudgetSlot(); slot != nil {
			slots = append(slots, slot.Target)
		}
	}
	// Only a spent budget has a guidance slot, and it is the same on every read.
	feedback, _ := observer.FeedbackContext(ctx, target, nil)
	if len(slots) != 1 || feedback.BudgetSlot() == nil || feedback.BudgetSlot().Target != slots[0] || fixture.Reviews != workerapi.ReviewRoundBudget {
		t.Fatalf("budget slots=%v reviews=%d", slots, fixture.Reviews)
	}
}

// An addressed finding a later round finds unfixed is reopened on its own
// thread: unresolved, answered with a reopen reply, and open again as a
// blocking finding. No new thread is opened for it.
func TestReviewReopensAnAddressedFindingOnItsOwnThread(t *testing.T) {
	fixture := &testenv.FeedbackServer{}
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" || strings.HasSuffix(r.URL.Path, "/reviews") {
			fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 91, "state": "open", "updated_at": "2026-09-22T00:00:00Z", "head": map[string]any{"sha": head, "ref": "feature", "repo": map[string]string{"full_name": "acme/first"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/first"}}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	comments, _ := NewCommentExecutor(server.URL)
	provider := &FeedbackProvider{CommentExecutor: comments}
	n := int64(91)
	target := workerapi.ResourceTarget{Kind: "pull_request", Repository: "acme/first", Number: &n}
	ctx := context.Background()
	reviewAuth := workerapi.EffectAuthorization{Token: "controller", Repository: target.Repository, Permission: "review:write", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	replyAuth := reviewAuth
	replyAuth.Permission = "guidance:write"
	first := workerapi.ReviewPublication{Round: 1, Change: strings.Repeat("c", 64), HeadSHA: head, BaseSHA: base, Summary: "Reviewed the importer", Findings: []workerapi.ReviewFinding{
		{ID: "r1-a", Path: "importer.go", Line: 12, Severity: workerapi.FindingSuggestion, Category: "correctness", Body: "An empty file panics"},
		{ID: "r1-b", Path: "importer.go", Line: 14, Severity: workerapi.FindingSuggestion, Category: "standards", Body: "Rename the helper"},
	}}
	if _, err := provider.PublishReview(ctx, target, first, "<!-- dirigent-effect:first -->", reviewAuth); err != nil {
		t.Fatal(err)
	}
	findings := func() map[string]Feedback {
		feedback, err := observer.FeedbackContext(ctx, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		items := map[string]Feedback{}
		for _, item := range feedback.Items {
			if item.Finding != "" {
				items[item.Finding] = item
			}
		}
		return items
	}
	answer := func(finding Feedback, disposition string) {
		t.Helper()
		reply := workerapi.FeedbackReply{Target: finding.Target, Kind: "reply", Body: "Answered", HeadSHA: head, BaseSHA: base, Disposition: disposition}
		if _, err := provider.PublishFeedback(ctx, target, reply, "<!-- dirigent-effect:"+finding.Finding+disposition+" -->", replyAuth); err != nil {
			t.Fatal(err)
		}
	}
	before := findings()
	answer(before["r1-a"], workerapi.FindingAddressed)
	answer(before["r1-b"], workerapi.FindingDeclined)
	answered := findings()
	if answered["r1-a"].Disposition != workerapi.FindingAddressed || answered["r1-b"].Disposition != workerapi.FindingDeclined || !answered["r1-a"].Resolved || !answered["r1-b"].Resolved {
		t.Fatalf("answered findings: %+v", answered)
	}
	threads := len(fixture.Threads)

	second := workerapi.ReviewPublication{Round: 2, Change: strings.Repeat("d", 64), HeadSHA: head, BaseSHA: base, Summary: "Confirmed the repair", Reopened: []workerapi.ReviewReopen{{Thread: answered["r1-a"].Thread, Finding: "r1-a", Body: "A file with only a header still panics"}}}
	// A declined finding is final, and only Dirigent's own finding threads reopen.
	for _, wrong := range []workerapi.ReviewReopen{{Thread: answered["r1-b"].Thread, Finding: "r1-b", Body: "Rename it"}, {Thread: answered["r1-b"].Thread, Finding: "r1-a", Body: "Wrong thread"}, {Thread: "human-thread", Finding: "r1-a", Body: "Not a finding"}} {
		invalid := second
		invalid.Reopened = []workerapi.ReviewReopen{wrong}
		if err := provider.RecheckReview(ctx, target, invalid, reviewAuth); err != ErrStaleResource {
			t.Fatalf("reopen of %+v was accepted: %v", wrong, err)
		}
	}
	fixture.LoseNextUnresolve = true
	if _, err := provider.PublishReview(ctx, target, second, "<!-- dirigent-effect:second -->", reviewAuth); err != nil {
		t.Fatal(err)
	}
	thread := answered["r1-a"].Thread
	replies := fixture.ThreadReplies(thread)
	if fixture.ThreadResolved(thread) || len(replies) != 2 || !strings.Contains(replies[1], "A file with only a header still panics") || len(fixture.Threads) != threads || fixture.Unresolutions != 1 {
		t.Fatalf("reopened thread resolved=%v replies=%q threads=%d unresolutions=%d", fixture.ThreadResolved(thread), replies, len(fixture.Threads)-threads, fixture.Unresolutions)
	}
	reviews := fixture.PublishedReviews()
	if len(reviews) != 2 || len(reviews[1].Threads) != 0 || !strings.Contains(reviews[1].Body, "Reopened 1") {
		t.Fatalf("second round: %+v", reviews)
	}
	reopened := findings()["r1-a"]
	if !reopened.Reopened || reopened.Severity != workerapi.FindingBlocking || !reopened.CanRespond || reopened.Responded || reopened.Disposition != "" || reopened.Target == answered["r1-a"].Target {
		t.Fatalf("reopened finding is not open and blocking: %+v", reopened)
	}
	// The repair pass answers the reopened finding again on the same thread.
	answer(reopened, workerapi.FindingAddressed)
	if again := findings()["r1-a"]; !again.Resolved || !again.Responded || again.Disposition != workerapi.FindingAddressed || len(fixture.ThreadReplies(thread)) != 3 {
		t.Fatalf("reopened finding was not answered: %+v", again)
	}

	// A round whose reopen reply was posted but whose review was lost is
	// retried under the same round after the finding was answered again; the
	// retry reopens the re-addressed finding instead of trusting the old reply.
	third := workerapi.ReviewPublication{Round: 3, Change: strings.Repeat("e", 64), HeadSHA: head, BaseSHA: base, Summary: "Confirmed the repair again", Reopened: []workerapi.ReviewReopen{{Thread: thread, Finding: "r1-a", Body: "A file with a trailing newline still panics"}}}
	if err := provider.reopenFindings(ctx, target, third, reviewAuth); err != nil {
		t.Fatal(err)
	}
	answer(findings()["r1-a"], workerapi.FindingAddressed)
	readdressed := findings()["r1-a"]
	if !readdressed.Resolved || readdressed.Disposition != workerapi.FindingAddressed {
		t.Fatalf("re-addressed finding: %+v", readdressed)
	}
	if err := provider.RecheckReview(ctx, target, third, reviewAuth); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.PublishReview(ctx, target, third, "<!-- dirigent-effect:third -->", reviewAuth); err != nil {
		t.Fatal(err)
	}
	if fixture.ThreadResolved(thread) || len(fixture.ThreadReplies(thread)) != 6 {
		t.Fatalf("retried reopen resolved=%v replies=%q", fixture.ThreadResolved(thread), fixture.ThreadReplies(thread))
	}
	if retried := findings()["r1-a"]; !retried.Reopened || retried.Responded || retried.Disposition != "" || retried.Target == readdressed.Target {
		t.Fatalf("retried reopen left the finding answered: %+v", retried)
	}
}
