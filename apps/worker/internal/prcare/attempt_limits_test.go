package prcare_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// attemptFixture is a merge update whose target conflicts with the PR, so
// every pass reserves a conflict attempt before verifying the combined tree.
type attemptFixture struct {
	controller prcare.MaintenanceController
	claim      *maintenanceClaim
	host       *fakeHost
	snapshot   githubapi.PullRequestObservation
	key        string
	writes     int
	pushErr    error
	origin     string
	head       string
	git        func(string, ...string) string
}

func newAttemptFixture(t *testing.T, verification string, attempts, seconds int) *attemptFixture {
	t.Helper()
	root := testenv.TempDir(t)
	origin := filepath.Join(root, "origin")
	os.Mkdir(origin, 0700)
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, data)
		}
		return strings.TrimSpace(string(data))
	}
	git(origin, "init", "-b", "main")
	os.WriteFile(filepath.Join(origin, "file"), []byte("start\n"), 0600)
	git(origin, "add", ".")
	git(origin, "commit", "-m", "base")
	git(origin, "checkout", "-b", "dirigent/issue-61")
	os.WriteFile(filepath.Join(origin, "file"), []byte("feature\n"), 0600)
	git(origin, "commit", "-am", "feature")
	head := git(origin, "rev-parse", "HEAD")
	git(origin, "checkout", "main")
	os.WriteFile(filepath.Join(origin, "file"), []byte("target\n"), 0600)
	git(origin, "commit", "-am", "target")
	base := git(origin, "rev-parse", "HEAD")

	control := filepath.Join(root, "control")
	initCheckout(t, control)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	policy := reviewedMaintenance(t, control, head)
	update := controlroot.BranchUpdatePolicy{Strategy: "merge", Conflicts: "agent", MaxAttempts: attempts, TimeoutSeconds: seconds, OwnedPullRequests: []int64{61}}
	skill := filepath.Join(control, ".dirigent/skills/babysit-pr")
	os.MkdirAll(skill, 0700)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Preserve issue behavior and tests."), 0600)
	f := &attemptFixture{origin: origin, head: head, git: git, key: "conflicts:" + base + head}
	// The conflict agent keeps both sides; a repair turn marks the tree repaired.
	f.host = &fakeHost{result: agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "61", Body: "Resolve"}}, Verification: []string{}, Handoff: "Resolved", NextWakeSeconds: 0}}}
	f.host.after = func() {
		content := "feature and target\n"
		if strings.Contains(f.host.request.Prompt, "<verification-failure>") {
			content = "feature and target repaired\n"
		}
		os.WriteFile(filepath.Join(f.host.request.Task.Workspace, "file"), []byte(content), 0600)
	}
	runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"repo:babysit-pr"}, Host: f.host})
	if err != nil {
		t.Fatal(err)
	}
	n := int64(61)
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: &n, Repository: "acme/repo", DefaultBranch: "main", ObservedBaseline: "pull_request:61:" + head, BaseRef: "main", BaseSHA: base, BranchUpdatePolicy: update.Fingerprint(), BranchOwned: true, BranchUpdateAllowed: true}
	f.claim = &maintenanceClaim{target: target}
	allowed := []int64{61}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/git/ref/"):
			json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": base}})
		case strings.Contains(r.URL.Path, "/rules/branches/"):
			w.Write([]byte("[]"))
		case strings.Contains(r.URL.Path, "/branches/"):
			w.Write([]byte(`{"protected":false}`))
		default:
			json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-10-23T09:00:00Z", "head": map[string]any{"sha": git(origin, "rev-parse", "dirigent/issue-61"), "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": base, "ref": "main", "repo": map[string]string{"full_name": "acme/repo"}}})
		}
	}))
	t.Cleanup(server.Close)
	provider := &githubapi.MaintenanceProvider{Root: server.URL, Policy: policy, BranchUpdate: update, AllowedPullRequests: allowed, Push: func(ctx context.Context, path, repo string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
		if err := auth.Check(ctx); err != nil {
			return err
		}
		if f.pushErr != nil {
			return f.pushErr
		}
		f.writes++
		git(path, "push", "--force-with-lease=refs/heads/"+p.Branch+":"+p.ExpectedHead, origin, p.HeadSHA+":refs/heads/"+p.Branch)
		return nil
	}}
	f.controller = prcare.MaintenanceController{Root: control, Origin: origin, Policy: policy, VerifyCommand: verification, BranchUpdate: update, AllowedPullRequests: allowed, Workspaces: manager, Care: runner,
		Executor: func(path string) workerapi.MaintenanceExecutor { p := *provider; p.Workspace = path; return &p },
		PreflightUpdate: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance) error {
			return provider.BranchUpdatePreflight(ctx, t, m, "fixture")
		}, Verify: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, id, intent string) error {
			return provider.Verify(ctx, t, m, id, intent, "fixture")
		}, SpecContext: func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
			return githubapi.ResolvedCareContext{Text: "Issue #61: preserve feature and target behavior"}, nil
		}}
	f.snapshot = githubapi.PullRequestObservation{Number: 61, HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", HeadSHA: head, BaseSHA: base, BaseRef: "main", MergeState: "behind"}
	return f
}

