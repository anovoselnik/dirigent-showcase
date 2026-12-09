package scheduler

import (
	"fmt"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

func TestUnchangedHealthDoesNotCopyRetainedTasks(t *testing.T) {
	engine, err := localengine.Open(localengine.Options{Root: testenv.TempDir(t), Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	for i := range 256 {
		if err := engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: fmt.Sprintf("task-%d", i), State: "completed"}); err != nil {
			t.Fatal(err)
		}
	}
	s := &Scheduler{options: Options{Engine: engine}}
	s.health(nil)
	cursor := engine.Snapshot().Cursor
	// The idle poll may allocate its health report, but must not clone the task
	// map on every check. Exercise the actual health call with full retention.
	if allocations := testing.AllocsPerRun(20, func() { s.health(nil) }); allocations > 1 {
		t.Fatalf("unchanged health allocated %.0f objects per poll with retained tasks", allocations)
	}
	if engine.Snapshot().Cursor != cursor {
		t.Fatal("unchanged health appended activity")
	}
}

// Worker health shows the provider installations turns currently resolve to,
// and follows an upgrade without a restart.
func TestHealthShowsCurrentProviderInstallations(t *testing.T) {
	engine, err := localengine.Open(localengine.Options{Root: testenv.TempDir(t), Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	installed := "claude /usr/local/bin/claude (2.1.0 (Claude Code))"
	s := &Scheduler{options: Options{Engine: engine, Providers: func() string { return installed }}}
	s.health(nil)
	if got := engine.Snapshot().Health.Providers; got != installed {
		t.Fatalf("health providers = %q", got)
	}
	installed = "claude /usr/local/bin/claude (2.2.0 (Claude Code))"
	s.health(nil)
	if got := engine.Snapshot().Health.Providers; got != installed {
		t.Fatalf("upgraded provider not shown: %q", got)
	}
}
