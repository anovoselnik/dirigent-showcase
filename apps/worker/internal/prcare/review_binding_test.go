package prcare_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// bindReview replaces the bundled Review workflow with an explicit binding.
func (pr *reviewPR) bindReview(t *testing.T, binding string) {
	t.Helper()
	reviewer, err := prcare.NewReviewer(prcare.ReviewOptions{ControlRoot: pr.control, Bindings: []string{binding}, Host: pr.reviewer})
	if err != nil {
		t.Fatal(err)
	}
	pr.controller.Review = reviewer
}

func TestRepositoryReviewWorkflowComesFromTheTrustedBase(t *testing.T) {
	pr := newReviewPR(t)
	skill := filepath.Join(pr.control, ".dirigent/skills/review-pr")
	os.MkdirAll(skill, 0700)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: review-pr\n---\nTrusted repository review workflow"), 0600)
	// The pull request carries its own review workflow, which must never be read.
	pr.git("checkout", "-q", "dirigent/issue-61")
	shadow := filepath.Join(pr.git("rev-parse", "--show-toplevel"), ".dirigent/skills/review-pr")
	os.MkdirAll(shadow, 0700)
	os.WriteFile(filepath.Join(shadow, "SKILL.md"), []byte("UNTRUSTED PULL REQUEST WORKFLOW"), 0600)
	pr.git("add", ".")
	pr.git("commit", "-q", "-m", "Shadow the review workflow")
	pr.head = pr.git("rev-parse", "HEAD")
	pr.git("checkout", "-q", "main")
	pr.bindReview(t, "repo:review-pr")
	pr.review()
	outcome, err := pr.pass(false)
	if err != nil || !outcome.EffectApplied || pr.reviewer.calls != 1 {
		t.Fatalf("review pass with a repository workflow: %+v %v", outcome, err)
	}
	// The pull request's own copy appears only as reviewed diff content, after
	// the bound workflow.
	prompt, _, _ := strings.Cut(pr.reviewer.request.Prompt, "Fresh review pass.")
	if !strings.Contains(prompt, "Trusted repository review workflow") || strings.Contains(prompt, "UNTRUSTED PULL REQUEST WORKFLOW") || strings.Contains(prompt, "Cover every review angle") {
		t.Fatalf("review followed the wrong workflow:\n%s", prompt)
	}
	if !strings.Contains(prompt, "repo:review-pr fingerprint ") || !slices.ContainsFunc(outcome.Evidence, func(e workerapi.Evidence) bool {
		return strings.HasPrefix(e.Summary, "Review skill repo:review-pr fingerprint ")
	}) {
		t.Fatalf("repository workflow is not fingerprinted: %+v", outcome.Evidence)
	}
}

func TestMissingReviewWorkflowBlocksOnlyReviewPasses(t *testing.T) {
	pr := newReviewPR(t)
	t.Setenv("HOME", t.TempDir())
	pr.bindReview(t, "user:review-pr")
	pr.review()
	_, err := pr.pass(false)
	var missing *prcare.SkillUnavailable
	if !errors.As(err, &missing) || pr.reviewer.calls != 0 || pr.fixture.Reviews != 0 {
		t.Fatalf("missing review workflow: %v reviewer=%d reviews=%d", err, pr.reviewer.calls, pr.fixture.Reviews)
	}
	// A repair pass does not need the Review workflow.
	pr.snapshot.Checks.Failed = 1
	if _, err := pr.pass(true, repairProposal()); err != nil || pr.host.calls != 1 || pr.pushes != 1 {
		t.Fatalf("repair pass blocked by the missing review workflow: %v care=%d pushes=%d", err, pr.host.calls, pr.pushes)
	}
}

func TestTaskStageNamesTheReviewOrRepairPass(t *testing.T) {
	pr := newReviewPR(t)
	var stages []string
	pr.controller.Stage = func(stage string) { stages = append(stages, stage) }
	pr.review()
	if _, err := pr.pass(false); err != nil || pr.reviewer.calls != 1 {
		t.Fatalf("review pass: %v", err)
	}
	if !slices.Contains(stages, "reviewing") || slices.Contains(stages, "repairing") {
		t.Fatalf("review pass stages: %v", stages)
	}
	stages = nil
	pr.snapshot.Checks.Failed = 1
	if _, err := pr.pass(true, repairProposal()); err != nil || pr.host.calls != 1 {
		t.Fatalf("repair pass: %v", err)
	}
	if !slices.Contains(stages, "repairing") || slices.Contains(stages, "reviewing") {
		t.Fatalf("repair pass stages: %v", stages)
	}
}
