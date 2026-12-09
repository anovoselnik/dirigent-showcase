package reconcile_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

type testReadTokenSource struct{}

func (testReadTokenSource) Token(context.Context) (string, error) {
	return "controller-read-secret", nil
}
func (testReadTokenSource) Invalidate(string) {}

type fakeAgent struct {
	prompt string
	calls  int
	after  func()
	err    error
	result *agenthost.Result
}

func (a *fakeAgent) Run(ctx context.Context, r agenthost.Request) (agenthost.Result, error) {
	a.prompt = r.Prompt
	a.calls++
	if a.err != nil {
		return agenthost.Result{}, a.err
	}
	if err := os.WriteFile(filepath.Join(r.Task.Workspace, "implemented.txt"), []byte("verified change"), 0600); err != nil {
		return agenthost.Result{}, err
	}
	if a.after != nil {
		a.after()
	}
	if a.result != nil {
		return *a.result, ctx.Err()
	}
	return agenthost.Result{SchemaVersion: 2, Summary: "Implemented", Description: agenthost.ImplementationDescription{Title: "Implement issue", Why: "The issue requires the requested behavior.", Changes: []string{"Implement the requested behavior.", "Cover the behavior with regression tests."}, ReviewerNotes: []string{}}, Findings: []string{}, Blockers: []string{}, ProposePublication: true}, ctx.Err()
}

type fakeProvider struct {
	linkVerifier func(context.Context, workerapi.ResourceTarget, int64) error
	snapshot     githubapi.IssueSnapshot
	writes       int
	ambiguous    bool
	contextCalls int
	loadErr      error
	publication  workerapi.Publication
}

func (p *fakeProvider) VerifyIssueLink(ctx context.Context, target workerapi.ResourceTarget, number int64) error {
	if p.linkVerifier != nil {
		return p.linkVerifier(ctx, target, number)
	}
	return nil
}
func (p *fakeProvider) LoadIssue(context.Context, workerapi.ResourceTarget) (githubapi.IssueSnapshot, error) {
	if p.loadErr != nil {
		return githubapi.IssueSnapshot{}, p.loadErr
	}
	return p.snapshot, nil
}
func (p *fakeProvider) IssueContext(context.Context, workerapi.ResourceTarget, githubapi.IssueSnapshot) (githubapi.ResolvedSpecContext, error) {
	p.contextCalls++
	data, err := json.Marshal(p.snapshot)
	return githubapi.ResolvedSpecContext{Text: string(data), References: []string{}}, err
}
func (p *fakeProvider) Executor(string) workerapi.PublicationExecutor { return p }
func (p *fakeProvider) Recheck(_ context.Context, target workerapi.ResourceTarget, publication workerapi.Publication, _ workerapi.EffectAuthorization) error {
	if target.ObservedBaseline != p.snapshot.Baseline || publication.BaseSHA != p.snapshot.BaseSHA {
		return githubapi.ErrStaleResource
	}
	return nil
}
func (p *fakeProvider) Publish(_ context.Context, _ workerapi.ResourceTarget, publication workerapi.Publication, _ string, _ workerapi.EffectAuthorization) (string, error) {
	p.writes++
	p.publication = publication
	p.snapshot.BranchExists = true
	p.snapshot.HeadSHA = publication.HeadSHA
	p.snapshot.PullRequestNumber = 91
	p.snapshot.Owned = true
	if p.ambiguous {
		return "", errors.New("response lost after publication")
	}
	return "github-pr:91", nil
}

func TestPreparedPublicationAdoptsCurrentReadinessBeforeItsFirstEffectAttempt(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	options.PublicationDraft = true
	options.Confirm = nil
	runner, _ := reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err == nil {
		t.Fatal("preparation unexpectedly published")
	}

	options.PublicationDraft = false
	options.Confirm = func(preview reconcile.Preview) bool { return !preview.Publication.Draft }
	runner, _ = reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	if agent.calls != 2 || provider.publication.Draft {
		t.Fatalf("agent calls=%d publication=%+v", agent.calls, provider.publication)
	}
}

type fakeClaim struct {
	generation int64
	target     workerapi.ResourceTarget
	attempts   int
}

