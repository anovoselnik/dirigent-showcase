package prcare_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// errStopped stands for a worker that stopped after GitHub accepted a review
// but before the task recorded it.
var errStopped = errors.New("worker stopped before recording the review")

var dropNextReviewResult bool

func (c findingClaim) ReviewPermitted() bool { return c.reviewDenied == nil || !*c.reviewDenied }

// ExecuteReview publishes a review the way a task attempt does: inspect the
// recorded action first, then recheck and publish.
func (c findingClaim) ExecuteReview(ctx context.Context, p workerapi.ReviewPublication, e workerapi.ReviewExecutor) (*workerapi.EffectResult, error) {
	marker := fmt.Sprintf("<!-- dirigent-effect:%.8s-0000-4000-8000-%012d -->", p.Change, p.Round)
	auth := workerapi.EffectAuthorization{Token: "controller-only", Repository: c.target.Repository, Permission: "review:read", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	identity, found, err := e.InspectReview(ctx, c.target, p, marker, auth)
	if err != nil {
		return nil, err
	}
	if !found {
		auth.Permission = "review:write"
		if err := e.RecheckReview(ctx, c.target, p, auth); err != nil {
			return nil, err
		}
		if identity, err = e.PublishReview(ctx, c.target, p, marker, auth); err != nil {
			return nil, err
		}
		if dropNextReviewResult {
			dropNextReviewResult = false
			return nil, errStopped
		}
	}
	return &workerapi.EffectResult{Status: "succeeded", ProviderIdentity: identity, ActionID: "action"}, nil
}

// reviewPR is a watched PR with a change on its branch and a separate
// reviewer following the bundled Review workflow.
type reviewPR struct {
	*findingPR
	reviewer *fakeHost
	// unfixed maps the thread of an addressed finding the reviewer reports
	// unfixed to its reason; every other addressed finding is reported fixed.
	unfixed map[string]string
}

const reviewedSpec = "spec:https://github.com/acme/repo/issues/61"

func newReviewPR(t *testing.T) *reviewPR {
	t.Helper()
	pr := &reviewPR{findingPR: newFindingPR(t), reviewer: &fakeHost{}}
	lines := []string{}
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	pr.git("checkout", "-q", "dirigent/issue-61")
	os.WriteFile(filepath.Join(pr.git("rev-parse", "--show-toplevel"), "feature.go"), []byte(strings.Join(lines, "\n")+"\n"), 0600)
	pr.git("add", ".")
	pr.git("commit", "-q", "-m", "Add the feature")
	pr.head = pr.git("rev-parse", "HEAD")
	pr.git("checkout", "-q", "main")
	reviewer, err := prcare.NewReviewer(prcare.ReviewOptions{ControlRoot: pr.control, Bindings: []string{"builtin:review-pr"}, Host: pr.reviewer})
	if err != nil {
		t.Fatal(err)
	}
	pr.controller.Review, pr.controller.ReviewExecutor = reviewer, pr.provider
	pr.controller.SpecContext = func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
		return githubapi.ResolvedCareContext{Text: "Handle empty input", References: []string{reviewedSpec}, RequirementsDigest: "spec"}, nil
	}
	return pr
}

func finding(path string, line int, severity, category, body string) agenthost.ReviewFinding {
	return agenthost.ReviewFinding{Path: path, Line: line, Severity: severity, Category: category, Body: body}
}

// review scripts the reviewer's result for the next review pass.
func (pr *reviewPR) review(findings ...agenthost.ReviewFinding) {
	conclusion := "clean"
	if len(findings) > 0 {
		conclusion = "findings"
	}
	pr.reviewer.result = agenthost.Result{Review: &agenthost.ReviewResult{SchemaVersion: 1, HeadSHA: pr.head, BaseSHA: pr.base, Conclusion: conclusion, Summary: "Reviewed the feature against the spec", Findings: append([]agenthost.ReviewFinding{}, findings...), SpecEvidence: []agenthost.ReviewEvidence{{Reference: reviewedSpec, Summary: "Empty input is handled"}}, Confirmations: pr.confirmations()}}
}

