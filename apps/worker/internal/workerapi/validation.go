package workerapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

var loadWorkerSpec = sync.OnceValues(workerv1.GetSpec)

func validateSessionRequest(request workerv1.SessionRequest) error {
	return validateComponent("SessionRequest", request)
}

func validateSessionResponse(response workerv1.SessionResponse, options SessionOptions) error {
	if err := validateComponent("SessionResponse", response); err != nil {
		return err
	}
	if response.ProjectId != options.ProjectID {
		return errors.New("session response changed the project binding")
	}
	return nil
}

func validateHeartbeatRequest(request workerv1.HeartbeatRequest) error {
	return validateComponent("HeartbeatRequest", request)
}

func validateHeartbeatResponse(response workerv1.HeartbeatResponse, session workerv1.SessionResponse) error {
	if err := validateComponent("HeartbeatResponse", response); err != nil {
		return err
	}
	if response.SessionId != session.SessionId {
		return errors.New("heartbeat response changed the session binding")
	}
	return nil
}

func validateAPIError(envelope workerv1.WorkerError) error {
	if err := validateComponent("ErrorEnvelope", envelope); err != nil {
		return fmt.Errorf("worker API returned an invalid error envelope: %w", err)
	}
	return nil
}

func validateComponent(name string, value any) error {
	specification, err := loadWorkerSpec()
	if err != nil {
		return fmt.Errorf("load worker API contract: %w", err)
	}
	schema, found := specification.Components.Schemas[name]
	if !found || schema.Value == nil {
		return fmt.Errorf("worker API contract has no %s schema", name)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	if err := schema.Value.VisitJSON(document); err != nil {
		return fmt.Errorf("%s violates worker API contract: %w", name, err)
	}
	return nil
}
