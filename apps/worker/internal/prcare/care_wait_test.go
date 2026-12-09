package prcare_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// guidancePR is a PR whose only failing check is the subject of a guidance
// request Dirigent posted about an earlier head's PR-level findings, so the
// request's target no longer names a current feedback item.
func guidancePR(t *testing.T, outcome string) *readyPR {
	t.Helper()
	pr := newReadyPR(t)
	failure := "failure"
	pr.snapshot.Checks = githubapi.CheckSummary{Total: 2, Successful: 1, Failed: 1}
	pr.snapshot.CheckDetails = []githubapi.CheckDetail{
		{ID: 1, Name: "foundation", HeadSHA: pr.snapshot.HeadSHA, Status: "completed", Conclusion: &failure},
	}
	request := githubapi.Feedback{Target: "own-guidance", Source: "comments", FeedbackComment: githubapi.FeedbackComment{ID: "guidance", URL: "https://github.com/acme/repo/pull/61#issuecomment-1", Own: true, CreatedAt: time.Date(2026, 12, 4, 8, 53, 34, 0, time.UTC), Body: "Should rack be bumped here or on main?\n\n" + workerapi.FeedbackMarker("guidance", "earlier-head-pr-slot")}}
	pr.feedback = githubapi.FeedbackContext{Items: []githubapi.Feedback{request}}
	care := pr.host.result.Care
	care.Outcome, care.Handoff, care.Verification = outcome, "Waiting for a human answer on the open guidance request", []string{}
	return pr
}

func TestCareTurnWaitingOnUnansweredGuidanceStartsNoSecondTurnOnAnUnchangedHead(t *testing.T) {
	for _, outcome := range []string{"waiting", "needs_human", "observed"} {
		t.Run(outcome, func(t *testing.T) {
			pr := guidancePR(t, outcome)
			first := pr.run(t)
			if pr.host.calls != 1 {
				t.Fatalf("first pass ran %d care turns", pr.host.calls)
			}
			if first.Handoff == nil || first.Handoff.UnresolvedAction == "" || first.EffectApplied || first.MergeReadiness != nil {
				t.Fatalf("a turn ending on an unanswered guidance request did not park the PR: %+v", first)
			}
			pr.report(first)
			for range 3 {
				again := pr.run(t)
				if pr.host.calls != 1 {
					t.Fatalf("unchanged head, checks and guidance started another care turn: calls=%d", pr.host.calls)
				}
				if again.Handoff == nil || !strings.Contains(again.Handoff.UnresolvedAction, "issuecomment-1") {
					t.Fatalf("passive recheck did not stay parked on the guidance request: %+v", again)
				}
				pr.report(again)
			}
		})
	}
}

func TestParkedGuidanceWaitWakesOnAnswerPushOrCheckChange(t *testing.T) {
	for _, change := range []string{"answer", "push", "checks"} {
		t.Run(change, func(t *testing.T) {
			pr := guidancePR(t, "waiting")
			pr.report(pr.run(t))
			pr.report(pr.run(t))
			if pr.host.calls != 1 {
				t.Fatalf("parked PR ran %d care turns", pr.host.calls)
			}
			switch change {
			case "answer":
				answer := githubapi.Feedback{Target: "answer", Source: "comments", CanRespond: true, FeedbackComment: githubapi.FeedbackComment{ID: "answer", Body: "Bump it on main; see https://github.com/acme/repo/pull/61#issuecomment-1", CreatedAt: time.Date(2026, 12, 4, 13, 0, 0, 0, time.UTC)}}
				answer.Author.Type, answer.Author.Login = "User", "maintainer"
				pr.feedback.Items = append(pr.feedback.Items, answer)
			case "push":
				pr.snapshot.HeadSHA = pushCommit(t, pr.controller.Origin, "dirigent/issue-61")
				pr.snapshot.CareReview.HeadSHA = pr.snapshot.HeadSHA
				pr.host.result.Care.HeadSHA = pr.snapshot.HeadSHA
			case "checks":
				pr.snapshot.CheckDetails[0].ID = 2
			}
			pr.run(t)
			if pr.host.calls != 2 {
				t.Fatalf("%s did not start a care turn: calls=%d", change, pr.host.calls)
			}
		})
	}
}

func TestOpenGuidanceIncludesRequestsAboutAnEarlierHead(t *testing.T) {
	asked := time.Date(2026, 12, 4, 8, 53, 34, 0, time.UTC)
	request := githubapi.Feedback{Target: "own", Source: "comments", FeedbackComment: githubapi.FeedbackComment{ID: "guidance", URL: "https://github.com/acme/repo/pull/61#issuecomment-1", Own: true, CreatedAt: asked, Body: "Question\n\n" + workerapi.FeedbackMarker("guidance", "earlier-head-pr-slot")}}
	feedback := githubapi.FeedbackContext{Items: []githubapi.Feedback{request}}
	if open := feedback.OpenGuidance(); len(open) != 1 || open[0] != request.URL || feedback.WaitingForGuidance() != "" {
		t.Fatalf("open=%v waiting=%q", open, feedback.WaitingForGuidance())
	}
	unrelated := githubapi.Feedback{Target: "other", Source: "comments", FeedbackComment: githubapi.FeedbackComment{ID: "other", Body: "Unrelated note", CreatedAt: asked.Add(time.Hour)}}
	unrelated.Author.Type = "User"
	feedback.Items = append(feedback.Items, unrelated)
	if len(feedback.OpenGuidance()) != 1 {
		t.Fatal("an unrelated comment answered the guidance request")
	}
	closed := githubapi.Feedback{Target: "reply", Source: "comments", FeedbackComment: githubapi.FeedbackComment{ID: "reply", Own: true, Body: "Done\n\n" + workerapi.FeedbackMarker("reply", "earlier-head-pr-slot")}}
	feedback.Items = append(feedback.Items, closed)
	if open := feedback.OpenGuidance(); len(open) != 0 {
		t.Fatalf("a reply to the request's target did not close it: %v", open)
	}
}

// pushCommit adds a commit to branch in origin and returns its SHA.
func pushCommit(t *testing.T, origin, branch string) string {
	t.Helper()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", origin}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("checkout", "-q", branch)
	os.WriteFile(filepath.Join(origin, "README"), []byte("pushed"), 0600)
	git("commit", "-qam", "push")
	head := git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	return head
}
