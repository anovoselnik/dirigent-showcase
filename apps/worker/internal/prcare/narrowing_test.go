package prcare_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// latestThreads returns the finding threads of the latest published round.
func (pr *reviewPR) latestThreads() []testenv.ReviewThread {
	reviews := pr.fixture.PublishedReviews()
	return reviews[len(reviews)-1].Threads
}

// findingItem returns the current state of the finding opened on thread.
func (pr *reviewPR) findingItem(thread string) githubapi.Feedback {
	pr.t.Helper()
	feedback, err := pr.observer.FeedbackContext(context.Background(), pr.claim.target, nil)
	if err != nil {
		pr.t.Fatal(err)
	}
	for _, item := range feedback.Items {
		if item.Thread == thread && item.Finding != "" {
			return item
		}
	}
	pr.t.Fatalf("thread %s has no finding", thread)
	return githubapi.Feedback{}
}

func TestLaterRoundsPublishOnlyBlockingFindings(t *testing.T) {
	pr := newReviewPR(t)
	pr.reviewRound(finding("feature.go", 3, workerapi.FindingBlocking, "correctness", "Empty input panics"))
	pr.repairRound()
	pr.reviewRound(
		finding("feature.go", 4, workerapi.FindingSuggestion, "standards", "Prefer a shorter helper name"),
		finding("feature.go", 5, workerapi.FindingBlocking, "correctness", "The repair drops the last line"))
	threads := pr.latestThreads()
	if len(threads) != 1 || !strings.Contains(threads[0].Body, "drops the last line") {
		t.Fatalf("second round published: %+v", threads)
	}
	pr.repairRound()
	pr.reviewRound(finding("feature.go", 6, workerapi.FindingSuggestion, "tests", "Name the test after the behaviour"))
	reviews := pr.fixture.PublishedReviews()
	if len(reviews[2].Threads) != 0 || strings.Contains(reviews[2].Body, "Name the test") || !strings.Contains(reviews[2].Body, "No findings") {
		t.Fatalf("third round published a suggestion: %+v", reviews[2])
	}
}

func TestDeclinedFindingIsNotRaisedAgainInAnyLaterRound(t *testing.T) {
	pr := newReviewPR(t)
	pr.reviewRound(
		finding("feature.go", 3, workerapi.FindingBlocking, "correctness", "Empty input panics"),
		finding("feature.go", 7, workerapi.FindingBlocking, "standards", "Rename the helper to parseLine"))
	// The repair addresses the first finding and declines the second.
	outcome, err := pr.pass(true, repairProposal(),
		reply(pr.target("review-1-comment-1"), "addressed", "Empty input returns early now"),
		reply(pr.target("review-1-comment-2"), "declined", "Declined: the name matches the importer"))
	if err != nil || unresolved(outcome) != "" || pr.pushes != 1 {
		t.Fatalf("repair pass: %+v %v", outcome, err)
	}
	// Round two raises the declined finding again, reworded and on another
	// line, next to a new blocking finding.
	pr.reviewRound(
		finding("feature.go", 8, workerapi.FindingBlocking, "standards", "Rename the helper to parseLine."),
		finding("feature.go", 9, workerapi.FindingBlocking, "correctness", "The early return skips the log line"))
	threads := pr.latestThreads()
	if len(threads) != 1 || !strings.Contains(threads[0].Body, "skips the log line") {
		t.Fatalf("second round published: %+v", threads)
	}
	pr.repairRound()
	pr.reviewRound(finding("feature.go", 2, workerapi.FindingBlocking, "standards", "Please rename the helper to parseLine"))
	reviews := pr.fixture.PublishedReviews()
	if len(reviews[2].Threads) != 0 || strings.Contains(reviews[2].Body, "parseLine") {
		t.Fatalf("third round raised the declined finding: %+v", reviews[2])
	}
}

func TestLaterReviewerReceivesEarlierFindingsAndTheRepairDiff(t *testing.T) {
	pr := newReviewPR(t)
	pr.reviewRound(
		finding("feature.go", 3, workerapi.FindingBlocking, "correctness", "Empty input panics"),
		finding("feature.go", 7, workerapi.FindingBlocking, "standards", "Rename the helper to parseLine"))
	if _, err := pr.pass(true, repairProposal(),
		reply(pr.target("review-1-comment-1"), "addressed", "Empty input returns early now"),
		reply(pr.target("review-1-comment-2"), "declined", "Declined: the name matches the importer")); err != nil {
		t.Fatal(err)
	}
	first := pr.reviewer.request.Prompt
	if strings.Contains(first, "<earlier-findings>") || strings.Contains(first, "<repair-diff>") {
		t.Fatal("round one was given earlier findings")
	}
	// A reviewer that does not confirm an addressed finding is not trusted.
	pr.review()
	pr.reviewer.result.Review.Confirmations = []agenthost.ReviewConfirmation{}
	var invalid *prcare.InvalidConclusion
	if _, err := pr.pass(false); !errors.As(err, &invalid) || pr.fixture.Reviews != 1 {
		t.Fatalf("unconfirmed addressed finding was accepted: %v", err)
	}
	pr.reviewRound()
	prompt := pr.reviewer.request.Prompt
	for _, want := range []string{"<earlier-findings>", "Empty input panics", `"disposition":"addressed"`, "Empty input returns early now", `"disposition":"declined"`, "the name matches the importer", "<repair-diff>", "repaired.txt"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("later reviewer was not given %q", want)
		}
	}
}

