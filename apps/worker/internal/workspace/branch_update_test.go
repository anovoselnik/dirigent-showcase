package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

func TestBranchUpdateGitSequencing(t *testing.T) {
	for _, strategy := range []string{"merge", "rebase"} {
		for _, scenario := range []string{"clean", "conflict", "multi-step", "restart-conflict", "budget", "manual-conflict", "ambiguous", "unsupported-history", "current", "restart-unpublished"} {
			t.Run(strategy+"/"+scenario, func(t *testing.T) {
				ctx := context.Background()
				origin, start := repository(t)
				git(t, origin, "checkout", "-b", "feature")
				conflict := scenario != "clean" && scenario != "current" && scenario != "unsupported-history"
				if conflict {
					write(t, filepath.Join(origin, "tracked.txt"), "PR first\n")
				} else {
					write(t, filepath.Join(origin, "feature.txt"), "feature\n")
				}
				git(t, origin, "add", ".")
				git(t, origin, "commit", "-m", "PR first")
				if scenario == "multi-step" || scenario == "budget" {
					write(t, filepath.Join(origin, "tracked.txt"), "PR second\n")
					git(t, origin, "commit", "-am", "PR second")
				}
				if scenario == "unsupported-history" {
					git(t, origin, "checkout", "-b", "side", start)
					write(t, filepath.Join(origin, "side.txt"), "side\n")
					git(t, origin, "add", ".")
					git(t, origin, "commit", "-m", "side")
					git(t, origin, "checkout", "feature")
					git(t, origin, "merge", "--no-ff", "side", "-m", "merge side")
				}
				head := git(t, origin, "rev-parse", "HEAD")
				git(t, origin, "checkout", "main")
				if scenario != "current" {
					if conflict {
						write(t, filepath.Join(origin, "tracked.txt"), "target\n")
					} else {
						write(t, filepath.Join(origin, "target.txt"), "target\n")
					}
					git(t, origin, "add", ".")
					git(t, origin, "commit", "-m", "advance target")
				}
				base := git(t, origin, "rev-parse", "HEAD")
				manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent"), MinimumFreeBytes: 1})
				if err != nil {
					t.Fatal(err)
				}
				request := workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 131}, Origin: origin, Branch: "feature", Head: head}
				plan := workspace.UpdatePlan{ExpectedHead: head, BaseSHA: base, BaseRef: "main", Strategy: strategy, Policy: "fixture"}
				lease, err := manager.PrepareUpdate(ctx, request, plan)
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				resolver := func(_ context.Context, conflicts []workspace.Conflict) error {
					calls++
					if len(conflicts) != 1 || conflicts[0].Path != "tracked.txt" || conflicts[0].Base == "" || conflicts[0].Ours == "" || conflicts[0].Theirs == "" {
						t.Fatalf("missing stages: %+v", conflicts)
					}
					if scenario == "restart-conflict" && calls == 1 {
						return errors.New("process interrupted")
					}
					if scenario == "ambiguous" {
						return errors.New("ambiguous intent")
					}
					write(t, filepath.Join(lease.Path(), "tracked.txt"), "target and PR "+strings.Repeat("step", calls)+"\n")
					return nil
				}
				budget := 4
				if scenario == "budget" {
					budget = 1
				}
				var resolve workspace.ConflictResolver = resolver
				if scenario == "manual-conflict" {
					resolve = nil
				}
				updated, err := lease.Update(ctx, budget, resolve, nil)
				if scenario == "restart-conflict" {
					if err == nil {
						t.Fatal("interruption ignored")
					}
					lease.Close()
					if err := manager.Discard(ctx, request.Resource); err != nil {
						t.Fatal(err)
					}
					lease, err = manager.PrepareUpdate(ctx, request, plan)
					if err != nil {
						t.Fatal(err)
					}
					updated, err = lease.Update(ctx, budget, resolve, nil)
				}
				defer lease.Close()
				blocked := scenario == "manual-conflict" || scenario == "ambiguous" || scenario == "unsupported-history" && strategy == "rebase" || scenario == "budget" && strategy == "rebase"
				if blocked {
					if err == nil {
						t.Fatal("unsafe update succeeded")
					}
					if scenario == "budget" && calls != 1 {
						t.Fatalf("attempt budget reset: %d", calls)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if updated == head && scenario != "current" {
					t.Fatal("did not update")
				}
				git(t, lease.Path(), "merge-base", "--is-ancestor", base, updated)
				if strategy == "merge" {
					git(t, lease.Path(), "merge-base", "--is-ancestor", head, updated)
				}
				if strategy == "rebase" && scenario == "multi-step" && calls != 2 {
					t.Fatalf("did not resolve successive commits: %d", calls)
				}
				if scenario == "clean" && calls != 0 {
					t.Fatal("clean update invoked agent")
				}
				if scenario == "restart-unpublished" {
					lease.Close()
					if err := manager.Discard(ctx, request.Resource); err != nil {
						t.Fatal(err)
					}
					lease, err = manager.PrepareUpdate(ctx, request, plan)
					if err != nil {
						t.Fatal(err)
					}
					before := calls
					again, err := lease.Update(ctx, budget, resolver, nil)
					if err != nil || again == "" || calls != before+1 {
						t.Fatalf("recovery %s %v", again, err)
					}
				}
				if git(t, origin, "rev-parse", "feature") != head {
					t.Fatal("local updater published unexpectedly")
				}
				if _, err := os.Stat(lease.Path()); err != nil {
					t.Fatal("workspace lost")
				}
			})
		}
	}
}

