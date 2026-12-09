package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

func TestDiscardIssueNeverFollowsWorkspaceStateIntoCheckout(t *testing.T) {
	origin, head := repository(t)
	root := filepath.Join(testenv.Checkout(t), "control")
	manager, err := workspace.New(workspace.Options{Root: root, MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	resource := workspace.Resource{Kind: "issue", Number: 41}
	request := workspace.Request{Resource: resource, Origin: origin, Branch: "dirigent/issue-41", Head: head}
	lease, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "settings"), "keep settings")
	write(t, filepath.Join(lease.Path(), "abandoned"), "abandoned edit")
	if _, err := lease.Commit(context.Background(), "Abandoned commit"); err != nil {
		t.Fatal(err)
	}
	if err := manager.DiscardIssue(context.Background(), 41); !errors.Is(err, workspace.ErrLocked) {
		t.Fatal("discarded active workspace", err)
	}
	lease.Close()
	// Dirty records and .git contents cannot redirect deletion. Symlinks under
	// the tree are removed as links; the user's checkout remains untouched.
	write(t, filepath.Join(lease.Path(), ".git"), "gitdir: "+filepath.Join(origin, ".git")+"\n")
	os.Symlink(origin, filepath.Join(lease.Path(), "outside"))
	write(t, filepath.Join(root, "workspaces/records/issue-41.json"), "invalid interrupted state")
	for range 2 {
		if err := manager.DiscardAttempts(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := git(t, origin, "rev-parse", "HEAD"); got != head {
		t.Fatal("changed checkout")
	}
	if got, _ := os.ReadFile(filepath.Join(root, "settings")); string(got) != "keep settings" {
		t.Fatal("changed settings")
	}
	lease, err = manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if got := git(t, lease.Path(), "rev-parse", "HEAD"); got != head {
		t.Fatal("reused local commit")
	}
	if _, err := os.Stat(filepath.Join(lease.Path(), "abandoned")); !os.IsNotExist(err) {
		t.Fatal("reused abandoned edit")
	}
}

func TestDiscardIssueCompletesAfterInterruptedRemoval(t *testing.T) {
	origin, head := repository(t)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), "control"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: origin, Branch: "dirigent/issue-41", Head: head}
	lease, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	os.RemoveAll(lease.Path())
	if err := manager.DiscardAttempts(context.Background()); err != nil {
		t.Fatal(err)
	}
	lease, err = manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
}

func TestPublicationRecoveryRunsInTheDevelopersRepository(t *testing.T) {
	origin, _ := repository(t)
	checkout := testenv.Checkout(t)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(checkout, "control"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	directory, err := manager.RecoveryDirectory(context.Background(), origin)
	if err != nil {
		t.Fatal(err)
	}
	if directory != filepath.Join(checkout, ".git") {
		t.Fatalf("recovery outside the developer's repository: %s", directory)
	}
}
