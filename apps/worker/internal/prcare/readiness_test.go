package prcare_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestReadyCareEmitsBoundedMaintenanceEvidence(t *testing.T) {
	root := testenv.TempDir(t)
	skill := filepath.Join(root, ".dirigent/skills/babysit-pr")
	os.MkdirAll(skill, 0700)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Review current spec and feedback"), 0600)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	mergeable := true
	request := prcare.Request{CheckBaseline: func(context.Context) error { return nil }, Task: devenv.Task{Workspace: root}, SpecReferences: []string{"spec:issue-51"}, SpecContext: "Resolved issue #51", Snapshot: githubapi.PullRequestObservation{Number: 90, Title: "Report readiness", URL: "https://github.com/acme/repo/pull/90", HeadSHA: head, BaseSHA: base, Mergeable: &mergeable, MergeState: "clean", CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: base, MergeState: "CLEAN"}}}
	result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Current reviews and threads cleared", Reference: "PR #90"}, {Kind: "observation", Summary: "Issue #51 requirements verified", Reference: "spec:issue-51"}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"Verified current diff against issue #51"}, Handoff: "Ready for human merge decision"}
	host := &fakeHost{result: agenthost.Result{Care: &result}}
	maintenance, _ := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{"repo:babysit-pr"}, Host: host})
	outcome, err := maintenance.Run(context.Background(), request)
	if err != nil || outcome.MergeReadiness == nil {
		t.Fatalf("maintenance=%+v err=%v", outcome, err)
	}
	first := outcome.MergeReadiness
	if first.HeadSHA != head || len(first.ResolvedSpecEvidence) != 1 || first.ReviewEvidence == "" || len(first.EvidenceVersion) != 64 || len(first.WorkflowFingerprint) != 64 {
		t.Fatalf("missing bounded evidence: %+v", first)
	}
	result.Handoff = "Equivalent wording in a later pass"
	outcome, err = maintenance.Run(context.Background(), request)
	if err != nil || outcome.MergeReadiness.EvidenceVersion != first.EvidenceVersion || outcome.MergeReadiness.WorkflowFingerprint != first.WorkflowFingerprint {
		t.Fatal("equivalent readiness changed deduplication identity")
	}
	// A moved target alone keeps the reviewed head's notification identity.
	moved := request
	movedBase := strings.Repeat("c", 40)
	movedReview := *request.Snapshot.CareReview
	moved.Snapshot.BaseSHA, movedReview.BaseSHA = movedBase, movedBase
	moved.Snapshot.CareReview = &movedReview
	result.BaseSHA = movedBase
	outcome, err = maintenance.Run(context.Background(), moved)
	result.BaseSHA = base
	if err != nil || outcome.MergeReadiness.EvidenceVersion != first.EvidenceVersion {
		t.Fatalf("target movement renewed the same head's notification: %v", err)
	}
	for _, name := range []string{"missing-spec", "invented-spec", "unresolved-spec", "missing-review", "missing-policy", "unresolved-thread", "proposal", "no-verification", "dirty-workspace"} {
		t.Run(name, func(t *testing.T) {
			changed := result
			local := request
			switch name {
			case "invented-spec":
				changed.Evidence = append([]agenthost.CareEvidence{}, changed.Evidence...)
				changed.Evidence[1].Reference = "spec:invented"
			case "unresolved-spec":
				local.SpecReferences = nil
			case "missing-spec":
				changed.Evidence = changed.Evidence[:1]
			case "missing-review":
				changed.Evidence = changed.Evidence[1:]
			case "missing-policy":
				local.Snapshot.CareReview = nil
			case "unresolved-thread":
				review := *local.Snapshot.CareReview
				review.UnresolvedThreads = 1
				local.Snapshot.CareReview = &review
			case "proposal":
				changed.Proposals = []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "90", Body: "Still needs repair"}}
			case "dirty-workspace":
				local.CheckBaseline = func(context.Context) error { return errors.New("workspace changed") }
			case "no-verification":
				changed.Verification = []string{}
			}
			host.result.Care = &changed
			if outcome, err := maintenance.Run(context.Background(), local); err == nil || outcome.MergeReadiness != nil {
				t.Fatalf("incomplete ready accepted: %+v %v", outcome, err)
			}
		})
	}
}

