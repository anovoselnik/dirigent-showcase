package prcare

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/risktier"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

type MaintenanceTask interface {
	ID() string
	Target() workerapi.ResourceTarget
	ExecuteMaintenance(context.Context, workerapi.Maintenance, workerapi.MaintenanceExecutor) (*workerapi.EffectResult, error)
}
type MaintenanceController struct {
	BranchUpdate        controlroot.BranchUpdatePolicy
	PreflightUpdate     func(context.Context, workerapi.ResourceTarget, workerapi.Maintenance) error
	Root, Origin        string
	Policy              controlroot.MaintenancePolicy
	AllowedPullRequests []int64
	Workspaces          *workspace.Manager
	Care                *Runner
	Executor            func(string) workerapi.MaintenanceExecutor
	Verify              func(context.Context, workerapi.ResourceTarget, workerapi.Maintenance, string, string) error
	FeedbackContext     func(context.Context, workerapi.ResourceTarget) (githubapi.FeedbackContext, error)
	FeedbackExecutor    workerapi.FeedbackExecutor
	// Review runs PR review passes; ReviewExecutor publishes their rounds.
	Review         *Reviewer
	ReviewExecutor workerapi.ReviewExecutor
	SpecContext    func(context.Context, workerapi.ResourceTarget, string) (githubapi.ResolvedCareContext, error)
	// VerifyCommand is the project's verify command; empty leaves checking
	// to CI.
	VerifyCommand string
	Output        io.Writer
	Activity      func(string)
	Stage         func(string)
	// Redact removes credentials from verify output quoted in a handoff.
	Redact func(string) string
}

func (c MaintenanceController) checkEvidence(target workerapi.ResourceTarget, branchUpdate bool) error {
	policy := c.Policy
	policy.AutomaticOwned = policy.AutomaticOwned && (target.PublicationBranch != "" || target.WatchedBranch != "") && (!branchUpdate || target.BranchUpdateAllowed && target.BranchOwned)
	return controlroot.CheckMaintenanceEvidence(c.Root, target.Repository, policy)
}
func (c MaintenanceController) blocked(reason string) (workerapi.Outcome, error) {
	if len(reason) > 300 {
		reason = reason[:300]
	}
	return workerapi.Outcome{Summary: "PR care needs human attention", Handoff: &workerapi.Handoff{Summary: reason, UnresolvedAction: reason}}, nil
}

// setupBlocked reports a failed setup command without a failed check: the
// change itself was never tested.
func (c MaintenanceController) setupBlocked(failure *workspace.SetupFailed) (workerapi.Outcome, error) {
	out, err := c.blocked(failure.Handoff())
	out.Summary = "PR care blocked by the setup command"
	return out, err
}

func (c MaintenanceController) verificationBlocked(reason string) (workerapi.Outcome, error) {
	out, err := c.blocked(reason)
	out.Evidence = append(out.Evidence, workerapi.Evidence{Kind: workerapi.EvidenceTest, Result: workerapi.EvidenceFailed, Summary: reason})
	return out, err
}

// interrupted returns the cancellation of a stopped or shut down pass. A
// command killed by that stop neither failed verification nor needs a human;
// the attempt is interrupted and retried from current repository facts.
func interrupted(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return nil
}
func (c MaintenanceController) stage(stage string) {
	if c.Stage != nil {
		c.Stage(stage)
	}
}
func (c MaintenanceController) activity(message string) {
	if c.Activity != nil {
		c.Activity(message)
	}
}

