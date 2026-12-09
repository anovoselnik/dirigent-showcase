package workerapi

import (
	"context"
	"errors"
	"slices"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

func (a *TaskAttempt) executeCIRetry(ctx context.Context, p Maintenance, executor MaintenanceExecutor) (*EffectResult, error) {
	if err := a.Heartbeat(ctx); err != nil {
		return nil, err
	}
	if a.CheckCurrent != nil {
		if err := a.CheckCurrent(ctx); err != nil {
			return nil, err
		}
	}
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(a.target.Repository+"\x00"+p.Key()))
	action := workerv1.TaskAction{Id: id, Key: p.Key(), Kind: "retry_ci", Branch: p.Branch, ExpectedHead: p.HeadSHA, HeadSha: p.HeadSHA, State: "pending"}
	marker := "<!-- dirigent-effect:" + id.String() + " -->"
	auth, err := a.authorization(ctx)
	if err != nil {
		return nil, err
	}
	auth.Permission = "ci:read"
	identity, found, err := executor.InspectMaintenance(ctx, a.target, p, marker, auth)
	if err != nil {
		return nil, err
	}
	if !found {
		a.mu.Lock()
		pending := a.report.Actions != nil && slices.ContainsFunc(*a.report.Actions, func(v workerv1.TaskAction) bool { return v.Id == id && v.State != "absent" })
		a.mu.Unlock()
		if pending {
			return nil, ErrCIRetryPending
		}
		auth.Permission = "ci:write"
		original := auth.Check
		auth.Check = func(ctx context.Context) error {
			if err := original(ctx); err != nil {
				return err
			}
			if a.CheckCurrent != nil {
				return a.CheckCurrent(ctx)
			}
			return nil
		}
		if err := executor.RecheckMaintenance(ctx, a.target, p, auth); err != nil {
			return nil, err
		}
		if err := a.ReserveCareBudget(ctx, p.Key(), p.HeadSHA, 1); err != nil {
			return nil, err
		}
		if err := a.recordAction(ctx, action); err != nil {
			return nil, err
		}
		_, applyErr := executor.ApplyMaintenance(ctx, a.target, p, marker, auth)
		auth.Permission = "ci:read"
		identity, found, err = executor.InspectMaintenance(ctx, a.target, p, marker, auth)
		if !found || err != nil {
			var rejected *DefiniteProviderError
			var throttled *RetryableProviderError
			if errors.As(applyErr, &rejected) || errors.As(applyErr, &throttled) {
				if err := a.rejectCIRetry(ctx, action); err != nil {
					return nil, err
				}
				return nil, applyErr
			}
			return nil, ErrCIRetryPending
		}
	}
	action.State = "applied"
	action.ProviderIdentity = &identity
	if err := a.recordAction(ctx, action); err != nil {
		return nil, err
	}
	return &EffectResult{Status: "succeeded", ProviderIdentity: identity, ActionID: id.String()}, nil
}

// A definite rejection consumed no provider attempt. Record absence and release
// its reservation together; an ambiguous result must never take this path.
func (a *TaskAttempt) rejectCIRetry(ctx context.Context, action workerv1.TaskAction) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range *a.report.Actions {
		if (*a.report.Actions)[i].Id == action.Id {
			(*a.report.Actions)[i].State = "absent"
		}
	}
	for i := range *a.report.CareBudgets {
		budget := &(*a.report.CareBudgets)[i]
		if budget.Key == action.Key && budget.HeadSha == action.HeadSha {
			budget.Used--
		}
	}
	a.report.Sequence++
	return a.send(ctx)
}
