package prcare_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// findingClaim is a care task that publishes feedback replies the way a task
// attempt does: inspect the recorded action first, then recheck and publish.
type findingClaim struct {
	*maintenanceClaim
	// reviewDenied stands for a project that does not let care publish
	// feedback and repairs.
	reviewDenied *bool
}

func (c findingClaim) ExecuteFeedback(ctx context.Context, p workerapi.FeedbackReply, e workerapi.FeedbackExecutor) (*workerapi.EffectResult, error) {
	marker := fmt.Sprintf("<!-- dirigent-effect:%.8s-0000-4000-8000-000000000000 -->", p.Target)
	auth := workerapi.EffectAuthorization{Token: "controller-only", Repository: c.target.Repository, Permission: "guidance:read", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	identity, found, err := e.InspectFeedback(ctx, c.target, p, marker, auth)
	if err != nil {
		return nil, err
	}
	if !found {
		auth.Permission = "guidance:write"
		if err := e.RecheckFeedback(ctx, c.target, p, auth); err != nil {
			return nil, err
		}
		if identity, err = e.PublishFeedback(ctx, c.target, p, marker, auth); err != nil {
			return nil, err
		}
	}
	return &workerapi.EffectResult{Status: "succeeded", ProviderIdentity: identity, ActionID: "action"}, nil
}

// findingPR is one watched PR with a real origin and execution workspace, the
// fake GitHub feedback server and a scripted agent host. Each run is a fresh
// care pass against the published head.
type findingPR struct {
	t          *testing.T
	fixture    *testenv.FeedbackServer
	host       *fakeHost
	controller prcare.MaintenanceController
	claim      findingClaim
	observer   *githubapi.Observer
	provider   *githubapi.FeedbackProvider
	snapshot   githubapi.PullRequestObservation
	head, base string
	pushes     int
	git        func(...string) string
	control    string
	denied     bool
}

func newFindingPR(t *testing.T) *findingPR {
	t.Helper()
	root := testenv.TempDir(t)
	origin := filepath.Join(root, "origin")
	os.Mkdir(origin, 0700)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", origin}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	os.WriteFile(filepath.Join(origin, "README"), []byte("base"), 0600)
	git("add", ".")
	git("commit", "-m", "base")
	branch := "dirigent/issue-61"
	git("branch", branch)
	control := filepath.Join(root, "control")
	initCheckout(t, control)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(control, ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(control, ".dirigent/skills/babysit-pr")
	os.MkdirAll(skill, 0700)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Answer every review finding in one bounded pass"), 0600)
	pr := &findingPR{t: t, fixture: &testenv.FeedbackServer{}, host: &fakeHost{}, head: git("rev-parse", "HEAD"), git: git, control: control}
	pr.base = pr.head
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" || strings.HasSuffix(r.URL.Path, "/comments") || strings.HasSuffix(r.URL.Path, "/reviews") {
			pr.fixture.ServeHTTP(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"user": map[string]string{"login": "maintainer"}, "number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "head": map[string]any{"sha": pr.head, "ref": branch, "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": pr.base, "ref": "main", "repo": map[string]string{"full_name": "acme/repo"}}})
	}))
	t.Cleanup(server.Close)
	runner, err := prcare.New(prcare.Options{ControlRoot: control, Bindings: []string{"repo:babysit-pr"}, Host: pr.host})
	if err != nil {
		t.Fatal(err)
	}
	policy := controlroot.MaintenancePolicy{AutomaticOwned: true}
	provider := &githubapi.MaintenanceProvider{Root: server.URL, Policy: policy, Push: func(ctx context.Context, path, _ string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
		if err := auth.Check(ctx); err != nil {
			return err
		}
		pr.pushes++
		git("fetch", path, p.HeadSHA)
		git("update-ref", "refs/heads/"+branch, p.HeadSHA, pr.head)
		pr.head = p.HeadSHA
		return nil
	}}
	pr.observer, _ = githubapi.NewObserver(server.URL, "read-only")
	comments, _ := githubapi.NewCommentExecutor(server.URL)
	pr.provider = &githubapi.FeedbackProvider{CommentExecutor: comments}
	number := int64(61)
	pr.claim = findingClaim{reviewDenied: &pr.denied, maintenanceClaim: &maintenanceClaim{target: workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", DefaultBranch: "main", PublicationBranch: branch, ObservedBaseline: "pull_request:61:" + pr.head}}}
	pr.controller = prcare.MaintenanceController{Root: control, Origin: origin, Policy: policy, VerifyCommand: "test -f repaired.txt", Workspaces: manager, Care: runner,
		Executor: func(path string) workerapi.MaintenanceExecutor {
			copy := *provider
			copy.Workspace = path
			return &copy
		},
		Verify: func(ctx context.Context, target workerapi.ResourceTarget, m workerapi.Maintenance, id, actionID string) error {
			return provider.Verify(ctx, target, m, id, actionID, "readonly")
		},
		FeedbackContext: func(ctx context.Context, target workerapi.ResourceTarget) (githubapi.FeedbackContext, error) {
			return pr.observer.FeedbackContext(ctx, target, nil)
		},
		FeedbackExecutor: pr.provider,
	}
	pr.snapshot = githubapi.PullRequestObservation{Number: 61, HeadSHA: pr.head, BaseSHA: pr.base, HeadRef: branch, Author: "maintainer", HeadRepository: "acme/repo"}
	return pr
}

// finding publishes a Review finding thread under Dirigent's identity, as a
// PR review pass would.
func (pr *findingPR) finding(id, severity string) string {
	thread := "thread-" + id
	pr.fixture.Add("thread", "finding-"+id, "Finding "+id+": the empty case is not handled\n\n"+workerapi.FindingMarker(id, severity), "dirigent[bot]", "Bot", thread, true)
	return thread
}

// target returns the care target of a comment as the care pass is given it.
func (pr *findingPR) target(comment string) string {
	pr.t.Helper()
	feedback, err := pr.observer.FeedbackContext(context.Background(), pr.claim.target, nil)
	if err != nil {
		pr.t.Fatal(err)
	}
	for _, item := range feedback.Items {
		if item.ID == comment {
			return item.Target
		}
	}
	pr.t.Fatalf("comment %s is not in the feedback context", comment)
	return ""
}

func (pr *findingPR) considered() string {
	pr.t.Helper()
	feedback, err := pr.observer.FeedbackContext(context.Background(), pr.claim.target, nil)
	if err != nil {
		pr.t.Fatal(err)
	}
	return feedback.Considered()
}

// pass runs one care pass in which the agent proposes proposals; repair makes
// the agent edit the workspace first.
func (pr *findingPR) pass(repair bool, proposals ...agenthost.CareProposal) (workerapi.Outcome, error) {
	pr.snapshot.HeadSHA = pr.head
	pr.claim.target.ObservedBaseline = "pull_request:61:" + pr.head
	pr.host.result = agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: pr.head, BaseSHA: pr.snapshot.BaseSHA, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: append([]agenthost.CareProposal{}, proposals...), Verification: []string{}, Handoff: "Care pass complete"}}
	pr.host.after = func() {
		if repair {
			os.WriteFile(filepath.Join(pr.host.request.Task.Workspace, "repaired.txt"), []byte(fmt.Sprint("repair ", pr.host.calls)), 0600)
		}
	}
	return pr.controller.Run(context.Background(), pr.claim, pr.snapshot)
}

