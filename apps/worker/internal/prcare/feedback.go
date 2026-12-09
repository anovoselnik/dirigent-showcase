package prcare

import (
	"context"
	"errors"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// respond publishes one reply or guidance request. Addressed replies share the
// pass's verification, so the verify command runs at most once on currentHead.
func (c MaintenanceController) respond(ctx context.Context, task MaintenanceTask, lease *workspace.Lease, feedback *githubapi.FeedbackContext, proposal agenthost.CareProposal, currentHead, base string, verify *verification, checkSpec func(context.Context) error) (workerapi.Outcome, error) {
	feedbackTask, ok := task.(interface {
		ExecuteFeedback(context.Context, workerapi.FeedbackReply, workerapi.FeedbackExecutor) (*workerapi.EffectResult, error)
	})
	if !ok || feedback == nil || c.FeedbackExecutor == nil {
		return c.blocked("Feedback controller is not configured")
	}
	var item *githubapi.Feedback
	for i := range feedback.Items {
		if feedback.Items[i].Target == proposal.Target {
			item = &feedback.Items[i]
			break
		}
	}
	// The PR-level slot only carries needs-human findings; a reply to it has
	// nothing to answer, so it is skipped rather than parking the PR.
	if item != nil && item.Source == "pr" && proposal.Kind != "guidance" {
		return workerapi.Outcome{}, nil
	}
	// A resolved finding thread is closed and needs no reply.
	if item != nil && item.Finding != "" && item.Resolved {
		return workerapi.Outcome{}, nil
	}
	if item == nil || !item.CanRespond {
		return c.blocked("Feedback target is unavailable or its author is not allowed")
	}
	// An answered finding whose thread is still open is completed below
	// without posting its reply again.
	if item.Responded && (item.Finding == "" || proposal.Kind == "guidance") {
		return workerapi.Outcome{}, nil
	}
	if err := lease.CheckHead(ctx, currentHead); err != nil {
		return c.blocked("Reply requires an unchanged published workspace; propose and verify the repair first")
	}
	body := proposal.Body
	kind := "reply"
	disposition := ""
	if proposal.Kind != "guidance" && item.Finding != "" {
		disposition = proposal.Disposition
	}
	if proposal.Kind == "guidance" {
		kind = "guidance"
	} else {
		if proposal.Disposition != "addressed" && proposal.Disposition != "declined" {
			return c.blocked("Feedback reply requires an addressed or declined classification")
		}
		if proposal.Disposition == "addressed" {
			if c.VerifyCommand == "" {
				body += "\n\nFixing commit: " + currentHead
			} else {
				_, blocked, err := c.check(ctx, verify, lease, "Feedback")
				if err != nil {
					return workerapi.Outcome{}, err
				}
				if blocked != nil {
					return *blocked, nil
				}
				if err := lease.CheckHead(ctx, currentHead); err != nil {
					return c.blocked("Feedback verification changed the published tree")
				}
				body += "\n\nVerified commit: " + currentHead + "\nPassed the verify command: " + verificationCommand(c.VerifyCommand)
			}
		}
	}
	if err := checkSpec(ctx); err != nil {
		return workerapi.Outcome{}, err
	}
	c.stage("responding_to_feedback")
	result, err := feedbackTask.ExecuteFeedback(ctx, workerapi.FeedbackReply{Target: proposal.Target, Kind: kind, Body: body, HeadSHA: currentHead, BaseSHA: base, Disposition: disposition}, specCheckedFeedback{FeedbackExecutor: c.FeedbackExecutor, check: checkSpec})
	if err != nil {
		return workerapi.Outcome{}, err
	}
	if result == nil || result.Status != "succeeded" {
		return c.blocked("Feedback response remains unconfirmed")
	}
	out := workerapi.Outcome{EffectApplied: true, EffectHead: currentHead}
	if kind == "guidance" {
		out.Summary = "Guidance requested; waiting for a human answer"
		action := "Reply in the feedback thread or link the guidance comment in your answer"
		if result.ProviderIdentity != "" {
			action += ": " + result.ProviderIdentity
		}
		out.Handoff = &workerapi.Handoff{Summary: out.Summary, UnresolvedAction: action}
	}
	return out, nil
}

// completeAnsweredFindings resolves the threads of Review findings whose
// addressed or declined reply was published by an earlier pass that stopped
// before resolving them. The reply is recognized by its marker and not posted
// again.
func (c MaintenanceController) completeAnsweredFindings(ctx context.Context, task MaintenanceTask, lease *workspace.Lease, feedback *githubapi.FeedbackContext, snapshot githubapi.PullRequestObservation, checkSpec func(context.Context) error) (bool, error) {
	if feedback == nil {
		return false, nil
	}
	feedbackTask, ok := task.(interface {
		ExecuteFeedback(context.Context, workerapi.FeedbackReply, workerapi.FeedbackExecutor) (*workerapi.EffectResult, error)
	})
	completed := false
	for i := range feedback.Items {
		item := &feedback.Items[i]
		if item.Finding == "" || !item.Responded || item.Resolved || !item.CanRespond {
			continue
		}
		if !ok || c.FeedbackExecutor == nil {
			return completed, errors.New("feedback controller is not configured")
		}
		if err := lease.CheckHead(ctx, snapshot.HeadSHA); err != nil {
			return completed, err
		}
		if err := checkSpec(ctx); err != nil {
			return completed, err
		}
		c.stage("responding_to_feedback")
		result, err := feedbackTask.ExecuteFeedback(ctx, workerapi.FeedbackReply{Target: item.Target, Kind: "reply", Body: "Resolve the answered review finding", HeadSHA: snapshot.HeadSHA, BaseSHA: snapshot.BaseSHA}, specCheckedFeedback{FeedbackExecutor: c.FeedbackExecutor, check: checkSpec})
		if err != nil {
			return completed, err
		}
		if result == nil || result.Status != "succeeded" {
			return completed, errors.New("finding thread resolution remains unconfirmed")
		}
		item.Resolved, item.CanRespond, completed = true, false, true
	}
	return completed, nil
}

type specCheckedFeedback struct {
	workerapi.FeedbackExecutor
	check func(context.Context) error
}

func (e specCheckedFeedback) PublishFeedback(ctx context.Context, t workerapi.ResourceTarget, p workerapi.FeedbackReply, marker string, auth workerapi.EffectAuthorization) (string, error) {
	original := auth.Check
	auth.Check = func(ctx context.Context) error {
		if original != nil {
			if err := original(ctx); err != nil {
				return err
			}
		}
		return e.check(ctx)
	}
	return e.FeedbackExecutor.PublishFeedback(ctx, t, p, marker, auth)
}
