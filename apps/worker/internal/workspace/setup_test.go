package workspace_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// projectRepository commits a worktree setup script that, like gymadmin's,
// finds the developer's checkout from the common Git directory and copies an
// untracked file from it.
func projectRepository(t *testing.T) (origin, head string) {
	t.Helper()
	origin = testenv.TempDir(t)
	git(t, origin, "init", "-b", "main")
	os.MkdirAll(filepath.Join(origin, "bin"), 0700)
	write(t, filepath.Join(origin, ".gitignore"), ".env\n.setup-runs\n")
	write(t, filepath.Join(origin, "tracked.txt"), "original\n")
	script := `#!/bin/sh
set -eu
main="$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)")"
cp "$main/.env" .env
echo "$DIRIGENT_WORKSPACE $DIRIGENT_SOURCE_CHECKOUT $DIRIGENT_TASK_ID" >> .setup-runs
echo prepared
`
	if err := os.WriteFile(filepath.Join(origin, "bin/setup-worktree"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-m", "initial")
	return origin, git(t, origin, "rev-parse", "HEAD")
}

func TestSetupRunsOnceInEachFreshWorkspaceLikeAHandMadeWorktree(t *testing.T) {
	origin, head := projectRepository(t)
	checkout := testenv.Checkout(t)
	write(t, filepath.Join(checkout, ".env"), "SECRET=from-developer-checkout\n")
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(checkout, ".dirigent"), Setup: "bin/setup-worktree", MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	request := workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 7}, Origin: origin, Branch: "dirigent/issue-7", Head: head, TaskID: "task-7", Output: &output}
	lease, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatalf("%v %s", err, output.String())
	}
	data, err := os.ReadFile(filepath.Join(lease.Path(), ".env"))
	if err != nil || string(data) != "SECRET=from-developer-checkout\n" {
		t.Fatalf("setup could not copy from the developer's checkout: %q %v", data, err)
	}
	runs, _ := os.ReadFile(filepath.Join(lease.Path(), ".setup-runs"))
	if string(runs) != lease.Path()+" "+checkout+" task-7\n" {
		t.Fatalf("setup ran with %q", runs)
	}
	if !strings.Contains(output.String(), "prepared") {
		t.Fatalf("setup output not streamed: %q", output.String())
	}
	if err := lease.CheckBaseline(context.Background()); err != nil {
		t.Fatalf("ignored setup output changed the baseline: %v", err)
	}
	lease.Close()
	if err := manager.Discard(context.Background(), request.Resource); err != nil {
		t.Fatal(err)
	}
	if listed := git(t, checkout, "worktree", "list", "--porcelain"); strings.Contains(listed, "issue-7") {
		t.Fatalf("discarded workspace still registered in the developer's checkout: %s", listed)
	}
	// The next attempt is a fresh workspace and runs setup again.
	lease, err = manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if runs, _ := os.ReadFile(filepath.Join(lease.Path(), ".setup-runs")); strings.Count(string(runs), "\n") != 1 {
		t.Fatalf("fresh workspace reused setup state: %q", runs)
	}
}

func TestFailedSetupReportsTheCommandAndItsOutputTail(t *testing.T) {
	origin, head := projectRepository(t)
	for name, setup := range map[string]string{
		"failed":       "echo database unavailable; exit 4",
		"left changes": "echo changed >> tracked.txt",
		"moved head":   "git -c user.name=Setup -c user.email=setup@example.com commit -q --allow-empty -m moved",
	} {
		t.Run(name, func(t *testing.T) {
			checkout := testenv.Checkout(t)
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(checkout, ".dirigent"), Setup: setup, MinimumFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			resource := workspace.Resource{Kind: "issue", Number: 8}
			_, err = manager.Prepare(context.Background(), workspace.Request{Resource: resource, Origin: origin, Branch: "dirigent/issue-8", Head: head})
			var failed *workspace.SetupFailed
			if !errors.As(err, &failed) || failed.Command != setup {
				t.Fatalf("setup failure not reported: %v", err)
			}
			if name == "failed" && !strings.Contains(failed.OutputTail, "database unavailable") {
				t.Fatalf("output tail missing: %q", failed.OutputTail)
			}
			if name == "left changes" && !strings.Contains(failed.Err.Error(), "tracked.txt") {
				t.Fatalf("changed path not named: %v", failed.Err)
			}
			// The failed attempt's scratch is discardable like any other.
			if err := manager.Discard(context.Background(), resource); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestControllerCommitHoldsTheFinalTreeEvenWhenTheAgentCommitted(t *testing.T) {
	origin, head := repository(t)
	checkout := testenv.Checkout(t)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(checkout, ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := manager.Prepare(context.Background(), workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 9}, Origin: origin, Branch: "dirigent/issue-9", Head: head})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	path := lease.Path()
	// The agent commits part of its work on a branch of its own, then keeps editing.
	write(t, filepath.Join(path, "agent.txt"), "committed by the agent\n")
	git(t, path, "switch", "-c", "agent-branch")
	git(t, path, "add", ".")
	git(t, path, "commit", "-m", "agent commit")
	write(t, filepath.Join(path, "tracked.txt"), "final\n")
	write(t, filepath.Join(path, "late.txt"), "uncommitted\n")
	// An ignored secret the agent forces into the index is never published.
	write(t, filepath.Join(path, ".gitignore"), ".env\n")
	write(t, filepath.Join(path, ".env"), "SECRET=1\n")
	git(t, path, "add", "--force", ".env")
	commit, err := lease.Commit(context.Background(), "Implement issue")
	if err != nil {
		t.Fatal(err)
	}
	if parent := git(t, path, "rev-parse", commit+"^"); parent != head {
		t.Fatalf("controller commit parent %s, want the prepared head %s", parent, head)
	}
	if author := git(t, path, "log", "-1", "--format=%an", commit); author != "Dirigent" {
		t.Fatalf("publication is not the controller's commit: %s", author)
	}
	files := git(t, path, "ls-tree", "-r", "--name-only", commit)
	if files != ".gitignore\nagent.txt\nlate.txt\ntracked.txt" {
		t.Fatalf("publication tree differs from the workspace: %q", files)
	}
	if git(t, path, "show", commit+":tracked.txt") != "final" {
		t.Fatal("publication missed the final edit")
	}
	if current := git(t, path, "rev-parse", "HEAD"); current != commit || git(t, path, "status", "--porcelain") != "" {
		t.Fatalf("workspace not at the controller commit: %s", current)
	}
	if err := lease.CheckHead(context.Background(), commit); err != nil {
		t.Fatal(err)
	}
}