// confirmations reports every addressed finding on the pull request as fixed
// unless the test marked its thread unfixed.
func (pr *reviewPR) confirmations() []agenthost.ReviewConfirmation {
	pr.t.Helper()
	feedback, err := pr.observer.FeedbackContext(context.Background(), pr.claim.target, nil)
	if err != nil {
		pr.t.Fatal(err)
	}
	confirmations := []agenthost.ReviewConfirmation{}
	for _, item := range feedback.Items {
		if item.Finding == "" || item.Disposition != workerapi.FindingAddressed {
			continue
		}
		if reason, ok := pr.unfixed[item.Thread]; ok {
			confirmations = append(confirmations, agenthost.ReviewConfirmation{Finding: item.Finding, Status: agenthost.FindingUnfixed, Body: reason})
		} else {
			confirmations = append(confirmations, agenthost.ReviewConfirmation{Finding: item.Finding, Status: agenthost.FindingFixed, Body: "Fixed by the repair"})
		}
	}
	return confirmations
}

func TestReviewPassPublishesOneRoundAndTheNextPassRepairsItsFindings(t *testing.T) {
	pr := newReviewPR(t)
	findings := []agenthost.ReviewFinding{}
	for i := 1; i <= 10; i++ {
		findings = append(findings, finding("feature.go", i, workerapi.FindingSuggestion, "standards", fmt.Sprintf("Suggestion %d", i)))
	}
	findings = append(findings,
		finding("feature.go", 5, workerapi.FindingBlocking, "correctness", "Empty input panics"),
		finding("", 0, workerapi.FindingBlocking, "spec", "The required import summary is missing"),
		finding("feature.go", 400, workerapi.FindingBlocking, "tests", "No test covers the empty input"))
	pr.review(findings...)
	quiet := pr.considered()
	outcome, err := pr.pass(false)
	if err != nil || unresolved(outcome) != "" || !outcome.EffectApplied {
		t.Fatalf("review pass: %+v %v", outcome, err)
	}
	if pr.reviewer.calls != 1 || pr.host.calls != 0 || pr.pushes != 0 {
		t.Fatalf("review pass ran reviewer=%d care=%d pushes=%d", pr.reviewer.calls, pr.host.calls, pr.pushes)
	}
	reviews := pr.fixture.PublishedReviews()
	if len(reviews) != 1 || reviews[0].Event != "COMMENT" || reviews[0].Commit != pr.head {
		t.Fatalf("published reviews: %+v", reviews)
	}
	review := reviews[0]
	if round, _, ok := workerapi.ParseReviewMarker(review.Body); !ok || round != 1 {
		t.Fatalf("review is not marked with its round: %q", review.Body)
	}
	// Blocking findings first and ten in total: three blocking, seven suggestions.
	if len(review.Threads) != 8 || !strings.Contains(review.Threads[0].Body, "Empty input panics") || review.Threads[0].Line != 5 {
		t.Fatalf("inline findings: %+v", review.Threads)
	}
	for _, thread := range review.Threads {
		if _, _, ok := workerapi.ParseFindingMarker(thread.Body); !ok {
			t.Fatalf("finding thread is not marked: %q", thread.Body)
		}
		if strings.Contains(thread.Body, "Suggestion 8") {
			t.Fatal("finding over the limit was published")
		}
	}
	if !strings.Contains(review.Body, "required import summary") || !strings.Contains(review.Body, "No test covers the empty input") {
		t.Fatalf("unanchored findings are not in the review body: %q", review.Body)
	}
	if pr.considered() == quiet {
		t.Fatal("published findings did not make the PR due for a repair pass")
	}

	// The next pass is a repair pass that answers the published findings.
	proposals := []agenthost.CareProposal{repairProposal()}
	for i := range review.Threads {
		proposals = append(proposals, reply(pr.target(fmt.Sprintf("review-1-comment-%d", i+1)), "addressed", "Handled in the repair"))
	}
	outcome, err = pr.pass(true, proposals...)
	if err != nil || unresolved(outcome) != "" || pr.pushes != 1 {
		t.Fatalf("repair pass: %+v %v pushes=%d", outcome, err, pr.pushes)
	}
	for _, thread := range review.Threads {
		if len(pr.fixture.ThreadReplies(thread.ID)) != 1 || !pr.fixture.ThreadResolved(thread.ID) {
			t.Fatalf("finding %s was not answered and resolved", thread.ID)
		}
	}
}

