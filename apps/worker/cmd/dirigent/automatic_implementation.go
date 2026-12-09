package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// The scheduler owns final reporting and cancellation. Capture the reconciler's
// verified completion so it goes through that same single reporting boundary.
type scheduledIssueClaim struct {
	reconcile.Claim
	revalidator workerapi.Revalidator
}

func (c *scheduledIssueClaim) Finish(_ context.Context, _ workerapi.Outcome, revalidator workerapi.Revalidator) error {
	c.revalidator = revalidator
	return nil
}

// Agent construction is the external execution boundary; scheduling and Git stay here.
var newIssueAgent = func(root string, policy controlroot.Policy) (agenthost.Host, error) {
	return providerChain(root, policy.Implementation.Providers, time.Duration(policy.Implementation.TimeoutSeconds)*time.Second, func() error { return policy.CheckUnchanged(root) })
}

type issueExecution func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error)

func newAutomaticIssueExecution(root string, policy controlroot.Policy, engine *localengine.Engine, client *workerapi.Client, publicationDraft bool) (*issueLoop, error) {
	if !policy.Implementation.Enabled {
		return nil, nil
	}
	if err := policy.CheckLocal(root); err != nil {
		return nil, err
	}
	host, err := newIssueAgent(root, policy)
	if err != nil {
		return nil, err
	}
	origin, err := exec.Command("git", "-C", root, "remote", "get-url", "origin").Output()
	if err != nil {
		return nil, err
	}
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(root, ".dirigent"), Setup: policy.Setup, Activity: func(a workspace.Activity) { _ = engine.RecordWorkspace(a) }})
	if err != nil {
		return nil, err
	}
	source := githubReadTokenSource(client, policy.ProjectID, policy.Repository)
	provider, err := githubapi.NewIssueProvider("https://api.github.com", "controller-managed")
	if err != nil {
		return nil, err
	}
	provider.TokenSource = source
	loop := &issueLoop{provider: provider, repository: policy.Repository, warn: prerequisiteWarning(engine), maxOpenPullRequests: policy.MaxOpenPullRequests, intake: intakeNotice(engine)}
	loop.execute = func(ctx context.Context, attempt *workerapi.TaskAttempt) (scheduler.Result, error) {
		previousCheck := attempt.CheckCurrent
		attempt.CheckCurrent = func(ctx context.Context) error {
			if err := policy.CheckUnchanged(root); err != nil {
				return err
			}
			if previousCheck != nil {
				return previousCheck(ctx)
			}
			return nil
		}
		runner, err := reconcile.New(reconcile.Options{Root: filepath.Join(root, ".dirigent"), Origin: strings.TrimSpace(string(origin)), Workspaces: manager, Provider: provider, Agent: reportProvider(host, engine, attempt.ID()), Verify: policy.Verify, PublicationDraft: publicationDraft,
			Output: taskOutput{engine: engine, taskID: attempt.ID()}, Stage: func(stage, detail string) {
				_ = engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: attempt.ID(), State: "running", Stage: stage, Message: detail})
				_ = attempt.Progress(ctx, stage)
			}, Confirm: func(reconcile.Preview) bool { return policy.Implementation.Enabled }})
		if err != nil {
			return scheduler.Result{}, automaticIssueFailure(err, "preparation")
		}
		result, err := executeScheduledIssue(ctx, runner, attempt)
		return issueExecutionResult(provider, result, err)
	}
	return loop, nil
}

func issueExecutionResult(provider issueLoader, result scheduler.Result, err error) (scheduler.Result, error) {
	var ineligible *githubapi.IssueIneligible
	if errors.As(err, &ineligible) {
		return settledIssueResult(provider, ineligible), nil
	}
	var blocked *githubapi.IssueBlocked
	if errors.As(err, &blocked) {
		return scheduler.Result{WaitUntil: time.Now().Add(time.Minute), WaitReason: blocked.Error(), Outcome: workerapi.Outcome{Summary: blocked.Error()}, Revalidator: workerapi.RevalidatorFunc(func(context.Context, workerapi.ResourceTarget) error { return nil })}, nil
	}
	var parent *githubapi.IssueParentSpec
	if errors.As(err, &parent) {
		return scheduler.Result{WaitUntil: time.Now().Add(parentSpecRecheck), WaitReason: parent.Error(), Outcome: workerapi.Outcome{Summary: parent.Error()}, Revalidator: workerapi.RevalidatorFunc(func(context.Context, workerapi.ResourceTarget) error { return nil })}, nil
	}
	return result, err
}