// The seam script checks the actual Rails notification row after both reports.
func TestReadyCareAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_V1_READY_TEST") == "" {
		t.Skip("requires sequential real Rails fixture")
	}
	root := testenv.TempDir(t)
	skill := filepath.Join(root, ".dirigent/skills/babysit-pr")
	os.MkdirAll(skill, 0700)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Review current spec and feedback"), 0600)
	project, _ := strconv.ParseInt(os.Getenv("WORKER_V1_PROJECT_ID"), 10, 64)
	client, err := workerapi.NewClient(os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{Execution: workerapi.NewExecution("test worker"), ProjectID: project, ClientName: "readiness-seam", ClientVersion: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Release(context.Background()) })
	if err := session.Heartbeat(context.Background(), "busy"); err != nil {
		t.Fatal(err)
	}
	number := int64(66)
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: session.RepositoryFullName()}
	for range 2 {
		control, err := session.TaskControl(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		claim, err := session.StartTask(context.Background(), target, control, previousCareTask(control, *target.Number))
		if err != nil {
			t.Fatal(err)
		}
		head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
		if err := claim.ObserveCare(context.Background(), head, false); err != nil {
			t.Fatal(err)
		}
		mergeable := true
		host := &fakeHost{result: agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Current reviews and threads cleared", Reference: "PR #66"}, {Kind: "observation", Summary: "Current requirements verified", Reference: "spec:PR-66"}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"Verified current implementation"}, Handoff: "Ready for human merge decision"}}}
		runner, err := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{"repo:babysit-pr"}, Host: host})
		if err != nil {
			t.Fatal(err)
		}
		request := prcare.Request{Task: devenv.Task{Workspace: root}, SpecReferences: []string{"spec:PR-66"}, SpecContext: "Current PR requirements", CheckBaseline: func(context.Context) error { return nil }, Snapshot: githubapi.PullRequestObservation{Number: number, Title: "Readiness seam", URL: "https://github.com/" + target.Repository + "/pull/66", HeadSHA: head, BaseSHA: base, Mergeable: &mergeable, MergeState: "clean", CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: base, MergeState: "CLEAN"}}}
		outcome, err := runner.Run(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		if outcome.MergeReadiness == nil {
			t.Fatal("production runner omitted notification evidence")
		}
		// Production reports a merge-ready PR as a handed-off wait.
		fresh, err := claim.Revalidate(context.Background(), workerapi.RevalidatorFunc(func(context.Context, workerapi.ResourceTarget) error { return nil }))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fresh.Wait(context.Background(), "Merge-ready; waiting for a human merge decision", time.Now().Add(15*time.Minute), outcome); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadyCareAcceptsInformationalFindings(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	mergeable := true
	codeRabbit := githubapi.Feedback{Target: "comment:skip", Source: "conversation", FeedbackComment: githubapi.FeedbackComment{ID: "skip", Body: "Review skipped"}}
	codeRabbit.Author.Type, codeRabbit.Author.Login = "Bot", "coderabbitai"
	for _, name := range []string{"empty", "informational", "pr-234", "actionable-repair", "actionable-guidance", "awaiting-guidance"} {
		t.Run(name, func(t *testing.T) {
			root := testenv.TempDir(t)
			request := prcare.Request{CheckBaseline: func(context.Context) error { return nil }, Task: devenv.Task{Workspace: root}, SpecReferences: []string{"spec:issue-234"}, Feedback: &githubapi.FeedbackContext{Items: []githubapi.Feedback{}}, Snapshot: githubapi.PullRequestObservation{Number: 234, HeadSHA: head, BaseSHA: base, Mergeable: &mergeable, MergeState: "clean", Checks: githubapi.CheckSummary{Successful: 3}, CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: base, MergeState: "CLEAN"}}}
			result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Current reviews and threads cleared", Reference: "PR #234"}, {Kind: "observation", Summary: "Issue requirements verified", Reference: "spec:issue-234"}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"go vet ./... && go test ./... passed"}, Handoff: "Ready for human merge decision"}
			switch name {
			case "informational":
				result.Findings = []string{"No actionable findings: current head satisfies the issue"}
			case "pr-234":
				// CI green and branch clean; the notes only explain why nothing remains to do.
				request.Feedback.Items = []githubapi.Feedback{codeRabbit, {Target: "pr", Source: "pr", CanRespond: true, FeedbackComment: githubapi.FeedbackComment{ID: "pr", Body: "Needs-human findings from this PR review"}}}
				result.Findings = []string{"No actionable findings: CI is green, the branch is clean and the spec is verified", "CodeRabbit skip notice cannot be responded to"}
			case "actionable-repair":
				result.Findings = []string{"Handler ignores the configured timeout"}
				result.Proposals = []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "234", Body: "Honor the configured timeout"}}
			case "actionable-guidance":
				result.Findings = []string{"Expected retry behavior is ambiguous"}
				result.Proposals = []agenthost.CareProposal{{Kind: "guidance", Disposition: "none", Target: "pr", Body: "Which retry behavior is expected?"}}
			case "awaiting-guidance":
				request.Feedback.Items = []githubapi.Feedback{{Target: "pr", Source: "pr", CanRespond: true, Guidance: "https://github.com/acme/repo/pull/234#issuecomment-1"}}
				result.Findings = []string{"Expected retry behavior awaits a human answer"}
			}
			maintenance, err := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{"builtin:babysit-pr"}, Host: &fakeHost{result: agenthost.Result{Care: &result}}})
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := maintenance.Run(context.Background(), request)
			accepted := name == "empty" || name == "informational" || name == "pr-234"
			if accepted && (err != nil || outcome.MergeReadiness == nil) {
				t.Fatalf("ready conclusion rejected: outcome=%+v err=%v", outcome, err)
			}
			var invalid *prcare.InvalidConclusion
			if !accepted && (!errors.As(err, &invalid) || outcome.MergeReadiness != nil) {
				t.Fatalf("actionable finding reached readiness: outcome=%+v err=%v", outcome, err)
			}
		})
	}
}

