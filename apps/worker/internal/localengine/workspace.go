package localengine

import (
	"fmt"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// RecordWorkspace routes manager activity through the same redaction, journal,
// and projection as engine-owned tasks. No workspace contents leave the host.
func (e *Engine) RecordWorkspace(activity workspace.Activity) error {
	if err := activity.Validate(e.root); err != nil {
		return err
	}
	resource := activity.Resource
	return e.Emit(Event{Kind: Workspace, TaskID: activity.TaskID, State: activity.State, Workspace: activity.Path, Source: WorkerOutput,
		Message: fmt.Sprintf("Workspace %s for %s #%d", activity.State, resource.Kind, resource.Number),
		Details: &TaskDetails{ResourceKind: resource.Kind, ResourceNumber: resource.Number, Head: activity.Head}})
}
