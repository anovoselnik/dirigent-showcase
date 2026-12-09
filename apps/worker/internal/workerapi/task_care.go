package workerapi

import (
	"context"
	"errors"
	"fmt"
	"slices"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

// Care actions retain only external identities. They never restore local code,
// verification state or a provider session on the next attempt.
func (a *TaskAttempt) ObserveCare(ctx context.Context, head string, draft bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.report.ObservedHead = &head
	if a.report.CareBudgets != nil {
		budgets := slices.DeleteFunc(slices.Clone(*a.report.CareBudgets), func(b workerv1.CareBudget) bool { return b.HeadSha != head })
		a.report.CareBudgets = &budgets
	}
	if a.report.Actions != nil {
		for i := range *a.report.Actions {
			action := &(*a.report.Actions)[i]
			if action.State != "pending" {
				continue
			}
			if action.HeadSha == head && (action.HeadSha != action.ExpectedHead || action.Kind == "promote_pull_request" && !draft) {
				action.State = "applied"
				identity := "github-commit:" + action.HeadSha
				if action.Kind == "promote_pull_request" {
					identity = "github-review-ready:" + fmt.Sprint(*a.target.Number) + ":" + head
				}
				action.ProviderIdentity = &identity
			} else if action.HeadSha != head && action.ExpectedHead == head {
				// Unpublished proposals are discarded, never reapplied from history.
				action.State = "absent"
			}
		}
	}
	a.report.Sequence++
	return a.send(ctx)
}

func (a *TaskAttempt) CarePolicy() workerv1.CarePolicy { return a.carePolicy }

func (a *TaskAttempt) DependencyContext() string { return a.target.Prerequisites }

func (a *TaskAttempt) ExecuteMaintenance(ctx context.Context, p Maintenance, executor MaintenanceExecutor) (*EffectResult, error) {
	if executor == nil || a.target.Kind != "pull_request" {
		return nil, errors.New("maintenance requires a PR task and controller executor")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if a.mode == "observation_only" || !slices.Contains(a.carePolicy.AllowedKinds, p.Kind()) {
		return nil, errors.New("current project policy does not permit this care action")
	}
	if p.BotLogin != "" && !slices.Contains(a.carePolicy.BotLogins, p.BotLogin) {
		return nil, errors.New("bot is not authorized by current project policy")
	}
	permission := "repair"
	switch p.Kind() {
	case "promote_pull_request":
		permission = "promotion"
	case "update_pull_request":
		permission = "update"
	case "rebase_pull_request":
		permission = "rewrite"
	case "retry_ci":
		permission = "ci"
	case "resolve_bot_thread":
		permission = "threads"
	}
	if p.Kind() == "retry_ci" {
		return a.executeCIRetry(ctx, p, executor)
	}
	return a.executeCareAction(ctx, p.Key(), p.Kind(), p.Branch, p.ExpectedHead, p.HeadSHA, p.Body, permission, maintenanceAdapter{p, executor})
}

type careActionExecutor interface {
	Recheck(context.Context, ResourceTarget, EffectAuthorization) error
	Apply(context.Context, ResourceTarget, string, EffectAuthorization) (string, error)
	Inspect(context.Context, ResourceTarget, string, EffectAuthorization) (string, bool, error)
}

func (a *TaskAttempt) executeCareAction(ctx context.Context, key, kind, branch, expected, head, body, permission string, executor careActionExecutor) (*EffectResult, error) {
	if err := a.Heartbeat(ctx); err != nil {
		return nil, err
	}
	if a.CheckCurrent != nil {
		if err := a.CheckCurrent(ctx); err != nil {
			return nil, err
		}
	}
	// Stable across fresh attempts so a sent reply is inspectable after a lost
	// response without retaining its text as prepared local execution state.
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(a.target.Repository+"\x00"+key+"\x00"+body))
	action := workerv1.TaskAction{Id: id, Key: key, Kind: kind, Branch: branch, ExpectedHead: expected, HeadSha: head, State: "pending"}
	if err := a.recordAction(ctx, action); err != nil {
		return nil, err
	}
	marker := "<!-- dirigent-effect:" + id.String() + " -->"
	var identity string
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		auth, authErr := a.authorization(ctx)
		if authErr != nil {
			return nil, authErr
		}
		auth.Permission = permission + ":read"
		var found bool
		identity, found, err = executor.Inspect(ctx, a.target, marker, auth)
		if err == nil && !found {
			auth.Permission = permission + ":write"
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
			if err = executor.Recheck(ctx, a.target, auth); err == nil {
				identity, err = executor.Apply(ctx, a.target, marker, auth)
			}
		}
		var rejected interface{ AuthorizationRejected() bool }
		if !errors.As(err, &rejected) || !rejected.AuthorizationRejected() {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	action.State, action.ProviderIdentity = "applied", &identity
	if err := a.recordAction(ctx, action); err != nil {
		return nil, err
	}
	return &EffectResult{Status: "succeeded", ProviderIdentity: identity, ActionID: id.String()}, nil
}

func (a *TaskAttempt) recordAction(ctx context.Context, action workerv1.TaskAction) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	actions := []workerv1.TaskAction{}
	if a.report.Actions != nil {
		actions = slices.Clone(*a.report.Actions)
	}
	index := slices.IndexFunc(actions, func(v workerv1.TaskAction) bool { return v.Id == action.Id })
	if index >= 0 {
		actions[index] = action
	} else {
		actions = append(actions, action)
	}
	// Retain bounded external history, not a maintenance replay queue.
	if len(actions) > 16 {
		actions = actions[len(actions)-16:]
	}
	a.report.Actions = &actions
	a.report.Sequence++
	return a.send(ctx)
}