// run performs one care pass. The claim then carries that pass's outcome
// evidence, as the task's previous report does for the next pass.
func (f *attemptFixture) run(t *testing.T) workerapi.Outcome {
	t.Helper()
	outcome, err := f.controller.Run(context.Background(), f.claim, f.snapshot)
	if err != nil {
		t.Fatal(err)
	}
	f.claim.evidence = outcome.Evidence
	return outcome
}

// Verification that outlasts the remaining shared window used to block the PR
// for a human with attempts left. Attempt 2 now starts its own full limit.
// Two verifications outlast one limit; one fits with the attempt's fetch and
// environment probes, which take over a second each under the race detector.
func TestBranchUpdateAttemptAfterFailedVerificationGetsAFreshTimeLimit(t *testing.T) {
	testenv.TimingBudget(t)
	f := newAttemptFixture(t, "sleep 5.5; grep -q repaired file", 3, 10)
	outcome := f.run(t)
	if !outcome.EffectApplied || f.writes != 1 || outcome.Handoff != nil {
		t.Fatalf("attempt 2 did not get a full time limit: %+v %+v writes=%d", outcome, outcome.Handoff, f.writes)
	}
	if f.host.calls != 2 || f.claim.budgets[f.key] != 2 {
		t.Fatalf("expected a conflict attempt and a repair attempt: calls=%d used=%d", f.host.calls, f.claim.budgets[f.key])
	}
	published := f.git(f.origin, "rev-parse", "dirigent/issue-61")
	if !strings.Contains(f.git(f.origin, "show", published+":file"), "repaired") {
		t.Fatal("published tree lacks the repair")
	}
}

// An attempt that reaches its limit while attempts remain defers to the next
// care pass. Only the last attempt hands off, naming what stopped each.
func TestBranchUpdateTimeLimitDefersUntilAttemptsAreExhausted(t *testing.T) {
	f := newAttemptFixture(t, "sleep 30", 2, 2)
	outcome := f.run(t)
	if outcome.Handoff != nil || outcome.EffectApplied || f.writes != 0 || f.claim.budgets[f.key] != 1 {
		t.Fatalf("attempt 1 time limit asked for a human: %+v %+v used=%d", outcome, outcome.Handoff, f.claim.budgets[f.key])
	}
	if !strings.Contains(outcome.Summary, "attempt 1/2 reached its 2s time limit during ") || !strings.Contains(outcome.Summary, "next care pass starts attempt 2") {
		t.Fatalf("attempt 1 did not defer at its own limit: %q", outcome.Summary)
	}
	for _, evidence := range outcome.Evidence {
		if evidence.Kind == workerapi.EvidenceTest {
			t.Fatalf("time limit reported as a verification failure: %+v", evidence)
		}
	}
	outcome = f.run(t)
	if outcome.Handoff == nil || f.writes != 0 || f.claim.budgets[f.key] != 2 || f.host.calls > 2 {
		t.Fatalf("last attempt did not hand off: %+v used=%d calls=%d", outcome, f.claim.budgets[f.key], f.host.calls)
	}
	for _, want := range []string{"2/2 attempts ran: 1) time limit reached during ", "; 2) time limit reached during "} {
		if !strings.Contains(outcome.Handoff.UnresolvedAction, want) {
			t.Fatalf("handoff does not name each attempt (%q): %q", want, outcome.Handoff.UnresolvedAction)
		}
	}
	// A later pass starts no further attempt and repeats the same account.
	calls := f.host.calls
	outcome = f.run(t)
	if outcome.Handoff == nil || f.host.calls != calls || !strings.Contains(outcome.Handoff.UnresolvedAction, "2/2 attempts ran: 1) time limit reached during ") {
		t.Fatalf("exhausted budget started work: %+v calls=%d", outcome.Handoff, f.host.calls)
	}
	if f.git(f.origin, "rev-parse", "dirigent/issue-61") != f.head {
		t.Fatal("timed-out attempts changed the branch")
	}
}

