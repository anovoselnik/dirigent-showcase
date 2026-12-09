package commandcenter

import (
	"fmt"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/google/uuid"
)

// ControlKey captures the target before showing confirmation, so live follow
// activity cannot redirect a confirmed cancellation or manual task request.
func (m *Model) ControlKey(key byte) *localengine.Request {
	if !m.Connected || m.controlBusy {
		return nil
	}
	if m.pendingControl != nil {
		if key == 'y' {
			request := m.pendingControl
			m.pendingControl = nil
			m.controlBusy = true
			m.ControlStatus = "Sending " + request.Method + "…"
			return request
		}
		if key == 'n' || key == 27 {
			m.pendingControl = nil
			m.ControlStatus = "Control dismissed"
		}
		return nil
	}
	request := &localengine.Request{Version: localengine.ProtocolVersion}
	switch key {
	case 'p':
		request.Method = "pause"
		if m.Snapshot.Paused {
			request.Method = "resume"
		}
		m.controlBusy = true
		m.ControlStatus = "Sending " + request.Method + "…"
		return request
	case 'c':
		task, ok := m.Snapshot.Tasks[m.Selected]
		if !ok || !task.Active() {
			m.ControlStatus = "Select an active task to abandon"
			return nil
		}
		request.Method = "cancel"
		request.TaskID = m.Selected
		m.ControlStatus = "Abandon " + value(task.Resource) + " and suppress automatic retry? [y/N]"
	case 'r':
		task, ok := m.Snapshot.Tasks[m.Selected]
		if !ok || task.ResourceKind == "" {
			m.ControlStatus = "Select a task with a known resource to reconcile"
			return nil
		}
		request.Method = "reconcile"
		request.ResourceKind = task.ResourceKind
		request.ResourceNumber = task.ResourceNumber
		request.RequestID = uuid.NewString()
		m.ControlStatus = "Reconcile " + value(task.Resource) + " now? [y/N]"
	case 'x':
		request.Method = "stop"
		m.ControlStatus = "Stop active execution; retry interrupted issues on start? [y/N]"
	default:
		return nil
	}
	m.pendingControl = request
	return nil
}
func (m *Model) ControlResult(err error) {
	m.controlBusy = false
	m.ControlStatus = "Control accepted"
	if err != nil {
		m.ControlStatus = fmt.Sprintf("Control failed: %v", err)
	}
}
