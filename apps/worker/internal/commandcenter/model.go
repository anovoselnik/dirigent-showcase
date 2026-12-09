// Package commandcenter projects local activity and submits guarded controls. It owns no leases.
package commandcenter

import (
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"sort"
)

type Model struct {
	panel            string
	panelOffset      int
	logOffset        int
	outputPageSize   int
	frozenLogs       []localengine.Event
	outputHeld       bool
	heldCursor       uint64
	pendingControl   *localengine.Request
	controlBusy      bool
	ControlStatus    string
	Snapshot         localengine.Snapshot
	Selected         string
	Follow           bool
	Connected        bool
	ConnectionDetail string
	Source           localengine.Source
	AllTasks         bool
	logs             []localengine.Event
	outputCursor     uint64
	latest           string
}
type WorkItem struct {
	ID    string
	Group string
	localengine.TaskState
}

func New(snapshot localengine.Snapshot) *Model {
	m := &Model{Follow: true, Connected: true}
	m.Replace(snapshot)
	return m
}
func (m *Model) Replace(snapshot localengine.Snapshot) {
	if snapshot.Cursor < m.Snapshot.Cursor {
		m.logs = nil
		m.outputCursor = 0
		m.LiveOutput()
	}
	m.Snapshot = snapshot.Clone()
	m.latest = ""
	for _, item := range m.Work() {
		if m.latest == "" || item.UpdatedAt.After(m.Snapshot.Tasks[m.latest].UpdatedAt) {
			m.latest = item.ID
		}
	}
	if m.Follow {
		m.Selected = m.latest
	}
}
func (m *Model) Apply(event localengine.Event) {
	if event.Cursor > m.Snapshot.Cursor {
		m.Snapshot.Apply(event)
		if event.TaskID != "" {
			m.latest = event.TaskID
			if m.Follow {
				m.Selected = event.TaskID
			}
		}
	}
	if event.Cursor <= m.outputCursor {
		return
	}
	m.outputCursor = event.Cursor
	if event.Message != "" {
		// Checkpoints carry state, not output; retaining them per line wastes memory.
		event.Checkpoint = nil
		m.logs = append(m.logs, event)
		if len(m.logs) > 512 {
			m.logs = append([]localengine.Event(nil), m.logs[len(m.logs)-512:]...)
		}
	}
}
func (m *Model) Select(id string) {
	if m.Selected != id {
		m.LiveOutput()
		m.panelOffset = 0
	}
	m.Selected = id
	m.Follow = false
}
func (m *Model) EnableFollow() { m.Follow = true; m.Selected = m.latest; m.LiveOutput() }

// LiveOutput leaves scrollback without changing task selection or source filters.
func (m *Model) LiveOutput() {
	m.outputHeld = false
	m.frozenLogs = nil
	m.logOffset = 0
}

func (m *Model) ToggleAllTasks() { m.AllTasks = !m.AllTasks; m.LiveOutput() }
func (m *Model) TogglePanel(panel string) {
	if m.panel == panel {
		panel = ""
	}
	m.panel = panel
	m.panelOffset = 0
	if panel == "detail" {
		m.Follow = false
	}
}

// Scroll freezes the filtered output while newer events continue updating health
// and tasks. Holding task selection keeps another worker's output from stealing it.
func (m *Model) Scroll(delta int) {
	if m.panel != "" {
		m.panelOffset = max(0, m.panelOffset-delta)
		return
	}
	if !m.outputHeld && delta > 0 {
		m.frozenLogs = append([]localengine.Event(nil), m.Logs()...)
		m.outputHeld = true
		m.heldCursor = m.outputCursor
		m.Follow = false
	}
	m.logOffset = max(0, m.logOffset+delta)
}
func (m *Model) Connection(connected bool, detail string) {
	if !connected {
		m.pendingControl = nil
	}
	m.Connected = connected
	m.ConnectionDetail = detail
}
func (m *Model) Move(delta int) {
	items := m.Work()
	if len(items) == 0 {
		return
	}
	index := 0
	for i, item := range items {
		if item.ID == m.Selected {
			index = i
			break
		}
	}
	index = max(0, min(len(items)-1, index+delta))
	m.Select(items[index].ID)
}
func (m *Model) CycleSource() {
	m.LiveOutput()
	sources := []localengine.Source{"", localengine.WorkerOutput, localengine.CommandOutput, localengine.AgentStdout, localengine.AgentStderr}
	for i, source := range sources {
		if m.Source == source {
			m.Source = sources[(i+1)%len(sources)]
			return
		}
	}
}
func (m *Model) Work() []WorkItem {
	items := make([]WorkItem, 0, len(m.Snapshot.Tasks))
	for id, task := range m.Snapshot.Tasks {
		group := "recent"
		switch {
		case task.Active():
			group = "active"
		case task.State == "queued", task.State == "waiting", task.State == "blocked", task.State == "failed":
			group = task.State
		case task.State == "suspended", task.State == "cancellation_pending":
			group = "blocked"
		}
		items = append(items, WorkItem{id, group, task})
	}
	order := map[string]int{"active": 0, "queued": 1, "waiting": 2, "blocked": 3, "failed": 4, "recent": 5}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Group != items[j].Group {
			return order[items[i].Group] < order[items[j].Group]
		}
		// Recent outcomes should actually be recent; keep active rows stationary.
		if items[i].Group != "active" && !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		return items[i].ID < items[j].ID
	})
	return items
}
func outputSource(e localengine.Event) localengine.Source {
	if e.Source != "" {
		return e.Source
	}
	switch e.Kind {
	case localengine.Command:
		return localengine.CommandOutput
	case localengine.Agent:
		return localengine.AgentStdout
	default:
		return localengine.WorkerOutput
	}
}
func (m *Model) Logs() []localengine.Event {
	var lines []localengine.Event
	for _, e := range m.logs {
		if !m.AllTasks && e.TaskID != "" && e.TaskID != m.Selected {
			continue
		}
		if m.Source != "" && outputSource(e) != m.Source {
			continue
		}
		lines = append(lines, e)
	}
	return lines
}