func TestDraftReviewReadyGateDoesNotRequireHumanApproval(t *testing.T) {
	for _, mode := range []string{"review-required", "null-decision", "pending", "failed", "worker-blocker", "missing-review", "missing-spec", "needs-human", "changed-head", "unresolved-thread", "human-changes"} {
		t.Run(mode, func(t *testing.T) {
			root := testenv.TempDir(t)
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			decision := "REVIEW_REQUIRED"
			mergeable := true
			review := &githubapi.CareReview{HeadSHA: head, BaseSHA: base, Decision: &decision, ApprovalRequired: true, MergeState: "BLOCKED"}
			request := prcare.Request{Task: devenv.Task{Workspace: root}, CheckBaseline: func(context.Context) error { return nil }, SpecReferences: []string{"spec:143"}, Snapshot: githubapi.PullRequestObservation{Number: 143, HeadSHA: head, BaseSHA: base, Draft: true, Mergeable: &mergeable, MergeState: "blocked", CareReview: review}}
			result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Worker review passed", Reference: "PR #143"}, {Kind: "observation", Summary: "Spec passed", Reference: "spec:143"}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"tests passed"}, Handoff: "Request human review"}
			switch mode {
			case "null-decision":
				review.Decision = nil
			case "pending":
				request.Snapshot.Checks.Pending = 1
			case "failed":
				request.Snapshot.Checks.Failed = 1
			case "worker-blocker":
				result.Findings = []string{"Missing acceptance criterion"}
				result.Proposals = []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "143", Body: "Implement the missing acceptance criterion"}}
			case "missing-review":
				result.Evidence = result.Evidence[1:]
			case "missing-spec":
				result.Evidence = result.Evidence[:1]
			case "needs-human":
				result.Outcome = "needs_human"
				result.Handoff = "Choose behavior"
			case "changed-head":
				result.HeadSHA = strings.Repeat("c", 40)
			case "unresolved-thread":
				review.UnresolvedThreads = 1
			case "human-changes":
				decision = "CHANGES_REQUESTED"
			}
			runner, err := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{"builtin:babysit-pr"}, Host: &fakeHost{result: agenthost.Result{Care: &result}}})
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := runner.Run(context.Background(), request)
			allowed := mode == "review-required" || mode == "null-decision" || mode == "needs-human"
			if allowed && err != nil || !allowed && err == nil {
				t.Fatalf("outcome=%+v err=%v", outcome, err)
			}
			if outcome.MergeReadiness != nil {
				t.Fatal("draft generated merge-ready notification")
			}
			if review.Ready(head, base) {
				t.Fatal("human merge approval gate was weakened")
			}
		})
	}
}