func reply(target, disposition, body string) agenthost.CareProposal {
	return agenthost.CareProposal{Kind: "reply_feedback", Disposition: disposition, Target: target, Body: body}
}

func repairProposal() agenthost.CareProposal {
	return agenthost.CareProposal{Kind: "repair", Disposition: "none", Target: "61", Body: "Handle the empty case"}
}

func unresolved(outcome workerapi.Outcome) string {
	if outcome.Handoff == nil {
		return ""
	}
	return outcome.Handoff.UnresolvedAction
}

func TestRepairPassAnswersEveryReviewFindingAndResolvesItsThread(t *testing.T) {
	pr := newFindingPR(t)
	pr.fixture.Add("thread", "human-1", "Please rename this helper", "reviewer", "User", "thread-human", false)
	pr.fixture.Add("thread", "mixed-1", "Is this branch reachable?", "reviewer", "User", "thread-mixed", false)
	pr.fixture.Add("thread", "mixed-2", "Dirigent automated note", "dirigent[bot]", "Bot", "thread-mixed", true)
	pr.fixture.Add("comments", "status-1", "Dirigent is reviewing this pull request", "dirigent[bot]", "Bot", "", true)
	quiet := pr.considered()
	threads := []string{}
	for i := range 10 {
		threads = append(threads, pr.finding(fmt.Sprintf("f%d", i), workerapi.FindingBlocking))
	}
	if pr.considered() == quiet {
		t.Fatal("open review findings did not make the PR due for a care pass")
	}
	original := pr.head
	proposals := []agenthost.CareProposal{repairProposal()}
	for i := range 9 {
		proposals = append(proposals, reply(pr.target(fmt.Sprintf("finding-f%d", i)), "addressed", "Handled the empty case and covered it with a test"))
	}
	proposals = append(proposals, reply(pr.target("finding-f9"), "declined", "Declined: the empty case is rejected earlier by the request validation, so this path never receives it"))
	proposals = append(proposals, reply(pr.target("human-1"), "addressed", "Renamed the helper"))
	proposals = append(proposals, reply(pr.target("mixed-1"), "declined", "Declined: the branch is reached by retries"))
	outcome, err := pr.pass(true, proposals...)
	if err != nil || unresolved(outcome) != "" {
		t.Fatalf("pass with one repair and twelve replies did not complete: %+v %v", outcome, err)
	}
	if pr.pushes != 1 || pr.head == original || !outcome.EffectApplied || outcome.EffectHead != pr.head {
		t.Fatalf("repair was not published once: pushes=%d outcome=%+v", pr.pushes, outcome)
	}
	for i, thread := range threads {
		replies := pr.fixture.ThreadReplies(thread)
		if len(replies) != 1 || !pr.fixture.ThreadResolved(thread) {
			t.Fatalf("finding %d: replies=%q resolved=%v", i, replies, pr.fixture.ThreadResolved(thread))
		}
		if i < 9 && (!strings.Contains(replies[0], "Verified commit: "+pr.head) || !strings.Contains(replies[0], "Passed the verify command:")) {
			t.Fatalf("addressed reply does not name the fixing commit and verification: %q", replies[0])
		}
		if i == 9 && (!strings.Contains(replies[0], "request validation") || strings.Contains(replies[0], "Verified commit")) {
			t.Fatalf("declined reply lost its reason: %q", replies[0])
		}
	}
	for _, thread := range []string{"thread-human", "thread-mixed"} {
		if len(pr.fixture.ThreadReplies(thread)) == 0 || pr.fixture.ThreadResolved(thread) {
			t.Fatalf("thread Dirigent did not open: replies=%q resolved=%v", pr.fixture.ThreadReplies(thread), pr.fixture.ThreadResolved(thread))
		}
	}
	if pr.fixture.Resolutions != 10 {
		t.Fatalf("resolutions=%d, want only the ten finding threads", pr.fixture.Resolutions)
	}

	// Answered findings leave nothing for the next pass to act on.
	replies := pr.fixture.Replies
	outcome, err = pr.pass(false)
	if err != nil || unresolved(outcome) != "" || outcome.EffectApplied || pr.fixture.Replies != replies {
		t.Fatalf("answered findings were acted on again: %+v %v", outcome, err)
	}
	before := pr.considered()
	if outcome.ConsideredFeedback != before {
		t.Fatal("considered feedback is not current")
	}
	feedback, _ := pr.observer.FeedbackContext(context.Background(), pr.claim.target, nil)
	if feedback.OpenFindings() != 0 {
		t.Fatalf("answered findings still open: %d", feedback.OpenFindings())
	}
	// Neither a finding answered and resolved by Dirigent nor one a human
	// resolved makes the PR due again.
	answered := pr.finding("answered", workerapi.FindingSuggestion)
	pr.fixture.Add("thread", "answer-answered", "Declined: out of scope\n\n"+workerapi.FeedbackMarker("reply", pr.target("finding-answered")), "dirigent[bot]", "Bot", answered, true)
	pr.fixture.Resolve(answered)
	pr.fixture.Resolve(pr.finding("dismissed", workerapi.FindingSuggestion))
	if pr.considered() != before {
		t.Fatal("an answered or human-resolved finding made the PR due")
	}

	// A comment Dirigent authored without a finding marker is not answerable.
	outcome, err = pr.pass(false, reply(pr.target("status-1"), "declined", "Declined: status"))
	if err != nil || !strings.Contains(unresolved(outcome), "Feedback target is unavailable") || pr.fixture.Replies != replies {
		t.Fatalf("unmarked own comment was answered: %+v %v", outcome, err)
	}

	// A second repair push in the same pass is still refused.
	next := pr.finding("f10", workerapi.FindingSuggestion)
	pushes := pr.pushes
	outcome, err = pr.pass(true, repairProposal(), reply(pr.target("finding-f10"), "addressed", "Handled"), repairProposal())
	if err != nil || !strings.Contains(unresolved(outcome), "repair only its current PR once") || pr.pushes != pushes+1 {
		t.Fatalf("second repair push was not refused: %+v %v pushes=%d", outcome, err, pr.pushes-pushes)
	}
	if len(pr.fixture.ThreadReplies(next)) != 1 || !pr.fixture.ThreadResolved(next) {
		t.Fatal("finding answered before the refused repair was not published")
	}
}

