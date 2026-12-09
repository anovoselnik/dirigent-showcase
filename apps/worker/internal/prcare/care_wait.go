package prcare

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// careWaitReference marks the outcome evidence naming the facts a care pass
// ended on without a repair while a human answer, a push or a check change is
// needed to make progress. The next pass reads it back from the task's
// previous outcome, and Rails treats an attempt that ends on the same facts it
// started from as a passive recheck.
const careWaitReference = "care-wait-facts:"

// careWaitFingerprint identifies what another care turn would reason from: the
// head and base, every check result, the feedback care considered and the open
// guidance requests. Any change, such as a human answer, a push or a rerun,
// changes it.
func careWaitFingerprint(snapshot githubapi.PullRequestObservation, considered string, guidance []string) string {
	checks := make([]string, 0, len(snapshot.CheckDetails))
	for _, check := range snapshot.CheckDetails {
		conclusion := ""
		if check.Conclusion != nil {
			conclusion = *check.Conclusion
		}
		checks = append(checks, fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s", check.ID, check.Name, check.HeadSHA, check.Status, conclusion))
	}
	slices.Sort(checks)
	facts := struct {
		Head, Base, Feedback string
		Checks, Guidance     []string
	}{Head: snapshot.HeadSHA, Base: snapshot.BaseSHA, Feedback: considered, Checks: checks, Guidance: guidance}
	data, _ := json.Marshal(facts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func careWaitEvidence(head, fingerprint string) workerapi.Evidence {
	return workerapi.Evidence{Kind: workerapi.EvidenceObservation, Result: workerapi.EvidenceInformational, Summary: fmt.Sprintf("Care pass ended without a repair at %.12s; head, checks, feedback and guidance requests recorded", head), Reference: careWaitReference + fingerprint}
}

// careWaitAction names what a parked PR waits for.
func careWaitAction(guidance []string) string {
	if len(guidance) > 0 {
		return "Waiting for a human answer to " + strings.Join(guidance, ", ")
	}
	return "Failed checks, feedback and head are unchanged since the last care pass ended without a repair; push, rerun checks or comment to continue"
}

// parkCareWait records the facts a care turn without an applied effect ended
// on while checks failed. A turn that leaves a guidance request unanswered
// parks the PR on that human, whatever outcome the agent chose; the next
// care turn waits for an answer, a push or a check change.
func parkCareWait(out *workerapi.Outcome, head, fingerprint string, guidance []string) {
	if fingerprint == "" || out.EffectApplied {
		return
	}
	out.Evidence = append(out.Evidence, careWaitEvidence(head, fingerprint))
	if len(guidance) > 0 && (out.Handoff == nil || out.Handoff.UnresolvedAction == "") {
		out.MergeReadiness = nil
		out.Summary = "PR care is waiting for a human answer to its guidance request"
		action := careWaitAction(guidance)
		if len(action) > 300 {
			action = action[:300]
		}
		out.Handoff = &workerapi.Handoff{Summary: out.Summary, UnresolvedAction: action}
	}
}

// stillWaiting parks the PR again without a care turn when the previous pass
// ended without a repair on the same head, check results, feedback and open
// guidance requests. Another turn would only reach the same conclusion.
func (c MaintenanceController) stillWaiting(task MaintenanceTask, head, fingerprint string, guidance []string) (workerapi.Outcome, bool) {
	previous, ok := task.(interface {
		PreviousEvidence(string) []workerapi.Evidence
	})
	if !ok || fingerprint == "" {
		return workerapi.Outcome{}, false
	}
	recorded := previous.PreviousEvidence(careWaitReference)
	if len(recorded) != 1 || recorded[0].Reference != careWaitReference+fingerprint {
		return workerapi.Outcome{}, false
	}
	c.activity(fmt.Sprintf("Head %.12s, checks, feedback and guidance requests are unchanged since the last care pass ended without a repair; waiting without a new care turn", head))
	out, _ := c.blocked(careWaitAction(guidance))
	out.Evidence = []workerapi.Evidence{careWaitEvidence(head, fingerprint)}
	return out, true
}
