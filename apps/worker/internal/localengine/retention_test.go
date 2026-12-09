package localengine_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

func TestTaskProjectionBoundsEveryStateAndPrioritizesActiveWork(t *testing.T) {
	for _, state := range []string{"queued", "waiting", "blocked", "running", "active", "cancellation_pending", "completed"} {
		t.Run(state, func(t *testing.T) {
			snapshot := localengine.Snapshot{}
			for i := 1; i <= 300; i++ {
				snapshot.Apply(localengine.Event{Cursor: uint64(i), Kind: localengine.Task, TaskID: fmt.Sprintf("task-%03d", i), State: state, Time: time.Unix(int64(i), 0)})
				if len(snapshot.Tasks) > 256 {
					t.Fatalf("%s projection grew to %d tasks", state, len(snapshot.Tasks))
				}
			}
			if _, ok := snapshot.Tasks["task-001"]; ok {
				t.Fatal("oldest task retained")
			}
			if _, ok := snapshot.Tasks["task-300"]; !ok {
				t.Fatal("newest task missing")
			}
		})
	}
	snapshot := localengine.Snapshot{}
	for i := 1; i <= 320; i++ {
		state := "waiting"
		if i <= 16 {
			state = "running"
		}
		if i > 316 {
			state = "completed"
		}
		snapshot.Apply(localengine.Event{Cursor: uint64(i), Kind: localengine.Task, TaskID: fmt.Sprintf("task-%03d", i), State: state, Time: time.Unix(int64(i), 0)})
	}
	for i := 1; i <= 16; i++ {
		if !snapshot.Tasks[fmt.Sprintf("task-%03d", i)].Active() {
			t.Fatal("active task evicted by pending work")
		}
	}
	if len(snapshot.Tasks) != 256 {
		t.Fatalf("retained %d tasks", len(snapshot.Tasks))
	}
	if _, ok := snapshot.Tasks["task-320"]; ok {
		t.Fatal("completed work displaced pending work")
	}
}

func TestOversizedCheckpointIsTrimmedDeterministically(t *testing.T) {
	checkpoint := localengine.Snapshot{Tasks: map[string]localengine.TaskState{}}
	for i := 1; i <= 300; i++ {
		checkpoint.Tasks[fmt.Sprintf("task-%03d", i)] = localengine.TaskState{State: "waiting"}
	}
	snapshot := localengine.Snapshot{}
	snapshot.Apply(localengine.Event{Cursor: 1, Kind: localengine.Queue, State: "queued", Queued: 300, Checkpoint: &checkpoint})
	if len(snapshot.Tasks) != 256 || snapshot.Queued != 300 {
		t.Fatalf("checkpoint: %d tasks, %d queued", len(snapshot.Tasks), snapshot.Queued)
	}
	if _, ok := snapshot.Tasks["task-044"]; ok {
		t.Fatal("tie-breaking retained oldest ID")
	}
	if _, ok := snapshot.Tasks["task-045"]; !ok {
		t.Fatal("tie-breaking evicted newer ID")
	}
}

func TestStaleBlockedTasksYieldToRecentCompletions(t *testing.T) {
	snapshot := localengine.Snapshot{}
	september := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	cursor := uint64(0)
	apply := func(id, state string, at time.Time) {
		cursor++
		snapshot.Apply(localengine.Event{Cursor: cursor, Kind: localengine.Task, TaskID: id, State: state, Time: at})
	}
	for i := 1; i <= 300; i++ {
		apply(fmt.Sprintf("blocked-%03d", i), "blocked", september.Add(time.Duration(i)*time.Minute))
	}
	today := september.Add(15 * 24 * time.Hour)
	apply("fresh-blocked", "blocked", today.Add(-localengine.StaleTaskAge/2))
	for i := 1; i <= 40; i++ {
		apply(fmt.Sprintf("completed-%02d", i), "completed", today.Add(time.Duration(i)*time.Second))
	}
	if len(snapshot.Tasks) != 256 {
		t.Fatalf("retained %d tasks", len(snapshot.Tasks))
	}
	for i := 1; i <= 40; i++ {
		if snapshot.Tasks[fmt.Sprintf("completed-%02d", i)].State != "completed" {
			t.Fatalf("completion %d trimmed behind stale blocked work", i)
		}
	}
	if snapshot.Tasks["fresh-blocked"].State != "blocked" {
		t.Fatal("blocked work inside the retention window was trimmed")
	}
	if _, ok := snapshot.Tasks["blocked-001"]; ok {
		t.Fatal("oldest stale blocked task retained ahead of completions")
	}
	if _, ok := snapshot.Tasks["blocked-300"]; !ok {
		t.Fatal("stale blocked tasks are trimmed oldest first")
	}
}