func TestReviewFindingNeedingHumanJudgmentStaysOpen(t *testing.T) {
	pr := newFindingPR(t)
	thread := pr.finding("risk", workerapi.FindingBlocking)
	target := pr.target("finding-risk")
	guidance := agenthost.CareProposal{Kind: "guidance", Disposition: "none", Target: target, Body: "Should deleting an account also delete its audit history?"}
	outcome, err := pr.pass(false, guidance)
	if err != nil || outcome.Handoff == nil || !strings.Contains(outcome.Handoff.UnresolvedAction, "https://github.com/") {
		t.Fatalf("guidance request was not reported: %+v %v", outcome, err)
	}
	outcome, err = pr.pass(false, guidance)
	if err != nil || !strings.Contains(unresolved(outcome), "Waiting for a human answer") {
		t.Fatalf("second pass did not wait for the answer: %+v %v", outcome, err)
	}
	replies := pr.fixture.ThreadReplies(thread)
	if len(replies) != 1 || !strings.Contains(replies[0], "audit history") || pr.fixture.ThreadResolved(thread) {
		t.Fatalf("finding needing a human: replies=%q resolved=%v", replies, pr.fixture.ThreadResolved(thread))
	}
	feedback, _ := pr.observer.FeedbackContext(context.Background(), pr.claim.target, nil)
	if feedback.OpenFindings() != 1 {
		t.Fatal("finding waiting for a human is not open")
	}
}

