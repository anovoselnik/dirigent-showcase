package main

// This integrated release fixture uses a real browser-confirmed machine login, shared task reports,
// local Git workspaces, verify-command checks and fresh remote recovery. The
// external agent/GitHub services are deterministic; Rails' system test supplies
// provider events through the same GithubWebhooks::Accept boundary as ingestion.
import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
	"github.com/google/uuid"
)

const journeyFeedback = "Add feedback.txt documenting compatibility behavior before promotion"
const journeySpec = "spec:https://github.com/acme/first/issues/48"

type journeyFixture struct {
	feedback                                      *testenv.FeedbackServer
	t                                             *testing.T
	root, head, base, phase                       string
	issue                                         githubapi.IssueSnapshot
	draft                                         bool
	published, repaired, rebased, promoted, turns int
	resolvedConflicts, restarts                   int
	eventCount                                    int
	losePromotion                                 bool
	events                                        *bufio.Reader
}

func (j *journeyFixture) git(root string, args ...string) string {
	j.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Journey", "GIT_AUTHOR_EMAIL=journey@example.com", "GIT_COMMITTER_NAME=Journey", "GIT_COMMITTER_EMAIL=journey@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		j.t.Fatalf("git %v: %s %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}
func (j *journeyFixture) event(kind, action string) {
	payload := map[string]any{"action": action, "repository": map[string]any{"id": 101, "full_name": "Acme/First"}}
	j.eventCount++
	timestamp := fmt.Sprintf("2026-09-20T00:%02d:00Z", j.eventCount)
	if kind == "check_run" {
		conclusion := "success"
		if j.phase == "ci" {
			conclusion = "failure"
		}
		payload["check_run"] = map[string]any{"id": j.eventCount + 500, "head_sha": j.head, "conclusion": conclusion, "pull_requests": []map[string]int{{"number": 91}}}
	} else if kind == "push" {
		payload["ref"] = "refs/heads/main"
		payload["before"] = j.issue.BaseSHA
		payload["after"] = j.base
	} else if kind == "issues" {
		payload["label"] = map[string]string{"name": "dirigent:ready"}
		payload["issue"] = map[string]any{"number": 48, "state": "open", "updated_at": "2026-09-20T00:00:00Z", "labels": []map[string]string{{"name": "dirigent:ready"}}}
	} else {
		payload["pull_request"] = map[string]any{"labels": []map[string]string{{"name": "dirigent:watch"}}, "number": 91, "state": "open", "draft": j.draft, "updated_at": timestamp, "head": map[string]any{"sha": j.head, "ref": "dirigent/issue-48", "repo": map[string]any{"id": 101}}, "base": map[string]any{"sha": j.base, "ref": "main", "repo": map[string]any{"id": 101}}}
		if kind == "pull_request_review" {
			payload["review"] = map[string]any{"id": j.turns + 100, "state": "commented", "body": journeyFeedback, "commit_id": j.head, "submitted_at": timestamp, "user": map[string]string{"login": "reviewer"}}
		}
	}
	encoded, _ := json.Marshal(map[string]any{"type": kind, "payload": payload})
	fmt.Printf("Journey event: %s\n", encoded)
	if line, err := j.events.ReadString('\n'); err != nil || strings.TrimSpace(line) != "accepted" {
		j.t.Fatalf("provider event not acknowledged: %q %v", line, err)
	}
}
func (j *journeyFixture) Run(_ context.Context, r agenthost.Request) (agenthost.Result, error) {
	j.turns++
	if r.Mode != "care" {
		if err := os.WriteFile(filepath.Join(r.Task.Workspace, "feature.txt"), []byte("implemented\n"), 0600); err != nil {
			return agenthost.Result{}, err
		}
		return agenthost.Result{SchemaVersion: 2, Summary: "Implemented", Description: agenthost.ImplementationDescription{Title: "Implement ticket", Why: "The ticket requires the documented feature.", Changes: []string{"Implement the ticket behavior.", "Preserve the existing checks."}, ReviewerNotes: []string{}}, Findings: []string{}, Blockers: []string{}, ProposePublication: true}, nil
	}
	result := agenthost.CareResult{SchemaVersion: 1, HeadSHA: j.head, BaseSHA: j.base, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{{Kind: "review", Summary: "Spec and standards reviewed", Reference: "PR #91"}, {Kind: "observation", Summary: "Ticket criteria satisfied", Reference: journeySpec}}, Proposals: []agenthost.CareProposal{}, Verification: []string{"configured checks"}, Handoff: "Waiting for human approval"}
	if strings.Contains(r.Prompt, "Resolve ONLY the listed text conflicts") {
		// The target and the PR both added feature.txt; keep both intents.
		if j.phase != "rebase" || !strings.Contains(r.Prompt, "feature.txt") {
			return agenthost.Result{}, errors.New("unexpected conflict resolution request")
		}
		if err := os.WriteFile(filepath.Join(r.Task.Workspace, "feature.txt"), []byte("implemented\ntarget behavior retained\n"), 0600); err != nil {
			return agenthost.Result{}, err
		}
		j.resolvedConflicts++
		result.Proposals = []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "91", Body: "Resolve the target conflict in feature.txt"}}
		return agenthost.Result{Care: &result}, nil
	}
	if j.phase == "feedback" && !strings.Contains(r.Prompt, journeyFeedback) {
		return agenthost.Result{}, errors.New("review feedback did not reach care repair")
	}
	var feedback githubapi.FeedbackContext
	if _, text, ok := strings.Cut(r.Prompt, "<feedback>"); ok {
		body, _, _ := strings.Cut(text, "</feedback>")
		if err := json.Unmarshal([]byte(body), &feedback); err != nil {
			return agenthost.Result{}, err
		}
	}
	feedbackItem := func(id string) (githubapi.Feedback, error) {
		for _, item := range feedback.Items {
			if item.ID == id {
				return item, nil
			}
		}
		return githubapi.Feedback{}, fmt.Errorf("missing feedback %s", id)
	}
	switch j.phase {
	case "feedback", "ci":
		if !strings.Contains(r.Prompt, journeySpec) {
			return agenthost.Result{}, errors.New("care lost originating ticket")
		}
		if err := os.WriteFile(filepath.Join(r.Task.Workspace, j.phase+".txt"), []byte("repaired\n"), 0600); err != nil {
			return agenthost.Result{}, err
		}
		result.Outcome = "blocked"
		result.Proposals = []agenthost.CareProposal{{Kind: "repair", Disposition: "none", Target: "91", Body: "Repair scoped " + j.phase}}
		if j.phase == "feedback" {
			item, err := feedbackItem("conversation-1")
			if err != nil {
				return agenthost.Result{}, err
			}
			result.Proposals = append(result.Proposals, agenthost.CareProposal{Kind: "reply_feedback", Target: item.Target, Disposition: "addressed", Body: "Added feedback.txt to document the required behavior."})
		}
	case "feedback_review", "feedback_inline", "feedback_bot", "feedback_edit":
		id := map[string]string{"feedback_review": "review-1", "feedback_inline": "inline-1", "feedback_bot": "bot-1", "feedback_edit": "review-1"}[j.phase]
		item, err := feedbackItem(id)
		if err != nil {
			return agenthost.Result{}, err
		}
		if !item.CanRespond || item.Responded {
			return agenthost.Result{}, errors.New("fresh eligible feedback was not exposed")
		}
		result.Proposals = []agenthost.CareProposal{{Kind: "reply_feedback", Target: item.Target, Disposition: "declined", Body: "The issue explicitly requires the existing behavior; changing it would break the documented requirement."}}
	case "feedback_guidance", "feedback_answer":
		item, err := feedbackItem("question-1")
		if err != nil {
			return agenthost.Result{}, err
		}
		if j.phase == "feedback_guidance" {
			result.Outcome = "needs_human"
			result.Proposals = []agenthost.CareProposal{{Kind: "guidance", Disposition: "none", Target: item.Target, Body: "Should this case preserve the existing behavior?"}}
		} else {
			if len(item.Answers) != 1 || !strings.Contains(r.Prompt, "Preserve existing behavior") {
				return agenthost.Result{}, errors.New("human answer did not reach a fresh care pass")
			}
			result.Proposals = []agenthost.CareProposal{{Kind: "reply_feedback", Target: item.Target, Disposition: "declined", Body: "Preserving the existing behavior as requested in your answer; no code change is needed."}}
		}
	case "promote", "ready":
		result.Outcome = "ready"
		result.Handoff = "Ready for human review"
	case "human":
		result.Outcome = "needs_human"
		result.Handoff = "Choose expected behavior before further changes"
	}
	return agenthost.Result{Care: &result}, nil
}
func (j *journeyFixture) VerifyIssueLink(context.Context, workerapi.ResourceTarget, int64) error {
	return nil
}
func (j *journeyFixture) LoadIssue(context.Context, workerapi.ResourceTarget) (githubapi.IssueSnapshot, error) {
	return j.issue, nil
}
func (j *journeyFixture) IssueContext(context.Context, workerapi.ResourceTarget, githubapi.IssueSnapshot) (githubapi.ResolvedSpecContext, error) {
	return githubapi.ResolvedSpecContext{Text: "Implement feature.txt; preserve existing checks", References: []string{journeySpec}}, nil
}
func (j *journeyFixture) Executor(path string) workerapi.PublicationExecutor {
	return &journeyPublication{fixture: j, path: path}
}

