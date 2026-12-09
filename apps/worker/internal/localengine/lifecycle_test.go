package localengine

import (
	"strings"
	"testing"
)

func TestLifecycleUsesTypedActivityAndRecovers(t *testing.T) {
	var snapshot Snapshot
	snapshot.Apply(Event{Cursor: 1, Kind: Task, TaskID: "claim", State: "running", Stage: "fixing_ci", Details: &TaskDetails{ResourceKind: "pull_request"}})
	snapshot.Apply(Event{Cursor: 2, Kind: Agent, TaskID: "claim", State: "output", Source: AgentStdout, Message: "rebasing needs human secret raw output"})
	if got := snapshot.Tasks["claim"].LifecycleLabel(); got != "Fixing CI" {
		t.Fatal(got)
	}
	snapshot.Apply(Event{Cursor: 3, Kind: Task, TaskID: "claim", State: "running", Stage: "rebasing"})
	if got := snapshot.Tasks["claim"].LifecycleLabel(); got != "Rebasing" {
		t.Fatal(got)
	}
	snapshot.Apply(Event{Cursor: 4, Kind: Task, TaskID: "claim", State: "completed", Stage: "needs_input", Details: &TaskDetails{Handoff: "Answer the conflict guidance request"}})
	if got := snapshot.Tasks["claim"].LifecycleLabel(); got != "Needs your input" {
		t.Fatal(got)
	}
	snapshot.Apply(Event{Cursor: 5, Kind: Task, TaskID: "claim", State: "running", Stage: "reviewing"})
	if got := snapshot.Tasks["claim"]; got.Handoff != "" || got.LifecycleLabel() != "Reviewing" {
		t.Fatal(got)
	}
	snapshot.Apply(Event{Cursor: 6, Kind: Task, TaskID: "claim", State: "completed", Stage: "waiting_for_review"})
	snapshot.Apply(Event{Cursor: 5, Kind: Task, TaskID: "claim", State: "failed", Stage: "needs_input"})
	if got := snapshot.Tasks["claim"].LifecycleLabel(); got != "Waiting for review" {
		t.Fatal(got)
	}
	snapshot.Apply(Event{Cursor: 7, Kind: Task, TaskID: "claim", State: "suspended"})
	if got := snapshot.Tasks["claim"].LifecycleLabel(); got != "Recovering; status unconfirmed" {
		t.Fatal(got)
	}
}

func TestLifecycleWaitAndFailureSemantics(t *testing.T) {
	for _, test := range []struct{ state, stage, want string }{
		{"waiting", "", "Waiting"}, {"waiting", "execution", "Waiting"},
		{"waiting", "waiting_for_ci", "Waiting for CI"},
		{"failed", "verification_failed", "Verification failed"},
		{"failed", "final_revalidation", "Failed"}, {"failed", "publication", "Failed"},
		{"completed", "publication", "Completed"}, {"completed", "needs_input", "Needs your input"},
		{"waiting", "ready_for_merge", "Ready for human merge"}, {"running", "ready_for_merge", "Observing"},
		{"blocked", "abandoned", "Abandoned by operator"}, {"blocked", "failed", "Failed"},
	} {
		task := TaskState{State: test.state, StageName: test.stage}
		if got := task.LifecycleLabel(); got != test.want {
			t.Errorf("%+v = %q", test, got)
		}
	}
	if got := DevelopmentLabel("observation_only"); !strings.Contains(got, "publication and maintenance disabled") || !strings.Contains(got, "project settings") {
		t.Fatal(got)
	}
}

func TestDurableTaskProjectionClearsSupersededWaitingDetails(t *testing.T) {
	snapshot := Snapshot{}
	snapshot.Apply(Event{Cursor: 1, Kind: Task, TaskID: "claim", State: "waiting", Details: &TaskDetails{AttemptOutcome: "deferred", Outcome: "Waiting for prerequisite", NextCheck: "2099-01-01T00:00:00Z", FailureCode: "provider_retry"}})
	snapshot.Apply(Event{Cursor: 2, Kind: Task, TaskID: "claim", State: "blocked", Details: &TaskDetails{AttemptOutcome: "deferred"}})
	task := snapshot.Tasks["claim"]
	if task.State != "blocked" || task.AttemptOutcome != "deferred" || task.Outcome != "" || task.NextCheck != "" || task.FailureCode != "" {
		t.Fatalf("stale deferred projection: %+v", task)
	}
}

func TestLifecycleDistinguishesReviewAndRepairPasses(t *testing.T) {
	for _, test := range []struct{ stage, lifecycle, label string }{
		{"reviewing", "reviewing", "Reviewing"},
		{"repairing", "repairing", "Repairing"},
		{"responding_to_feedback", "repairing", "Repairing"},
	} {
		task := TaskState{State: "running", ResourceKind: "pull_request", StageName: test.stage}
		if task.LifecycleStage() != test.lifecycle || task.LifecycleLabel() != test.label {
			t.Fatalf("%s: %s %s", test.stage, task.LifecycleStage(), task.LifecycleLabel())
		}
	}
}