// A review with no needs-human findings reaches ready even when the provider
// mentions the PR-level slot; guidance against the slot stays a real action.
func TestReviewSlotReplyDoesNotBlockReadiness(t *testing.T) {
	root := testenv.TempDir(t)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	slot := strings.Repeat("d", 64)
	mergeable := true
	feedback := &githubapi.FeedbackContext{Items: []githubapi.Feedback{{Target: slot, Source: "pr", CanRespond: true, FeedbackComment: githubapi.FeedbackComment{ID: "pr", URL: "https://github.com/acme/repo/pull/90", Body: "Needs-human findings from this PR review"}}}}
	request := prcare.Request{Feedback: feedback, CheckBaseline: func(context.Context) error { return nil }, Task: devenv.Task{Workspace: root}, SpecReferences: []string{"spec:issue-51"}, SpecContext: "Resolved issue #51", Snapshot: githubapi.PullRequestObservation{Number: 90, Title: "Report readiness", URL: "https://github.com/acme/repo/pull/90", HeadSHA: head, BaseSHA: base, Mergeable: &mergeable, MergeState: "clean", CareReview: &githubapi.CareReview{HeadSHA: head, BaseSHA: base, MergeState: "CLEAN"}}}
	result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "ready", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Current reviews and threads cleared", Reference: "PR #90"}, {Kind: "observation", Summary: "Issue #51 requirements verified", Reference: "spec:issue-51"}}, Proposals: []agenthost.CareProposal{{Kind: "reply_feedback", Disposition: "declined", Target: slot, Body: "No needs-human findings"}}, Verification: []string{"Verified current diff against issue #51"}, Handoff: "Ready for human merge decision"}
	host := &fakeHost{result: agenthost.Result{Care: &result}}
	runner, err := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{"builtin:babysit-pr"}, Host: host})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := runner.Run(context.Background(), request)
	if err != nil || outcome.MergeReadiness == nil || outcome.Care == nil || len(outcome.Care.ProposedEffects) != 0 {
		t.Fatalf("slot reply blocked readiness: %+v %v", outcome, err)
	}
	if !strings.Contains(host.request.Prompt, "Never reply_feedback to it") {
		t.Fatal("prompt does not explain the PR-level slot")
	}
	result.Outcome, result.Handoff = "needs_human", "Retry limit needs a decision"
	result.Proposals = []agenthost.CareProposal{{Kind: "guidance", Disposition: "none", Target: slot, Body: "Which retry limit is intended?"}}
	outcome, err = runner.Run(context.Background(), request)
	if err != nil || outcome.Care == nil || len(outcome.Care.ProposedEffects) != 1 || outcome.Care.ProposedEffects[0].Target != slot {
		t.Fatalf("slot guidance was dropped: %+v %v", outcome, err)
	}
}