// A finite task always reasons from the current published tree. Only external
// action identities survive; unpublished repairs and agent state are disposable.
func (c MaintenanceController) Run(ctx context.Context, task MaintenanceTask, snapshot githubapi.PullRequestObservation) (out workerapi.Outcome, runErr error) {
	publishedHead, considered := "", ""
	defer func() {
		if publishedHead != "" {
			out.EffectApplied, out.EffectHead = true, publishedHead
		}
		out.ConsideredFeedback = considered
	}()
	target := task.Target()
	if target.Kind != "pull_request" || target.Number == nil {
		return c.blocked("Care requires one PR")
	}
	if err := c.checkEvidence(target, false); err != nil {
		return c.blocked(err.Error())
	}
	if !c.Policy.Authorizes(c.AllowedPullRequests, controlroot.PRAuthority{OwnedBranch: target.PublicationBranch, WatchedBranch: target.WatchedBranch, Number: *target.Number, Repository: target.Repository, HeadRepository: snapshot.HeadRepository, DefaultBranch: target.DefaultBranch, Branch: snapshot.HeadRef, Author: snapshot.Author, Labels: snapshot.Labels, Fork: snapshot.Fork}) {
		return c.blocked("PR does not match current same-repository maintenance authority")
	}
	if c.Workspaces == nil || c.Care == nil || c.Executor == nil || c.Verify == nil {
		return c.blocked("Care controller is not configured")
	}
	resource := workspace.Resource{Kind: "pull_request", Number: *target.Number}
	if err := c.Workspaces.Discard(ctx, resource); err != nil {
		return out, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		runErr = errors.Join(runErr, c.Workspaces.Discard(cleanup, resource))
	}()
	scratch, err := c.Workspaces.Scratch(resource)
	if err != nil {
		return out, err
	}
	ctx = taskprocess.WithScratch(ctx, scratch)
	if snapshot.Checks.Failed > 0 {
		c.stage("fixing_ci")
	}
	if branch, handled, err := c.updateBranch(ctx, task, snapshot, scratch); handled || err != nil {
		return branch, err
	}
	if snapshot.Checks.Pending > 0 {
		return workerapi.Outcome{Summary: "Waiting for current-head CI checks"}, nil
	}
	spec := githubapi.ResolvedCareContext{}
	if c.SpecContext != nil {
		spec, err = c.SpecContext(ctx, target, snapshot.Body)
		if err != nil {
			return out, err
		}
	}
	var feedback *githubapi.FeedbackContext
	var openGuidance []string
	if c.FeedbackContext != nil {
		current, err := c.FeedbackContext(ctx, target)
		if err != nil {
			return out, err
		}
		considered = current.Considered()
		openGuidance = current.OpenGuidance()
		if request := current.WaitingForGuidance(); request != "" {
			blocked, err := c.blocked("Waiting for a human answer to " + request)
			blocked.Evidence = []workerapi.Evidence{careWaitEvidence(snapshot.HeadSHA, careWaitFingerprint(snapshot, considered, openGuidance))}
			return blocked, err
		}
		feedback = &current
	}
	// A care turn that ends without a repair on failed checks records what it
	// reasoned from; the next pass on the same facts needs no new turn.
	careWait := ""
	if snapshot.Checks.Failed > 0 {
		careWait = careWaitFingerprint(snapshot, considered, openGuidance)
		if waiting, ok := c.stillWaiting(task, snapshot.HeadSHA, careWait, openGuidance); ok {
			return waiting, nil
		}
	}
	verify := newVerification(c.VerifyCommand, task)
	defer func() {
		out.Evidence = append(out.Evidence, verify.carried(out.Evidence)...)
	}()
	readyFacts := readinessFingerprint(snapshot, spec, considered)
	if ready, ok := c.stillMergeReady(task, snapshot, feedback, readyFacts); ok {
		return ready, nil
	}
	lease, err := c.Workspaces.Prepare(ctx, workspace.Request{Resource: resource, Origin: c.Origin, Branch: snapshot.HeadRef, Head: snapshot.HeadSHA, TaskID: task.ID(), Output: c.Output})
	var setup *workspace.SetupFailed
	if errors.As(err, &setup) {
		return c.setupBlocked(setup)
	}
	if err != nil {
		return out, err
	}
	defer lease.Close()
	verify.prepareWrapper(scratch, lease)
	checkSpec := func(ctx context.Context) error {
		return c.revalidateSpec(ctx, target, snapshot.Body, spec.RequirementsDigest)
	}
	completed, err := c.completeAnsweredFindings(ctx, task, lease, feedback, snapshot, checkSpec)
	if err != nil {
		return out, err
	}
	if completed {
		publishedHead = snapshot.HeadSHA
	}
	// A review pass runs while the latest marked review does not cover the
	// reviewed change and a round remains. With the budget spent, an uncovered
	// change gets one guidance request instead.
	reviewing := c.reviewPermitted(task, feedback)
	spent := reviewing && feedback.ReviewRounds() >= workerapi.ReviewRoundBudget
	// A repair for Allowed bot reviewer feedback changes the reviewed change
	// and so needs a review round. With the budget spent the repair pass does
	// not see bot feedback, and the guidance request lists it instead.
	careFeedback := feedback
	if spent {
		careFeedback = feedback.WithoutBotFeedback()
	}
	if reviewing && reviewSettled(snapshot, feedback) {
		change, err := currentReviewedChange(ctx, lease, snapshot.BaseSHA, feedback)
		if err != nil {
			return out, err
		}
		if !change.covered && !spent {
			// The marker round stays unique after a deleted review; the
			// reviewer is told the round's position within the budget.
			latest, _, _, _ := feedback.LatestReview()
			return c.review(ctx, task, lease, feedback, snapshot, spec, latest+1, feedback.ReviewRounds()+1, change, checkSpec)
		}
		if !change.covered || spent && len(feedback.UnansweredBotFeedback()) > 0 {
			return c.budgetGuidance(ctx, task, lease, feedback, snapshot.HeadSHA, snapshot.BaseSHA, !change.covered, verify, checkSpec)
		}
	}
	c.stage("repairing")
	out, err = c.Care.Run(ctx, Request{VerifyWrapper: verify.wrapper, Feedback: careFeedback, CheckBaseline: lease.CheckBaseline, Task: lease.Task(), Snapshot: snapshot, SpecReferences: spec.References, SpecContext: spec.Text, Output: c.Output, Activity: c.Activity})
	if err != nil || out.Care == nil {
		return out, err
	}
	if (out.Care.Outcome == "needs_human" || out.Care.Outcome == "blocked") && len(out.Care.ProposedEffects) == 0 {
		out.Handoff.UnresolvedAction = out.Care.Handoff
		parkCareWait(&out, snapshot.HeadSHA, careWait, openGuidance)
		return out, nil
	}
	proposals := out.Care.ProposedEffects
	// The controller enforces the spent budget instead of trusting the care
	// turn: bot feedback it was not shown stays unanswered and unresolved.
	if spent {
		proposals = proposals[:0:0]
		for _, proposal := range out.Care.ProposedEffects {
			if !answersBotFeedback(feedback, string(proposal.Kind), proposal.Target) {
				proposals = append(proposals, proposal)
			}
		}
	}
	// Replies to findings and feedback, and resolving Dirigent's own finding
	// threads with them, do not count against the action limit.
	actions := 0
	for _, proposal := range proposals {
		if proposal.Kind != "reply_feedback" {
			actions++
		}
	}
	if actions > 4 {
		return c.blocked("Care pass exceeds four controller actions")
	}
	currentHead := snapshot.HeadSHA
	repaired := false
	responses := 0
	var guidance *workerapi.Handoff
	// A proposed CI rerun settles before anyone is asked about the PR as a whole.
	retrying := false
	for _, proposal := range proposals {
		retrying = retrying || proposal.Kind == "retry_ci"
	}
	for _, proposal := range proposals {
		mutation := workerapi.Maintenance{BaseSHA: snapshot.BaseSHA, ExpectedHead: currentHead, HeadSHA: currentHead, Branch: snapshot.HeadRef, Body: proposal.Body, ShadowEvidenceSHA: c.Policy.ShadowEvidenceSHA}
		switch proposal.Kind {
		case "reply_feedback", "guidance":
			// One guidance request parks the PR; further questions wait for its answer.
			if proposal.Kind == "guidance" && (guidance != nil || retrying && feedback.ReviewSlot(proposal.Target)) {
				continue
			}
			response, err := c.respond(ctx, task, lease, feedback, agenthost.CareProposal{Kind: string(proposal.Kind), Target: proposal.Target, Body: proposal.Body, Disposition: string(proposal.Disposition)}, currentHead, snapshot.BaseSHA, verify, checkSpec)
			if err != nil {
				return out, err
			}
			if response.Handoff != nil && response.Handoff.UnresolvedAction != "" && !response.EffectApplied {
				return response, nil
			}
			if response.EffectApplied {
				responses++
				if proposal.Kind == "guidance" {
					guidance = response.Handoff
				}
				out.EffectApplied, out.EffectHead = true, currentHead
				publishedHead = currentHead
				out.MergeReadiness = nil
			}
			continue
		case "repair":
			if repaired || proposal.Target != strconv.FormatInt(*target.Number, 10) {
				return c.blocked("A care pass can repair only its current PR once")
			}
			evidence, blocked, err := c.check(ctx, verify, lease, "Repair")
			if err != nil {
				return out, err
			}
			if blocked != nil {
				return *blocked, nil
			}
			out.Evidence = append(out.Evidence, evidence...)
			mutation.HeadSHA, err = lease.Commit(ctx, fmt.Sprintf("Repair PR #%d", *target.Number))
			if err != nil {
				return out, err
			}
			repaired = true
		case "retry_ci":
			if err := lease.CheckHead(ctx, currentHead); err != nil {
				return c.blocked("CI retry requires an unchanged published workspace")
			}
			run, attempt, ok := strings.Cut(proposal.Target, "/")
			if !ok {
				return c.blocked("CI retry requires a workflow run and attempt")
			}
			mutation.WorkflowRunID, mutation.RunAttempt = run, attempt
		case "resolve_bot_thread":
			if err := lease.CheckHead(ctx, currentHead); err != nil {
				return c.blocked("Thread action requires an unchanged published workspace")
			}
			bot, thread, ok := strings.Cut(proposal.Target, "/")
			if !ok || !slices.Contains(c.Policy.BotLogins, bot) {
				return c.blocked("Bot thread is not explicitly configured")
			}
			mutation.BotLogin, mutation.ThreadID = bot, thread
		default:
			continue
		}
		c.stage("publishing")
		result, err := task.ExecuteMaintenance(ctx, mutation, specCheckedExecutor{MaintenanceExecutor: c.Executor(lease.Path()), check: checkSpec})
		if err != nil {
			if errors.Is(err, workerapi.ErrCIRetryPending) {
				return workerapi.Outcome{Summary: err.Error()}, nil
			}
			var throttled *workerapi.RetryableProviderError
			if errors.As(err, &throttled) {
				return workerapi.Outcome{Summary: "GitHub deferred the CI request before acceptance; waiting before another attempt"}, nil
			}
			var rejected *workerapi.DefiniteProviderError
			if errors.As(err, &rejected) {
				return c.blocked("GitHub rejected the care action: " + err.Error())
			}
			var exhausted *workerapi.CareBudgetExhausted
			if errors.As(err, &exhausted) {
				return c.blocked(err.Error())
			}
			return out, err
		}
		if result == nil || result.Status != "succeeded" {
			return c.blocked("Maintenance action did not complete")
		}
		if err := c.Verify(ctx, target, mutation, result.ProviderIdentity, result.ActionID); err != nil {
			return out, err
		}
		currentHead = mutation.HeadSHA
		out.EffectApplied, out.EffectHead = true, currentHead
		publishedHead = currentHead
		out.MergeReadiness = nil
	}
	// With the budget spent, the repair pass has answered what it could of the
	// last round; whatever is still open goes to a human in one request.
	if spent && guidance == nil {
		current, err := c.FeedbackContext(ctx, target)
		if err != nil {
			return out, err
		}
		change, err := currentReviewedChange(ctx, lease, snapshot.BaseSHA, &current)
		if err != nil {
			return out, err
		}
		if !change.covered || current.OpenFindings() > 0 || len(current.UnansweredBotFeedback()) > 0 {
			response, err := c.budgetGuidance(ctx, task, lease, &current, currentHead, snapshot.BaseSHA, !change.covered, verify, checkSpec)
			if err != nil {
				return out, err
			}
			if !response.EffectApplied {
				return response, nil
			}
			guidance = response.Handoff
			out.EffectApplied, out.EffectHead, out.MergeReadiness = true, currentHead, nil
			publishedHead = currentHead
		}
	}
	// Merge readiness names the verified published head, like draft promotion.
	if len(proposals) == 0 && guidance == nil && !snapshot.Draft && out.MergeReadiness != nil {
		evidence, blocked, err := c.verifyHead(ctx, verify, lease, "Merge readiness")
		if err != nil {
			return out, err
		}
		if blocked != nil {
			return *blocked, nil
		}
		out.Evidence = append(out.Evidence, evidence...)
		// The facts are recorded only while no review pass is due, so the next
		// pass still reviews a change the latest marked review does not cover.
		covered := !reviewing
		if reviewing {
			change, err := currentReviewedChange(ctx, lease, snapshot.BaseSHA, feedback)
			if err != nil {
				return out, err
			}
			covered = change.covered
		}
		if covered {
			out.Evidence = append(out.Evidence, readinessEvidence(snapshot.HeadSHA, readyFacts))
		}
		tier, err := c.classify(ctx, lease, snapshot)
		if err != nil {
			return out, err
		}
		out.MergeReadiness.RiskTier = tier
	}
	if len(proposals) == 0 && guidance == nil && snapshot.Draft && out.Care.Outcome == "ready" {
		if target.PublicationBranch != snapshot.HeadRef {
			return c.blocked("Draft promotion requires durable publication ownership")
		}
		_, blocked, err := c.verifyHead(ctx, verify, lease, "Draft promotion")
		if err != nil {
			return out, err
		}
		if blocked != nil {
			return *blocked, nil
		}
		mutation := workerapi.Maintenance{Promotion: "review", BaseSHA: snapshot.BaseSHA, ExpectedHead: snapshot.HeadSHA, HeadSHA: snapshot.HeadSHA, Branch: snapshot.HeadRef, Body: "Current-head verification and spec/standards review passed", ShadowEvidenceSHA: c.Policy.ShadowEvidenceSHA}
		result, err := task.ExecuteMaintenance(ctx, mutation, specCheckedExecutor{MaintenanceExecutor: c.Executor(lease.Path()), check: checkSpec})
		if err != nil {
			return out, err
		}

		if result == nil || result.Status != "succeeded" {
			return c.blocked("Draft promotion did not complete")
		}
		if err := c.Verify(ctx, target, mutation, result.ProviderIdentity, result.ActionID); err != nil {
			return out, err
		}
		out.EffectApplied, out.EffectHead = true, snapshot.HeadSHA
	}
	if out.EffectApplied {
		out.Care = nil
		out.Summary = "PR care applied verified maintenance; waiting for current-head checks and review"
		if responses > 0 {
			out.Summary = fmt.Sprintf("PR care sent %d feedback responses; waiting for current-head checks and review", responses)
		}
		if guidance != nil {
			out.Summary = guidance.Summary
			out.Handoff = guidance
		}
	}
	parkCareWait(&out, snapshot.HeadSHA, careWait, openGuidance)
	return out, nil
}

