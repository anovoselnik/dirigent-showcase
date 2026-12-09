package commandcenter_test

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/commandcenter"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

func recording(t *testing.T) []localengine.Event {
	t.Helper()
	f, err := os.Open("testdata/concurrent.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var events []localengine.Event
	s := bufio.NewScanner(f)
	for s.Scan() {
		var e localengine.Event
		if err := json.Unmarshal(s.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func TestRecordedConcurrentTasksKeepManualSelectionUntilFollow(t *testing.T) {
	events := recording(t)
	m := commandcenter.New(localengine.Snapshot{Repository: "acme/widget"})
	for _, e := range events[:3] {
		m.Apply(e)
	}
	if m.Selected != "pr-40" || len(m.Work()) != 2 {
		t.Fatalf("concurrent work: %+v", m)
	}
	m.Select("pr-39")
	for _, e := range events[3:5] {
		m.Apply(e)
	}
	if m.Selected != "pr-39" || m.Follow {
		t.Fatal("live output stole manual selection")
	}
	view := m.View(120, 35, time.Date(2026, 9, 7, 9, 0, 10, 0, time.UTC))
	for _, want := range []string{"acme/widget", "PR #39", "PR #40", "abc123", "webhook", "codex", "repo:review", "workspaces/pr-39", "task slot busy", "9s"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	m.EnableFollow()
	if m.Selected != "pr-40" || !m.Follow {
		t.Fatal("follow did not select latest active task")
	}
}

func TestRecordedHealthFiltersAndReconnectPreserveSelectedDetail(t *testing.T) {
	events := recording(t)
	m := commandcenter.New(localengine.Snapshot{Repository: "acme/widget"})
	for _, e := range events[:5] {
		m.Apply(e)
	}
	m.Select("pr-39")
	m.Source = localengine.AgentStderr
	if len(m.Logs()) != 0 {
		t.Fatal("another task leaked into selected logs")
	}
	m.AllTasks = true
	if logs := m.Logs(); len(logs) != 1 || logs[0].TaskID != "pr-40" {
		t.Fatalf("source filter: %+v", logs)
	}
	m.Apply(events[5])
	if view := m.View(120, 40, time.Now()); !strings.Contains(view, "degraded") || !strings.Contains(view, "task slot") {
		t.Fatal(view)
	}
	for _, e := range events[6:] {
		m.Apply(e)
	}
	m.Connection(false, "detached")
	saved := m.Snapshot.Clone()
	m.Replace(saved)
	m.Connection(true, "")
	if m.Selected != "pr-39" || m.Follow || !m.Snapshot.Paused {
		t.Fatal("reconnect lost local selection or pause state")
	}
	view := m.View(120, 45, time.Now())
	for _, want := range []string{"update_required", "waiting_for_checks", "Reconcile after CI completes", "7s", "queued", "active", "waiting", "blocked", "failed", "recent"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q:\n%s", want, view)
		}
	}
}

func TestSnapshotAttachReplaysLocalOutputWithoutRewindingState(t *testing.T) {
	events := recording(t)
	snapshot := localengine.Snapshot{Repository: "acme/widget"}
	for _, e := range events {
		snapshot.Apply(e)
	}
	m := commandcenter.New(snapshot)
	m.Select("pr-39")
	for _, e := range events {
		m.Apply(e)
	}
	if m.Snapshot.State != "update_required" || m.Snapshot.Tasks["pr-39"].State != "waiting" {
		t.Fatal("history rewound current state")
	}
	if logs := m.Logs(); len(logs) != 2 || logs[0].Message != "Reviewing current head" || logs[1].Message != "Rails unavailable" {
		t.Fatalf("attach lost local output: %+v", logs)
	}
	for _, e := range events {
		m.Apply(e)
	}
	if len(m.Logs()) != 2 {
		t.Fatal("replayed output duplicated")
	}
}

func TestBusyStandardTerminalKeepsDetailsAndLiveOutputVisible(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{Repository: "acme/widget", Detail: "Rails coordinator connected"})
	for i, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		m.Apply(localengine.Event{Cursor: uint64(i + 1), Kind: localengine.Task, TaskID: id, State: "running", Details: &localengine.TaskDetails{Outcome: "observed", Handoff: "Check CI next"}})
	}
	m.Apply(localengine.Event{Cursor: 9, Kind: localengine.Agent, TaskID: "h", State: "running", Message: "latest provider output"})
	view := m.View(80, 24, time.Now())
	for _, want := range []string{"DETAIL", "Outcome: observed", "Handoff: Check CI next", "LIVE OUTPUT", "latest provider output", "q detach"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q at 80x24:\n%s", want, view)
		}
	}
}

func TestConnectingCoordinatorDoesNotAdvertiseFreeTaskSlot(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{State: "idle", Health: localengine.Health{Coordinator: "connecting"}})
	view := m.View(120, 35, time.Now())
	if !strings.Contains(view, "task slot unavailable") || !strings.Contains(view, "Work outcomes (stale): not yet reported") || strings.Contains(view, "Work outcomes (stale): 0 failed") {
		t.Fatal(view)
	}
}

func TestOfflineCoordinatorMarksRetainedWorkOutcomesStale(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{State: "degraded", Detail: "Rails unavailable", Health: localengine.Health{Coordinator: "disconnected", Observation: localengine.ObservationHealth{Reported: true, Failed: 2, NeedsAttention: 1, DependencyBlocked: 1}}})
	m.TogglePanel("health")
	view := m.View(120, 35, time.Now())
	for _, want := range []string{"Rails: disconnected", "Work outcomes (stale): 2 failed · 1 need attention · 1 dependency blocked"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q:\n%s", want, view)
		}
	}
}

func TestTerminalWidthAndControlCharactersCannotDisplacePanes(t *testing.T) {
	for _, glyph := range []string{"界", "🚀", "☀️", "👩‍💻"} {
		repo := strings.Repeat(glyph, 3)
		m := commandcenter.New(localengine.Snapshot{Repository: repo})
		first := strings.Split(m.View(13, 24, time.Now()), "\n")[0]
		want := "DIRIGENT  " + glyph + "…"
		if first != want {
			t.Errorf("wide terminal line: got %q want %q", first, want)
		}
	}
	m := commandcenter.New(localengine.Snapshot{Repository: "a\u0301bc\x1b[2J"})
	first := strings.Split(m.View(13, 24, time.Now()), "\n")[0]
	if first != "DIRIGENT  a\u0301b…" {
		t.Errorf("combining/control output: %q", first)
	}
}