func TestCleanReviewPassPublishesAMarkedReviewWithoutFindings(t *testing.T) {
	pr := newReviewPR(t)
	pr.review()
	outcome, err := pr.pass(false)
	if err != nil || !outcome.EffectApplied {
		t.Fatalf("clean review: %+v %v", outcome, err)
	}
	reviews := pr.fixture.PublishedReviews()
	if len(reviews) != 1 || len(reviews[0].Threads) != 0 || !strings.Contains(reviews[0].Body, "No findings") {
		t.Fatalf("clean review: %+v", reviews)
	}
	if _, _, ok := workerapi.ParseReviewMarker(reviews[0].Body); !ok {
		t.Fatal("clean review is not marked")
	}
	if _, err := pr.pass(false); err != nil || pr.reviewer.calls != 1 || pr.host.calls != 1 || pr.fixture.Reviews != 1 {
		t.Fatalf("after a clean review: %v reviewer=%d care=%d reviews=%d", err, pr.reviewer.calls, pr.host.calls, pr.fixture.Reviews)
	}
}

func TestReviewPassWaitsForChecksAndFollowsFindingsAndFeedback(t *testing.T) {
	pr := newReviewPR(t)
	pr.review()
	pr.snapshot.Checks.Pending = 1
	outcome, err := pr.pass(false)
	if err != nil || !strings.Contains(outcome.Summary, "Waiting for current-head CI checks") || pr.reviewer.calls+pr.host.calls != 0 {
		t.Fatalf("pending checks: %+v %v", outcome, err)
	}
	pr.snapshot.Checks.Pending, pr.snapshot.Checks.Failed = 0, 1
	if _, err := pr.pass(false); err != nil || pr.host.calls != 1 {
		t.Fatalf("failing checks did not get the care turn: %v", err)
	}
	pr.snapshot.Checks.Failed = 0
	pr.fixture.Add("comments", "human-1", "Please also log the import", "reviewer", "User", "", false)
	if _, err := pr.pass(false); err != nil || pr.host.calls != 2 {
		t.Fatalf("unanswered feedback did not get the care turn: %v", err)
	}
	pr.fixture.Add("comments", "answer-1", "Logged\n\n"+workerapi.FeedbackMarker("reply", pr.target("human-1")), "dirigent[bot]", "Bot", "", true)
	pr.finding("open", workerapi.FindingBlocking)
	if _, err := pr.pass(false); err != nil || pr.host.calls != 3 {
		t.Fatalf("an open finding did not get the care turn: %v", err)
	}
	if pr.reviewer.calls != 0 || pr.fixture.Reviews != 0 {
		t.Fatalf("reviewed while checks, feedback or findings were pending: %d", pr.fixture.Reviews)
	}
}

func TestPullRequestsDirigentMayNotRepairGetNoReviewPass(t *testing.T) {
	pr := newReviewPR(t)
	pr.review(finding("feature.go", 2, workerapi.FindingBlocking, "correctness", "Wrong"))
	pr.snapshot.Fork = true
	if outcome, err := pr.pass(false); err != nil || unresolved(outcome) == "" {
		t.Fatalf("fork: %+v %v", outcome, err)
	}
	pr.snapshot.Fork = false
	owned := pr.claim.target.PublicationBranch
	pr.claim.target.PublicationBranch, pr.claim.target.WatchedBranch = "", owned
	if outcome, err := pr.pass(false); err != nil || unresolved(outcome) == "" {
		t.Fatalf("unwatched PR: %+v %v", outcome, err)
	}
	pr.claim.target.PublicationBranch, pr.claim.target.WatchedBranch = owned, ""
	pr.denied = true
	if _, err := pr.pass(false); err != nil || pr.host.calls != 1 {
		t.Fatalf("a project without repair and reply authority did not get the care turn: %v", err)
	}
	if pr.reviewer.calls != 0 || pr.fixture.Reviews != 0 {
		t.Fatalf("reviewed a PR Dirigent may not repair: %d", pr.fixture.Reviews)
	}
}

