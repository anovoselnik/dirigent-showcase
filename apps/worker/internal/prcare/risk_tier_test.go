package prcare_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

const branchedMap = `
[[tier]]
name = "high"
paths = ["app/**"]

[[tier]]
name = "docs-when-branched"
paths = ["docs/**"]
`

const currentMap = `
[[tier]]
name = "high"
paths = ["app/**"]

[[tier]]
name = "docs"
paths = ["docs/**"]
max_changed_lines = 5
`

// A merge-ready care pass classifies the PR against the map on the target
// branch's current head: not the copy at the merge base, not the PR's own
// copy and not the developer's checkout. It writes nothing to the PR.
func TestMergeReadinessReportsTheRiskTierFromTheTargetBranchHead(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(write func(string, string), git func(...string) string)
		target func(write func(string, string), git func(...string) string)
		want   workerapi.RiskTier
	}{
		{
			name: "a docs change takes the tier of the current map",
			change: func(write func(string, string), git func(...string) string) {
				write("docs/guide.md", "one\ntwo\nthree\n")
			},
			want: workerapi.RiskTier{Tier: "docs", ChangedLines: 3, MaxChangedLines: 5},
		},
		{
			name: "a change over the line limit is reported with its tier",
			change: func(write func(string, string), git func(...string) string) {
				write("docs/guide.md", "1\n2\n3\n4\n5\n6\n")
			},
			want: workerapi.RiskTier{Tier: "docs", ChangedLines: 6, MaxChangedLines: 5, OverLimit: true},
		},
		{
			name: "a rename counts under its old and its new path",
			change: func(write func(string, string), git func(...string) string) {
				write("docs/.keep", "")
				git("mv", "app/notes.md", "docs/notes.md")
			},
			want: workerapi.RiskTier{Tier: "high", ChangedLines: 2},
		},
		{
			name: "the PR's own map neither classifies it nor escapes the policy report",
			change: func(write func(string, string), git func(...string) string) {
				write("docs/guide.md", "one\n")
				write(".dirigent/risk-tiers.toml", "[[tier]]\nname = \"pr-says-low\"\npaths = [\"**\"]\n")
			},
			// The map itself matches no tier, so it takes the first.
			want: workerapi.RiskTier{Tier: "high", ChangedLines: 10, ChangesPolicy: true},
		},
		{
			name: "a target branch without a map yields no tier",
			change: func(write func(string, string), git func(...string) string) {
				write("docs/guide.md", "one\n")
			},
			target: func(write func(string, string), git func(...string) string) {
				git("rm", "-q", "-f", ".dirigent/risk-tiers.toml")
			},
			want: workerapi.RiskTier{Reason: "map_missing", ChangedLines: 1},
		},
		{
			name: "duplicate tier names on the target branch yield no tier",
			change: func(write func(string, string), git func(...string) string) {
				write("docs/guide.md", "one\n")
			},
			target: func(write func(string, string), git func(...string) string) {
				write(".dirigent/risk-tiers.toml", currentMap+"\n[[tier]]\nname = \"docs\"\npaths = []\n")
			},
			want: workerapi.RiskTier{Reason: "duplicate_tier_name", ChangedLines: 1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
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
			write := func(path, content string) {
				full := filepath.Join(origin, path)
				os.MkdirAll(filepath.Dir(full), 0700)
				if err := os.WriteFile(full, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			git("init", "-b", "main")
			write(".dirigent/risk-tiers.toml", branchedMap)
			write("app/notes.md", "note\n")
			git("add", ".")
			git("commit", "-m", "base")
			base := git("rev-parse", "HEAD")
			git("checkout", "-q", "-b", "dirigent/issue-61")
			test.change(write, git)
			git("add", "-A")
			git("commit", "-m", "change")
			head := git("rev-parse", "HEAD")
			// The target branch moves on after the PR branched.
			git("checkout", "-q", "main")
			write(".dirigent/risk-tiers.toml", currentMap)
			if test.target != nil {
				test.target(write, git)
			}
			git("add", "-A")
			git("commit", "-m", "current map")
			mapCommit := git("rev-parse", "HEAD")

			control := filepath.Join(root, "control")
			initCheckout(t, control)
			os.MkdirAll(filepath.Join(control, ".dirigent"), 0700)
			os.WriteFile(filepath.Join(control, ".dirigent", "risk-tiers.toml"), []byte("[[tier]]\nname = \"checkout\"\npaths = [\"**\"]\n"), 0600)
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Worker review passed", Reference: "PR #61"}, {Kind: "observation", Summary: "Requirement passed", Reference: "spec:61"}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"verified"}, Handoff: "Ready for a human merge decision"}
			runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"builtin:babysit-pr"}, Host: &fakeHost{result: agenthost.Result{Care: &result}}})
			if err != nil {
				t.Fatal(err)
			}
			number := int64(61)
			claim := &maintenanceClaim{target: workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", PublicationBranch: "dirigent/issue-61"}}
			mergeable, approved := true, "APPROVED"
			snapshot := githubapi.PullRequestObservation{Number: 61, HeadSHA: head, BaseSHA: base, BaseRef: "main", HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", Mergeable: &mergeable, MergeState: "clean", CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: base, Decision: &approved, ApprovalRequired: true, MergeState: "CLEAN"}}
			executor := &promotionExecutor{}
			controller := prcare.MaintenanceController{Root: control, Origin: origin, Policy: controlroot.MaintenancePolicy{AutomaticOwned: true}, Workspaces: manager, Care: runner,
				Executor: func(string) workerapi.MaintenanceExecutor { return executor },
				Verify: func(context.Context, workerapi.ResourceTarget, workerapi.Maintenance, string, string) error {
					return nil
				},
				SpecContext: func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error) {
					return githubapi.ResolvedCareContext{Text: "spec", References: []string{"spec:61"}}, nil
				}}
			outcome, err := controller.Run(context.Background(), claim, snapshot)
			if err != nil || outcome.MergeReadiness == nil || outcome.MergeReadiness.RiskTier == nil {
				t.Fatalf("merge-ready pass reported no risk tier: %+v %v", outcome, err)
			}
			got := *outcome.MergeReadiness.RiskTier
			want := test.want
			want.MapCommit = mapCommit
			if (got.Detail != "") != (want.Reason == "duplicate_tier_name") {
				t.Fatalf("reason detail = %q", got.Detail)
			}
			got.Detail = ""
			if got != want {
				t.Fatalf("risk tier = %+v, want %+v", got, want)
			}
			if executor.writes != 0 || outcome.EffectApplied {
				t.Fatalf("classification wrote to the PR: %d writes", executor.writes)
			}
		})
	}
}
