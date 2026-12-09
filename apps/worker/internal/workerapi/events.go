package workerapi

import (
	"context"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

func (session *Session) ConsumeEvents(ctx context.Context, events []workerv1.RepositoryEventHint) error {
	if len(events) == 0 {
		return nil
	}
	response, err := session.client.transport.ConsumeRepositoryEventsWithResponse(ctx, session.response.SessionId, workerv1.RepositoryEventConsumption{Events: events})
	if err != nil {
		return err
	}
	if response.StatusCode() != 204 {
		return firstAPIError(response.StatusCode(), "consume events", response.JSON400, response.JSON401, response.JSON403, response.JSON409, response.JSON503)
	}
	return nil
}
