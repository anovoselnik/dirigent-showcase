package prcare

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

type feedbackTask struct {
	replies []workerapi.FeedbackReply
}

func (t *feedbackTask) ID() string                       { return "feedback-task" }
func (t *feedbackTask) Target() workerapi.ResourceTarget { return workerapi.ResourceTarget{} }
func (t *feedbackTask) ExecuteMaintenance(context.Context, workerapi.Maintenance, workerapi.MaintenanceExecutor) (*workerapi.EffectResult, error) {
	return nil, nil
}
func (t *feedbackTask) ExecuteFeedback(_ context.Context, p workerapi.FeedbackReply, _ workerapi.FeedbackExecutor) (*workerapi.EffectResult, error) {
	t.replies = append(t.replies, p)
	return &workerapi.EffectResult{Status: "succeeded", ProviderIdentity: "https://github.com/acme/repo/pull/61#issuecomment-7", ActionID: "action"}, nil
}

type unusedFeedbackExecutor struct{ workerapi.FeedbackExecutor }

// The prompt-supplied PR-level slot never parks a PR as an unavailable target:
// a reply to it is skipped, and guidance against it posts one request.
func TestReviewSlotAcceptsGuidanceAndSkipsReplies(t *testing.T) {
	root := testenv.TempDir(t)
	origin := filepath.Join(root, "origin")
	os.Mkdir(origin, 0700)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", origin}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	os.WriteFile(filepath.Join(origin, "README"), []byte("base"), 0600)
	git("add", ".")
	git("commit", "-m", "base")
	head := git("rev-parse", "HEAD")
	git("branch", "dirigent/issue-61")
	if output, err := exec.Command("git", "init", "--quiet", filepath.Join(root, "control")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, output)
	}
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(root, "control", ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	lease, err := manager.Prepare(ctx, workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 61}, Origin: origin, Branch: "dirigent/issue-61", Head: head, TaskID: "feedback-task"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	slot := strings.Repeat("d", 64)
	feedback := &githubapi.FeedbackContext{Items: []githubapi.Feedback{{Target: slot, Source: "pr", CanRespond: true, FeedbackComment: githubapi.FeedbackComment{ID: "pr", URL: "https://github.com/acme/repo/pull/61", Body: "Needs-human findings from this PR review"}}}}
	controller := MaintenanceController{FeedbackExecutor: unusedFeedbackExecutor{}}
	checkSpec := func(context.Context) error { return nil }
	for _, mode := range []string{"reply", "guidance", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			task := &feedbackTask{}
			proposal := agenthost.CareProposal{Kind: "reply_feedback", Target: slot, Body: "No needs-human findings", Disposition: "declined"}
			switch mode {
			case "guidance":
				proposal = agenthost.CareProposal{Kind: "guidance", Disposition: "none", Target: slot, Body: "Which retry limit is intended?"}
			case "unknown":
				proposal.Target = strings.Repeat("e", 64)
			}
			out, err := controller.respond(ctx, task, lease, feedback, proposal, head, head, newVerification("", task), checkSpec)
			if err != nil {
				t.Fatal(err)
			}
			unavailable := out.Handoff != nil && strings.Contains(out.Handoff.UnresolvedAction, "Feedback target is unavailable")
			switch mode {
			case "reply":
				if unavailable || out.Handoff != nil || out.EffectApplied || len(task.replies) != 0 {
					t.Fatalf("slot reply parked or posted: %+v %v", out, task.replies)
				}
			case "guidance":
				if unavailable || !out.EffectApplied || len(task.replies) != 1 || task.replies[0].Kind != "guidance" || task.replies[0].Target != slot {
					t.Fatalf("slot guidance was not posted once: %+v %v", out, task.replies)
				}
				if out.Handoff == nil || !strings.Contains(out.Handoff.UnresolvedAction, "https://github.com/acme/repo/pull/61#issuecomment-7") {
					t.Fatalf("guidance handoff omits the request URL: %+v", out.Handoff)
				}
			case "unknown":
				if !unavailable || len(task.replies) != 0 {
					t.Fatalf("unsupplied target was accepted: %+v", out)
				}
			}
		})
	}
}