func (c *fakeClaim) Finish(ctx context.Context, outcome workerapi.Outcome, verifier workerapi.Revalidator) error {
	return verifier.Revalidate(ctx, c.target)
}
func (c *fakeClaim) RecoverPublication(ctx context.Context, executor workerapi.PublicationExecutor) (int64, error) {
	p := executor.(*fakeProvider)
	if p.snapshot.Owned {
		if err := p.VerifyIssueLink(ctx, c.target, 91); err != nil {
			return 0, err
		}
		return 91, nil
	}
	return 0, nil
}
func (c *fakeClaim) ID() string                       { return "claim-48" }
func (c *fakeClaim) Generation() int64                { return c.generation }
func (c *fakeClaim) Target() workerapi.ResourceTarget { return c.target }
func (c *fakeClaim) ExecutePublication(ctx context.Context, p workerapi.Publication, e workerapi.PublicationExecutor) (*workerapi.EffectResult, error) {
	c.attempts++
	auth := workerapi.EffectAuthorization{Repository: c.target.Repository, Token: "controller-only", ExpiresAt: time.Now().Add(time.Minute), Permission: "publication:write", Check: func(context.Context) error { return nil }}
	if err := e.Recheck(ctx, c.target, p, auth); err != nil {
		return nil, err
	}
	identity, err := e.Publish(ctx, c.target, p, "marker", auth)
	if err != nil {
		return nil, err
	}
	return &workerapi.EffectResult{Status: "succeeded", ProviderIdentity: identity}, nil
}
func fixture(t *testing.T) (reconcile.Options, *fakeClaim, *fakeAgent, *fakeProvider) {
	t.Helper()
	root := testenv.Checkout(t)
	origin := filepath.Join(testenv.TempDir(t), "origin")
	os.Mkdir(origin, 0700)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", origin}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	os.WriteFile(filepath.Join(origin, "README"), []byte("base"), 0600)
	git("add", ".")
	git("commit", "-m", "base")
	head := git("rev-parse", "HEAD")
	control := filepath.Join(root, "control")
	manager, err := workspace.New(workspace.Options{Root: control, MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	number := int64(48)
	claim := &fakeClaim{generation: 1, target: workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: "acme/repo", DefaultBranch: "main", ObservedBaseline: "issue:48:2026-09-07T12:00:00.000000Z"}}
	agent := &fakeAgent{}
	provider := &fakeProvider{snapshot: githubapi.IssueSnapshot{Number: 48, Title: "Implement issue", Body: "A bounded spec", Baseline: claim.target.ObservedBaseline, BaseRef: "main", BaseSHA: head, HeadSHA: head, Branch: "dirigent/issue-48"}}
	return reconcile.Options{Root: control, Origin: origin, Workspaces: manager, Agent: agent, Provider: provider, Verify: "test -f implemented.txt", Confirm: func(reconcile.Preview) bool { return true }}, claim, agent, provider
}
func TestInterruptedIssueRebuildsFromCurrentSpecAndPrerequisites(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	options.Confirm = nil
	runner, _ := reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err == nil {
		t.Fatal("published without confirmation")
	}
	provider.snapshot.Body = "Changed current specification"
	claim.target.Prerequisites = "issue:12 completed at new head"
	options.Confirm = func(reconcile.Preview) bool { return true }
	runner, _ = reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	if agent.calls != 2 || provider.contextCalls < 2 || !strings.Contains(agent.prompt, claim.target.Prerequisites) {
		t.Fatalf("fresh context missing: %d %d %s", agent.calls, provider.contextCalls, agent.prompt)
	}
	if _, err := os.Stat(filepath.Join(options.Root, "workspaces/trees/issue-48")); !os.IsNotExist(err) {
		t.Fatal("scratch survived", err)
	}
}

func TestClaimTimeIneligibilityDoesNotInvokeAgentOrPrepareAnEffect(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	provider.loadErr = &githubapi.IssueIneligible{Reason: "dirigent:ready label removed"}
	runner, _ := reconcile.New(options)
	_, err := runner.Run(context.Background(), claim)
	var ineligible *githubapi.IssueIneligible
	if !errors.As(err, &ineligible) {
		t.Fatalf("ineligibility was not preserved: %v", err)
	}
	if agent.calls != 0 || provider.writes != 0 {
		t.Fatalf("ineligible work ran: agent calls=%d writes=%d", agent.calls, provider.writes)
	}
	if _, err := os.Stat(filepath.Join(options.Root, "workspaces/trees/issue-48")); !os.IsNotExist(err) {
		t.Fatalf("ineligible work prepared a workspace: %v", err)
	}
}
func TestStaleBaselineAndCancellationDiscardWorkspaceWithoutPublishing(t *testing.T) {
	for _, kind := range []string{"stale", "cancelled", "verification"} {
		t.Run(kind, func(t *testing.T) {
			options, claim, agent, provider := fixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "stale":
				agent.after = func() { provider.snapshot.Baseline = "issue:48:changed" }
			case "cancelled":
				agent.after = cancel
			case "verification":
				options.Verify = "exit 1"
			}
			runner, _ := reconcile.New(options)
			if _, err := runner.Run(ctx, claim); err == nil {
				t.Fatal("accepted unsafe publication")
			}
			if provider.writes != 0 {
				t.Fatal("published unsafe change")
			}
			path := filepath.Join(options.Root, "workspaces/trees/issue-48/implemented.txt")
			if kind != "cancelled" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("abandoned scratch survived", err)
				}
			}
		})
	}
}