type issueLoader interface {
	LoadIssue(context.Context, workerapi.ResourceTarget) (githubapi.IssueSnapshot, error)
}

func settledIssueResult(provider issueLoader, observed *githubapi.IssueIneligible) scheduler.Result {
	summary := "No implementation work: " + observed.Error()
	return scheduler.Result{
		Outcome: workerapi.Outcome{Summary: summary, Evidence: []workerapi.Evidence{{
			Kind: workerapi.EvidenceObservation, Result: workerapi.EvidenceInformational, Summary: summary,
		}}},
		Revalidator: workerapi.RevalidatorFunc(func(ctx context.Context, target workerapi.ResourceTarget) error {
			_, err := provider.LoadIssue(ctx, target)
			var current *githubapi.IssueIneligible
			if errors.As(err, &current) {
				return nil
			}
			if err == nil {
				return githubapi.ErrStaleResource
			}
			return err
		}),
	}
}

type issueRunner interface {
	Run(context.Context, reconcile.Claim) (workerapi.Outcome, error)
}

func executeScheduledIssue(ctx context.Context, runner issueRunner, claim reconcile.Claim) (scheduler.Result, error) {
	scheduled := &scheduledIssueClaim{Claim: claim}
	outcome, err := runner.Run(ctx, scheduled)
	result := scheduler.Result{Outcome: outcome, Revalidator: scheduled.revalidator}
	var human *reconcile.NeedsHuman
	if errors.As(err, &human) {
		if human.Stage == "" {
			human.Stage = "execution"
		}
		if human.Verification == "" {
			human.Verification = "not_run"
		}
		result.Verification = human.Verification
		code := human.Code
		if code == "" {
			code = "implementation_needs_human"
		}
		action := human.Reason
		if human.Handoff != nil && human.Handoff.UnresolvedAction != "" {
			action = human.Handoff.UnresolvedAction
		}
		return result, &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureNeedsHuman, Code: code, Message: "Issue implementation needs human attention", Stage: human.Stage, Verification: human.Verification, Action: action}, Cause: err}
	}
	if err == nil {
		// Without a verify command the change was published for CI to gate.
		result.Verification = "not_configured"
		for _, evidence := range outcome.Evidence {
			if evidence.Kind == workerapi.EvidenceTest && evidence.Result == workerapi.EvidencePassed {
				result.Verification = "passed"
			}
		}
		return result, nil
	}
	stage := "execution"
	var staged *reconcile.StageError
	if errors.As(err, &staged) {
		stage = staged.Stage
	}
	return result, automaticIssueFailure(err, stage)
}

func automaticIssueFailure(err error, stage string) error {
	// Preserved progress keeps the timeout retryable; the next attempt resumes.
	var timedOut *reconcile.TimedOut
	if errors.As(err, &timedOut) {
		return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureProvider, Code: "agent_turn_timed_out", Message: fmt.Sprintf("Agent turn timed out; %d changed files preserved and the next attempt resumes from them", timedOut.Files), Stage: stage, Verification: "not_run", Action: "Let the next attempt resume, or raise implementation.timeout_seconds (at most 3600) for slow verification"}, Cause: err}
	}
	mapped := careFailure(err)
	var failure *scheduler.ExecutionFailure
	if errors.As(mapped, &failure) {
		failure.Failure.Stage = stage
		if failure.Failure.Verification == "" {
			failure.Failure.Verification = "not_run"
		}
		if failure.Failure.Action == "" {
			failure.Failure.Action = "Correct the reported failure and reconcile the issue again"
		}
		failure.Cause = err
		return failure
	}
	return &scheduler.ExecutionFailure{Failure: workerapi.Failure{Category: workerapi.FailureProvider, Code: "issue_execution_failed", Message: "Issue implementation execution failed", Stage: stage, Verification: "not_run", Action: "Review the local diagnostic cause, correct the failure, and reconcile the issue again"}, Cause: err}
}