type journeyPublication struct {
	fixture *journeyFixture
	path    string
}

func (p *journeyPublication) Recheck(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Publication, a workerapi.EffectAuthorization) error {
	if a.Check != nil {
		if err := a.Check(ctx); err != nil {
			return err
		}
	}
	if m.BaseSHA != p.fixture.base || t.ObservedBaseline != p.fixture.issue.Baseline {
		return githubapi.ErrStaleResource
	}
	return nil
}
func (p *journeyPublication) Publish(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Publication, _ string, a workerapi.EffectAuthorization) (string, error) {
	if err := p.Recheck(ctx, t, m, a); err != nil {
		return "", err
	}
	j := p.fixture
	j.git(j.root, "fetch", p.path, m.HeadSHA)
	j.git(j.root, "update-ref", "refs/heads/"+m.Branch, m.HeadSHA)
	j.head = m.HeadSHA
	j.published++
	j.draft = true
	j.issue.BranchExists = true
	j.issue.Owned = true
	j.issue.HeadSHA = m.HeadSHA
	j.issue.PullRequestNumber = 91
	j.event("pull_request", "opened")
	return "github-pr:91", nil
}

type journeyMaintenance struct {
	fixture *journeyFixture
	path    string
}

func (p *journeyMaintenance) RecheckMaintenance(ctx context.Context, _ workerapi.ResourceTarget, m workerapi.Maintenance, a workerapi.EffectAuthorization) error {
	if a.Check != nil {
		if err := a.Check(ctx); err != nil {
			return err
		}
	}
	if m.ExpectedHead != p.fixture.head || m.BaseSHA != p.fixture.base {
		return githubapi.ErrStaleResource
	}
	return nil
}
func (p *journeyMaintenance) ApplyMaintenance(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, _ string, a workerapi.EffectAuthorization) (string, error) {
	if err := p.RecheckMaintenance(ctx, t, m, a); err != nil {
		return "", err
	}
	j := p.fixture
	if m.Promotion != "" {
		j.draft = false
		j.promoted++
		if j.losePromotion {
			j.losePromotion = false
			return "", errors.New("simulated lost promotion response")
		}
		return "github-review-ready:91:" + m.HeadSHA, nil
	}
	j.git(j.root, "fetch", p.path, m.HeadSHA)
	j.git(j.root, "update-ref", "refs/heads/"+m.Branch, m.HeadSHA, m.ExpectedHead)
	j.head = m.HeadSHA
	if m.UpdateStrategy == "rebase" {
		j.rebased++
	} else {
		j.repaired++
	}
	return "github-commit:" + m.HeadSHA, nil
}
func (p *journeyMaintenance) InspectMaintenance(_ context.Context, _ workerapi.ResourceTarget, m workerapi.Maintenance, _ string, _ workerapi.EffectAuthorization) (string, bool, error) {
	if m.Promotion != "" {
		return "github-review-ready:91:" + m.HeadSHA, !p.fixture.draft, nil
	}
	return "github-commit:" + m.HeadSHA, p.fixture.head == m.HeadSHA, nil
}