// verifyHead verifies the unchanged published tree, once per pass. A failure
// or modified tree blocks the pass without later effects; a stop interrupts
// it. Without a verify command, current-head CI is the only gate.
func (c MaintenanceController) verifyHead(ctx context.Context, verify *verification, lease *workspace.Lease, label string) ([]workerapi.Evidence, *workerapi.Outcome, error) {
	evidence, blocked, err := c.check(ctx, verify, lease, label)
	if err != nil || blocked != nil {
		return nil, blocked, err
	}
	if err := lease.CheckBaseline(ctx); err != nil {
		out, _ := c.blocked(label + " verification changed the reviewed tree")
		return nil, &out, nil
	}
	return evidence, nil, nil
}

// The provider adapter invokes Check immediately before its external mutation,
// after verification and credential acquisition have completed.
type specCheckedExecutor struct {
	workerapi.MaintenanceExecutor
	check func(context.Context) error
}

func (e specCheckedExecutor) ApplyMaintenance(ctx context.Context, target workerapi.ResourceTarget, p workerapi.Maintenance, marker string, auth workerapi.EffectAuthorization) (string, error) {
	original := auth.Check
	auth.Check = func(ctx context.Context) error {
		if original != nil {
			if err := original(ctx); err != nil {
				return err
			}
		}
		return e.check(ctx)
	}
	return e.MaintenanceExecutor.ApplyMaintenance(ctx, target, p, marker, auth)
}

