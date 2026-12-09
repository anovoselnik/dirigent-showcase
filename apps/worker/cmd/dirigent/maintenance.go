package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// runMaintenance runs one built maintenance controller pass.
var runMaintenance = func(ctx context.Context, controller prcare.MaintenanceController, claim *workerapi.TaskAttempt, snapshot githubapi.PullRequestObservation) (workerapi.Outcome, error) {
	return controller.Run(ctx, claim, snapshot)
}

func newMaintenanceExecution(root string, policy controlroot.Policy, engine *localengine.Engine, observer *githubapi.Observer, host, reviewHost agenthost.Host) (careExecution, func() string, error) {
	origin, err := exec.Command("git", "-C", root, "remote", "get-url", "origin").Output()
	if err != nil {
		return nil, nil, err
	}
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(root, ".dirigent"), Setup: policy.Setup, Activity: func(a workspace.Activity) { _ = engine.RecordWorkspace(a) }})
	if err != nil {
		return nil, nil, err
	}
	options := prcare.Options{ControlRoot: root, Bindings: []string{policy.Care.Skill}, Host: host, VerifyCommand: policy.Verify, Redact: engine.Redact}
	// The Review workflow resolves from the control root, the trusted base,
	// never from a pull request workspace.
	reviewOptions := prcare.ReviewOptions{ControlRoot: root, Bindings: []string{policy.Care.ReviewSkillBinding()}, Host: reviewHost, Redact: engine.Redact}
	var skillBlocked atomic.Bool
	status := func() string {
		if _, err := prcare.New(options); err != nil {
			return "Care skill unavailable; observation remains active"
		}
		if reviewer, err := prcare.NewReviewer(reviewOptions); err != nil || reviewer.Available() != nil {
			return "Review workflow unavailable; review passes blocked while repair and observation continue"
		}
		if skillBlocked.Load() {
			return "Care skill unavailable; observation remains active"
		}
		if controlroot.CheckMaintenanceEvidence(root, policy.Repository, policy.Care.Maintenance) != nil {
			return "Preview maintenance blocked by shadow evidence; observation remains active"
		}
		return ""
	}
	return func(ctx context.Context, claim *workerapi.TaskAttempt, snapshot githubapi.PullRequestObservation) (workerapi.Outcome, error) {
		taskPolicy := policy
		policy := taskPolicy
		policy.Care.Maintenance = centralMaintenance(claim.CarePolicy(), policy.DevelopmentMode == "automatic")
		bounded, cancel := context.WithTimeout(ctx, time.Duration(policy.Care.TimeoutSeconds)*time.Second)
		defer cancel()
		attemptOptions := options
		attemptOptions.Host = reportProvider(host, engine, claim.ID())
		runner, err := prcare.New(attemptOptions)
		if err != nil {
			skillBlocked.Store(true)
			return unavailableCareOutcome(snapshot, err), nil
		}
		attemptReview := reviewOptions
		attemptReview.Host = reportProvider(reviewHost, engine, claim.ID())
		// A missing Review workflow fails the review pass that needs it, as an
		// unavailable skill, and leaves repair passes running.
		reviewer, err := prcare.NewReviewer(attemptReview)
		if err != nil {
			skillBlocked.Store(true)
			return unavailableCareOutcome(snapshot, err), nil
		}
		skillBlocked.Store(false)
		if snapshot.MergeState != "behind" && snapshot.MergeState != "dirty" {
			snapshot.CareReview, err = observer.CareReview(bounded, claim.Target(), snapshot.HeadSHA, snapshot.BaseSHA)
			if err != nil {
				return workerapi.Outcome{}, maintenanceFailure(err)
			}
		}
		provider := &githubapi.MaintenanceProvider{CheckLocalPolicy: maintenancePolicyCheck(root, policy, claim.CarePolicy()), BranchUpdate: policy.Care.BranchUpdate, Root: "https://api.github.com", Policy: policy.Care.Maintenance, AllowedPullRequests: policy.Care.AllowedPullRequests}
		comments, err := githubapi.NewCommentExecutor("https://api.github.com")
		if err != nil {
			return workerapi.Outcome{}, err
		}
		// Activity names the workflow of the pass that is running: the Review
		// workflow during a review pass, the care skill otherwise.
		var stage atomic.Value
		stage.Store("")
		feedbackProvider := &githubapi.FeedbackProvider{CheckLocalPolicy: provider.CheckLocalPolicy, CommentExecutor: comments, BotLogins: claim.CarePolicy().BotLogins}
		controller := prcare.MaintenanceController{FeedbackExecutor: feedbackProvider, Review: reviewer, ReviewExecutor: feedbackProvider, FeedbackContext: func(ctx context.Context, t workerapi.ResourceTarget) (githubapi.FeedbackContext, error) {
			return observer.FeedbackContext(ctx, t, claim.CarePolicy().BotLogins)
		}, BranchUpdate: policy.Care.BranchUpdate,
			PreflightUpdate: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance) error {
				token, err := observer.ReadToken(ctx)
				if err != nil {
					return err
				}
				return provider.BranchUpdatePreflight(ctx, t, m, token)
			}, Root: root, Origin: strings.TrimSpace(string(origin)), Policy: policy.Care.Maintenance, AllowedPullRequests: policy.Care.AllowedPullRequests, Workspaces: manager, Care: runner, VerifyCommand: policy.Verify, Redact: engine.Redact, Output: taskOutput{engine: engine, taskID: claim.ID()},
			Executor: func(path string) workerapi.MaintenanceExecutor {
				copy := *provider
				copy.Workspace = path
				return &copy
			},
			Verify: func(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, id, intentID string) error {
				token, err := observer.ReadToken(ctx)
				if err != nil {
					return err
				}
				return provider.Verify(ctx, t, m, id, intentID, token)
			},
			SpecContext: func(ctx context.Context, t workerapi.ResourceTarget, body string) (githubapi.ResolvedCareContext, error) {
				spec, err := observer.CareContext(ctx, t, body)
				if err != nil {
					return githubapi.ResolvedCareContext{}, err
				}
				readToken, err := observer.ReadToken(ctx)
				if err != nil {
					return githubapi.ResolvedCareContext{}, err
				}
				ci, err := provider.CIContext(ctx, t, snapshot.HeadSHA, readToken)
				if err != nil {
					return githubapi.ResolvedCareContext{}, err
				}
				diagnostics, err := observer.CIFailureContext(ctx, t, snapshot.CheckDetails)
				spec.Text = "Rails prerequisite baselines: " + t.Prerequisites + "\n" + spec.Text + "\n" + ci + "\n" + diagnostics
				return spec, err
			},
			Stage: func(current string) {
				stage.Store(current)
				_ = claim.Progress(ctx, current)
				_ = engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "running", Stage: current})
			},
			Activity: func(message string) {
				skill := policy.Care.Skill
				if stage.Load() == string(workerv1.TaskStageReviewing) {
					skill = policy.Care.ReviewSkillBinding()
				}
				_ = engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: claim.ID(), State: "running", Message: engine.Redact(message), Details: &localengine.TaskDetails{Skill: skill, Head: snapshot.HeadSHA}})
			},
		}
		result, err := runMaintenance(bounded, controller, claim, snapshot)
		var missing *prcare.SkillUnavailable
		if errors.As(err, &missing) {
			skillBlocked.Store(true)
			return unavailableCareOutcome(snapshot, err), nil
		}
		return result, maintenanceFailure(err)
	}, status, nil
}

