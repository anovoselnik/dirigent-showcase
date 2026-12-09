package prcare

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// readyFactsReference marks the outcome evidence naming the facts a merge-ready
// conclusion was reached on. The next pass reads it back from the task's
// previous outcome.
const readyFactsReference = "merge-ready-facts:"

// readinessFingerprint identifies what a merge-ready conclusion depends on
// beyond the gates read from the snapshot: the head and base, the feedback
// care considered, the PR's requirements and the review decision.
func readinessFingerprint(snapshot githubapi.PullRequestObservation, spec githubapi.ResolvedCareContext, considered string) string {
	facts := struct {
		Head, Base, Feedback, Requirements string
		Decision                           *string
		ApprovalRequired                   bool
	}{Head: snapshot.HeadSHA, Base: snapshot.BaseSHA, Feedback: considered, Requirements: spec.RequirementsDigest}
	if snapshot.CareReview != nil {
		facts.Decision, facts.ApprovalRequired = snapshot.CareReview.Decision, snapshot.CareReview.ApprovalRequired
	}
	data, _ := json.Marshal(facts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func readinessEvidence(head, fingerprint string) workerapi.Evidence {
	return workerapi.Evidence{Kind: workerapi.EvidenceObservation, Result: workerapi.EvidenceInformational, Summary: fmt.Sprintf("Merge-ready at %.12s; head, base, feedback, requirements and review decision recorded", head), Reference: readyFactsReference + fingerprint}
}

// stillMergeReady reports the previous merge readiness again when nothing it
// depends on changed: the same head, base, feedback, requirements and review
// decision, and a snapshot that still passes every readiness gate. The PR then
// waits for the human merge decision without a new care pass or verify run.
func (c MaintenanceController) stillMergeReady(task MaintenanceTask, snapshot githubapi.PullRequestObservation, feedback *githubapi.FeedbackContext, fingerprint string) (workerapi.Outcome, bool) {
	previous, ok := task.(interface {
		PreviousMergeReadiness() *workerapi.MergeReadiness
		PreviousEvidence(string) []workerapi.Evidence
	})
	if !ok || snapshot.Draft {
		return workerapi.Outcome{}, false
	}
	readiness := previous.PreviousMergeReadiness()
	if readiness == nil || readiness.Decision != workerapi.MergeReady || readiness.HeadSHA != snapshot.HeadSHA {
		return workerapi.Outcome{}, false
	}
	recorded := previous.PreviousEvidence(readyFactsReference)
	if len(recorded) != 1 || recorded[0].Reference != readyFactsReference+fingerprint {
		return workerapi.Outcome{}, false
	}
	if snapshot.Checks.Failed > 0 || snapshot.Checks.Pending > 0 || snapshot.Reviews.ChangesRequested > 0 || snapshot.MergeState != "clean" || snapshot.Mergeable == nil || !*snapshot.Mergeable || !snapshot.CareReview.Ready(snapshot.HeadSHA, snapshot.BaseSHA) {
		return workerapi.Outcome{}, false
	}
	if feedback != nil {
		if feedback.OpenFindings() > 0 || feedback.WaitingForGuidance() != "" {
			return workerapi.Outcome{}, false
		}
		for _, item := range feedback.Items {
			if item.Finding != "" && item.Responded && !item.Resolved && item.CanRespond {
				return workerapi.Outcome{}, false
			}
		}
	}
	c.activity(fmt.Sprintf("Merge-ready at %.12s with unchanged head, base and feedback; waiting for a human merge decision without a new care pass", snapshot.HeadSHA))
	return workerapi.Outcome{
		Summary:        fmt.Sprintf("PR care: merge-ready at %.12s; head, base and feedback unchanged", snapshot.HeadSHA),
		MergeReadiness: readiness,
		Evidence:       []workerapi.Evidence{readinessEvidence(snapshot.HeadSHA, fingerprint)},
	}, true
}
