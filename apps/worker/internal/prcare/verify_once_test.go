package prcare_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// readyPR is an approved, clean PR whose care agent concludes merge-ready.
// Every verify command run appends a line to runs, outside the workspace.
type readyPR struct {
	controller prcare.MaintenanceController
	claim      *maintenanceClaim
	snapshot   githubapi.PullRequestObservation
	host       *fakeHost
	feedback   githubapi.FeedbackContext
	runs       string
}

func newReadyPR(t *testing.T) *readyPR {
	t.Helper()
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
	pr := &readyPR{host: &fakeHost{result: agenthost.Result{Care: &result}}, runs: filepath.Join(root, "runs"), feedback: githubapi.FeedbackContext{Items: []githubapi.Feedback{}}}
	runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"builtin:babysit-pr"}, Host: pr.host, VerifyCommand: pr.verify("true")})
	if err != nil {
		t.Fatal(err)
	}
	number := int64(61)
	pr.claim = &maintenanceClaim{target: workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", PublicationBranch: "dirigent/issue-61"}}
	mergeable, approved := true, "APPROVED"
	pr.snapshot = githubapi.PullRequestObservation{Number: 61, HeadSHA: head, BaseSHA: head, BaseRef: "main", HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", BaseCurrent: true, Mergeable: &mergeable, MergeState: "clean", CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: head, Decision: &approved, ApprovalRequired: true, MergeState: "CLEAN"}}
	pr.controller = prcare.MaintenanceController{Root: control, Origin: origin, Policy: controlroot.MaintenancePolicy{AutomaticOwned: true}, VerifyCommand: pr.verify("true"), Workspaces: manager, Care: runner,
		Executor: func(string) workerapi.MaintenanceExecutor { return &promotionExecutor{} },
		Verify: func(context.Context, workerapi.ResourceTarget, workerapi.Maintenance, string, string) error {
			return nil
		},
		SpecContext: func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
			return githubapi.ResolvedCareContext{Text: "spec", References: []string{"spec:61"}, RequirementsDigest: "requirements"}, nil
		},
		FeedbackContext: func(context.Context, workerapi.ResourceTarget) (githubapi.FeedbackContext, error) {
			return pr.feedback, nil
		}}
	return pr
}

// verify counts each run before running script.
func (pr *readyPR) verify(script string) string {
	return "echo run >> '" + pr.runs + "'; " + script
}

func (pr *readyPR) verifyRuns(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(pr.runs)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "run\n")
}

// report records outcome as the task's previous report, as Rails returns it to
// the next attempt.
func (pr *readyPR) report(outcome workerapi.Outcome) {
	pr.claim.readiness, pr.claim.evidence = outcome.MergeReadiness, outcome.Evidence
}

