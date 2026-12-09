package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// A workspace's tree identity is the tree a commit of it would record: it
// follows source edits, skips ignored files and leaves the index untouched.
func TestTreeNamesTheSourceTreeACommitWouldRecord(t *testing.T) {
	origin, head := repository(t)
	root := filepath.Join(testenv.Checkout(t), "control")
	manager, err := workspace.New(workspace.Options{Root: root, MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	lease, err := manager.Prepare(ctx, workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 42}, Origin: origin, Branch: "dirigent/issue-42", Head: head})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	clean, err := lease.Tree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := git(t, lease.Path(), "rev-parse", head+"^{tree}"); clean != want {
		t.Fatalf("clean tree = %s, want %s", clean, want)
	}
	write(t, filepath.Join(lease.Path(), ".gitignore"), "build/\n")
	edited, err := lease.Tree(ctx)
	if err != nil || edited == clean {
		t.Fatalf("an untracked source file did not change the tree: %s %v", edited, err)
	}
	os.Mkdir(filepath.Join(lease.Path(), "build"), 0700)
	write(t, filepath.Join(lease.Path(), "build/output"), "ignored")
	if ignored, err := lease.Tree(ctx); err != nil || ignored != edited {
		t.Fatalf("an ignored file changed the tree: %s %v", ignored, err)
	}
	if status := git(t, lease.Path(), "diff", "--cached", "--name-only"); status != "" {
		t.Fatalf("tree identity staged files: %s", status)
	}
	if err := lease.CheckBaseline(ctx); err == nil {
		t.Fatal("edited workspace still matches its baseline")
	}
	commit, err := lease.Commit(ctx, "Record the edit")
	if err != nil {
		t.Fatal(err)
	}
	if committed := git(t, lease.Path(), "rev-parse", commit+"^{tree}"); committed != edited {
		t.Fatalf("commit recorded %s, tree identity named %s", committed, edited)
	}
}