func TestLostFindingReplyIsRecognizedOnTheNextPass(t *testing.T) {
	pr := newFindingPR(t)
	thread := pr.finding("lost", workerapi.FindingSuggestion)
	pr.fixture.LoseNextReply, pr.fixture.RejectNextResolve = true, true
	target := pr.target("finding-lost")
	if _, err := pr.pass(false, reply(target, "declined", "Declined: the helper is shared by the importer")); err == nil {
		t.Fatal("unconfirmed resolution was reported as complete")
	}
	if len(pr.fixture.ThreadReplies(thread)) != 1 || pr.fixture.ThreadResolved(thread) {
		t.Fatal("fixture did not accept the reply and refuse the resolution")
	}
	// The fresh agent words its answer differently; the published one stands.
	outcome, err := pr.pass(false, reply(target, "declined", "Declined after another look"))
	if err != nil || unresolved(outcome) != "" || !outcome.EffectApplied {
		t.Fatalf("next pass did not complete the answered finding: %+v %v", outcome, err)
	}
	replies := pr.fixture.ThreadReplies(thread)
	if len(replies) != 1 || !strings.Contains(replies[0], "shared by the importer") || !pr.fixture.ThreadResolved(thread) {
		t.Fatalf("lost reply: replies=%q resolved=%v", replies, pr.fixture.ThreadResolved(thread))
	}
}