func TestRebaseEmptyStopNeverDropsCommitOnRestart(t *testing.T) {
	ctx := context.Background()
	origin, _ := repository(t)
	git(t, origin, "checkout", "-b", "feature")
	write(t, filepath.Join(origin, "tracked.txt"), "same change\n")
	git(t, origin, "commit", "-am", "feature intent")
	head := git(t, origin, "rev-parse", "HEAD")
	git(t, origin, "checkout", "main")
	write(t, filepath.Join(origin, "tracked.txt"), "same change\n")
	git(t, origin, "commit", "-am", "independent target change")
	base := git(t, origin, "rev-parse", "HEAD")
	root := filepath.Join(testenv.Checkout(t), ".dirigent")
	manager, err := workspace.New(workspace.Options{Root: root, MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 131}, Origin: origin, Branch: "feature", Head: head}
	plan := workspace.UpdatePlan{ExpectedHead: head, BaseSHA: base, BaseRef: "main", Strategy: "rebase", Policy: "fixture"}
	lease, err := manager.PrepareUpdate(ctx, request, plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Update(ctx, 2, nil, nil); err == nil {
		t.Fatal("emptied commit silently dropped")
	}
	lease.Close()
	for i := 0; i < 2; i++ {
		if err := manager.Discard(ctx, request.Resource); err != nil {
			t.Fatal(err)
		}
		lease, err = manager.PrepareUpdate(ctx, request, plan)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lease.Update(ctx, 2, nil, nil); err == nil {
			t.Fatal("restart dropped empty commit")
		}
		lease.Close()
	}
}

func TestCompletedNoopAllowsPublishedHumanAdvance(t *testing.T) {
	ctx := context.Background()
	origin, base := repository(t)
	git(t, origin, "branch", "feature")
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "pull_request", Number: 131}, Origin: origin, Branch: "feature", Head: base}
	plan := workspace.UpdatePlan{ExpectedHead: base, BaseSHA: base, BaseRef: "main", Strategy: "merge", Policy: "fixture"}
	lease, err := manager.PrepareUpdate(ctx, request, plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Update(ctx, 1, nil, nil); err != nil {
		t.Fatal(err)
	}
	lease.Close()
	if err := manager.Discard(ctx, request.Resource); err != nil {
		t.Fatal(err)
	}
	git(t, origin, "checkout", "feature")
	write(t, filepath.Join(origin, "human.txt"), "human\n")
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-m", "human advance")
	request.Head = git(t, origin, "rev-parse", "HEAD")
	plan.ExpectedHead = request.Head
	lease, err = manager.PrepareUpdate(ctx, request, plan)
	if err != nil {
		t.Fatal("completed no-op blocked ordinary care", err)
	}
	defer lease.Close()
	if head, err := lease.Update(ctx, 1, nil, nil); err != nil || head != request.Head {
		t.Fatalf("follow-up %s %v", head, err)
	}
}
