package commandcenter_test

import (
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/commandcenter"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

func TestOperatorControlsCaptureSelectionAndRequireConfirmation(t *testing.T) {
	m := commandcenter.New(localengine.Snapshot{Tasks: map[string]localengine.TaskState{
		"a": {State: "running", TaskDetails: localengine.TaskDetails{Resource: "PR #40", ResourceKind: "pull_request", ResourceNumber: 40}},
		"b": {State: "running"},
	}})
	m.Select("a")
	if request := m.ControlKey('c'); request != nil {
		t.Fatal("cancellation skipped confirmation")
	}
	m.Select("b")
	request := m.ControlKey('y')
	if request == nil || request.TaskID != "a" || request.Method != "cancel" {
		t.Fatal("confirmation changed target")
	}
	m.ControlResult(nil)
	if request := m.ControlKey('x'); request != nil {
		t.Fatal("stop skipped confirmation")
	}
	if !strings.Contains(m.View(100, 30, time.Now()), "retry interrupted") {
		t.Fatal("stop did not explain scope")
	}
	if request := m.ControlKey('n'); request != nil {
		t.Fatal("decline sent a control")
	}
	m.ControlKey('x')
	request = m.ControlKey('y')
	if request == nil || request.Method != "stop" {
		t.Fatal("stop confirmation missing")
	}
	m.ControlResult(nil)
	m.Select("a")
	m.ControlKey('r')
	request = m.ControlKey('y')
	if request == nil || request.ResourceKind != "pull_request" || request.ResourceNumber != 40 || request.RequestID == "" {
		t.Fatal("manual reconcile lost resource identity")
	}
	m.ControlResult(nil)
	m.Connection(false, "offline")
	if request := m.ControlKey('p'); request != nil {
		t.Fatal("disconnected view sent a control")
	}
}