// directedPass runs one care pass with an agent that acts only on the
// direction it is supplied: each open Review finding with a human reply in its
// thread is declined when the human says to skip it, and otherwise fixed the
// way the human asks and answered as addressed.
func (pr *findingPR) directedPass() (workerapi.Outcome, error) {
	pr.snapshot.HeadSHA = pr.head
	pr.claim.target.ObservedBaseline = "pull_request:61:" + pr.head
	pr.host.result = agenthost.Result{}
	pr.host.after = func() {
		prompt := pr.host.request.Prompt
		start, end := strings.LastIndex(prompt, "<feedback>"), strings.LastIndex(prompt, "</feedback>")
		var feedback githubapi.FeedbackContext
		if start < 0 || end < start || json.Unmarshal([]byte(prompt[start+len("<feedback>"):end]), &feedback) != nil {
			pr.t.Fatal("care pass was not given its feedback")
		}
		bodies := map[string]string{}
		for _, item := range feedback.Items {
			bodies[item.Target] = item.Body
		}
		proposals := []agenthost.CareProposal{}
		repair := false
		for _, item := range feedback.Items {
			if item.Finding == "" || !item.CanRespond || item.Responded || len(item.Direction) == 0 {
				continue
			}
			direction := bodies[item.Direction[len(item.Direction)-1]]
			if strings.Contains(direction, "skip") {
				proposals = append(proposals, reply(item.Target, "declined", "Declined as the reviewer directed: "+direction))
				continue
			}
			repair = true
			proposals = append(proposals, reply(item.Target, "addressed", "Fixed as the reviewer directed: "+direction))
		}
		if repair {
			os.WriteFile(filepath.Join(pr.host.request.Task.Workspace, "repaired.txt"), []byte("directed repair"), 0600)
			proposals = append([]agenthost.CareProposal{repairProposal()}, proposals...)
		}
		pr.host.result = agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: pr.head, BaseSHA: pr.snapshot.BaseSHA, Outcome: "observed", Findings: []string{}, Evidence: []agenthost.CareEvidence{}, Proposals: proposals, Verification: []string{}, Handoff: "Care pass complete"}}
	}
	return pr.controller.Run(context.Background(), pr.claim, pr.snapshot)
}

func TestHumanReplyDirectsReviewFindingAndDirigentResolvesItsThread(t *testing.T) {
	pr := newFindingPR(t)
	pr.fixture.Add("thread", "human-1", "Please rename this helper", "reviewer", "User", "thread-human", false)
	skip := pr.finding("skip", workerapi.FindingSuggestion)
	differently := pr.finding("differently", workerapi.FindingBlocking)
	undirected := pr.considered()
	pr.fixture.Add("thread", "direct-skip", "Please skip this, the caller already guards it", "reviewer", "User", skip, false)
	pr.fixture.Add("thread", "direct-differently", "Do it differently: return an error instead of a default", "reviewer", "User", differently, false)
	if pr.considered() == undirected {
		t.Fatal("a human reply on an open finding did not make the PR due")
	}

	original := pr.head
	outcome, err := pr.directedPass()
	if err != nil || unresolved(outcome) != "" {
		t.Fatalf("directed pass did not complete: %+v %v", outcome, err)
	}
	if pr.pushes != 1 || pr.head == original || outcome.EffectHead != pr.head {
		t.Fatalf("the directed fix was not published once: pushes=%d outcome=%+v", pr.pushes, outcome)
	}
	for thread, want := range map[string]string{skip: "Declined as the reviewer directed: Please skip this", differently: "Fixed as the reviewer directed: Do it differently"} {
		replies := pr.fixture.ThreadReplies(thread)
		if len(replies) != 1 || !strings.Contains(replies[0], want) || !pr.fixture.ThreadResolved(thread) {
			t.Fatalf("directed finding %s: replies=%q resolved=%v", thread, replies, pr.fixture.ThreadResolved(thread))
		}
	}
	if !strings.Contains(pr.fixture.ThreadReplies(differently)[0], "Verified commit: "+pr.head) {
		t.Fatalf("directed fix does not name its verified commit: %q", pr.fixture.ThreadReplies(differently)[0])
	}
	if pr.fixture.Resolutions != 2 {
		t.Fatalf("resolutions=%d, want only the two finding threads", pr.fixture.Resolutions)
	}
	// The followed directions are answered through their findings; only the
	// human thread Dirigent did not open is still waiting.
	replies, pushes := pr.fixture.Replies, pr.pushes
	human := pr.target("human-1")
	outcome, err = pr.pass(false, reply(human, "addressed", "Renamed the helper"))
	if err != nil || unresolved(outcome) != "" || pr.fixture.Replies != replies+1 || pr.pushes != pushes {
		t.Fatalf("human thread was not answered alone: %+v %v replies=%d", outcome, err, pr.fixture.Replies-replies)
	}
	// A human reply on a thread Dirigent did not open is answered as before
	// and that thread is never resolved by Dirigent.
	pr.fixture.Add("thread", "human-2", "Thanks, one more: keep the old name as an alias", "reviewer", "User", "thread-human", false)
	outcome, err = pr.pass(false, reply(pr.target("human-2"), "declined", "Declined: nothing else uses the old name"))
	if err != nil || unresolved(outcome) != "" || len(pr.fixture.ThreadReplies("thread-human")) != 2 || pr.fixture.ThreadResolved("thread-human") || pr.fixture.Resolutions != 2 {
		t.Fatalf("human thread: %+v %v replies=%q resolved=%v", outcome, err, pr.fixture.ThreadReplies("thread-human"), pr.fixture.ThreadResolved("thread-human"))
	}
	feedback, _ := pr.observer.FeedbackContext(context.Background(), pr.claim.target, nil)
	if feedback.OpenFindings() != 0 {
		t.Fatalf("directed findings still open: %d", feedback.OpenFindings())
	}
}

