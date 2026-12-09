package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

func TestResumedProgressBecomesTheFallbackBaseline(t *testing.T) {
	ctx := context.Background()
	origin, head := repository(t)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(testenv.Checkout(t), ".dirigent")})
	if err != nil {
		t.Fatal(err)
	}
	request := workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 244}, Origin: origin, Branch: "dirigent/issue-244", Head: head}
	lease, err := manager.Prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if patch, files, err := lease.Changes(ctx); err != nil || patch != nil || files != nil {
		t.Fatalf("clean workspace changes: %q %v %v", patch, files, err)
	}
	write(t, filepath.Join(lease.Path(), "tracked.txt"), "partial\n")
	write(t, filepath.Join(lease.Path(), "new.bin"), "\x00\x01binary")
	patch, files, err := lease.Changes(ctx)
	if err != nil || !slices.Equal(files, []string{"new.bin", "tracked.txt"}) {
		t.Fatalf("changes=%v err=%v", files, err)
	}
	lease.Close()
	if err := manager.DiscardIssue(ctx, 244); err != nil {
		t.Fatal(err)
	}

	lease, err = manager.Prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := lease.Resume(ctx, patch); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(lease.Path(), "new.bin")); string(data) != "\x00\x01binary" {
		t.Fatalf("binary change not resumed: %q", data)
	}
	if err := lease.CheckBaseline(ctx); err != nil {
		t.Fatalf("resumed progress rejected as baseline: %v", err)
	}
	write(t, filepath.Join(lease.Path(), "tracked.txt"), "further work\n")
	if !errors.Is(lease.CheckBaseline(ctx), workspace.ErrPreserved) {
		t.Fatal("work beyond resumed progress accepted as baseline")
	}
	if err := lease.Resume(ctx, patch); err == nil {
		t.Fatal("resume applied over a changed workspace")
	}
}
