package prcare_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

const botReviewer = "coderabbitai"

// botPR is a reviewed PR whose project allows one bot reviewer.
type botPR struct {
	*reviewPR
	comments int
}

func newBotPR(t *testing.T) *botPR {
	t.Helper()
	pr := &botPR{reviewPR: newReviewPR(t)}
	pr.controller.Policy.BotLogins = []string{botReviewer}
	pr.provider.BotLogins = []string{botReviewer}
	pr.controller.FeedbackContext = func(ctx context.Context, target workerapi.ResourceTarget) (githubapi.FeedbackContext, error) {
		return pr.observer.FeedbackContext(ctx, target, []string{botReviewer})
	}
	return pr
}

// botComment publishes an inline comment of the allowed bot reviewer in a new
// thread and returns the comment's ID and URL.
func (pr *botPR) botComment() (string, string) {
	pr.comments++
	id := fmt.Sprintf("bot-%d", pr.comments)
	url := pr.fixture.Add("thread", id, fmt.Sprintf("Nitpick %d: consider a guard clause", pr.comments), botReviewer, "Bot", "thread-"+id, false)
	return id, url
}

func TestBotFeedbackWithinTheBudgetIsRepairedOrDeclinedAndRepairsAreReviewed(t *testing.T) {
	pr := newBotPR(t)
	pr.reviewRound()
	// Declined bot feedback changes nothing: the review still covers the
	// change and no round is spent.
	declined, _ := pr.botComment()
	if outcome, err := pr.pass(false, reply(pr.target(declined), "declined", "Declined: the guard is already in the caller")); err != nil || unresolved(outcome) != "" || pr.pushes != 0 {
		t.Fatalf("declined bot feedback: %+v %v pushes=%d", outcome, err, pr.pushes)
	}
	if replies := pr.fixture.ThreadReplies("thread-" + declined); len(replies) != 1 || !strings.Contains(replies[0], "already in the caller") {
		t.Fatalf("declined bot feedback was not answered: %q", replies)
	}
	if outcome, err := pr.pass(false); err != nil || unresolved(outcome) != "" || pr.fixture.Reviews != 1 || pr.pushes != 0 {
		t.Fatalf("declined bot feedback spent a round: %+v %v reviews=%d", outcome, err, pr.fixture.Reviews)
	}
	// An actionable bot comment is repaired and answered, and the repair is
	// reviewed as the next round.
	addressed, _ := pr.botComment()
	if outcome, err := pr.pass(true, repairProposal(), reply(pr.target(addressed), "addressed", "Added the guard clause")); err != nil || unresolved(outcome) != "" || pr.pushes != 1 {
		t.Fatalf("bot repair: %+v %v pushes=%d", outcome, err, pr.pushes)
	}
	if replies := pr.fixture.ThreadReplies("thread-" + addressed); len(replies) != 1 || !strings.Contains(replies[0], "Verified commit: "+pr.head) {
		t.Fatalf("bot repair was not answered with its commit: %q", replies)
	}
	if round := pr.reviewRound(); round != 2 {
		t.Fatalf("bot repair was not reviewed as round two: %d", round)
	}
}

func TestBotThatCommentsAfterEveryPushStopsAfterThreeReviewRounds(t *testing.T) {
	pr := newBotPR(t)
	latest, latestURL := pr.botComment()
	var outcome workerapi.Outcome
	for range 12 {
		pr.review()
		pushes := pr.pushes
		var err error
		outcome, err = pr.pass(true, repairProposal(), reply(pr.target(latest), "addressed", "Added the guard clause"))
		if err != nil {
			t.Fatalf("care pass: %v", err)
		}
		if pr.pushes > pushes {
			latest, latestURL = pr.botComment()
		}
	}
	if pr.fixture.Reviews != workerapi.ReviewRoundBudget || pr.pushes != workerapi.ReviewRoundBudget-1 {
		t.Fatalf("bot loop published reviews=%d pushes=%d", pr.fixture.Reviews, pr.pushes)
	}
	// Every bot repair was reviewed: the last round covers the final head.
	reviews := pr.fixture.PublishedReviews()
	if reviews[len(reviews)-1].Commit != pr.head {
		t.Fatalf("last bot repair was not reviewed: %+v", reviews[len(reviews)-1])
	}
	// The comment that arrived after the last round is named in the one
	// guidance request and left unanswered and unresolved.
	requests := pr.guidanceRequests()
	if len(requests) != 1 || !strings.Contains(requests[0], latestURL) || !strings.Contains(requests[0], botReviewer) {
		t.Fatalf("guidance requests: %q", requests)
	}
	if len(pr.fixture.ThreadReplies("thread-"+latest)) != 0 || pr.fixture.ThreadResolved("thread-"+latest) {
		t.Fatal("bot feedback after the spent budget was answered or resolved")
	}
	if !strings.Contains(unresolved(outcome), "Waiting for a human answer") {
		t.Fatalf("spent budget does not wait for a human: %+v", outcome)
	}
}

