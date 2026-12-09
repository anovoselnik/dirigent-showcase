package workerapi

import (
	"context"
	"errors"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

// CancellationIntent is private local recovery data. Never include it in
// activity, diagnostics or health: it identifies the original task attempt.
type CancellationIntent struct {
	TaskAttemptID uuid.UUID      `json:"task_attempt_id"`
	ProjectID     int64          `json:"project_id"`
	RequestID     uuid.UUID      `json:"request_id"`
	Target        ResourceTarget `json:"target"`
}

func (client *Client) CancelPending(ctx context.Context, intent CancellationIntent, current ...*Session) error {
	{
		if (intent.Target.Kind != "issue" && intent.Target.Kind != "pull_request") || intent.Target.Number == nil || *intent.Target.Number < 1 {
			return errors.New("invalid issue abandonment target; repair the private cancellation recovery file")
		}
		if len(current) != 1 || current[0] == nil {
			return errors.New("current execution owner is required to settle abandonment")
		}
		var request workerv1.TaskRequest
		if err := request.FromTaskAbandonmentRequest(workerv1.TaskAbandonmentRequest{ResourceKind: workerv1.TaskAbandonmentRequestResourceKind(intent.Target.Kind), Action: workerv1.Abandon, AttemptId: intent.TaskAttemptID, Number: *intent.Target.Number, RequestId: intent.RequestID}); err != nil {
			return err
		}
		response, err := client.transport.RequestTaskWithResponse(ctx, current[0].response.SessionId, request)
		if err != nil {
			return err
		}
		if response.JSON200 == nil {
			return firstAPIError(response.StatusCode(), "issue abandonment", response.JSON400, response.JSON401, response.JSON403, response.JSON409, response.JSON503)
		}
		return validateComponent("WorkerTaskState", response.JSON200)
	}
}