// A pass restarted mid-attempt continues against that attempt's recorded
// deadline instead of starting or spending another.
func TestRestartedBranchUpdateAttemptKeepsItsDeadline(t *testing.T) {
	f := newAttemptFixture(t, "sleep 120", 2, 90)
	f.claim.budgets = map[string]int{f.key: 1}
	f.claim.deadlines = map[string]time.Time{f.key: time.Now().Add(2 * time.Second)}
	started := time.Now()
	outcome := f.run(t)
	if outcome.Handoff != nil || f.claim.budgets[f.key] != 1 || f.host.calls > 1 {
		t.Fatalf("restart spent another attempt: %+v used=%d calls=%d", outcome, f.claim.budgets[f.key], f.host.calls)
	}
	if !strings.Contains(outcome.Summary, "attempt 1/2 reached its 90s time limit") || time.Since(started) > 60*time.Second {
		t.Fatalf("restart did not keep the recorded deadline: %q after %v", outcome.Summary, time.Since(started))
	}
}

// Issue #388: agent turns also ran the full verify command, so one attempt's
// limit held two verify runs and every attempt ran out of time. The conflict
// turn leaves verification to the controller; the repair turn runs it through
// the recording wrapper and the controller reuses that pass.
func TestBranchUpdateAttemptsHoldOneVerifyRunEach(t *testing.T) {
	runs := filepath.Join(testenv.TempDir(t), "runs")
	command := "echo run >> '" + runs + "'; grep -q repaired file"
	f := newAttemptFixture(t, command, 3, 60)
	runner, err := prcare.New(prcare.Options{ControlRoot: f.controller.Root, Bindings: []string{"repo:babysit-pr"}, Host: f.host, VerifyCommand: command})
	if err != nil {
		t.Fatal(err)
	}
	f.controller.Care = runner
	prompts := []string{}
	after := f.host.after
	f.host.after = func() {
		prompt := f.host.request.Prompt
		prompts = append(prompts, prompt)
		after()
		if _, rest, ok := strings.Cut(prompt, "recording wrapper `"); ok {
			wrapper, _, _ := strings.Cut(rest, "`")
			if out, err := exec.Command(wrapper).CombinedOutput(); err != nil {
				t.Fatalf("verify wrapper: %v %s", err, out)
			}
		}
	}
	outcome := f.run(t)
	if !outcome.EffectApplied || f.writes != 1 || len(prompts) != 2 || f.claim.budgets[f.key] != 2 {
		t.Fatalf("expected a conflict attempt and a repair attempt: %+v prompts=%d used=%d", outcome, len(prompts), f.claim.budgets[f.key])
	}
	if !strings.Contains(prompts[0], "Do not run the full verify command (`"+command+"`)") || !strings.Contains(prompts[0], "intermediate state") || strings.Contains(prompts[0], "make it pass before") {
		t.Fatalf("conflict turn still runs the full verify command: %s", prompts[0])
	}
	if !strings.Contains(prompts[1], "through its recording wrapper") {
		t.Fatalf("repair turn lacks the verify wrapper: %s", prompts[1])
	}
	// The controller verified the conflicted update once and reused the repair
	// turn's pass on the repaired tree.
	data, _ := os.ReadFile(runs)
	if count := strings.Count(string(data), "run"); count != 2 {
		t.Fatalf("verify ran %d times, want the controller's failing run and the repair turn's run", count)
	}
	reused := false
	for _, evidence := range outcome.Evidence {
		reused = reused || evidence.Result == workerapi.EvidencePassed && strings.Contains(evidence.Summary, "in the repair turn on this tree")
	}
	if !reused {
		t.Fatalf("published update lacks the reused verification: %+v", outcome.Evidence)
	}
}

// A conflict turn that the time limit ends names conflict resolution, not the
// update that called it.
func TestBranchUpdateTimeLimitDuringConflictTurnNamesConflictResolution(t *testing.T) {
	// The limit outlasts workspace preparation on a loaded machine.
	f := newAttemptFixture(t, "true", 2, 10)
	f.host.block = true
	outcome := f.run(t)
	if outcome.Handoff != nil || f.writes != 0 || f.claim.budgets[f.key] != 1 {
		t.Fatalf("attempt 1 did not defer: %+v used=%d", outcome, f.claim.budgets[f.key])
	}
	if !strings.Contains(outcome.Summary, "time limit during conflict resolution") {
		t.Fatalf("stop does not name conflict resolution: %q", outcome.Summary)
	}
}