func TestUnfixedAddressedFindingIsReopenedAndAnsweredAsBlocking(t *testing.T) {
	pr := newReviewPR(t)
	pr.reviewRound(finding("feature.go", 3, workerapi.FindingSuggestion, "correctness", "Empty input panics"))
	thread := pr.latestThreads()[0].ID
	pr.repairRound()
	threads := len(pr.fixture.Threads)
	pr.unfixed = map[string]string{thread: "A header-only file still panics"}
	pr.review()
	outcome, err := pr.pass(false)
	if err != nil || unresolved(outcome) != "" || pr.fixture.Reviews != 2 {
		t.Fatalf("second round: %+v %v", outcome, err)
	}
	reviews := pr.fixture.PublishedReviews()
	replies := pr.fixture.ThreadReplies(thread)
	if len(reviews[1].Threads) != 0 || len(pr.fixture.Threads) != threads || pr.fixture.ThreadResolved(thread) || len(replies) != 2 || !strings.Contains(replies[1], "A header-only file still panics") {
		t.Fatalf("finding was not reopened on its own thread: review=%+v resolved=%v replies=%q", reviews[1], pr.fixture.ThreadResolved(thread), replies)
	}
	if item := pr.findingItem(thread); item.Severity != workerapi.FindingBlocking {
		t.Fatalf("reopened finding is not blocking: %+v", item)
	}
	// The next pass repairs and answers the reopened finding instead of
	// reviewing, and resolves its thread again.
	pr.unfixed = nil
	reviewer := pr.reviewer.calls
	outcome, err = pr.pass(true, repairProposal(), reply(pr.target("review-1-comment-1"), "addressed", "Header-only files return early too"))
	if err != nil || unresolved(outcome) != "" || pr.reviewer.calls != reviewer || pr.pushes != 2 {
		t.Fatalf("reopened finding repair: %+v %v reviewer=%d", outcome, err, pr.reviewer.calls-reviewer)
	}
	if replies := pr.fixture.ThreadReplies(thread); len(replies) != 3 || !strings.Contains(replies[2], "Header-only files return early too") || !pr.fixture.ThreadResolved(thread) {
		t.Fatalf("reopened finding was not answered: %q resolved=%v", replies, pr.fixture.ThreadResolved(thread))
	}
	// Round three confirms the fix.
	if round := pr.reviewRound(); round != 3 || pr.fixture.Unresolutions != 1 {
		t.Fatalf("third round = %d unresolutions=%d", round, pr.fixture.Unresolutions)
	}
}

func TestFindingStillReopenedWhenTheBudgetIsSpentIsNamedInTheGuidanceRequest(t *testing.T) {
	pr := newReviewPR(t)
	pr.reviewRound(finding("feature.go", 3, workerapi.FindingBlocking, "correctness", "Empty input panics"))
	pr.repairRound()
	pr.reviewRound(finding("feature.go", 5, workerapi.FindingBlocking, "correctness", "The repair drops the last line"))
	thread := pr.latestThreads()[0].ID
	pr.repairRound()
	pr.unfixed = map[string]string{thread: "The last line is still dropped"}
	pr.reviewRound()
	// The repair pass with the budget spent leaves the reopened finding open.
	outcome, err := pr.pass(false)
	if err != nil || !strings.Contains(outcome.Summary, "budget spent") {
		t.Fatalf("spent budget: %+v %v", outcome, err)
	}
	requests := pr.guidanceRequests()
	url := pr.findingItem(thread).URL
	if len(requests) != 1 || !strings.Contains(requests[0], "Reopened blocking review finding: "+url) || strings.Contains(requests[0], "not covered") {
		t.Fatalf("guidance requests: %q", requests)
	}
	if pr.fixture.Reviews != workerapi.ReviewRoundBudget {
		t.Fatalf("reviews=%d", pr.fixture.Reviews)
	}
}