func (pr *readyPR) run(t *testing.T) workerapi.Outcome {
	t.Helper()
	outcome, err := pr.controller.Run(context.Background(), pr.claim, pr.snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func TestUnchangedMergeReadyPRWaitsWithoutANewCarePassOrVerifyRun(t *testing.T) {
	pr := newReadyPR(t)
	first := pr.run(t)
	if first.MergeReadiness == nil || pr.host.calls != 1 || pr.verifyRuns(t) != 1 {
		t.Fatalf("first pass was not merge-ready after one verify run: %+v calls=%d runs=%d", first, pr.host.calls, pr.verifyRuns(t))
	}
	pr.report(first)

	for range 3 {
		again := pr.run(t)
		if pr.host.calls != 1 || pr.verifyRuns(t) != 1 {
			t.Fatalf("unchanged merge-ready PR started care again: calls=%d runs=%d", pr.host.calls, pr.verifyRuns(t))
		}
		if again.MergeReadiness == nil || again.MergeReadiness.WorkflowFingerprint != first.MergeReadiness.WorkflowFingerprint || again.MergeReadiness.EvidenceVersion != first.MergeReadiness.EvidenceVersion || again.MergeReadiness.HeadSHA != pr.snapshot.HeadSHA {
			t.Fatalf("unchanged PR lost its readiness: %+v", again.MergeReadiness)
		}
		pr.report(again)
	}

	// New feedback is a fresh reason to care for the PR.
	pr.feedback = githubapi.FeedbackContext{Items: []githubapi.Feedback{{Target: "comment:1", Source: "conversation", CanRespond: true, FeedbackComment: githubapi.FeedbackComment{ID: "1", Body: "Please rename the flag"}}}}
	changed := pr.run(t)
	if pr.host.calls != 2 || pr.verifyRuns(t) != 2 || changed.MergeReadiness == nil {
		t.Fatalf("changed feedback did not start a care pass: calls=%d runs=%d %+v", pr.host.calls, pr.verifyRuns(t), changed)
	}
	pr.report(changed)
	pr.run(t)
	if pr.host.calls != 2 {
		t.Fatal("unchanged feedback started another care pass")
	}

	// A failed check on the same head withdraws the shortcut too.
	pr.snapshot.Checks.Failed = 1
	pr.host.result.Care.Outcome = "blocked"
	pr.run(t)
	if pr.host.calls != 3 {
		t.Fatal("a failed check on a merge-ready head did not start a care pass")
	}
}

var wrapperPath = regexp.MustCompile("recording wrapper `([^`]+)`")

func TestCarePassVerifiesATreeOnceWhenTheAgentAlreadyVerifiedIt(t *testing.T) {
	for _, mode := range []string{"agent-verified", "agent-skipped", "agent-failed"} {
		t.Run(mode, func(t *testing.T) {
			pr := newReadyPR(t)
			if mode == "agent-failed" {
				pr.controller.VerifyCommand = pr.verify("test -f agent-passes")
			}
			pr.host.after = func() {
				match := wrapperPath.FindStringSubmatch(pr.host.request.Prompt)
				if match == nil {
					t.Fatalf("care prompt names no verify wrapper: %s", pr.host.request.Prompt)
				}
				if mode == "agent-skipped" {
					return
				}
				cmd := exec.Command(match[1])
				cmd.Dir = pr.host.request.Task.Workspace
				output, err := cmd.CombinedOutput()
				if mode == "agent-failed" {
					// Only a pass is recorded, so the controller runs it again.
					if err == nil {
						t.Fatalf("wrapper hid a failed verify run: %s", output)
					}
					return
				}
				if err != nil {
					t.Fatalf("wrapper: %v %s", err, output)
				}
			}
			outcome := pr.run(t)
			want := 1
			if mode == "agent-failed" {
				want = 2
			}
			if pr.verifyRuns(t) != want {
				t.Fatalf("verify runs = %d, want %d", pr.verifyRuns(t), want)
			}
			if mode == "agent-failed" {
				if outcome.MergeReadiness != nil || outcome.Handoff == nil {
					t.Fatalf("failed verify reached readiness: %+v", outcome)
				}
				return
			}
			if outcome.MergeReadiness == nil {
				t.Fatalf("merge readiness missing: %+v", outcome)
			}
			reused := slices.ContainsFunc(outcome.Evidence, func(e workerapi.Evidence) bool {
				return e.Kind == workerapi.EvidenceTest && e.Result == workerapi.EvidencePassed && strings.Contains(e.Summary, "already passed on this tree in this pass")
			})
			if reused != (mode == "agent-verified") {
				t.Fatalf("reuse=%v for %s: %+v", reused, mode, outcome.Evidence)
			}
		})
	}
}

// A tree changed while the wrapper verified it is not recorded as passed.
func TestVerifyWrapperDoesNotRecordATreeChangedDuringVerification(t *testing.T) {
	pr := newReadyPR(t)
	pr.controller.VerifyCommand = pr.verify("test -f changed || touch changed")
	pr.host.after = func() {
		match := wrapperPath.FindStringSubmatch(pr.host.request.Prompt)
		if match == nil {
			t.Fatal("care prompt names no verify wrapper")
		}
		cmd := exec.Command(match[1])
		cmd.Dir = pr.host.request.Task.Workspace
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("wrapper: %v %s", err, output)
		}
		os.Remove(filepath.Join(pr.host.request.Task.Workspace, "changed"))
	}
	pr.run(t)
	if pr.verifyRuns(t) != 2 {
		t.Fatalf("a tree changed during verification was reused: runs=%d", pr.verifyRuns(t))
	}
}

func TestVerifyFailureOnATreeThatPassedBeforeIsRetriedOnce(t *testing.T) {
	for _, mode := range []string{"flaky", "failing", "never-passed"} {
		t.Run(mode, func(t *testing.T) {
			pr := newReadyPR(t)
			first := pr.run(t)
			if first.MergeReadiness == nil {
				t.Fatalf("first pass not ready: %+v", first)
			}
			// Feedback changed, so the next pass verifies the same tree again.
			pr.report(first)
			pr.feedback = githubapi.FeedbackContext{Items: []githubapi.Feedback{{Target: "comment:1", Source: "conversation", CanRespond: true, FeedbackComment: githubapi.FeedbackComment{ID: "1", Body: "Looks good"}}}}
			if mode == "never-passed" {
				pr.claim.evidence = nil
			}
			// The first run of the second pass fails; a flaky suite passes on its rerun.
			script := "exit 1"
			if mode == "flaky" {
				script = "[ \"$(wc -l < '" + pr.runs + "')\" -ge 3 ]"
			}
			pr.controller.VerifyCommand = pr.verify("printf -- '--- FAIL: TestWorkerSetup (0.20s)\\n    setup_test.go:42: worker did not start\\n'; " + script)
			outcome := pr.run(t)
			runs := pr.verifyRuns(t) - 1
			switch mode {
			case "flaky":
				if runs != 2 || outcome.MergeReadiness == nil {
					t.Fatalf("flaky failure blocked the PR: runs=%d %+v", runs, outcome)
				}
				if !slices.ContainsFunc(outcome.Evidence, func(e workerapi.Evidence) bool {
					return e.Result == workerapi.EvidenceWarning && strings.Contains(e.Summary, "possibly flaky") && strings.Contains(e.Summary, "TestWorkerSetup")
				}) {
					t.Fatalf("possibly flaky failure not reported: %+v", outcome.Evidence)
				}
			case "failing":
				if runs != 2 || outcome.MergeReadiness != nil || outcome.Handoff == nil || !strings.Contains(outcome.Handoff.Summary, "failed twice on a tree that passed before") {
					t.Fatalf("repeated failure not blocked after one rerun: runs=%d %+v", runs, outcome)
				}
			case "never-passed":
				if runs != 1 || outcome.MergeReadiness != nil || outcome.Handoff == nil {
					t.Fatalf("failure on an unproven tree was retried: runs=%d %+v", runs, outcome)
				}
			}
		})
	}
}

func TestVerifyBlockNamesFailingTestsAndQuotesTheFirstError(t *testing.T) {
	pr := newReadyPR(t)
	output := `Running 120 tests in parallel
..F

Error:
WorkerSetupTest#test_setup_completes:
Capybara::ElementNotFound: Unable to find button "Start worker"
    test/system/worker_setup_test.rb:23:in 'block in <class:WorkerSetupTest>'

Failure:
OperationalStatusTest#test_shows_status [test/system/operational_status_test.rb:15]:
Expected "idle" to include "busy".

rails test test/system/worker_setup_test.rb:20
120 runs, 300 assertions, 1 failures, 1 errors, 0 skips
`
	os.WriteFile(filepath.Join(filepath.Dir(pr.runs), "output"), []byte(output), 0600)
	pr.controller.VerifyCommand = pr.verify("cat '" + filepath.Join(filepath.Dir(pr.runs), "output") + "'; exit 1")
	outcome := pr.run(t)
	if outcome.MergeReadiness != nil || outcome.Handoff == nil {
		t.Fatalf("failed verify did not block: %+v", outcome)
	}
	summary := outcome.Handoff.Summary
	for _, want := range []string{"Merge readiness verify command failed", "WorkerSetupTest#test_setup_completes", "OperationalStatusTest#test_shows_status", `Capybara::ElementNotFound: Unable to find button "Start worker"`} {
		if !strings.Contains(summary, want) {
			t.Fatalf("handoff summary %q lacks %q", summary, want)
		}
	}
	if strings.Contains(summary, "Expected \"idle\"") {
		t.Fatalf("handoff quotes more than the first error: %q", summary)
	}
	if !strings.Contains(outcome.Handoff.UnresolvedAction, "WorkerSetupTest#test_setup_completes") || len(outcome.Handoff.UnresolvedAction) > 300 || len(summary) > 500 {
		t.Fatalf("handoff exceeds its bounds or omits the tests: %+v", outcome.Handoff)
	}
}

// A tree verified only for draft promotion is remembered, so a flaky failure
// on it in the next pass is retried once instead of blocking.
func TestVerifyFailureAfterDraftPromotionIsRetriedOnce(t *testing.T) {
	pr := newReadyPR(t)
	pr.snapshot.Draft = true
	promoted := pr.run(t)
	if !promoted.EffectApplied || pr.verifyRuns(t) != 1 {
		t.Fatalf("draft was not promoted after one verify run: runs=%d %+v", pr.verifyRuns(t), promoted)
	}
	if !slices.ContainsFunc(promoted.Evidence, func(e workerapi.Evidence) bool { return strings.HasPrefix(e.Reference, "verified-tree:") }) {
		t.Fatalf("promotion did not record its verified tree: %+v", promoted.Evidence)
	}
	pr.report(promoted)
	pr.snapshot.Draft = false
	pr.controller.VerifyCommand = pr.verify("printf -- '--- FAIL: TestWorkerSetup (0.20s)\\n'; [ \"$(wc -l < '" + pr.runs + "')\" -ge 3 ]")
	outcome := pr.run(t)
	if pr.verifyRuns(t) != 3 || outcome.MergeReadiness == nil {
		t.Fatalf("flaky failure after promotion blocked the PR: runs=%d %+v", pr.verifyRuns(t), outcome)
	}
}
