package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type careExecution func(context.Context, *workerapi.TaskAttempt, githubapi.PullRequestObservation) (workerapi.Outcome, error)

var newCareAgents = careProviders

func newCareExecution(root string, policy controlroot.Policy, engine *localengine.Engine, observer *githubapi.Observer) (careExecution, func() string, error) {
	if policy.Care.Mode != "maintenance" {
		return nil, nil, nil
	}
	timeout := time.Duration(policy.Care.TimeoutSeconds) * time.Second
	host, err := newCareAgents(root, policy.Care.ProviderOrder(), timeout)
	if err != nil {
		return nil, nil, err
	}
	// Review passes run on their own provider order; an order equal to care's
	// shares care's host and its usage-limit state.
	reviewHost := host
	if !slices.Equal(policy.Care.ReviewProviderOrder(), policy.Care.ProviderOrder()) {
		if reviewHost, err = newCareAgents(root, policy.Care.ReviewProviderOrder(), timeout); err != nil {
			return nil, nil, err
		}
	}
	return newMaintenanceExecution(root, policy, engine, observer, host, reviewHost)
}

func unavailableCareOutcome(snapshot githubapi.PullRequestObservation, cause error) workerapi.Outcome {
	result := observationOutcome(snapshot)
	result.Summary = "Observed PR; care blocked by unavailable skill"
	action := "Restore the explicitly bound care skill and reconcile again"
	var skill *controlroot.SkillFailure
	if errors.As(cause, &skill) {
		result.CareFailure = &workerv1.CareFailure{Kind: workerv1.CareFailureKind(skill.Kind), Binding: skill.Binding, Summary: skill.Detail}
		action = "Restore the explicitly bound " + skill.Binding + " skill and reconcile again"
	}
	result.Handoff = &workerapi.Handoff{Summary: "Observation continues while the configured care skill is unavailable", UnresolvedAction: action}
	return result
}

func careProviders(root string, order []controlroot.ProviderPolicy, timeout time.Duration) (agenthost.Host, error) {
	return providerChain(root, order, timeout, nil)
}

// pullRequestFailure defers a PR pass on a transient GitHub outage before
// classifying any other care failure.
func pullRequestFailure(err error) error {
	if unavailable, ok := githubUnavailable(err); ok {
		return unavailable
	}
	return careFailure(err)
}

func careFailure(err error) error {
	if rejected, ok := githubRejection(err); ok {
		return rejected
	}
	if checkout, ok := checkoutFailure(err); ok {
		return checkout
	}
	if remote, ok := remoteFailure(err); ok {
		return remote
	}
	if failure, ok := githubRequestFailure(err); ok {
		return &scheduler.ExecutionFailure{Cause: err, Failure: failure}
	}
	if errors.Is(err, githubapi.ErrStaleResource) {
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureProvider, Code: "stale_observed_baseline", Message: "Current resource, review, or check state changed; refreshing provider state"}}
	}
	if errors.Is(err, githubapi.ErrIncompleteCareReview) || errors.Is(err, githubapi.ErrIncompleteCareSpec) || errors.Is(err, githubapi.ErrIncompleteFeedback) {
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureSafetyCheckFailed, Code: "incomplete_review_context", Message: "Complete approval and review-thread evidence is unavailable; inspect the PR before reconciling again"}}
	}
	var conclusion *prcare.InvalidConclusion
	if errors.As(err, &conclusion) {
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureSafetyCheckFailed, Code: "invalid_conclusion", Message: conclusion.Reason}}
	}
	var skill *prcare.SkillUnavailable
	if errors.As(err, &skill) {
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureInvalidConfiguration, Code: "skill_unavailable", Message: "Restore the explicitly bound care skill before reconciling again"}}
	}

	if agent := agentFailure(err); agent != nil {
		return agent
	}
	return err
}