func TestSpentBudgetLeavesBotFeedbackForTheOneGuidanceRequest(t *testing.T) {
	pr := newBotPR(t)
	for round := 1; round < workerapi.ReviewRoundBudget; round++ {
		pr.reviewRound(finding("feature.go", round, workerapi.FindingBlocking, "correctness", fmt.Sprintf("Defect %d", round)))
		pr.repairRound()
	}
	pr.reviewRound(finding("feature.go", 7, workerapi.FindingBlocking, "correctness", "Defect 3"))
	// Bot feedback arrives while the last round's finding is open. The repair
	// pass still answers the finding, but nothing answers or resolves the bot
	// comment, even when the care turn proposes it.
	bot, botURL := pr.botComment()
	pushes := pr.pushes
	outcome, err := pr.pass(true, repairProposal(),
		reply(pr.target("review-3-comment-1"), "addressed", "Handled in the repair"),
		reply(pr.target(bot), "addressed", "Added the guard clause"),
		agenthost.CareProposal{Kind: "resolve_bot_thread", Disposition: "none", Target: botReviewer + "/thread-" + bot, Body: "Added the guard clause"})
	if err != nil || pr.pushes != pushes+1 || !strings.Contains(outcome.Summary, "budget spent") {
		t.Fatalf("last repair: %+v %v pushes=%d", outcome, err, pr.pushes-pushes)
	}
	if len(pr.fixture.ThreadReplies("thread-"+bot)) != 0 || pr.fixture.ThreadResolved("thread-"+bot) {
		t.Fatal("bot feedback was answered or resolved with the budget spent")
	}
	requests := pr.guidanceRequests()
	if len(requests) != 1 || !strings.Contains(requests[0], botURL) || !strings.Contains(requests[0], "not covered by a Dirigent review") {
		t.Fatalf("guidance requests: %q", requests)
	}
	// Later bot feedback causes no repair push and no second request.
	pr.botComment()
	for range 2 {
		outcome, err := pr.pass(true, repairProposal())
		if err != nil || !strings.Contains(unresolved(outcome), "Waiting for a human answer") {
			t.Fatalf("spent budget did not keep waiting: %+v %v", outcome, err)
		}
	}
	if pr.pushes != pushes+1 || pr.fixture.Reviews != workerapi.ReviewRoundBudget || len(pr.guidanceRequests()) != 1 {
		t.Fatalf("spent budget published pushes=%d reviews=%d requests=%d", pr.pushes-pushes, pr.fixture.Reviews, len(pr.guidanceRequests()))
	}
}

func TestBotFeedbackOnACoveredChangeWithASpentBudgetAsksOnceWithoutRepair(t *testing.T) {
	pr := newBotPR(t)
	for round := 1; round < workerapi.ReviewRoundBudget; round++ {
		pr.reviewRound(finding("feature.go", round, workerapi.FindingBlocking, "correctness", fmt.Sprintf("Defect %d", round)))
		pr.repairRound()
	}
	pr.reviewRound()
	// The clean last round covers the change; then the bot comments.
	bot, botURL := pr.botComment()
	pushes, calls := pr.pushes, pr.host.calls
	outcome, err := pr.pass(true, repairProposal(), reply(pr.target(bot), "addressed", "Added the guard clause"))
	if err != nil || pr.pushes != pushes || pr.host.calls != calls || !strings.Contains(unresolved(outcome), "https://github.com/") {
		t.Fatalf("bot feedback with a spent budget: %+v %v pushes=%d care=%d", outcome, err, pr.pushes-pushes, pr.host.calls-calls)
	}
	requests := pr.guidanceRequests()
	if len(requests) != 1 || !strings.Contains(requests[0], botURL) || strings.Contains(requests[0], "not covered") {
		t.Fatalf("guidance requests: %q", requests)
	}
	if len(pr.fixture.ThreadReplies("thread-"+bot)) != 0 || pr.fixture.ThreadResolved("thread-"+bot) {
		t.Fatal("bot feedback was answered or resolved with the budget spent")
	}
	// An ordinary answer to the request neither restores the budget nor asks
	// again.
	url := strings.TrimPrefix(unresolved(outcome), "Reply in the feedback thread or link the guidance comment in your answer: ")
	pr.fixture.Add("comments", "human-answer", "I will handle the bot myself: "+url, "maintainer", "User", "", false)
	if outcome, err := pr.pass(true, repairProposal()); err != nil || unresolved(outcome) == "" || pr.pushes != pushes || pr.host.calls != calls {
		t.Fatalf("answered request: %+v %v pushes=%d care=%d", outcome, err, pr.pushes-pushes, pr.host.calls-calls)
	}
	if len(pr.guidanceRequests()) != 1 || pr.fixture.Reviews != workerapi.ReviewRoundBudget {
		t.Fatalf("answered request published requests=%d reviews=%d", len(pr.guidanceRequests()), pr.fixture.Reviews)
	}
}
