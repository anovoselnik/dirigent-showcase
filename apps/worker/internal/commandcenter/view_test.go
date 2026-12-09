package commandcenter_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/commandcenter"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/rivo/uniseg"
)

func TestResponsiveViewsReserveOutputAndKeepEveryLineInsideTerminal(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{Repository: "acme/widget", State: "running", Health: localengine.Health{Coordinator: "connected"}})
	for i := 1; i <= 8; i++ {
		m.Apply(localengine.Event{Cursor: uint64(i), Kind: localengine.Task, TaskID: fmt.Sprint(i), State: "running", Details: &localengine.TaskDetails{Resource: fmt.Sprintf("PR #%d", i), Outcome: "observed", Handoff: "Check CI next"}})
	}
	m.Apply(localengine.Event{Cursor: 9, Kind: localengine.Agent, TaskID: "8", State: "running", Message: "latest provider output"})
	for _, size := range [][2]int{{80, 24}, {120, 35}, {160, 48}, {60, 20}, {40, 12}, {100, 12}, {1, 1}, {20, 5}} {
		for _, panel := range []string{"", "health", "detail", "help"} {
			if panel != "" {
				m.TogglePanel(panel)
			}
			view := m.View(size[0], size[1], time.Now())
			lines := strings.Split(view, "\n")
			if len(lines) > size[1] {
				t.Fatalf("%v %s overflows height", size, panel)
			}
			for _, line := range lines {
				if uniseg.StringWidth(line) > size[0] {
					t.Fatalf("%v %s overflows width: %q", size, panel, line)
				}
			}
			if size[0] >= 60 && size[1] >= 20 && panel == "" {
				for _, want := range []string{"LIVE OUTPUT", "latest provider output", "q detach", "Handoff: Check CI next"} {
					if !strings.Contains(view, want) {
						t.Errorf("%v missing %q:\n%s", size, want, view)
					}
				}
			}
			if panel != "" {
				m.TogglePanel(panel)
			}
		}
	}
}

func TestScrollbackStaysStillWhileConcurrentOutputArrives(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{})
	for i := 1; i <= 40; i++ {
		m.Apply(localengine.Event{Cursor: uint64(i), Kind: localengine.Agent, TaskID: "a", Message: fmt.Sprintf("line-%02d", i)})
	}
	now := time.Now()
	m.Scroll(8)
	before := m.View(80, 24, now)
	if !strings.Contains(before, "HELD") || strings.Contains(before, "line-40") {
		t.Fatal(before)
	}
	m.Apply(localengine.Event{Cursor: 41, Kind: localengine.Agent, TaskID: "b", Message: "other task"})
	m.Apply(localengine.Event{Cursor: 42, Kind: localengine.Agent, TaskID: "a", Message: "new output"})
	after := m.View(80, 24, now)
	output := func(s string) string {
		tail := s[strings.Index(s, "─ LIVE OUTPUT"):]
		return tail[strings.Index(tail, "\n"):]
	}
	if output(before) != output(after) || m.Selected != "a" {
		t.Fatalf("held output moved:\n%s\n%s", before, after)
	}
	if !strings.Contains(after, "1 new") {
		t.Fatal("held output did not report incoming events")
	}
	m.LiveOutput()
	if view := m.View(80, 24, now); !strings.Contains(view, "new output") || strings.Contains(view, "HELD") {
		t.Fatal(view)
	}
	m.Scroll(100000)
	if view := m.View(80, 24, now); !strings.Contains(view, "line-01") {
		t.Fatal("cannot reach oldest retained output:\n" + view)
	}
	m.CycleSource()
	if view := m.View(80, 24, now); strings.Contains(view, "HELD") {
		t.Fatal("source filter kept unrelated frozen output")
	}
}

func TestLongOutputAndDiagnosticsAreReadableWithoutTerminalEscapes(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{Repository: "acme/\x1b[2Jwidget", Tasks: map[string]localengine.TaskState{"a": {State: "running", Workspace: strings.Repeat("long-path/", 30) + "END-OF-PATH", TaskDetails: localengine.TaskDetails{Resource: "PR #42"}}}})
	m.Apply(localengine.Event{Cursor: 1, Kind: localengine.Agent, TaskID: "a", Source: localengine.AgentStderr, Message: strings.Repeat("界", 90) + "MESSAGE-END\x1b[2J\u202e"})
	view := m.View(80, 24, time.Now())
	if !strings.Contains(view, "MESSAGE-END") || strings.Contains(view, "\x1b") || strings.Contains(view, "\u202e") {
		t.Fatal(view)
	}
	styled := m.TerminalView(80, 24, time.Now(), true)
	stripped := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(styled, "")
	if strings.Contains(stripped, "\x1b") || stripped != view {
		t.Fatalf("unsafe styling or changed layout:\n%q", styled)
	}
	m.TogglePanel("detail")
	m.Scroll(-1000)
	if view := m.View(60, 20, time.Now()); !strings.Contains(view, "END-OF-PATH") {
		t.Fatal("full workspace is not reachable:\n" + view)
	}
}