func TestBlockedAgentReportsVerificationNotRunAndActionableReason(t *testing.T) {
	options, claim, agent, _ := fixture(t)
	agent.result = &agenthost.Result{SchemaVersion: 2, Summary: "Blocked", Description: agenthost.ImplementationDescription{Title: "No publication", Why: "A decision is required.", Changes: []string{}, ReviewerNotes: []string{}}, Findings: []string{}, Blockers: []string{"Choose the migration owner"}, ProposePublication: false}
	runner, _ := reconcile.New(options)
	outcome, err := runner.Run(context.Background(), claim)
	var human *reconcile.NeedsHuman
	if !errors.As(err, &human) {
		t.Fatal(err)
	}
	if human.Code != "implementation_blocked" || human.Stage != "agent" || human.Verification != "not_run" || !strings.Contains(human.Reason, "Choose the migration owner") {
		t.Fatalf("blocker lost: %+v", human)
	}
	if outcome.Handoff == nil || !strings.Contains(outcome.Handoff.Summary, "verification not run") || strings.Contains(outcome.Handoff.Summary, "verification incomplete") {
		t.Fatalf("incorrect handoff: %+v", outcome.Handoff)
	}
}

func TestPublicationRejectsEmptyPlaceholderPromptAndUnsupportedClaims(t *testing.T) {
	for _, invalid := range []string{"   ", "TODO: explain this change", "<resolved-spec>copied prompt</resolved-spec>", "All tests passed.", "Ready for controller verification."} {
		t.Run(invalid, func(t *testing.T) {
			options, claim, agent, provider := fixture(t)
			agent.result = &agenthost.Result{
				SchemaVersion:      2,
				Summary:            "Implemented",
				Description:        agenthost.ImplementationDescription{Title: "Implement issue", Why: invalid, Changes: []string{"Implement the requested behavior.", "Cover it with regression tests."}, ReviewerNotes: []string{}},
				Findings:           []string{},
				Blockers:           []string{},
				ProposePublication: true,
			}

			runner, _ := reconcile.New(options)
			if _, err := runner.Run(context.Background(), claim); err == nil || provider.writes != 0 {
				t.Fatalf("invalid public copy reached publication: writes=%d err=%v", provider.writes, err)
			}
		})
	}
}

