package scheduler

import (
	"testing"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/google/uuid"
)

func TestProjectionChangedJournalsUnchangedRecordsOnce(t *testing.T) {
	s := &Scheduler{}
	record := projection{State: "completed", Stage: "completed", Details: localengine.TaskDetails{
		DurableTaskID: "task", AttemptID: "attempt", AttemptOutcome: "completed",
		PullRequestURL: "https://github.com/acme/repo/pull/7", RetryBudget: "2 / 3",
		Outcome: "Automatic care stopped: PR closed, merged, unwatched or excluded",
	}}

	if !s.projectionChanged("attempt", record) {
		t.Fatal("first projection must be journaled")
	}
	for i := 0; i < 3; i++ {
		if s.projectionChanged("attempt", record) {
			t.Fatalf("unchanged projection %d must not be journaled again", i)
		}
	}

	changed := record
	changed.Details.NextCheck = "2026-10-09T12:20:46Z"
	if !s.projectionChanged("attempt", changed) {
		t.Fatal("a changed next check must be journaled")
	}
	if s.projectionChanged("attempt", changed) {
		t.Fatal("the changed record must then be remembered")
	}
	if !s.projectionChanged("other", record) {
		t.Fatal("another attempt is projected independently")
	}
}

func TestReconcileBlockedRetiresEntriesTheCoordinatorMovedOn(t *testing.T) {
	engine, err := localengine.Open(localengine.Options{Root: testenv.TempDir(t), Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	completed, stillBlocked, removed := uuid.New(), uuid.New(), uuid.New()
	for id, durable := range map[string]uuid.UUID{"completed-attempt": completed, "blocked-attempt": stillBlocked, "removed-attempt": removed} {
		if err := engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: id, State: "blocked", Details: &localengine.TaskDetails{DurableTaskID: durable.String()}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: "local-attempt", State: "blocked"}); err != nil {
		t.Fatal(err)
	}
	s := &Scheduler{options: Options{Engine: engine}}
	control := &workerv1.TaskControl{Tasks: []workerv1.WorkerTaskState{
		{TaskId: completed, Status: workerv1.WorkerTaskStateStatusCompleted},
		{TaskId: stillBlocked, Status: workerv1.WorkerTaskStateStatusBlocked},
	}}
	s.reconcileBlocked(control)
	tasks := engine.Snapshot().Tasks
	for id, want := range map[string]string{"completed-attempt": "superseded", "removed-attempt": "superseded", "blocked-attempt": "blocked", "local-attempt": "blocked"} {
		if tasks[id].State != want {
			t.Fatalf("%s is %q, want %q", id, tasks[id].State, want)
		}
	}
	cursor := engine.Snapshot().Cursor
	s.reconcileBlocked(control)
	if engine.Snapshot().Cursor != cursor {
		t.Fatal("reconciled entries must not be journaled again")
	}
}