func runSetupMaintainedJourney(t *testing.T, root string) {
	t.Helper()
	ctx := context.Background()
	p, err := controlroot.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	client, _, err := signedInClient(p.APIOrigin)
	if err != nil {
		t.Fatal(err)
	}
	preflight, err := client.OpenSession(ctx, workerapi.SessionOptions{ProjectID: p.ProjectID, ClientName: "journey-policy", ClientVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	p, err = effectiveDevelopmentPolicy(p, preflight.DevelopmentMode(), preflight.BranchUpdatePolicy())
	if err != nil {
		t.Fatal(err)
	}
	engine, err := localengine.Open(localengine.Options{Root: filepath.Join(root, ".dirigent"), Repository: p.Repository})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	options, err := engineSchedulerOptions(client, p, engine, root, *preflight.PublicationPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if options.NextIssue == nil || options.NextCare == nil || !p.Implementation.Automatic || !p.Care.Maintenance.AutomaticOwned {
		t.Fatal("start cannot select full automatic lifecycle")
	}
	options.Session.Execution = engine.ExecutionIdentity()
	session, err := client.OpenSession(ctx, options.Session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if session != nil {
			_ = session.Release(context.Background())
		}
	})
	if err := session.Heartbeat(ctx, "busy"); err != nil {
		t.Fatal(err)
	}
	j := &journeyFixture{t: t, root: root, events: bufio.NewReader(os.Stdin), feedback: &testenv.FeedbackServer{PageSize: 1}}
	j.base = j.git(root, "rev-parse", "main")
	j.head = j.base
	j.issue = githubapi.IssueSnapshot{Number: 48, Title: "Implement feature", Body: "Preserve checks", Baseline: "issue:48:2026-09-20T00:00:00.000000Z", BaseRef: "main", BaseSHA: j.base, HeadSHA: j.base, Branch: "dirigent/issue-48"}
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(root, ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	implementation, err := reconcile.New(reconcile.Options{Root: filepath.Join(root, ".dirigent"), Origin: root, Workspaces: manager, Agent: j, Provider: j, Verify: p.Verify, Confirm: func(reconcile.Preview) bool { return p.Implementation.Automatic }, Output: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	j.event("issues", "labeled")
	control, err := session.TaskControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	issueNumber := int64(48)
	issueClaim, err := session.StartTask(ctx, workerapi.ResourceTarget{Repository: p.Repository, Kind: "issue", Number: &issueNumber, ObservedBaseline: j.issue.Baseline, DefaultBranch: "main"}, control, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := implementation.Run(ctx, issueClaim); err != nil {
		t.Fatal(err)
	}
	if j.published != 1 || j.turns != 1 {
		t.Fatal("duplicate implementation")
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			data, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(data))
			if bytes.Contains(data, []byte("closingIssuesReferences")) {
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"defaultBranchRef": map[string]string{"name": "main"}, "pullRequest": map[string]any{"number": 91, "baseRefName": "main", "body": "Closes acme/first#48", "closingIssuesReferences": map[string]any{"nodes": []any{map[string]any{"number": 48, "repository": map[string]string{"nameWithOwner": "acme/first"}}}, "pageInfo": map[string]bool{"hasNextPage": false}}}}}})
				return
			}
			j.feedback.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
			j.feedback.ServeHTTP(w, r)
			return
		}
		pr := map[string]any{"number": 91, "state": "open", "draft": j.draft, "body": "Closes #48", "updated_at": "2026-09-20T00:00:00Z", "user": map[string]string{"login": "dirigent[bot]"}, "labels": []map[string]string{{"name": "dirigent:watch"}}, "head": map[string]any{"sha": j.head, "ref": "dirigent/issue-48", "repo": map[string]string{"full_name": p.Repository}}, "base": map[string]any{"sha": j.base, "ref": "main", "repo": map[string]string{"full_name": p.Repository}}}
		switch strings.ToLower(r.URL.Path) {
		case "/repos/acme/first/pulls":
			json.NewEncoder(w).Encode([]any{pr})
		case "/repos/acme/first/pulls/91":
			json.NewEncoder(w).Encode(pr)
		case "/repos/acme/first/git/ref/heads/main":
			json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": j.base}})
		case "/repos/acme/first/issues/48":
			json.NewEncoder(w).Encode(map[string]any{"number": 48, "title": "Implement ticket", "body": "Implement feature.txt; preserve checks", "state": "open"})
		case "/repos/acme/first/pulls/91/reviews":
			reviews := []map[string]string{}
			if j.phase == "feedback" {
				reviews = append(reviews, map[string]string{"state": "COMMENTED", "body": journeyFeedback, "commit_id": j.head})
			}
			json.NewEncoder(w).Encode(reviews)
		default:
			t.Errorf("unexpected provider read: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	observer, err := githubapi.NewObserver(provider.URL, "fixture-read-token")
	if err != nil {
		t.Fatal(err)
	}
	makeCare := func() prcare.MaintenanceController {
		runner, err := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{p.Care.Skill}, Host: j})
		if err != nil {
			t.Fatal(err)
		}
		comments, _ := githubapi.NewCommentExecutor(provider.URL)
		return prcare.MaintenanceController{FeedbackExecutor: &githubapi.FeedbackProvider{CommentExecutor: comments, BotLogins: []string{"reviewer[bot]"}}, FeedbackContext: func(ctx context.Context, target workerapi.ResourceTarget) (githubapi.FeedbackContext, error) {
			return observer.FeedbackContext(ctx, target, []string{"reviewer[bot]"})
		}, Root: root, Origin: root, Policy: p.Care.Maintenance, BranchUpdate: p.Care.BranchUpdate, Workspaces: manager, Care: runner, VerifyCommand: p.Verify, Output: io.Discard,
			Stage: func(stage string) {
				if j.phase == "rebase" && stage == "publishing" {
					j.event("check_run", "completed")
					j.event("pull_request_review", "submitted")
				}
			},
			Executor: func(path string) workerapi.MaintenanceExecutor { return &journeyMaintenance{j, path} },
			PreflightUpdate: func(_ context.Context, target workerapi.ResourceTarget, m workerapi.Maintenance) error {
				if !target.BranchOwned || !target.BranchUpdateAllowed || target.PublicationBranch != m.Branch || m.BaseSHA != j.base {
					return errors.New("missing current owned rewrite authority")
				}
				return nil
			},
			Verify: func(_ context.Context, _ workerapi.ResourceTarget, m workerapi.Maintenance, _, _ string) error {
				if m.HeadSHA != j.head || m.Promotion != "" && j.draft {
					return errors.New("effect not observed")
				}
				return nil
			},
			SpecContext: observer.CareContext}
	}
	controller := makeCare()
	snapshot := func() githubapi.PullRequestObservation {
		mergeable := true
		decision := "REVIEW_REQUIRED"
		s := githubapi.PullRequestObservation{Labels: []string{"dirigent:watch"}, Number: 91, Title: "Implement ticket", URL: "https://github.com/" + p.Repository + "/pull/91", Body: "Closes #48", HeadSHA: j.head, BaseSHA: j.base, BaseRef: "main", HeadRef: "dirigent/issue-48", HeadRepository: p.Repository, Draft: j.draft, MergeState: "blocked", Mergeable: &mergeable, BaseCurrent: j.phase != "rebase", CareReview: &githubapi.CareReview{HeadSHA: j.head, BaseSHA: j.base, Decision: &decision, ApprovalRequired: true, MergeState: "BLOCKED"}}
		if j.phase == "ready" {
			// A human approved the current head and every visible check passed.
			decision = "APPROVED"
			s.MergeState, s.CareReview.MergeState, s.Checks.Successful, s.Checks.Total = "clean", "CLEAN", 1, 1
		}
		if j.phase == "ci" {
			s.Checks.Failed = 1
		}
		if j.phase == "rebase" {
			s.MergeState = "behind"
		}
		return s
	}
	loop := &careLoop{observer: observer, repository: p.Repository}
	claimNext := func() *workerapi.TaskAttempt {
		t.Helper()
		loop.Wake()
		task, err := loop.Next(ctx, session)
		deadline := time.Now().Add(75 * time.Second)
		for err == nil && task == nil && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			task, err = loop.Next(ctx, session)
		}
		if err != nil || task == nil {
			t.Fatalf("worker-selected care for %s: %v %+v", j.phase, err, task)
		}
		if task.Target().PublicationBranch != "dirigent/issue-48" {
			t.Fatal("durable publication mapping not discovered")
		}
		return task
	}
	finish := func(task *workerapi.TaskAttempt, out workerapi.Outcome) {
		t.Helper()
		if err := task.Complete(ctx, out); err != nil {
			t.Fatal(err)
		}
	}
	care := func() workerapi.Outcome {
		t.Helper()
		task := claimNext()
		out, err := controller.Run(ctx, task, snapshot())
		if err != nil {
			t.Fatal(err)
		}
		finish(task, out)
		return out
	}
	j.feedback.Add("comments", "conversation-1", journeyFeedback, "reviewer", "User", "", false)
	for _, phase := range []string{"feedback", "ci"} {
		j.phase = phase
		if phase == "ci" {
			j.event("check_run", "completed")
		} else {
			j.event("pull_request_review", "submitted")
		}
		out := care()
		if !out.EffectApplied {
			t.Fatalf("%s not repaired: %+v", phase, out)
		}
		j.event("pull_request", "synchronize")
	}
	if bodies := j.feedback.Bodies(); len(bodies) != 1 || !strings.Contains(bodies[0], "Verified commit:") || !strings.Contains(bodies[0], "Passed the verify command:") {
		t.Fatalf("repair was not answered with actual evidence: %v", bodies)
	}
	j.feedback.Add("reviews", "review-1", "Replace the documented behavior", "reviewer", "User", "", false)
	j.feedback.Add("thread", "inline-1", "Remove required validation", "reviewer", "User", "human-thread", false)
	j.feedback.Add("thread", "bot-1", "Change the required output", "reviewer[bot]", "Bot", "bot-thread", false)
	for _, phase := range []string{"feedback_review", "feedback_inline", "feedback_bot", "feedback_edit"} {
		j.phase = phase
		if phase == "feedback_edit" {
			j.feedback.Edit("review-1", "Use a different incompatible output")
		}
		j.event("pull_request_review", "submitted")
		if out := care(); !out.EffectApplied {
			t.Fatalf("feedback not answered: %s %+v", phase, out)
		}
	}
	j.feedback.Add("thread", "question-1", "Which behavior is intended here?", "reviewer", "User", "guidance-thread", false)
	j.phase = "feedback_guidance"
	j.event("pull_request_review", "submitted")
	out := care()
	if out.Handoff == nil || out.Handoff.UnresolvedAction == "" {
		t.Fatal("guidance next step was not visible")
	}
	turnsBeforeAnswer := j.turns
	if err := session.RequestTask(ctx, "pull_request", 91, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if out := care(); out.Handoff == nil || out.Handoff.UnresolvedAction == "" || j.turns != turnsBeforeAnswer {
		t.Fatal("unanswered guidance started another agent")
	}
	j.feedback.Add("thread", "answer-1", "Preserve existing behavior", "reviewer", "User", "guidance-thread", false)
	j.phase = "feedback_answer"
	if err := session.RequestTask(ctx, "pull_request", 91, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if out := care(); !out.EffectApplied || j.turns != turnsBeforeAnswer+1 {
		t.Fatal("human answer did not unblock a fresh care pass")
	}
	if j.feedback.Replies != 7 {
		t.Fatalf("unexpected duplicate or missing feedback responses: %d", j.feedback.Replies)
	}
	for _, thread := range j.feedback.Threads {
		if thread["isResolved"] != false {
			t.Fatal("feedback silently resolved a thread")
		}
	}
	// The target independently adds the same file, so the rebase conflicts and
	// the conflict agent must retain both intents before verification.
	j.git(root, "checkout", "main")
	os.WriteFile(filepath.Join(root, "feature.txt"), []byte("target behavior\n"), 0600)
	j.git(root, "add", "feature.txt")
	j.git(root, "commit", "-m", "Advance target")
	j.base = j.git(root, "rev-parse", "HEAD")
	j.phase = "rebase"
	j.event("push", "")
	out = care()
	if !out.EffectApplied || j.rebased != 1 || j.resolvedConflicts != 1 {
		t.Fatalf("target update conflict was not resolved once: %+v resolved=%d", out, j.resolvedConflicts)
	}
	if resolved := j.git(root, "show", j.head+":feature.txt"); resolved != "implemented\ntarget behavior retained" {
		t.Fatalf("published conflict resolution lost an intent: %q", resolved)
	}
	j.phase = "verified"
	turnsBeforeReview := j.turns
	out = care()
	if out.Care == nil || j.turns != turnsBeforeReview+1 || j.rebased != 1 {
		t.Fatalf("branch verification did not continue pending care: %+v", out)
	}
	j.event("pull_request", "synchronize")
	if j.git(root, "merge-base", j.head, j.base) != j.base {
		t.Fatal("published branch not rebased")
	}
	j.phase = "promote"
	j.event("check_run", "completed")
	j.losePromotion = true
	promotionClaim := claimNext()
	turns := j.turns
	if _, err := controller.Run(ctx, promotionClaim, snapshot()); err == nil || !strings.Contains(err.Error(), "lost promotion response") {
		t.Fatal("expected lost response", err)
	}
	if err := promotionClaim.Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	// Stop and restart: discard scratch, then discover the current remote PR.
	if err := session.Release(ctx); err != nil {
		t.Fatal(err)
	}
	j.restarts++
	options.Session.Execution = workerapi.NewExecution("restarted journey")
	options.Session.Execution.EngineId = engine.ExecutionIdentity().EngineId
	session, err = client.OpenSession(ctx, options.Session)
	if err != nil {
		t.Fatal(err)
	}
	manager, err = workspace.New(workspace.Options{Root: filepath.Join(root, ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.DiscardAttempts(ctx); err != nil {
		t.Fatal(err)
	}
	controller = makeCare()
	j.phase = "verified"
	out = care()
	if j.promoted != 1 || j.turns != turns+2 || j.draft || out.EffectApplied {
		t.Fatal("fresh restart duplicated promotion")
	}
	j.phase = "human"
	j.event("pull_request_review", "submitted")
	out = care()
	if out.Care == nil || out.Care.Outcome != "needs_human" || out.EffectApplied {
		t.Fatalf("missing human handoff %+v", out)
	}
	// Readiness settles through the production wait decision. A human push
	// observed after the ready pass must not let Rails announce the old head.
	settle := func(task *workerapi.TaskAttempt, out workerapi.Outcome) workerapi.Outcome {
		t.Helper()
		until, reason := settleCare(snapshot(), &out, "")
		if until.IsZero() {
			finish(task, out)
		} else if _, err := task.WaitOutcome(ctx, reason, until, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	j.phase = "ready"
	j.event("pull_request_review", "submitted")
	staleClaim := claimNext()
	stale, err := controller.Run(ctx, staleClaim, snapshot())
	if err != nil || stale.MergeReadiness == nil {
		t.Fatalf("approved promoted head was not ready: %+v %v", stale, err)
	}
	staleHead := j.head
	j.git(root, "checkout", "dirigent/issue-48")
	os.WriteFile(filepath.Join(root, "human.txt"), []byte("human follow-up\n"), 0600)
	j.git(root, "add", "human.txt")
	j.git(root, "commit", "-m", "Human follow-up")
	j.head = j.git(root, "rev-parse", "HEAD")
	j.git(root, "checkout", "main")
	j.event("pull_request", "synchronize")
	settle(staleClaim, stale)
	readyPass := func() (*workerapi.TaskAttempt, workerapi.Outcome) {
		t.Helper()
		task := claimNext()
		out, err := controller.Run(ctx, task, snapshot())
		if err != nil {
			t.Fatal(err)
		}
		return task, settle(task, out)
	}
	readyClaim, out := readyPass()
	if out.MergeReadiness == nil || out.MergeReadiness.HeadSHA != j.head || j.head == staleHead {
		t.Fatalf("current head readiness missing: %+v", out)
	}
	// A lost acknowledgement replays the identical ordered report.
	if _, err := readyClaim.Replay(ctx); err != nil {
		t.Fatal(err)
	}
	// A restarted engine evaluates the same head from scratch.
	if err := session.Release(ctx); err != nil {
		t.Fatal(err)
	}
	j.restarts++
	options.Session.Execution = workerapi.NewExecution("restarted after readiness")
	options.Session.Execution.EngineId = engine.ExecutionIdentity().EngineId
	if session, err = client.OpenSession(ctx, options.Session); err != nil {
		t.Fatal(err)
	}
	if err := manager.DiscardAttempts(ctx); err != nil {
		t.Fatal(err)
	}
	controller = makeCare()
	if err := session.RequestTask(ctx, "pull_request", 91, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, repeated := readyPass(); repeated.MergeReadiness == nil || repeated.MergeReadiness.EvidenceVersion != out.MergeReadiness.EvidenceVersion {
		t.Fatalf("repeated readiness changed identity: %+v", repeated)
	}
	if j.published != 1 || j.repaired != 2 || j.rebased != 1 || j.resolvedConflicts != 1 || j.promoted != 1 {
		t.Fatalf("incorrect lifecycle counts: %+v", j)
	}
	fmt.Printf("Journey ready head: %s\n", j.head)
	fmt.Printf("Journey evidence: %s\n", mustJSON(map[string]int{"publications": j.published, "repairs": j.repaired, "rebases": j.rebased, "resolved_conflicts": j.resolvedConflicts, "promotions": j.promoted, "feedback_replies": j.feedback.Replies, "agent_turns": j.turns, "restarts": j.restarts}))
	fmt.Println("Journey complete: one publication, human and bot feedback, CI repair, conflicting target rebase, promotion recovered once, human handoff and one current-head readiness notification across stale, replayed and restarted reports; no configuration edits or ownership registration.")
}

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
