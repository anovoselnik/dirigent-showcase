package prcare_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

type promotionExecutor struct {
	applied, loseResponse bool
	writes                int
}

func (e *promotionExecutor) RecheckMaintenance(context.Context, workerapi.ResourceTarget, workerapi.Maintenance, workerapi.EffectAuthorization) error {
	return nil
}
func (e *promotionExecutor) ApplyMaintenance(_ context.Context, _ workerapi.ResourceTarget, m workerapi.Maintenance, _ string, _ workerapi.EffectAuthorization) (string, error) {
	if m.Kind() != "promote_pull_request" || m.Validate() != nil {
		return "", errors.New("invalid promotion")
	}
	e.applied = true
	e.writes++
	if e.loseResponse {
		e.loseResponse = false
		return "", errors.New("lost response")
	}
	return "github-review-ready:61:" + m.HeadSHA, nil
}
func (e *promotionExecutor) InspectMaintenance(_ context.Context, _ workerapi.ResourceTarget, m workerapi.Maintenance, _ string, _ workerapi.EffectAuthorization) (string, bool, error) {
	return "github-review-ready:61:" + m.HeadSHA, e.applied, nil
}

func TestOwnedDraftJourneyAndRestart(t *testing.T) {
	for _, mode := range []string{"promote", "lost-response", "pending", "failed-ci", "worker-blocker", "needs-human", "failed-verification", "verification-edits-tree", "unowned"} {
		t.Run(mode, func(t *testing.T) {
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
			os.WriteFile(filepath.Join(origin, "README"), []byte("verified"), 0600)
			git("add", ".")
			git("commit", "-m", "base")
			head := git("rev-parse", "HEAD")
			git("branch", "dirigent/issue-61")
			control := filepath.Join(root, "control")
			initCheckout(t, control)
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: head, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Worker spec and standards review passed", Reference: "PR #61"}, {Kind: "observation", Summary: "Requirement passed", Reference: "spec:61"}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"verified README"}, Handoff: "Request human review"}
			host := &fakeHost{result: agenthost.Result{Care: &result}}
			if mode == "worker-blocker" || mode == "failed-ci" {
				result.Outcome = "blocked"
				result.Findings = []string{"Fix the failing acceptance test"}
			}
			if mode == "needs-human" {
				result.Outcome = "needs_human"
				result.Handoff = "Choose expected behavior before review"
			}
			runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"builtin:babysit-pr"}, Host: host})
			if err != nil {
				t.Fatal(err)
			}
			number := int64(61)
			claim := &maintenanceClaim{target: workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", PublicationBranch: "dirigent/issue-61", ObservedBaseline: "pull_request:61:" + head}}
			if mode == "unowned" {
				claim.target.PublicationBranch = ""
			}
			mergeable := true
			decision := "REVIEW_REQUIRED"
			snapshot := githubapi.PullRequestObservation{Number: 61, HeadSHA: head, BaseSHA: head, BaseRef: "main", HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", Draft: true, Mergeable: &mergeable, MergeState: "blocked", CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: head, Decision: &decision, ApprovalRequired: true, MergeState: "BLOCKED"}}
			if mode == "pending" {
				snapshot.Checks.Pending = 1
			}
			if mode == "failed-ci" {
				snapshot.Checks.Failed = 1
			}
			policy := controlroot.MaintenancePolicy{AutomaticOwned: true}
			verify := "test -f README"
			if mode == "failed-verification" {
				verify = "exit 1"
			}
			if mode == "verification-edits-tree" {
				verify = "echo changed > README"
			}
			executor := &promotionExecutor{loseResponse: mode == "lost-response"}
			controller := prcare.MaintenanceController{Root: control, Origin: origin, Policy: policy, VerifyCommand: verify, Workspaces: manager, Care: runner, Executor: func(string) workerapi.MaintenanceExecutor { return executor }, Verify: func(context.Context, workerapi.ResourceTarget, workerapi.Maintenance, string, string) error {
				if !executor.applied {
					return errors.New("not promoted")
				}
				return nil
			}, SpecContext: func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
				return githubapi.ResolvedCareContext{Text: "spec", References: []string{"spec:61"}}, nil
			}}
			outcome, err := controller.Run(context.Background(), claim, snapshot)
			if mode == "lost-response" {
				if err == nil {
					t.Fatal("expected lost response")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if mode != "promote" && mode != "lost-response" {
				if executor.writes != 0 || outcome.EffectApplied {
					t.Fatalf("unsafe promotion %+v", outcome)
				}
				if mode == "pending" && host.calls != 0 {
					t.Fatal("pending checks invoked agent")
				}
				return
			}
			if executor.writes != 1 || host.calls != 1 {
				t.Fatalf("promotion writes=%d calls=%d", executor.writes, host.calls)
			}
			snapshot.Draft = false

			// A fresh pass observes the published draft state and waits for human review.
			claim.verification = false
			result.Outcome = "observed"
			result.Handoff = "Waiting for human approval"
			outcome, err = controller.Run(context.Background(), claim, snapshot)
			if err != nil || host.calls != 2 || executor.writes != 1 || outcome.EffectApplied || outcome.MergeReadiness != nil {
				t.Fatalf("continued care %+v %v", outcome, err)
			}

			// After human approval the promoted head is verified before readiness.
			approved := "APPROVED"
			snapshot.MergeState = "clean"
			snapshot.CareReview = &githubapi.CareReview{HeadSHA: head, BaseSHA: head, Decision: &approved, ApprovalRequired: true, MergeState: "CLEAN"}
			result.Outcome = "ready"
			result.Handoff = "Ready for a human merge decision"
			outcome, err = controller.Run(context.Background(), claim, snapshot)
			if err != nil || outcome.MergeReadiness == nil || outcome.MergeReadiness.HeadSHA != head || executor.writes != 1 {
				t.Fatalf("approved promoted head was not announced once: %+v %v", outcome, err)
			}
			if !slices.ContainsFunc(outcome.Evidence, func(e workerapi.Evidence) bool {
				return e.Kind == workerapi.EvidenceTest && e.Result == workerapi.EvidencePassed && e.Summary == "Merge readiness verify command passed"
			}) {
				t.Fatalf("readiness skipped configured verification: %+v", outcome.Evidence)
			}
		})
	}
}

