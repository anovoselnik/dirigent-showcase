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

// Ignored output created within one attempt, such as build caches, is never
// overwritten by the branch update that attempt performs.
func TestIgnoredOutputSurvivesBranchUpdates(t *testing.T) {
	for _, scenario := range []struct {
		name, strategy, collision string
	}{
		{"merge", "merge", ""},
		{"merge collision", "merge", "target"},
		{"rebase", "rebase", ""},
		{"rebase collision", "rebase", "target"},
		{"replay collision", "rebase", "replay"},
		{"directory collision", "rebase", "directory"},
		{"file blocks directory", "rebase", "ancestor"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			origin, _ := repository(t)
			git(t, origin, "checkout", "-b", "feature")
			{
				write(t, filepath.Join(origin, "feature.txt"), "feature content\n")
				git(t, origin, "add", ".")
				git(t, origin, "commit", "-m", "feature change")
			}
			if scenario.collision == "replay" {
				write(t, filepath.Join(origin, "ignored.txt"), "temporary tracked content\n")
				git(t, origin, "add", ".")
				git(t, origin, "commit", "-m", "add temporary file")
				git(t, origin, "rm", "ignored.txt")
				git(t, origin, "commit", "-m", "remove temporary file")
			}
			head := git(t, origin, "rev-parse", "HEAD")
			git(t, origin, "checkout", "main")
			target := "target.txt"
			if scenario.collision == "target" || scenario.collision == "directory" {
				target = "ignored.txt"
			}
			if scenario.collision == "ancestor" {
				if err := os.Mkdir(filepath.Join(origin, "ignored.txt"), 0700); err != nil {
					t.Fatal(err)
				}
				target = "ignored.txt/target.txt"
			}
			write(t, filepath.Join(origin, target), "target content\n")
			git(t, origin, "add", ".")
			git(t, origin, "commit", "-m", "advance base")
			base := git(t, origin, "rev-parse", "HEAD")
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent"), MinimumFreeBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			request := workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 165}, Origin: origin, Branch: "feature", Head: head}
			lease, err := manager.PrepareUpdate(ctx, request, workspace.UpdatePlan{ExpectedHead: head, BaseSHA: base, BaseRef: "main", Strategy: scenario.strategy, Policy: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			path := lease.Path()
			ignore := filepath.Join(testenv.TempDir(t), "ignore")
			write(t, ignore, "ignored.txt\n")
			git(t, path, "config", "core.excludesFile", ignore)
			artifact := filepath.Join(path, "ignored.txt")
			if scenario.collision == "directory" {
				if err := os.Mkdir(artifact, 0700); err != nil {
					t.Fatal(err)
				}
				artifact = filepath.Join(artifact, "local.log")
			}
			write(t, artifact, "preserve local output\n")
			_, err = lease.Update(ctx, 1, nil, nil)
			if scenario.collision != "" {
				if !errors.Is(err, workspace.ErrPreserved) {
					t.Fatalf("collision must preserve workspace: %v", err)
				}
				if got := git(t, path, "rev-parse", "HEAD"); got != head {
					t.Fatal("collision changed HEAD")
				}
			} else {
				if err != nil {
					t.Fatalf("safe update blocked: %v", err)
				}
				git(t, path, "merge-base", "--is-ancestor", base, "HEAD")
			}
			data, err := os.ReadFile(artifact)
			if err != nil || string(data) != "preserve local output\n" {
				t.Fatalf("lost ignored output: %q %v", data, err)
			}
		})
	}
}

func TestRebaseContinuationPreservesIgnoredResolverOutput(t *testing.T) {
	t.Run("pending collision", func(t *testing.T) { testIgnoredResolverOutput(t, true) })
	t.Run("already replayed path", func(t *testing.T) { testIgnoredResolverOutput(t, false) })
}

func testIgnoredResolverOutput(t *testing.T, pendingCollision bool) {
	ctx := context.Background()
	origin, _ := repository(t)
	git(t, origin, "checkout", "-b", "feature")
	conflictingCommit := func() {
		write(t, filepath.Join(origin, "tracked.txt"), "feature change\n")
		git(t, origin, "commit", "-am", "conflicting feature change")
	}
	if pendingCollision {
		conflictingCommit()
	}
	write(t, filepath.Join(origin, "ignored.txt"), "temporary tracked file\n")
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-m", "add intermediate file")
	git(t, origin, "rm", "ignored.txt")
	git(t, origin, "commit", "-m", "remove intermediate file")
	if !pendingCollision {
		conflictingCommit()
	}
	head := git(t, origin, "rev-parse", "HEAD")
	git(t, origin, "checkout", "main")
	write(t, filepath.Join(origin, "tracked.txt"), "base change\n")
	git(t, origin, "commit", "-am", "conflicting base change")
	base := git(t, origin, "rev-parse", "HEAD")
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 165}, Origin: origin, Branch: "feature", Head: head}
	plan := workspace.UpdatePlan{ExpectedHead: head, BaseSHA: base, BaseRef: "main", Strategy: "rebase", Policy: "fixture"}
	lease, err := manager.PrepareUpdate(ctx, request, plan)
	if err != nil {
		t.Fatal(err)
	}
	ignore := filepath.Join(testenv.TempDir(t), "ignore")
	write(t, ignore, "ignored.txt\n")
	git(t, lease.Path(), "config", "core.excludesFile", ignore)
	artifact := filepath.Join(lease.Path(), "ignored.txt")
	_, err = lease.Update(ctx, 2, func(_ context.Context, _ []workspace.Conflict) error {
		write(t, filepath.Join(lease.Path(), "tracked.txt"), "resolved change\n")
		write(t, artifact, "resolver output\n")
		return nil
	}, nil)
	if pendingCollision {
		if !errors.Is(err, workspace.ErrPreserved) {
			t.Fatalf("continuation ignored collision: %v", err)
		}
		if err := lease.Close(); err != nil {
			t.Fatal(err)
		}

	} else if err != nil {
		t.Fatalf("already replayed path blocked continuation: %v", err)
	}
	defer lease.Close()
	data, err := os.ReadFile(artifact)
	if err != nil || string(data) != "resolver output\n" {
		t.Fatalf("lost resolver output: %q %v", data, err)
	}
}