func TestReviewPassPublishesNothingWhenItCannotBeTrusted(t *testing.T) {
	pr := newReviewPR(t)
	invalid := func(err error) bool {
		var conclusion *prcare.InvalidConclusion
		return errors.As(err, &conclusion)
	}
	pr.review(finding("feature.go", 2, workerapi.FindingBlocking, "correctness", "Wrong"))
	pr.reviewer.after = func() {
		os.WriteFile(filepath.Join(pr.reviewer.request.Task.Workspace, "feature.go"), []byte("fixed"), 0600)
	}
	if _, err := pr.pass(false); !invalid(err) {
		t.Fatalf("a reviewer that edited the workspace was accepted: %v", err)
	}
	pr.reviewer.after = nil

	pr.review(finding("feature.go", 2, workerapi.FindingBlocking, "correctness", "Wrong"))
	pr.reviewer.result.Review.Conclusion = "clean"
	if _, err := pr.pass(false); !invalid(err) {
		t.Fatalf("a contradictory review was accepted: %v", err)
	}
	pr.review()
	pr.reviewer.result.Review.SpecEvidence = []agenthost.ReviewEvidence{}
	if _, err := pr.pass(false); !invalid(err) {
		t.Fatalf("a review without spec evidence was accepted: %v", err)
	}
	pr.reviewer.result = agenthost.Result{}
	if _, err := pr.pass(false); !invalid(err) {
		t.Fatalf("a missing review result was accepted: %v", err)
	}

	// The head moves while the reviewer works.
	pr.review(finding("feature.go", 2, workerapi.FindingBlocking, "correctness", "Wrong"))
	pr.reviewer.after = func() {
		pr.git("update-ref", "refs/heads/dirigent/issue-61", pr.git("commit-tree", "-p", pr.head, "-m", "Human change", pr.head+"^{tree}"), pr.head)
		pr.head = pr.git("rev-parse", "refs/heads/dirigent/issue-61")
	}
	if _, err := pr.pass(false); !errors.Is(err, githubapi.ErrStaleResource) {
		t.Fatalf("review of a moved head was not discarded: %v", err)
	}
	// The base moves while the reviewer works.
	pr.review(finding("feature.go", 2, workerapi.FindingBlocking, "correctness", "Wrong"))
	pr.reviewer.after = func() { pr.base = strings.Repeat("e", 40) }
	if _, err := pr.pass(false); !errors.Is(err, githubapi.ErrStaleResource) {
		t.Fatalf("review of a moved base was not discarded: %v", err)
	}
	if pr.fixture.Reviews != 0 || pr.host.calls != 0 {
		t.Fatalf("untrusted review published=%d care=%d", pr.fixture.Reviews, pr.host.calls)
	}
}

func TestLostReviewPublicationIsRecognizedAndNotPostedTwice(t *testing.T) {
	pr := newReviewPR(t)
	pr.review(finding("feature.go", 3, workerapi.FindingBlocking, "correctness", "Wrong"))
	pr.fixture.LoseNextReview = true
	if outcome, err := pr.pass(false); err != nil || !outcome.EffectApplied {
		t.Fatalf("review with a lost response: %+v %v", outcome, err)
	}
	other := newReviewPR(t)
	other.review()
	dropNextReviewResult = true
	if _, err := other.pass(false); !errors.Is(err, errStopped) {
		t.Fatalf("stopped worker: %v", err)
	}
	// The fresh reviewer would find something now; the published review stands.
	other.review(finding("feature.go", 4, workerapi.FindingSuggestion, "tests", "Different"))
	if _, err := other.pass(false); err != nil {
		t.Fatal(err)
	}
	reviews := pr.fixture.PublishedReviews()
	if pr.fixture.Reviews != 1 || len(reviews) != 1 || len(reviews[0].Threads) != 1 || !strings.Contains(reviews[0].Threads[0].Body, "Wrong") {
		t.Fatalf("lost response: review posted twice or replaced: %+v", reviews)
	}
	reviews = other.fixture.PublishedReviews()
	if other.fixture.Reviews != 1 || len(reviews) != 1 || len(reviews[0].Threads) != 0 {
		t.Fatalf("stopped worker: review posted twice or replaced: %+v", reviews)
	}
	if other.reviewer.calls != 1 || other.host.calls != 1 {
		t.Fatalf("next pass reviewed again: reviewer=%d care=%d", other.reviewer.calls, other.host.calls)
	}
}