// maintenancePolicyCheck runs before each maintenance effect. Captured policy
// is immutable: any configuration change requires a restart, and local
// execution config cannot grant or change rewrite authority.
func maintenancePolicyCheck(root string, policy controlroot.Policy, care workerv1.CarePolicy) func() error {
	return func() error {
		// Any change to shared or local configuration requires a
		// restart; there is no partial reload of execution settings.
		if err := policy.CheckUnchanged(root); err != nil {
			return err
		}
		current, err := controlroot.Load(root)
		if err != nil {
			return err
		}
		current, err = effectiveDevelopmentPolicy(current, policy.DevelopmentMode)
		if err != nil {
			return err
		}
		// Project policy is fenced by Rails session version and effect checks.
		current.Care.BranchUpdate = policy.Care.BranchUpdate
		current.Care.Maintenance = centralMaintenance(care, policy.DevelopmentMode == "automatic")
		if current.Care.Mode != "maintenance" || !reflect.DeepEqual(current.Care.BranchUpdate, policy.Care.BranchUpdate) || !reflect.DeepEqual(current.Care.Maintenance, policy.Care.Maintenance) || !reflect.DeepEqual(current.Care.AllowedPullRequests, policy.Care.AllowedPullRequests) {
			return errors.New("local branch update authority changed; reconcile with the current policy")
		}
		return nil
	}
}

func maintenanceFailure(err error) error {
	if err == nil {
		return nil
	}
	if unavailable, ok := githubUnavailable(err); ok {
		return unavailable
	}
	if rejected, ok := githubRejection(err); ok {
		return rejected
	}
	if failure, ok := githubRequestFailure(err); ok {
		return &scheduler.ExecutionFailure{Cause: err, Failure: failure}
	}
	if errors.Is(err, githubapi.ErrStaleResource) {
		return &scheduler.ExecutionFailure{Cause: err, Failure: workerapi.Failure{Category: workerapi.FailureProvider, Code: "stale_observed_baseline", Message: "Current resource state changed; refreshing provider state"}}
	}
	var api *workerapi.APIError
	var provider *workerapi.DefiniteProviderError
	category := workerapi.FailureSafetyCheckFailed
	blocked := errors.Is(err, githubapi.ErrMaintenanceAuthority)
	if errors.As(err, &api) && !api.Retryable {
		blocked = true
	}
	if errors.As(err, &provider) {
		blocked = true
		category = workerapi.FailurePermissionDenied
	}
	if blocked {
		return &scheduler.ExecutionFailure{Cause: err, Failure: workerapi.Failure{Category: category, Code: "maintenance_blocked", Message: "Maintenance authority or baseline changed; refresh current PR facts before retrying"}}
	}
	return careFailure(err)
}