func (c MaintenanceController) revalidateSpec(ctx context.Context, target workerapi.ResourceTarget, body, digest string) error {
	if c.SpecContext == nil {
		return nil
	}
	current, err := c.SpecContext(ctx, target, body)
	if err != nil {
		return err
	}
	if current.RequirementsDigest != digest {
		return errors.New("PR specification changed during care; reevaluate current requirements")
	}
	return nil
}

// classify reports the pull request's Risk tier from the map on the head of
// its target branch and the paths of its Reviewed change. Nothing is written
// to the pull request; the tier only reaches the task report.
func (c MaintenanceController) classify(ctx context.Context, lease *workspace.Lease, snapshot githubapi.PullRequestObservation) (*workerapi.RiskTier, error) {
	inputs, err := lease.RiskTierInputs(ctx, snapshot.BaseSHA, snapshot.BaseRef, risktier.MapPath)
	if err != nil {
		return nil, fmt.Errorf("classify the risk tier: %w", err)
	}
	result := risktier.Classify(risktier.Input{Map: inputs.Map, MapPresent: inputs.MapPresent, Paths: inputs.Paths, ChangedLines: inputs.ChangedLines})
	tier := &workerapi.RiskTier{Tier: result.Tier, Reason: string(result.Reason), Detail: result.Detail, ChangedLines: result.ChangedLines, MaxChangedLines: result.MaxChangedLines, OverLimit: result.OverLimit, ChangesPolicy: result.ChangesPolicy, MapCommit: inputs.MapCommit}
	if c.Redact != nil {
		tier.Detail = c.Redact(tier.Detail)
	}
	if len(tier.Detail) > 300 {
		tier.Detail = tier.Detail[:300]
	}
	if tier.Tier != "" {
		c.activity(fmt.Sprintf("Risk tier %s from the map at %.12s; %d changed lines", tier.Tier, tier.MapCommit, tier.ChangedLines))
	} else {
		c.activity(fmt.Sprintf("No risk tier from the map at %.12s: %s", tier.MapCommit, tier.Reason))
	}
	return tier, nil
}