func TestHumanResolvedReviewFindingIsClosedWithoutReplyOrRepair(t *testing.T) {
	pr := newFindingPR(t)
	quiet := pr.considered()
	dismissed := pr.finding("dismissed", workerapi.FindingBlocking)
	asked := pr.finding("asked", workerapi.FindingBlocking)
	askedTarget := pr.target("finding-asked")
	outcome, err := pr.pass(false, agenthost.CareProposal{Kind: "guidance", Disposition: "none", Target: askedTarget, Body: "Should an expired token be refreshed silently?"})
	if err != nil || outcome.Handoff == nil || !strings.Contains(outcome.Handoff.UnresolvedAction, "https://github.com/") {
		t.Fatalf("guidance request was not reported: %+v %v", outcome, err)
	}

	// The human dismisses one finding with a parting reply and resolves the
	// other one instead of answering its guidance request.
	pr.fixture.Add("thread", "dismiss-note", "Not worth it, closing", "reviewer", "User", dismissed, false)
	pr.fixture.Resolve(dismissed)
	pr.fixture.Resolve(asked)
	if pr.considered() != quiet {
		t.Fatal("human-resolved findings still make the PR due")
	}
	replies, pushes := pr.fixture.Replies, pr.pushes
	outcome, err = pr.pass(false, reply(pr.target("finding-dismissed"), "declined", "Declined: closing"), reply(askedTarget, "declined", "Declined"))
	if err != nil || unresolved(outcome) != "" || outcome.EffectApplied {
		t.Fatalf("human-resolved findings were acted on or still waited on: %+v %v", outcome, err)
	}
	if pr.fixture.Replies != replies || pr.pushes != pushes || pr.fixture.Resolutions != 0 {
		t.Fatalf("human-resolved findings got replies=%d pushes=%d resolutions=%d", pr.fixture.Replies-replies, pr.pushes-pushes, pr.fixture.Resolutions)
	}
	if outcome.ConsideredFeedback != quiet {
		t.Fatal("human-resolved findings count as considered feedback")
	}
	for _, thread := range []string{dismissed, asked} {
		if !pr.fixture.ThreadResolved(thread) {
			t.Fatalf("finding thread %s was reopened", thread)
		}
	}
	if len(pr.fixture.ThreadReplies(dismissed)) != 0 {
		t.Fatalf("the parting reply on a resolved finding was answered: %q", pr.fixture.ThreadReplies(dismissed))
	}
}