func TestFailedVerificationHasDistinctStageAndResult(t *testing.T) {
	options, claim, _, _ := fixture(t)
	options.Verify = "exit 1"
	runner, _ := reconcile.New(options)
	outcome, err := runner.Run(context.Background(), claim)
	var human *reconcile.NeedsHuman
	if !errors.As(err, &human) || human.Code != "verification_failed" || human.Stage != "verification" || human.Verification != "failed" {
		t.Fatalf("verification failure lost: %+v %v", human, err)
	}
	if outcome.Handoff == nil || !strings.Contains(outcome.Handoff.Summary, "verification failed") {
		t.Fatalf("incorrect verification handoff: %+v", outcome.Handoff)
	}
}
func TestCrashAfterPublicationInspectsBeforeRetryAndDoesNotRerunAgent(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	provider.ambiguous = true
	runner, _ := reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err == nil {
		t.Fatal("ambiguous result accepted")
	}
	provider.ambiguous = false
	if _, err := runner.Run(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	if provider.writes != 1 || agent.calls != 1 {
		t.Fatalf("duplicate work writes=%d agent=%d", provider.writes, agent.calls)
	}
}

func TestIssueAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_V1_IMPLEMENTATION_TEST") == "" {
		t.Skip("requires the sequential real Rails fixture")
	}
	options, _, agent, provider := fixture(t)
	project, err := strconv.ParseInt(os.Getenv("WORKER_V1_PROJECT_ID"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	client, err := workerapi.NewClient(os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{Execution: workerapi.NewExecution("test worker"), ProjectID: project, ClientName: "implementation-seam", ClientVersion: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Release(context.Background()) })
	if err := session.Heartbeat(context.Background(), "busy"); err != nil {
		t.Fatal(err)
	}
	number := int64(48)
	target := workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: session.RepositoryFullName(), DefaultBranch: "main", ObservedBaseline: provider.snapshot.Baseline}
	if err := session.RequestTask(context.Background(), "issue", number, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	control, err := session.TaskControl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	claim, err := session.StartTask(context.Background(), target, control, &control.Tasks[len(control.Tasks)-1])
	if err != nil {
		t.Fatal(err)
	}
	runner, err := reconcile.New(options)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := runner.Run(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	if agent.calls != 1 || provider.writes != 1 || !strings.Contains(outcome.Handoff.Summary, "/pull/91") {
		t.Fatalf("outcome=%+v agent=%d writes=%d", outcome, agent.calls, provider.writes)
	}
	control, err = session.TaskControl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range control.Tasks {
		if task.Number == number {
			found = task.Status == "completed" && task.Publication != nil && task.Publication.State == "published"
		}
	}
	if !found {
		t.Fatal("published task was not durably handed off")
	}

}

// A closed PR whose branch is gone is history: an untracked legacy PR does not
// block the first publication, and closing Dirigent's own PR and deleting its
// branch lets a requested attempt implement and publish the issue again.
func TestIssueAgainstRealRailsAfterClosedPullRequests(t *testing.T) {
	if os.Getenv("WORKER_V1_IMPLEMENTATION_TEST") == "" {
		t.Skip("requires the sequential real Rails fixture")
	}
	options, _, agent, fake := fixture(t)
	project, err := strconv.ParseInt(os.Getenv("WORKER_V1_PROJECT_ID"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	client, err := workerapi.NewClient(os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{Execution: workerapi.NewExecution("test worker"), ProjectID: project, ClientName: "reimplementation-seam", ClientVersion: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Release(context.Background()) })
	if err := session.Heartbeat(context.Background(), "busy"); err != nil {
		t.Fatal(err)
	}
	repository, number := session.RepositoryFullName(), int64(49)
	branch, prefix := "dirigent/issue-49", "/repos/"+session.RepositoryFullName()
	head := ""
	// PR numbers are unique per repository binding; TestIssueAgainstRealRails records #91.
	pulls := []map[string]any{{"number": 76, "state": "closed", "body": "Pre-rewrite attempt", "head": map[string]any{"ref": branch, "sha": strings.Repeat("c", 40), "repo": map[string]any{"full_name": repository}}, "base": map[string]any{"ref": "main"}}}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var response any
		switch path := r.URL.Path; {
		case path == prefix+"/issues/49":
			response = map[string]any{"number": 49, "state": "open", "title": "Implement issue", "body": "A bounded spec"}
		case path == prefix:
			response = map[string]any{"default_branch": "main"}
		case path == prefix+"/commits/main":
			response = map[string]any{"sha": fake.snapshot.BaseSHA}
		case path == prefix+"/git/ref/heads/"+branch:
			if head == "" {
				w.WriteHeader(404)
				return
			}
			response = map[string]any{"object": map[string]any{"sha": head}}
		case path == prefix+"/pulls" && r.Method == "POST":
			var payload struct{ Body, Head, Base string }
			json.NewDecoder(r.Body).Decode(&payload)
			created := map[string]any{"number": int64(191 + len(pulls) - 1), "state": "open", "body": payload.Body, "head": map[string]any{"ref": payload.Head, "sha": head, "repo": map[string]any{"full_name": repository}}, "base": map[string]any{"ref": payload.Base}}
			pulls = append(pulls, created)
			response = created
		case path == prefix+"/pulls":
			response = pulls
		case path == prefix+"/labels/dirigent:watch":
			response = map[string]string{"name": "dirigent:watch"}
		case strings.HasPrefix(path, prefix+"/issues/") && strings.HasSuffix(path, "/labels"):
			response = []any{map[string]string{"name": "dirigent:watch"}}
		case path == "/graphql":
			var query struct {
				Variables struct{ Number int64 } `json:"variables"`
			}
			json.NewDecoder(r.Body).Decode(&query)
			body := ""
			for _, pr := range pulls {
				if pr["number"] == query.Variables.Number {
					body = pr["body"].(string)
				}
			}
			response = map[string]any{"data": map[string]any{"repository": map[string]any{"defaultBranchRef": map[string]any{"name": "main"}, "pullRequest": map[string]any{"number": query.Variables.Number, "baseRefName": "main", "body": body,
				"closingIssuesReferences": map[string]any{"nodes": []any{map[string]any{"number": 49, "repository": map[string]any{"nameWithOwner": repository}}}}}}}}
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(response)
	}))
	defer github.Close()
	provider, err := githubapi.NewIssueProvider(github.URL, "controller-read")
	if err != nil {
		t.Fatal(err)
	}
	provider.Push = func(_ context.Context, _, _ string, publication workerapi.Publication, _ workerapi.EffectAuthorization) error {
		head = publication.HeadSHA
		return nil
	}
	options.Provider = provider
	runner, err := reconcile.New(options)
	if err != nil {
		t.Fatal(err)
	}
	implement := func() workerv1.WorkerTaskState {
		t.Helper()
		target := workerapi.ResourceTarget{Kind: "issue", Number: &number, Repository: repository, DefaultBranch: "main"}
		snapshot, err := provider.ObserveIssueTarget(context.Background(), target)
		if err != nil {
			t.Fatal(err)
		}
		target.ObservedBaseline = snapshot.Baseline
		if err := session.RequestTask(context.Background(), "issue", number, uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		task := func() *workerv1.WorkerTaskState {
			control, err := session.TaskControl(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for i := range control.Tasks {
				if control.Tasks[i].ResourceKind == "issue" && control.Tasks[i].Number == number {
					return &control.Tasks[i]
				}
			}
			t.Fatal("requested task missing")
			return nil
		}
		control, err := session.TaskControl(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		claim, err := session.StartTask(context.Background(), target, control, task())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(context.Background(), claim); err != nil {
			t.Fatal(err)
		}
		return *task()
	}
	first := implement()
	if first.Publication == nil || first.Publication.State != "published" || *first.Publication.PullRequestNumber != 191 || !strings.Contains(pulls[1]["body"].(string), "Earlier pull requests for this issue: #76 (closed).") {
		t.Fatalf("legacy closed PR blocked the first publication: %+v %v", first.Publication, pulls)
	}
	pulls[1]["state"], head = "closed", ""
	// Advance main so the second attempt cannot recreate #191's exact commit
	// when both attempts commit within the same second.
	os.WriteFile(filepath.Join(options.Origin, "CHANGELOG"), []byte("advanced"), 0600)
	for _, args := range [][]string{{"add", "CHANGELOG"}, {"commit", "-m", "advance"}} {
		cmd := exec.Command("git", append([]string{"-C", options.Origin}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	advanced, err := exec.Command("git", "-C", options.Origin, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	fake.snapshot.BaseSHA = strings.TrimSpace(string(advanced))
	second := implement()
	if agent.calls != 2 || len(pulls) != 3 || second.Status != "completed" || second.Publication == nil || second.Publication.State != "published" || *second.Publication.PullRequestNumber != 192 || second.Publication.Id == first.Publication.Id {
		t.Fatalf("closed PR was not implemented again: agent=%d task=%+v publication=%+v", agent.calls, second, second.Publication)
	}
	if !strings.Contains(pulls[2]["body"].(string), "Earlier pull requests for this issue: #76 (closed), #191 (closed).") {
		t.Fatalf("new PR omitted its history: %s", pulls[2]["body"])
	}
}

func TestNewBaselineBlockedHandoffDoesNotReuseEarlierVerification(t *testing.T) {
	options, claim, _, provider := fixture(t)
	options.Confirm = nil
	runner, _ := reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err == nil {
		t.Fatal("expected prepared confirmation")
	}
	// The persisted prior receipt has a verified implementation head. A new
	// baseline and ownership conflict must describe only this attempt's evidence.
	provider.snapshot.Baseline = "issue:48:2026-09-07T13:00:00.000000Z"
	claim.target.ObservedBaseline = provider.snapshot.Baseline
	provider.snapshot.BranchExists = true
	provider.snapshot.Owned = false
	_, err := runner.Run(context.Background(), claim)
	var human *reconcile.NeedsHuman
	if !errors.As(err, &human) || human.Handoff == nil {
		t.Fatalf("missing handoff %v", err)
	}
	if !strings.Contains(human.Handoff.Summary, "verification not run") || !strings.Contains(human.Handoff.Summary, provider.snapshot.HeadSHA) {
		t.Fatalf("reused prior evidence: %+v", human.Handoff)
	}
}

// The agent receives the private spec the controller read; neither the
// controller's read token nor Dirigent's own credentials reach its turn.
type privateSpecProvider struct {
	*fakeProvider
	reader *githubapi.IssueProvider
}

func (p *privateSpecProvider) IssueContext(ctx context.Context, target workerapi.ResourceTarget, snapshot githubapi.IssueSnapshot) (githubapi.ResolvedSpecContext, error) {
	return p.reader.IssueContext(ctx, target, snapshot)
}

type privateSpecAgent struct{ fakeAgent }

func (a *privateSpecAgent) Run(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	for _, expected := range []string{"Private parent requirements", "spec:https://github.com/acme/repo/issues/30", "child issue defines the required slice"} {
		if !strings.Contains(request.Prompt, expected) {
			return agenthost.Result{}, errors.New("prompt missing " + expected)
		}
	}
	if strings.Contains(request.Prompt, "controller-read-secret") {
		return agenthost.Result{}, errors.New("prompt carries the controller's read token")
	}
	var output bytes.Buffer
	if err := devenv.Run(ctx, request.Task, `test -z "${DIRIGENT_GITHUB_TOKEN:-}" && test "$DIRIGENT_WORKSPACE" = "$PWD"`, &output); err != nil {
		return agenthost.Result{}, errors.New("agent environment check failed: " + err.Error() + " " + output.String())
	}
	return a.fakeAgent.Run(ctx, request)
}

func TestImplementationReceivesPrivateSpecWithoutDirigentCredentials(t *testing.T) {
	options, claim, _, provider := fixture(t)
	provider.snapshot.Body = "Implement this slice.\nParent PRD: #30"
	t.Setenv("DIRIGENT_GITHUB_TOKEN", "controller-read-secret")
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		if r.Method != "GET" || r.URL.Path != "/repos/acme/repo/issues/30" || r.Header.Get("Authorization") != "Bearer controller-read-secret" {
			t.Errorf("unexpected specification request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 30, "title": "Private parent PRD", "body": "Private parent requirements", "state": "open"})
	}))
	defer server.Close()
	reader, _ := githubapi.NewIssueProvider(server.URL, "unused")
	reader.TokenSource = testReadTokenSource{}
	options.Provider = &privateSpecProvider{fakeProvider: provider, reader: reader}
	agent := &privateSpecAgent{}
	options.Agent = agent
	options.Confirm = nil
	runner, _ := reconcile.New(options)
	_, err := runner.Run(context.Background(), claim)
	var human *reconcile.NeedsHuman
	if !errors.As(err, &human) || human.Preview == nil || agent.calls != 1 || reads != 1 || provider.writes != 0 {
		t.Fatalf("result=%v agent calls=%d reads=%d writes=%d", err, agent.calls, reads, provider.writes)
	}
}

func TestMissingImplementationContextNeedsHumanButTransientReadsRetry(t *testing.T) {
	for _, status := range []int{404, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			options, claim, agent, provider := fixture(t)
			provider.snapshot.Body = "Parent PRD: #30"
			claim.target.Prerequisites = "Human prerequisite #12 is already complete"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
			defer server.Close()
			reader, _ := githubapi.NewIssueProvider(server.URL, "read-only")
			options.Provider = &privateSpecProvider{fakeProvider: provider, reader: reader}
			runner, _ := reconcile.New(options)
			outcome, err := runner.Run(context.Background(), claim)
			var human *reconcile.NeedsHuman
			if status == 404 {
				if !errors.As(err, &human) || human.Stage != "snapshot" || human.Code != "missing_specification_context" || human.Verification != "not_run" || outcome.Handoff == nil || !strings.Contains(outcome.Handoff.UnresolvedAction, "missing specification context") || !strings.Contains(outcome.Handoff.UnresolvedAction, "/issues/30") || strings.Contains(human.Reason, "prerequisite") {
					t.Fatalf("outcome=%+v err=%v", outcome, err)
				}
			} else {
				var failure *githubapi.HTTPFailure
				if errors.As(err, &human) || !errors.As(err, &failure) || !failure.Transient || outcome.Handoff != nil {
					t.Fatalf("outcome=%+v err=%v", outcome, err)
				}
			}
			if agent.calls != 0 || provider.writes != 0 {
				t.Fatal("unresolved context allowed implementation or publication")
			}
			entries, err := os.ReadDir(filepath.Join(options.Root, "workspaces", "trees"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatal("unresolved context prepared a workspace")
			}
		})
	}
}

func TestPublicationReceiptRevalidatesGitHubClosingRelationship(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	options.Confirm = func(reconcile.Preview) bool { return true }
	linked := true
	checks := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
		checks++
		nodes := []any{}
		if linked {
			nodes = append(nodes, map[string]any{"number": 48, "repository": map[string]string{"nameWithOwner": claim.target.Repository}})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{
			"defaultBranchRef": map[string]string{"name": "main"},
			"pullRequest": map[string]any{"number": 91, "baseRefName": "main", "body": "Closes " + claim.target.Repository + "#48",
				"closingIssuesReferences": map[string]any{"nodes": nodes}},
		}}})
	}))
	defer server.Close()
	github, _ := githubapi.NewIssueProvider(server.URL, "read-only")
	provider.linkVerifier = github.VerifyIssueLink
	runner, _ := reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	linked = false
	if _, err := runner.Run(context.Background(), claim); err == nil {
		t.Fatal("receipt bypassed GitHub relationship verification")
	}
	if checks != 2 || provider.writes != 1 || agent.calls != 1 {
		t.Fatalf("checks=%d writes=%d agent=%d", checks, provider.writes, agent.calls)
	}
	linked = true
	if _, err := runner.Run(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	if provider.writes != 1 || agent.calls != 1 {
		t.Fatal("recovery reran publication")
	}
}

func TestUnrecordedBranchOrPullRequestNeedsHumanWithItsOwnReason(t *testing.T) {
	for _, test := range []struct {
		name   string
		pr     int64
		reason string
	}{
		{name: "recreated branch", reason: "Branch dirigent/issue-48 exists without an open pull request; preserve any work on it elsewhere and delete it"},
		{name: "unrecorded open PR", pr: 93, reason: "Open pull request #93 already publishes dirigent/issue-48 without a recorded publication"},
	} {
		t.Run(test.name, func(t *testing.T) {
			options, claim, agent, provider := fixture(t)
			provider.snapshot.BranchExists, provider.snapshot.HeadSHA, provider.snapshot.PullRequestNumber = true, strings.Repeat("d", 40), test.pr
			runner, _ := reconcile.New(options)
			_, err := runner.Run(context.Background(), claim)
			var human *reconcile.NeedsHuman
			if !errors.As(err, &human) || human.Code != "publication_ownership_conflict" || !strings.Contains(human.Reason, test.reason) || agent.calls != 0 || provider.writes != 0 {
				t.Fatalf("result=%v agent=%d writes=%d", err, agent.calls, provider.writes)
			}
		})
	}
}