func TestMergeReadinessRequiresTheVerifyCommandToPassOnThePublishedHead(t *testing.T) {
	for _, mode := range []string{"unset", "failed", "edits-tree"} {
		t.Run(mode, func(t *testing.T) {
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
			os.WriteFile(filepath.Join(origin, "README"), []byte("verified"), 0600)
			git("add", ".")
			git("commit", "-m", "base")
			head := git("rev-parse", "HEAD")
			git("branch", "dirigent/issue-61")
			control := filepath.Join(root, "control")
			initCheckout(t, control)
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: head, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Worker review passed", Reference: "PR #61"}, {Kind: "observation", Summary: "Requirement passed", Reference: "spec:61"}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"verified README"}, Handoff: "Ready for a human merge decision"}
			runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"builtin:babysit-pr"}, Host: &fakeHost{result: agenthost.Result{Care: &result}}})
			if err != nil {
				t.Fatal(err)
			}
			policy := controlroot.MaintenancePolicy{AutomaticOwned: true}
			verify := map[string]string{"unset": "", "failed": "exit 1", "edits-tree": "echo changed > README"}[mode]
			number := int64(61)
			claim := &maintenanceClaim{target: workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", PublicationBranch: "dirigent/issue-61"}}
			mergeable, approved := true, "APPROVED"
			snapshot := githubapi.PullRequestObservation{Number: 61, HeadSHA: head, BaseSHA: head, BaseRef: "main", HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", Mergeable: &mergeable, MergeState: "clean", CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: head, Decision: &approved, ApprovalRequired: true, MergeState: "CLEAN"}}
			executor := &promotionExecutor{}
			controller := prcare.MaintenanceController{Root: control, Origin: origin, Policy: policy, VerifyCommand: verify, Workspaces: manager, Care: runner, Executor: func(string) workerapi.MaintenanceExecutor { return executor }, Verify: func(context.Context, workerapi.ResourceTarget, workerapi.Maintenance, string, string) error {
				return nil
			}, SpecContext: func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
				return githubapi.ResolvedCareContext{Text: "spec", References: []string{"spec:61"}}, nil
			}}
			outcome, err := controller.Run(context.Background(), claim, snapshot)
			if mode == "unset" {
				// Without a verify command, current-head CI is the only gate.
				if err != nil || outcome.MergeReadiness == nil || slices.ContainsFunc(outcome.Evidence, func(e workerapi.Evidence) bool { return e.Kind == workerapi.EvidenceTest }) {
					t.Fatalf("readiness without a verify command: %+v %v", outcome, err)
				}
				return
			}
			if err != nil || outcome.MergeReadiness != nil || outcome.Handoff == nil || !strings.HasPrefix(outcome.Handoff.UnresolvedAction, "Merge readiness ") || executor.writes != 0 {
				t.Fatalf("unverified head was announced: %+v %v", outcome, err)
			}
		})
	}
}
