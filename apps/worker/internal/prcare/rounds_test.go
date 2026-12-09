package prcare_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

const budgetSpent = "review round budget is spent"

// reviewRound runs a review pass that raises findings and returns the
// published round.
func (pr *reviewPR) reviewRound(findings ...agenthost.ReviewFinding) int {
	pr.t.Helper()
	pr.review(findings...)
	calls := pr.reviewer.calls
	outcome, err := pr.pass(false)
	if err != nil || unresolved(outcome) != "" || pr.reviewer.calls != calls+1 {
		pr.t.Fatalf("review pass: %+v %v reviewer=%d", outcome, err, pr.reviewer.calls-calls)
	}
	reviews := pr.fixture.PublishedReviews()
	round, _, ok := workerapi.ParseReviewMarker(reviews[len(reviews)-1].Body)
	if !ok || len(reviews) != round {
		pr.t.Fatalf("published reviews do not count rounds: %d reviews, latest round %d", len(reviews), round)
	}
	return round
}

// repairRound answers every finding of the latest round as addressed with one
// repair push.
func (pr *reviewPR) repairRound() workerapi.Outcome {
	pr.t.Helper()
	reviews := pr.fixture.PublishedReviews()
	review := reviews[len(reviews)-1]
	proposals := []agenthost.CareProposal{repairProposal()}
	for i := range review.Threads {
		proposals = append(proposals, reply(pr.target(fmt.Sprintf("review-%d-comment-%d", len(reviews), i+1)), "addressed", "Handled in the repair"))
	}
	pushes := pr.pushes
	outcome, err := pr.pass(true, proposals...)
	if err != nil || pr.pushes != pushes+1 {
		pr.t.Fatalf("repair pass: %+v %v pushes=%d", outcome, err, pr.pushes-pushes)
	}
	for _, thread := range review.Threads {
		if len(pr.fixture.ThreadReplies(thread.ID)) != 1 || !pr.fixture.ThreadResolved(thread.ID) {
			pr.t.Fatalf("finding %s was not answered and resolved", thread.ID)
		}
	}
	return outcome
}

// guidanceRequests returns the published requests that name the spent budget.
func (pr *reviewPR) guidanceRequests() []string {
	requests := []string{}
	for _, body := range pr.fixture.Bodies() {
		if strings.Contains(body, budgetSpent) {
			requests = append(requests, body)
		}
	}
	return requests
}

// branch runs git on the PR branch of the origin and publishes its new head.
func (pr *reviewPR) onBranch(change func()) {
	pr.git("checkout", "-q", "dirigent/issue-61")
	change()
	pr.head = pr.git("rev-parse", "HEAD")
	pr.git("checkout", "-q", "main")
}

func (pr *reviewPR) root() string { return pr.git("rev-parse", "--show-toplevel") }

func (pr *reviewPR) advanceMain(file, content string) {
	os.WriteFile(filepath.Join(pr.root(), file), []byte(content), 0600)
	pr.git("add", ".")
	pr.git("commit", "-q", "-m", "Target change")
	pr.base = pr.git("rev-parse", "HEAD")
	pr.snapshot.BaseSHA = pr.base
}

func TestRepairPushIsReviewedAgainAsALaterRound(t *testing.T) {
	pr := newReviewPR(t)
	if round := pr.reviewRound(finding("feature.go", 3, workerapi.FindingBlocking, "correctness", "Empty input panics")); round != 1 {
		t.Fatalf("first round = %d", round)
	}
	if outcome := pr.repairRound(); unresolved(outcome) != "" {
		t.Fatalf("repair pass needs a human: %+v", outcome)
	}
	// The repair changed the reviewed change: the next pass is round two.
	if round := pr.reviewRound(); round != 2 {
		t.Fatalf("second round = %d", round)
	}
	if !strings.Contains(pr.fixture.PublishedReviews()[1].Body, "No findings") || pr.fixture.PublishedReviews()[1].Commit != pr.head {
		t.Fatalf("second round does not cover the repaired head: %+v", pr.fixture.PublishedReviews()[1])
	}
	// The clean second round covers the change; nothing is reviewed again.
	calls := pr.host.calls
	if outcome, err := pr.pass(false); err != nil || unresolved(outcome) != "" || pr.reviewer.calls != 2 || pr.fixture.Reviews != 2 || pr.host.calls != calls+1 {
		t.Fatalf("covered change reviewed again: %+v %v reviews=%d", outcome, err, pr.fixture.Reviews)
	}
}

