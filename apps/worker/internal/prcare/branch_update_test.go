package prcare_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

func TestControllerUpdatesBranchesWithBoundedAgentConflicts(t *testing.T) {
	for _, owned := range []bool{false, true} {
		for _, strategy := range []string{"merge", "rebase", "manual"} {
			for _, mode := range []string{"missing-evidence", "clean", "metadata-changed", "follow-up", "follow-up-retry", "retry-before-push", "stopped-rebasing", "stopped-verifying", "revoked", "agent-conflict", "large-conflict", "usage-limited", "lost-ack", "verification-failed", "semantic-conflict", "authority-mismatch", "not-owned", "protected", "ambiguous", "current", "rails-denied"} {
				t.Run(fmt.Sprintf("owned=%v/%s/%s", owned, strategy, mode), func(t *testing.T) {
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
					// Six source files whose three stages together far exceed the
					// provider's prompt limit while each stays within the per-file limit.
					large := mode == "large-conflict"
					largeFiles := []string{"a/review.go", "a/review_test.go", "b/care.go", "b/review.go", "c/review.go", "docs/watch.md"}
					writeLarge := func(side string, size int) {
						for _, name := range largeFiles {
							os.MkdirAll(filepath.Dir(filepath.Join(origin, name)), 0700)
							var content strings.Builder
							for i := 0; content.Len() < size; i++ {
								fmt.Fprintf(&content, "%s line %d of %s\n", side, i, name)
							}
							os.WriteFile(filepath.Join(origin, name), []byte(content.String()), 0600)
						}
					}
					if large {
						writeLarge("base", 16<<10)
					}
					// Both sides declare the same constant in one package: each
					// verifies alone, but the combined tree does not compile.
					semantic := mode == "semantic-conflict"
					goBinary := ""
					if semantic {
						goBinary = filepath.Join(runtime.GOROOT(), "bin", "go")
						if _, err := os.Stat(goBinary); err != nil {
							t.Skip("Go toolchain unavailable for the combined-tree build")
						}
						os.WriteFile(filepath.Join(origin, "go.mod"), []byte("module example.com/controlroot\n\ngo 1.21\n"), 0600)
					}
					git(origin, "add", ".")
					git(origin, "commit", "-m", "base")
					git(origin, "checkout", "-b", "dirigent/issue-61")
					os.WriteFile(filepath.Join(origin, "file"), []byte("feature\n"), 0600)
					if large {
						writeLarge("feature", 24<<10)
					}
					if semantic {
						os.WriteFile(filepath.Join(origin, "feature.go"), []byte("package controlroot\n\nconst localFile = \"feature\"\n\nfunc Feature() string { return localFile }\n"), 0600)
						git(origin, "add", ".")
					}
					git(origin, "commit", "-am", "feature")
					head := git(origin, "rev-parse", "HEAD")
					git(origin, "checkout", "-b", "release/next", "main")
					conflict := mode == "agent-conflict" || large || mode == "ambiguous" || mode == "usage-limited"
					if conflict {
						os.WriteFile(filepath.Join(origin, "file"), []byte("target\n"), 0600)
						if large {
							writeLarge("target", 24<<10)
						}
					} else {
						os.WriteFile(filepath.Join(origin, "target"), []byte("target\n"), 0600)
					}
					if semantic {
						os.WriteFile(filepath.Join(origin, "target.go"), []byte("package controlroot\n\nconst localFile = \"target\"\n\nfunc Target() string { return localFile }\n"), 0600)
					}
					git(origin, "add", ".")
					if mode != "current" {
						git(origin, "commit", "-m", "target")
					} else {
						git(origin, "reset", "--hard", "main")
					}
					base := git(origin, "rev-parse", "HEAD")
					control := filepath.Join(root, "control")
					initCheckout(t, control)
					manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
					if err != nil {
						t.Fatal(err)
					}
					policy := reviewedMaintenance(t, control, head)
					if mode == "missing-evidence" {
						policy.AutomaticOwned = false
						os.Remove(filepath.Join(control, ".dirigent/evidence/shadow.json"))
					}
					verify := "test -f target || grep -q 'feature and target' file"
					if mode == "verification-failed" {
						verify = "exit 1"
					}
					if semantic {
						verify = "'" + goBinary + "' build ./..."
					}
					if owned && mode != "missing-evidence" {
						policy.AutomaticOwned = true
						policy.ShadowEvidenceSHA = ""
						os.Remove(filepath.Join(control, ".dirigent/evidence/shadow.json"))
					}
					update := controlroot.BranchUpdatePolicy{Strategy: strategy, Conflicts: "agent", MaxAttempts: 2, TimeoutSeconds: 60, OwnedPullRequests: []int64{61}}
					if owned {
						update.OwnedPullRequests = nil
					}
					skill := filepath.Join(control, ".dirigent/skills/babysit-pr")
					os.MkdirAll(skill, 0700)
					os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Preserve issue behavior and tests."), 0600)
					host := &fakeHost{result: agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "61", Body: "Resolve text conflict"}}, Verification: []string{}, Handoff: "Resolved", NextWakeSeconds: 0}}}
					calls := 0
					host.after = func() {
						calls++
						if mode == "current" {
							return
						}
						if semantic {
							// The repair turn sees the failing command and its output.
							if !strings.Contains(host.request.Prompt, "<verification-failure>") || !strings.Contains(host.request.Prompt, "localFile redeclared") || !strings.Contains(host.request.Prompt, "Preserve issue behavior") {
								t.Errorf("repair turn lacks verification output or context: %s", host.request.Prompt)
							}
							os.WriteFile(filepath.Join(host.request.Task.Workspace, "feature.go"), []byte("package controlroot\n\nconst featureLocalFile = \"feature\"\n\nfunc Feature() string { return featureLocalFile }\n"), 0600)
							return
						}
						if !strings.Contains(host.request.Prompt, "Originating issue/spec context") || !strings.Contains(host.request.Prompt, "Preserve issue behavior") {
							t.Error("conflict agent lacks context")
						}
						if large {
							// The prompt names the files; the agent reads their stages from
							// the workspace, so the provider accepts the prompt.
							if err := agenthost.CheckPrompt(host.request.Prompt); err != nil {
								t.Errorf("resolver prompt rejected: %v", err)
							}
							for _, name := range largeFiles {
								if !strings.Contains(host.request.Prompt, name) {
									t.Errorf("prompt does not name %s", name)
								}
								stage := git(host.request.Task.Workspace, "show", ":3:"+name)
								if !strings.Contains(stage, " line 0 of "+name) || strings.Contains(host.request.Prompt, "line 0 of "+name) {
									t.Errorf("stage of %s not in workspace or inlined in prompt", name)
								}
								os.WriteFile(filepath.Join(host.request.Task.Workspace, name), []byte("feature and target\n"), 0600)
							}
						}
						if mode == "ambiguous" {
							host.result.Care.Outcome = "needs_human"
							return
						}
						if mode == "usage-limited" {
							host.err = &agenthost.ProviderFailure{Provider: "codex", Code: "usage_limited"}
							return
						}
						os.WriteFile(filepath.Join(host.request.Task.Workspace, "file"), []byte("feature and target\n"), 0600)
					}
					if mode == "current" {
						host.result.Care.Proposals = []agenthost.CareProposal{}
					}
					runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"repo:babysit-pr"}, Host: host})
					if err != nil {
						t.Fatal(err)
					}
					n := int64(61)
					target := workerapi.ResourceTarget{Kind: "pull_request", Number: &n, Repository: "acme/repo", DefaultBranch: "main", ObservedBaseline: "pull_request:61:" + head, BaseRef: "release/next", BaseSHA: base, BranchUpdatePolicy: update.Fingerprint(), BranchOwned: true, BranchUpdateAllowed: true}
					if mode == "authority-mismatch" {
						target.BranchUpdatePolicy = strings.Repeat("f", 64)
					}
					if mode == "current" || mode == "rails-denied" {
						target.BranchUpdateAllowed = false
						target.BranchOwned = false
					}
					if mode == "not-owned" {
						target.BranchOwned = false
					}
					if owned {
						target.PublicationBranch = "dirigent/issue-61"
					}
					allowed := []int64{61}
					if owned {
						allowed = nil
					}
					claim := &maintenanceClaim{target: target, revoked: mode == "revoked" || mode == "retry-before-push"}
					writes := 0
					updatedAt := "2026-09-04T09:00:00Z"
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch {
						case strings.Contains(r.URL.Path, "/git/ref/"):
							json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": base}})
						case strings.Contains(r.URL.Path, "/rules/branches/"):
							if mode == "protected" {
								kind := "required_linear_history"
								if strategy == "rebase" {
									kind = "non_fast_forward"
								}
								json.NewEncoder(w).Encode([]map[string]string{{"type": kind}})
							} else {
								w.Write([]byte("[]"))
							}
						case strings.Contains(r.URL.Path, "/branches/"):
							w.Write([]byte(`{"protected":false}`))
						default:
							json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": updatedAt, "head": map[string]any{"sha": git(origin, "rev-parse", "dirigent/issue-61"), "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": base, "ref": "release/next", "repo": map[string]string{"full_name": "acme/repo"}}})
						}
					}))
					defer server.Close()
					provider := &githubapi.MaintenanceProvider{Root: server.URL, Policy: policy, BranchUpdate: update, AllowedPullRequests: allowed, Push: func(ctx context.Context, path, repo string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
						if err := auth.Check(ctx); err != nil {
							return err
						}
						writes++
						args := []string{"push", "--force-with-lease=refs/heads/" + p.Branch + ":" + p.ExpectedHead, origin, p.HeadSHA + ":refs/heads/" + p.Branch}
						git(path, args...)
						if mode == "target-after-push" {
							os.WriteFile(filepath.Join(origin, "later-target"), []byte("later"), 0600)
							git(origin, "add", ".")
							git(origin, "commit", "-m", "target advances after accepted push")
						}
						if mode == "lost-ack" && writes == 1 {
							return errors.New("ack lost")
						}
						return nil
					}}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					controller := prcare.MaintenanceController{Stage: func(stage string) {
						if mode == "metadata-changed" && stage == "publishing" {
							updatedAt = "2026-09-04T09:01:00Z"
						}
						if mode == "stopped-rebasing" && stage == "rebasing" || mode == "stopped-verifying" && stage == "verifying" {
							cancel()
						}
					}, Root: control, Origin: origin, Policy: policy, VerifyCommand: verify, BranchUpdate: update, AllowedPullRequests: allowed, Workspaces: manager, Care: runner, Executor: func(path string) workerapi.MaintenanceExecutor { p := *provider; p.Workspace = path; return &p }, PreflightUpdate: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance) error {
						return provider.BranchUpdatePreflight(ctx, t, m, "fixture")
					}, Verify: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, id, intent string) error {
						return provider.Verify(ctx, t, m, id, intent, "fixture")
					}, SpecContext: func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
						return githubapi.ResolvedCareContext{Text: "Issue #61: preserve feature and target behavior"}, nil
					}}
					snapshot := githubapi.PullRequestObservation{Number: 61, HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", HeadSHA: head, BaseSHA: base, BaseRef: "release/next", MergeState: "behind"}
					if mode == "current" {
						snapshot.BaseCurrent = true
						snapshot.MergeState = "clean"
					}
					outcome, err := controller.Run(ctx, claim, snapshot)
					if mode == "retry-before-push" && strategy != "manual" {
						if err == nil || writes != 0 {
							t.Fatalf("expected discarded unpublished update: %+v %v", outcome, err)
						}
						claim.revoked = false
						controller.VerifyCommand = "exit 1"
						outcome, err = controller.Run(ctx, claim, snapshot)
					}
					if mode == "revoked" && strategy != "manual" {
						if err == nil || writes != 0 || git(origin, "rev-parse", "dirigent/issue-61") != head {
							t.Fatalf("revoked rewrite escaped: %+v %v %d", outcome, err, writes)
						}
						if _, err := os.Stat(filepath.Join(control, ".dirigent/state/maintenance/pull-request-61.json")); !os.IsNotExist(err) {
							t.Fatal("revoked work preserved a receipt", err)
						}
						return
					}

					if mode == "lost-ack" && strategy != "manual" {
						claim.verification = true
						if err == nil {
							t.Fatal("expected ambiguous acknowledgement")
						}
						snapshot.HeadSHA = git(origin, "rev-parse", "dirigent/issue-61")
						snapshot.Checks.Pending = 1
						snapshot.BaseCurrent = true
						outcome, err = controller.Run(context.Background(), claim, snapshot)
						if err != nil || outcome.EffectApplied || writes != 1 {
							t.Fatalf("fresh lost-ack pass: %+v %v writes=%d", outcome, err, writes)
						}
						return
					}
					if mode == "usage-limited" && strategy != "manual" {
						// A usage-limited conflict agent is an availability wait: no human
						// handoff, no update, and the conflict budget stays unspent.
						var failure *agenthost.ProviderFailure
						if !errors.As(err, &failure) || !failure.UsageLimited() || outcome.Handoff != nil || writes != 0 || calls != 1 {
							t.Fatalf("usage-limited conflict agent did not wait: %+v %v writes=%d calls=%d", outcome, err, writes, calls)
						}
						if used := claim.budgets["conflicts:"+base+head]; used != 0 || git(origin, "rev-parse", "dirigent/issue-61") != head {
							t.Fatalf("usage-limited conflict spent budget %d or changed the branch", used)
						}
						return
					}
					stopped := mode == "stopped-verifying" && strategy != "manual" || mode == "stopped-rebasing" && strategy == "rebase"
					if stopped {
						// An engine stop interrupts the pass instead of failing verification
						// or asking a human; the next start retries from current facts.
						if !errors.Is(err, context.Canceled) || outcome.Handoff != nil || len(outcome.Evidence) != 0 || writes != 0 || calls != 0 || git(origin, "rev-parse", "dirigent/issue-61") != head {
							t.Fatalf("stop was not an interruption: %+v %v writes=%d calls=%d", outcome, err, writes, calls)
						}
						if used := claim.budgets["conflicts:"+base+head]; used != 0 {
							t.Fatalf("interrupted update spent conflict budget %d", used)
						}
						controller.Workspaces, err = workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
						if err != nil {
							t.Fatal(err)
						}
						outcome, err = controller.Run(context.Background(), claim, snapshot)
					}
					if err != nil {
						t.Fatal(err)
					}
					if mode == "current" {
						if outcome.EffectApplied || writes != 0 || calls != 1 {
							t.Fatalf("current branch did not proceed to ordinary care: %+v writes=%d calls=%d", outcome, writes, calls)
						}
						return
					}
					blocked := mode == "retry-before-push" || mode == "missing-evidence" || mode == "rails-denied" || strategy == "manual" || mode == "verification-failed" || mode == "authority-mismatch" || mode == "not-owned" && (strategy == "rebase" || owned) || mode == "protected" || mode == "ambiguous"
					if blocked {
						if outcome.Handoff == nil || writes != 0 {
							t.Fatalf("unsafe update: %+v writes %d", outcome, writes)
						}
						if mode == "verification-failed" && strategy != "manual" && (calls != 2 || !strings.Contains(outcome.Handoff.UnresolvedAction, "(exit 1) failed after 2 repair attempts")) {
							t.Fatalf("exhausted repairs did not name the failed command: %+v calls=%d", outcome.Handoff, calls)
						}
						if git(origin, "rev-parse", "dirigent/issue-61") != head {
							t.Fatal("blocked branch changed")
						}
						return
					}
					if !outcome.EffectApplied || writes != 1 {
						t.Fatalf("update missing %+v writes=%d", outcome, writes)
					}
					if conflict && calls != 1 {
						t.Fatalf("agent did not resolve conflict: %d", calls)
					}
					if !conflict && !semantic && calls != 0 {
						t.Fatal("clean update invoked agent")
					}
					published := git(origin, "rev-parse", "dirigent/issue-61")
					if semantic {
						// One repair turn ran; the published head is the verified fix
						// committed on top of the cleanly updated tree.
						if calls != 1 || !strings.Contains(outcome.Summary, "combined-tree repair") {
							t.Fatalf("combined tree was not repaired once: %+v calls=%d", outcome, calls)
						}
						if !strings.Contains(git(origin, "show", published+":feature.go"), "featureLocalFile") || !strings.Contains(git(origin, "show", published+":target.go"), "localFile") {
							t.Fatal("published tree lacks the repair or the target change")
						}
						git(origin, "merge-base", "--is-ancestor", base, published+"^")
						passed := false
						for _, evidence := range outcome.Evidence {
							passed = passed || evidence.Result == workerapi.EvidencePassed && evidence.Summary == "Complete updated tree verify command passed"
						}
						if !passed {
							t.Fatalf("repaired tree lacks verification evidence: %+v", outcome.Evidence)
						}
					}
					if mode != "target-after-push" {
						git(origin, "merge-base", "--is-ancestor", base, published)
					}
					if strategy == "merge" {
						git(origin, "merge-base", "--is-ancestor", head, published)
					}
					if mode == "follow-up" || mode == "follow-up-retry" || mode == "delayed-webhook" {
						snapshot.HeadSHA, snapshot.BaseCurrent, snapshot.MergeState = published, true, "clean"
						if mode == "delayed-webhook" {
							outcome, err = controller.Run(ctx, claim, snapshot)
							if !errors.Is(err, githubapi.ErrStaleResource) || calls != 0 || writes != 1 || outcome.Handoff != nil {
								t.Fatalf("delayed webhook did not refresh automatically: %+v %v", outcome, err)
							}
						}
						claim.target.ObservedBaseline = "pull_request:61:" + published
						host.result.Care.HeadSHA = published
						host.result.Care.Proposals = []agenthost.CareProposal{}
						host.after = func() { calls++ }
						if mode == "follow-up-retry" {
							host.err = errors.New("care provider unavailable after publication verification")
							if _, err := controller.Run(ctx, claim, snapshot); !errors.Is(err, host.err) {
								t.Fatalf("expected interrupted care: %v", err)
							}
							host.err = nil
							calls = 0
							controller.Workspaces, err = workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
							if err != nil {
								t.Fatal(err)
							}
						}
						outcome, err = controller.Run(ctx, claim, snapshot)
						if err != nil || outcome.Care == nil || calls != 1 || writes != 1 {
							t.Fatalf("published update skipped ordinary review: %+v %v calls=%d writes=%d", outcome, err, calls, writes)
						}

					}
				})
			}
		}
	}
}
