package prcare_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// A failed setup command blocks PR care with its command output; the change
// was never checked, so no check is reported as failed.
func TestFailedSetupBlocksCareWithoutAFailedCheck(t *testing.T) {
	root := testenv.TempDir(t)
	origin := filepath.Join(root, "origin")
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", origin}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	os.Mkdir(origin, 0700)
	git("init", "-b", "main")
	os.WriteFile(filepath.Join(origin, "README"), []byte("base"), 0600)
	git("add", ".")
	git("commit", "-m", "base")
	head := git("rev-parse", "HEAD")
	git("branch", "dirigent/issue-61")
	control := filepath.Join(root, "control")
	initCheckout(t, control)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), Setup: "echo gems unavailable; exit 5", MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{}
	runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"builtin:babysit-pr"}, Host: host})
	if err != nil {
		t.Fatal(err)
	}
	number := int64(61)
	claim := &maintenanceClaim{target: workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", PublicationBranch: "dirigent/issue-61"}}
	controller := prcare.MaintenanceController{Root: control, Origin: origin, Policy: controlroot.MaintenancePolicy{AutomaticOwned: true}, VerifyCommand: "true", Workspaces: manager, Care: runner,
		Executor: func(string) workerapi.MaintenanceExecutor { return nil },
		Verify: func(context.Context, workerapi.ResourceTarget, workerapi.Maintenance, string, string) error {
			return nil
		}}
	snapshot := githubapi.PullRequestObservation{Number: 61, HeadSHA: head, BaseSHA: head, HeadRef: "dirigent/issue-61", HeadRepository: "acme/repo", BaseCurrent: true, MergeState: "clean"}
	outcome, err := controller.Run(context.Background(), claim, snapshot)
	if err != nil || outcome.Handoff == nil || !strings.Contains(outcome.Handoff.UnresolvedAction, "echo gems unavailable; exit 5") || !strings.Contains(outcome.Handoff.UnresolvedAction, "Output: gems unavailable") || !strings.Contains(outcome.Handoff.UnresolvedAction, "exit status 5") {
		t.Fatalf("setup failure not handed off: %+v %v", outcome, err)
	}
	if host.calls != 0 {
		t.Fatal("care turn ran without a prepared workspace")
	}
	for _, evidence := range outcome.Evidence {
		if evidence.Result == workerapi.EvidenceFailed {
			t.Fatalf("setup failure reported as a failed check: %+v", evidence)
		}
	}
}