func TestCleanRebaseKeepsTheReviewAndAChangedResolutionIsReviewed(t *testing.T) {
	pr := newReviewPR(t)
	pr.reviewRound()
	// A clean rebase onto a moved target leaves the reviewed change the same.
	pr.advanceMain("README", "moved target")
	pr.onBranch(func() { pr.git("rebase", "-q", "main") })
	pr.review(finding("feature.go", 1, workerapi.FindingBlocking, "correctness", "Would be a new round"))
	if outcome, err := pr.pass(false); err != nil || unresolved(outcome) != "" || pr.reviewer.calls != 1 || pr.fixture.Reviews != 1 || pr.host.calls != 1 {
		t.Fatalf("clean rebase spent a round: %+v %v reviews=%d", outcome, err, pr.fixture.Reviews)
	}
	// So does a clean merge of the target.
	pr.advanceMain("README", "moved target again")
	pr.onBranch(func() { pr.git("merge", "-q", "--no-edit", "main") })
	if outcome, err := pr.pass(false); err != nil || unresolved(outcome) != "" || pr.reviewer.calls != 1 || pr.fixture.Reviews != 1 {
		t.Fatalf("clean base merge spent a round: %+v %v reviews=%d", outcome, err, pr.fixture.Reviews)
	}
	// A conflict resolution that changes what the pull request does is
	// reviewed as the next round.
	pr.advanceMain("feature.go", "target version\n")
	pr.onBranch(func() {
		merge := exec.Command("git", "-C", pr.root(), "merge", "-q", "main")
		merge.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		if out, err := merge.CombinedOutput(); err == nil || !strings.Contains(string(out), "CONFLICT") {
			t.Fatalf("target change did not conflict: %v %s", err, out)
		}
		os.WriteFile(filepath.Join(pr.root(), "feature.go"), []byte("line 1\nresolved\n"), 0600)
		pr.git("add", "feature.go")
		pr.git("commit", "-q", "--no-edit")
	})
	if round := pr.reviewRound(finding("feature.go", 2, workerapi.FindingBlocking, "correctness", "Check the resolution")); round != 2 {
		t.Fatalf("conflict resolution round = %d", round)
	}
}

func TestReviewRoundBudgetEndsWithOneGuidanceRequest(t *testing.T) {
	pr := newReviewPR(t)
	for round := 1; round <= workerapi.ReviewRoundBudget; round++ {
		if got := pr.reviewRound(finding("feature.go", round, workerapi.FindingBlocking, "correctness", fmt.Sprintf("Defect %d", round))); got != round {
			t.Fatalf("round = %d, want %d", got, round)
		}
		if round == workerapi.ReviewRoundBudget {
			break
		}
		if outcome := pr.repairRound(); unresolved(outcome) != "" {
			t.Fatalf("repair within the budget needs a human: %+v", outcome)
		}
		if round == 1 {
			// A worker restart with fresh workspaces keeps the round count:
			// it is read from the pull request.
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(pr.control, ".dirigent"), MinimumFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			pr.controller.Workspaces = manager
		}
	}
	// The last round's finding is still answered by the repair pass, which
	// then asks a human once.
	outcome := pr.repairRound()
	if !strings.Contains(unresolved(outcome), "https://github.com/") || !strings.Contains(outcome.Summary, "budget spent") {
		t.Fatalf("spent budget did not wait for a human: %+v", outcome)
	}
	requests := pr.guidanceRequests()
	if len(requests) != 1 || !strings.Contains(requests[0], "3 of 3 review rounds") || !strings.Contains(requests[0], "not covered by a Dirigent review") {
		t.Fatalf("guidance requests: %q", requests)
	}
	// Repeated care cycles wait and publish nothing more.
	for range 2 {
		pr.review(finding("feature.go", 9, workerapi.FindingBlocking, "correctness", "A fourth round"))
		outcome, err := pr.pass(false)
		if err != nil || !strings.Contains(unresolved(outcome), "Waiting for a human answer") {
			t.Fatalf("spent budget did not keep waiting: %+v %v", outcome, err)
		}
	}
	// An ordinary answer neither restores the budget nor asks again.
	url := strings.TrimPrefix(unresolved(outcome), "Reply in the feedback thread or link the guidance comment in your answer: ")
	pr.fixture.Add("comments", "human-answer", "Thanks, I will look at it myself: "+url, "maintainer", "User", "", false)
	calls := pr.host.calls
	outcome, err := pr.pass(false)
	if err != nil || unresolved(outcome) == "" || pr.host.calls != calls {
		t.Fatalf("answered budget request: %+v %v care=%d", outcome, err, pr.host.calls-calls)
	}
	if pr.fixture.Reviews != workerapi.ReviewRoundBudget || pr.reviewer.calls != workerapi.ReviewRoundBudget || len(pr.guidanceRequests()) != 1 {
		t.Fatalf("spent budget published reviews=%d reviewer=%d requests=%d", pr.fixture.Reviews, pr.reviewer.calls, len(pr.guidanceRequests()))
	}
}

func TestSpentBudgetWithAnsweredFindingsAndCoveredChangeAsksNobody(t *testing.T) {
	pr := newReviewPR(t)
	for round := 1; round < workerapi.ReviewRoundBudget; round++ {
		pr.reviewRound(finding("feature.go", round, workerapi.FindingBlocking, "correctness", fmt.Sprintf("Defect %d", round)))
		pr.repairRound()
	}
	pr.reviewRound(finding("feature.go", 7, workerapi.FindingBlocking, "standards", "Rename the helper"))
	// The repair pass declines the last finding without a push: the third
	// round still covers the change and nothing is open.
	outcome, err := pr.pass(false, reply(pr.target("review-3-comment-1"), "declined", "Declined: the name matches the importer"))
	if err != nil || unresolved(outcome) != "" || len(pr.guidanceRequests()) != 0 {
		t.Fatalf("covered change with answered findings: %+v %v requests=%q", outcome, err, pr.guidanceRequests())
	}
	if outcome, err := pr.pass(false); err != nil || unresolved(outcome) != "" || pr.fixture.Reviews != 3 || len(pr.guidanceRequests()) != 0 {
		t.Fatalf("settled PR with a spent budget: %+v %v reviews=%d", outcome, err, pr.fixture.Reviews)
	}
}
