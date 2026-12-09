package workspace_test

import (
	"context"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Workspace Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Workspace Test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func repository(t *testing.T) (string, string) {
	t.Helper()
	dir := testenv.TempDir(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "tracked.txt"), "original\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "initial")
	return dir, git(t, dir, "rev-parse", "HEAD")
}
func write(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestPrepareMakesAWorktreeOfTheDevelopersCheckoutAtImmutableHead(t *testing.T) {
	origin, head := repository(t)
	write(t, filepath.Join(origin, "tracked.txt"), "user changes\n")
	write(t, filepath.Join(origin, "untracked.txt"), "user file\n")
	before := git(t, origin, "status", "--porcelain")
	checkout := testenv.Checkout(t)
	root := filepath.Join(checkout, ".dirigent")
	manager, err := workspace.New(workspace.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	resource := workspace.Resource{Kind: "issue", Number: 41}
	lease, err := manager.Prepare(context.Background(), workspace.Request{Resource: resource, Origin: origin, Branch: "issue-41", Head: head})
	if err != nil {
		t.Fatal(err)
	}
	path := lease.Path()
	if path == origin || !strings.HasPrefix(path, root+string(os.PathSeparator)) {
		t.Fatalf("not isolated: %s", path)
	}
	if got := git(t, path, "rev-parse", "HEAD"); got != head || git(t, path, "status", "--porcelain") != "" {
		t.Fatalf("head = %s", got)
	}
	// A project's worktree script finds the developer's checkout from the
	// common Git directory, as in a worktree made by hand.
	if got := git(t, path, "rev-parse", "--path-format=absolute", "--git-common-dir"); got != filepath.Join(checkout, ".git") {
		t.Fatalf("not a worktree of the developer's checkout: %s", got)
	}
	if branches := git(t, checkout, "for-each-ref", "refs/heads"); branches != "" {
		t.Fatalf("workspace added branches to the developer's checkout: %s", branches)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if got := git(t, origin, "status", "--porcelain"); got != before {
		t.Fatalf("user checkout changed: %s", got)
	}
	data, _ := os.ReadFile(filepath.Join(origin, "tracked.txt"))
	if string(data) != "user changes\n" || git(t, origin, "branch", "--show-current") != "main" {
		t.Fatal("user work changed")
	}
}

func records(t *testing.T, root string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "workspaces", "records"))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// Every attempt starts from fresh scratch. A leftover tree from an interrupted
// attempt is never reused; the owner discards it and prepares again.
func TestPrepareHoldsResourceLockAndNeverReusesAttemptScratch(t *testing.T) {
	origin, head := repository(t)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent")})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 41}, Origin: origin, Branch: "main", Head: head}
	first, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Prepare(context.Background(), request); !errors.Is(err, workspace.ErrLocked) {
		t.Fatalf("same resource: %v", err)
	}
	secondRequest := request
	secondRequest.Resource.Number = 42
	other, err := manager.Prepare(context.Background(), secondRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	write(t, filepath.Join(first.Path(), "tracked.txt"), "abandoned edit\n")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(origin, "tracked.txt"), "next\n")
	git(t, origin, "commit", "-am", "next")
	request.Head = git(t, origin, "rev-parse", "HEAD")
	if _, err := manager.Prepare(context.Background(), request); !errors.Is(err, workspace.ErrUnfinishedScratch) {
		t.Fatalf("reused abandoned scratch: %v", err)
	}
	if err := manager.Discard(context.Background(), request.Resource); err != nil {
		t.Fatal(err)
	}
	fresh, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	data, _ := os.ReadFile(filepath.Join(fresh.Path(), "tracked.txt"))
	if git(t, fresh.Path(), "rev-parse", "HEAD") != request.Head || string(data) != "next\n" {
		t.Fatalf("fresh attempt kept abandoned work: %q", data)
	}
}

func TestBaselineRejectsSourceChangesAndReleasedLeases(t *testing.T) {
	for _, change := range []string{"tracked", "untracked", "committed", "released"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			origin, head := repository(t)
			manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent")})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := manager.Prepare(ctx, workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 165}, Origin: origin, Branch: "main", Head: head})
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			if err := lease.CheckBaseline(ctx); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "tracked", "committed":
				write(t, filepath.Join(lease.Path(), "tracked.txt"), "changed\n")
				if change == "committed" {
					git(t, lease.Path(), "commit", "-am", "unverified change")
				}
			case "untracked":
				write(t, filepath.Join(lease.Path(), "new.txt"), "new source\n")
			case "released":
				if err := lease.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if !errors.Is(lease.CheckBaseline(ctx), workspace.ErrPreserved) {
				t.Fatalf("accepted %s workspace", change)
			}
		})
	}
}

func TestInterruptedWorkspaceCannotRedirectGitToUserCheckout(t *testing.T) {
	origin, head := repository(t)
	root := filepath.Join(testenv.Checkout(t), ".dirigent")
	manager, err := workspace.New(workspace.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: origin, Branch: "issue-41", Head: head}
	lease, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	path := lease.Path()
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	// A replaced worktree is never treated as a managed checkout or followed.
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(origin, path); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Prepare(context.Background(), request); !errors.Is(err, workspace.ErrUnfinishedScratch) {
		t.Fatalf("accepted redirected workspace: %v", err)
	}
	if err := manager.Discard(context.Background(), request.Resource); err != nil {
		t.Fatal(err)
	}
	if got := git(t, origin, "branch", "--show-current"); got != "main" {
		t.Fatal("changed user's branch")
	}
	if data, err := os.ReadFile(filepath.Join(origin, "tracked.txt")); err != nil || string(data) != "original\n" {
		t.Fatal("cleanup followed the redirected workspace into the user's checkout")
	}
	fresh, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
}

func TestResourceLockSurvivesProcessesAndReleasesAfterCrash(t *testing.T) {
	if os.Getenv("DIRIGENT_WORKSPACE_TEST_CHILD") == "1" {
		manager, err := workspace.New(workspace.Options{Root: os.Getenv("DIRIGENT_WORKSPACE_TEST_ROOT")})
		if err != nil {
			t.Fatal(err)
		}
		_, err = manager.Prepare(context.Background(), workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: os.Getenv("DIRIGENT_WORKSPACE_TEST_ORIGIN"), Branch: "issue-41", Head: os.Getenv("DIRIGENT_WORKSPACE_TEST_HEAD")})
		if os.Getenv("DIRIGENT_WORKSPACE_TEST_EXPECT_LOCK") == "1" {
			if !errors.Is(err, workspace.ErrLocked) {
				t.Fatalf("process bypassed lock: %v", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		os.Exit(0) // Simulate process exit without releasing the lease or saving state.
	}
	origin, head := repository(t)
	root := filepath.Join(testenv.Checkout(t), ".dirigent")
	manager, err := workspace.New(workspace.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: origin, Branch: "issue-41", Head: head}
	lease, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	child := func(expectLock string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestResourceLockSurvivesProcessesAndReleasesAfterCrash$")
		cmd.Env = append(os.Environ(), "DIRIGENT_WORKSPACE_TEST_CHILD=1", "DIRIGENT_WORKSPACE_TEST_ROOT="+root, "DIRIGENT_WORKSPACE_TEST_ORIGIN="+origin, "DIRIGENT_WORKSPACE_TEST_HEAD="+head, "DIRIGENT_WORKSPACE_TEST_EXPECT_LOCK="+expectLock)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child: %s %v", out, err)
		}
	}
	child("1")
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := manager.Discard(context.Background(), request.Resource); err != nil {
		t.Fatal(err)
	}
	child("0")
	// The crashed child left scratch but no kernel lock; startup discards it.
	if _, err := manager.Prepare(context.Background(), request); !errors.Is(err, workspace.ErrUnfinishedScratch) {
		t.Fatalf("stale scratch: %v", err)
	}
	if err := manager.DiscardAttempts(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatalf("stale kernel lock: %v", err)
	}
	defer recovered.Close()
}

func TestInvalidBaselinesAndOriginsDoNotCreateWorkspaces(t *testing.T) {
	origin, head := repository(t)
	for _, invalid := range []string{"main", head[:12], strings.Repeat("a", 40)} {
		root := filepath.Join(testenv.Checkout(t), ".dirigent")
		manager, err := workspace.New(workspace.Options{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Prepare(context.Background(), workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: origin, Branch: "issue-41", Head: invalid}); err == nil {
			t.Fatalf("accepted baseline %q", invalid)
		}
		if left := records(t, root); len(left) != 0 {
			t.Fatalf("left workspace: %v", left)
		}
	}
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Prepare(context.Background(), workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: "https://user:private-token@example.com/repo.git", Branch: "issue-41", Head: head}); err == nil || strings.Contains(err.Error(), "private-token") {
		t.Fatalf("unsafe origin handling: %v", err)
	}
}

func TestFetchCannotSpendWorkspaceDiskReserve(t *testing.T) {
	origin, head := repository(t)
	probes := 0
	root := filepath.Join(testenv.Checkout(t), ".dirigent")
	manager, err := workspace.New(workspace.Options{Root: root, FreeBytes: func(string) (uint64, error) {
		probes++
		if probes == 1 {
			return 2 << 30, nil
		}
		return 0, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.Prepare(context.Background(), workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: origin, Branch: "issue-41", Head: head})
	if !errors.Is(err, workspace.ErrDiskPressure) {
		t.Fatalf("created after fetch exhausted reserve: %v", err)
	}
	if left := records(t, root); len(left) != 0 {
		t.Fatalf("created under pressure: %v", left)
	}
}

func TestSetupFreeWorkspaceStateIsIgnoredWithoutReplacingUserRules(t *testing.T) {
	origin, head := repository(t)
	checkout, _ := repository(t)
	root := filepath.Join(checkout, ".dirigent")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, ".gitignore"), "custom-cache/\n!workspaces/\n")
	manager, err := workspace.New(workspace.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := manager.Prepare(context.Background(), workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: origin, Branch: "issue-41", Head: head})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	ignored := git(t, checkout, "check-ignore", ".dirigent/workspaces/records/issue-41.json", ".dirigent/workspaces/trees/issue-41/tracked.txt")
	if !strings.Contains(ignored, "records/issue-41.json") || !strings.Contains(ignored, "trees/issue-41/tracked.txt") {
		t.Fatalf("unprotected state: %s", ignored)
	}
	data, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil || !strings.HasPrefix(string(data), "custom-cache/\n!workspaces/\n") {
		t.Fatalf("overwrote rules: %s %v", data, err)
	}
	if _, err := workspace.New(workspace.Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(filepath.Join(root, ".gitignore"))
	if string(again) != string(data) {
		t.Fatal("rerun duplicated ignore rules")
	}
}

func TestCancelledFetchStopsBeforeReleasingResource(t *testing.T) {
	origin, head := repository(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// Fetches run with the developer's login-shell environment, so the shim
	// reads its switch from a file rather than the engine's environment.
	shim := testenv.TempDir(t)
	slow := filepath.Join(shim, "slow")
	write(t, slow, "")
	started := filepath.Join(shim, "started")
	write(t, filepath.Join(shim, "git"), "#!/bin/sh\ncase \" $* \" in *\" fetch \"*) if [ -f '"+slow+"' ]; then touch '"+started+"'; sleep 30 & wait; fi;; esac\nexec '"+realGit+"' \"$@\"\n")
	if err := os.Chmod(filepath.Join(shim, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent")})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 41}, Origin: origin, Branch: "issue-41", Head: head}
	// Cancel only once the slow fetch runs, after the environment probe.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelled time.Time
	go func() {
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				break
			}
		}
		cancelled = time.Now()
		cancel()
	}()
	if _, err := manager.Prepare(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled fetch: %v", err)
	}
	if _, err := os.Stat(started); err != nil {
		t.Fatal("the slow fetch never started")
	}
	if time.Since(cancelled) > 2*time.Second {
		t.Fatal("cancellation did not stop fetch process tree promptly")
	}
	if err := os.Remove(slow); err != nil {
		t.Fatal(err)
	}
	lease, err := manager.Prepare(context.Background(), request)
	if err != nil {
		t.Fatalf("failed to recover cancelled fetch: %v", err)
	}
	defer lease.Close()
}
