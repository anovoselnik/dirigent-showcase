package prcare_test

import (
	"context"
	"encoding/json"
	"errors"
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

// GitHub answering check-runs with 500 after the conflict agent resolved a
// rebase is an outage, not a local cause: short outages retry inside the
// attempt, longer ones defer without a handoff or a spent conflict attempt.
func TestConflictRebaseSurvivesTransientCheckRunFailures(t *testing.T) {
	previous := githubapi.TransientReadBackoff
	githubapi.TransientReadBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { githubapi.TransientReadBackoff = previous }()
	for _, fixture := range []struct {
		name     string
		failures int
	}{{"recovers", 2}, {"outage", 1000}} {
		t.Run(fixture.name, func(t *testing.T) {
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
			git(origin, "checkout", "-b", "release/next", "main")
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
			update := controlroot.BranchUpdatePolicy{Strategy: "rebase", Conflicts: "agent", MaxAttempts: 3, TimeoutSeconds: 60, OwnedPullRequests: []int64{61}}
			skill := filepath.Join(control, ".dirigent/skills/babysit-pr")
			os.MkdirAll(skill, 0700)
			os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Preserve issue behavior and tests."), 0600)
			resolved := false
			host := &fakeHost{result: agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "61", Body: "Resolve text conflict"}}, Verification: []string{}, Handoff: "Resolved", NextWakeSeconds: 0}}}
			host.after = func() {
				os.WriteFile(filepath.Join(host.request.Task.Workspace, "file"), []byte("feature and target\n"), 0600)
				resolved = true
			}
			runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"repo:babysit-pr"}, Host: host})
			if err != nil {
				t.Fatal(err)
			}
			n := int64(61)
			target := workerapi.ResourceTarget{Kind: "pull_request", Number: &n, Repository: "acme/repo", DefaultBranch: "main", ObservedBaseline: "pull_request:61:" + head, BaseRef: "release/next", BaseSHA: base, BranchUpdatePolicy: update.Fingerprint(), BranchOwned: true, BranchUpdateAllowed: true}
			claim := &maintenanceClaim{target: target}
			failed, writes := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					if resolved && failed < fixture.failures {
						failed++
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					w.Write([]byte(`{"check_runs":[]}`))
				case strings.HasSuffix(r.URL.Path, "/reviews"):
					w.Write([]byte("[]"))
				case strings.Contains(r.URL.Path, "/compare/"):
					w.Write([]byte(`{"behind_by":0}`))
				case strings.Contains(r.URL.Path, "/git/ref/"):
					json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": base}})
				case strings.Contains(r.URL.Path, "/rules/branches/"):
					w.Write([]byte("[]"))
				case strings.Contains(r.URL.Path, "/branches/"):
					w.Write([]byte(`{"protected":false}`))
				default:
					json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "head": map[string]any{"sha": git(origin, "rev-parse", "dirigent/issue-61"), "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": base, "ref": "release/next", "repo": map[string]string{"full_name": "acme/repo"}}})
				}
			}))
			defer server.Close()
			observer, err := githubapi.NewObserver(server.URL, "read-only")
			if err != nil {
				t.Fatal(err)
			}
			provider := &githubapi.MaintenanceProvider{Root: server.URL, Policy: policy, BranchUpdate: update, AllowedPullRequests: []int64{61}, Push: func(ctx context.Context, path, repo string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
				if err := auth.Check(ctx); err != nil {
					return err
				}
				writes++
				git(path, "push", "--force-with-lease=refs/heads/"+p.Branch+":"+p.ExpectedHead, origin, p.HeadSHA+":refs/heads/"+p.Branch)
				return nil
			}}
			controller := prcare.MaintenanceController{Root: control, Origin: origin, Policy: policy, VerifyCommand: "grep -q 'feature and target' file", BranchUpdate: update, AllowedPullRequests: []int64{61}, Workspaces: manager, Care: runner,
				Executor: func(path string) workerapi.MaintenanceExecutor { p := *provider; p.Workspace = path; return &p },
				PreflightUpdate: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance) error {
					return provider.BranchUpdatePreflight(ctx, t, m, "fixture")
				},
				Verify: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, id, intent string) error {
					return provider.Verify(ctx, t, m, id, intent, "fixture")
				},
				// Like production CI context, every spec read observes current-head checks.
				SpecContext: func(ctx context.Context, t workerapi.ResourceTarget, _ string) (githubapi.ResolvedCareContext, error) {
					if _, err := observer.Observe(ctx, t); err != nil {
						return githubapi.ResolvedCareContext{}, err
					}
					return githubapi.ResolvedCareContext{Text: "Issue #61: preserve feature and target behavior"}, nil
				}}
			snapshot := githubapi.PullRequestObservation{Number: 61, HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", HeadSHA: head, BaseSHA: base, BaseRef: "release/next", MergeState: "behind"}
			outcome, err := controller.Run(context.Background(), claim, snapshot)
			if !resolved || host.calls != 1 {
				t.Fatalf("conflict agent did not resolve the rebase: calls=%d", host.calls)
			}
			if outcome.Handoff != nil || strings.Contains(outcome.Summary, "human") {
				t.Fatalf("transient GitHub failure asked for a human: %+v", outcome)
			}
			used := claim.budgets["conflicts:"+base+head]
			if fixture.name == "recovers" {
				if err != nil || !outcome.EffectApplied || writes != 1 || failed != 2 || used != 1 {
					t.Fatalf("retried read did not complete the update: %+v %v writes=%d failed=%d used=%d", outcome, err, writes, failed, used)
				}
				git(origin, "merge-base", "--is-ancestor", base, git(origin, "rev-parse", "dirigent/issue-61"))
				return
			}
			var failure *githubapi.HTTPFailure
			if !errors.As(err, &failure) || !failure.Transient || failure.Status != http.StatusInternalServerError || failure.Endpoint != "repos/{owner}/{repo}/commits/{sha}/check-runs" {
				t.Fatalf("outage did not surface as transient GitHub failure: %v", err)
			}
			if outcome.EffectApplied || writes != 0 || used != 0 || failed != 1+len(githubapi.TransientReadBackoff) || git(origin, "rev-parse", "dirigent/issue-61") != head {
				t.Fatalf("outage spent a conflict attempt or changed the branch: %+v writes=%d used=%d failed=%d", outcome, writes, used, failed)
			}
		})
	}
}