func TestWorkerEventsStayVisibleWithTaskSelectionAndHonorSourceFilter(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{})
	m.Select("a")
	m.Apply(localengine.Event{Cursor: 1, Kind: localengine.Worker, Message: "Lease reporting delayed"})
	m.Apply(localengine.Event{Cursor: 2, Kind: localengine.Agent, TaskID: "b", Message: "another task"})
	if logs := m.Logs(); len(logs) != 1 || logs[0].TaskID != "" {
		t.Fatalf("selected output: %+v", logs)
	}
	m.Source = localengine.AgentStdout
	if len(m.Logs()) != 0 {
		t.Fatal("worker event bypassed source filter")
	}
}

func TestConfirmationRemainsVisibleForLongResourceAtCompactSizes(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{Tasks: map[string]localengine.TaskState{"a": {State: "running", TaskDetails: localengine.TaskDetails{Resource: strings.Repeat("very long resource ", 100)}}}})
	m.ControlKey('c')
	for _, height := range []int{12, 24} {
		view := m.View(60, height, time.Now())
		if !strings.Contains(view, "Abandon") || !strings.Contains(view, "y confirm") || !strings.Contains(view, "n / Escape dismiss") || len(strings.Split(view, "\n")) > height {
			t.Fatal(view)
		}
	}
}

func TestHealthViewExposesMonitoringAndDependencies(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{Health: localengine.Health{Version: "0.2.0", Providers: "claude /opt/claude (2.1.0)", Observation: localengine.ObservationHealth{Monitoring: "healthy", Dependencies: "review skill missing"}}})
	m.TogglePanel("health")
	view := m.View(100, 35, time.Now())
	for _, want := range []string{"0.2.0", "Providers: claude /opt/claude (2.1.0)", "healthy", "review skill missing", "Last webhook", "Local: connected"} {
		if !strings.Contains(view, want) {
			t.Fatal(view)
		}
	}
}

func TestLongRepositoryKeepsConnectionAndUptimeVisible(t *testing.T) {
	now := time.Now()
	m := commandcenter.New(localengine.Snapshot{Repository: strings.Repeat("long-repository/", 20), StartedAt: now.Add(-time.Minute)})
	for _, connected := range []bool{true, false} {
		m.Connection(connected, "socket unavailable")
		first := strings.Split(m.View(80, 24, now), "\n")[0]
		want := "local connected"
		if !connected {
			want = "reconnecting"
		}
		if !strings.Contains(first, want) || !strings.Contains(first, "up 1m0s") || !strings.Contains(first, "DIRIGENT") {
			t.Fatal(first)
		}
	}
}

func TestSelectedOutputIdentifiesResourceAlongsideWorkerEvents(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{})
	m.Apply(localengine.Event{Cursor: 1, Kind: localengine.Task, TaskID: "a", State: "running", Details: &localengine.TaskDetails{Resource: "PR #42"}})
	m.Apply(localengine.Event{Cursor: 2, Kind: localengine.Worker, Message: "Global reporting delayed"})
	m.Apply(localengine.Event{Cursor: 3, Kind: localengine.Task, TaskID: "a", Message: "Task reporting delayed"})
	view := m.View(100, 30, time.Now())
	output := view[strings.Index(view, "─ LIVE OUTPUT"):]
	if !strings.Contains(output, "worker PR #42 ·") || !strings.Contains(output, "worker Global reporting delayed") {
		t.Fatal(output)
	}
}

func TestHealthViewExplainsDisabledAuthority(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{Health: localengine.Health{DevelopmentMode: "observation_only", ExecutionBlocker: "none"}})
	m.TogglePanel("health")
	view := m.View(140, 60, time.Now())
	for _, want := range []string{"publication and maintenance disabled", "project settings", "Final PR merge requires a human"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q: %s", want, view)
		}
	}
}
