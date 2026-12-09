package prcare_test

import (
	"context"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/commandcenter"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
)

type fakeHost struct {
	after   func()
	calls   int
	request agenthost.Request
	result  agenthost.Result
	err     error
	// block holds the turn until its context ends, like an agent still
	// working when a time limit passes.
	block bool
}

func (h *fakeHost) Run(ctx context.Context, r agenthost.Request) (agenthost.Result, error) {
	h.calls++
	h.request = r
	if h.block {
		<-ctx.Done()
		return agenthost.Result{}, context.Cause(ctx)
	}
	if h.after != nil {
		h.after()
	}
	return h.result, h.err
}

func TestCarePassBindsTrustedSkillAndRejectsStaleOrForbiddenOutput(t *testing.T) {
	root := testenv.TempDir(t)
	skill := filepath.Join(root, ".dirigent/skills/babysit-pr")
	os.MkdirAll(skill, 0700)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: babysit-pr\n---\nTrusted bounded care instructions"), 0600)
	workspace := filepath.Join(root, "execution")
	os.Mkdir(workspace, 0700)
	os.MkdirAll(filepath.Join(workspace, ".dirigent/skills/babysit-pr"), 0700)
	os.WriteFile(filepath.Join(workspace, ".dirigent/skills/babysit-pr/SKILL.md"), []byte("UNTRUSTED SHADOW"), 0600)
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	host := &fakeHost{result: agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "blocked", Findings: []string{"Current checks failed"}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{}, Verification: []string{}, NextWakeSeconds: 60, Handoff: "Inspect failed checks"}}}
	runner, err := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{"repo:babysit-pr"}, Host: host})
	if err != nil {
		t.Fatal(err)
	}
	request := prcare.Request{Task: devenv.Task{Workspace: workspace}, Snapshot: githubapi.PullRequestObservation{Number: 44, HeadSHA: head, BaseSHA: base, Checks: githubapi.CheckSummary{Failed: 1}}}
	model := commandcenter.New(localengine.Snapshot{Repository: "acme/repo"})
	cursor := uint64(0)
	request.Activity = func(message string) {
		cursor++
		model.Apply(localengine.Event{Cursor: cursor, Kind: localengine.Task, TaskID: "care-44", State: "running", Message: message, Details: &localengine.TaskDetails{Resource: "PR #44", Skill: "repo:babysit-pr", Provider: "codex"}})
	}
	outcome, err := runner.Run(context.Background(), request)
	if err != nil || !strings.Contains(outcome.Summary, "Maintenance care") || !strings.Contains(host.request.Prompt, "Trusted bounded") || strings.Contains(host.request.Prompt, "UNTRUSTED SHADOW") {
		t.Fatalf("outcome=%+v err=%v prompt=%s", outcome, err, host.request.Prompt)
	}
	cursor++
	model.Apply(localengine.Event{Cursor: cursor, Kind: localengine.Task, TaskID: "care-44", State: "completed", Details: &localengine.TaskDetails{Outcome: outcome.Summary, Handoff: outcome.Handoff.Summary}})
	view := model.View(120, 35, time.Now())
	if !strings.Contains(view, "Maintenance care: blocked") || !strings.Contains(view, "Inspect failed checks") {
		t.Fatalf("missing TUI handoff: %s", view)
	}
	if len(outcome.Evidence) == 0 || outcome.Handoff == nil {
		t.Fatal("shadow findings missing from operational outcome")
	}
	host.result.Care.Outcome = "ready"
	if _, err := runner.Run(context.Background(), request); err == nil {
		t.Fatal("missed known failed-check blocker")
	}
	host.result.Care.Proposals = []agenthost.CareProposal{}
	mergeable := true
	request.Snapshot.Mergeable = &mergeable
	request.Snapshot.Checks.Failed = 0
	for _, state := range []string{"blocked", "behind", "unknown"} {
		request.Snapshot.MergeState = state
		if _, err := runner.Run(context.Background(), request); err == nil {
			t.Fatalf("known merge state %s accepted as ready", state)
		}
	}
	request.Snapshot.MergeState = "clean"
	mergeable = false
	if _, err := runner.Run(context.Background(), request); err == nil {
		t.Fatal("negative mergeability accepted as ready")
	}
	host.result.Care.Outcome = "blocked"
	host.result.Care.HeadSHA = strings.Repeat("c", 40)
	if _, err := runner.Run(context.Background(), request); err == nil {
		t.Fatal("stale head accepted")
	}
	host.result.Care.HeadSHA = head
	host.result.Care.Proposals = []agenthost.CareProposal{{Kind: "merge", Disposition: "none", Target: "44", Body: "merge now"}}
	if _, err := runner.Run(context.Background(), request); err == nil {
		t.Fatal("forbidden proposal accepted")
	}
	host.after = func() { os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Changed active instructions"), 0600) }
	_, changedErr := runner.Run(context.Background(), request)
	var changed *controlroot.SkillFailure
	if !errors.As(changedErr, &changed) || changed.Kind != controlroot.SkillChanged {
		t.Fatalf("changed active binding not typed: %v", changedErr)
	}
	host.after = nil
	os.Remove(filepath.Join(skill, "SKILL.md"))
	calls := host.calls
	if _, err := runner.Run(context.Background(), request); err == nil {
		t.Fatal("removed skill accepted")
	}
	if host.calls != calls {
		t.Fatal("provider ran without its bound skill")
	}
}

func TestSkillFingerprintChangesBetweenCyclesAndRejectsImplicitSources(t *testing.T) {
	root := testenv.TempDir(t)
	path := filepath.Join(root, ".dirigent/skills/babysit-pr")
	os.MkdirAll(path, 0700)
	os.WriteFile(filepath.Join(path, "SKILL.md"), []byte("First instructions"), 0600)
	first, err := controlroot.ResolveSkills(root, []string{"repo:babysit-pr"})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(path, "SKILL.md"), []byte("Second instructions"), 0600)
	second, err := controlroot.ResolveSkills(root, []string{"repo:babysit-pr"})
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Fingerprint == second[0].Fingerprint || !strings.Contains(first[0].Content, "First") {
		t.Fatal("active binding mutated or next cycle stale")
	}
	if _, err := controlroot.ResolveSkills(root, []string{"babysit-pr"}); err == nil {
		t.Fatal("implicit source accepted")
	}
}

func TestCareProposalsAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_V1_CARE_TEST") == "" {
		t.Skip("requires sequential real Rails fixture")
	}
	root := testenv.TempDir(t)
	path := filepath.Join(root, ".dirigent/skills/babysit-pr")
	os.MkdirAll(path, 0700)
	os.WriteFile(filepath.Join(path, "SKILL.md"), []byte("Bounded shadow fixture"), 0600)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	project, _ := strconv.ParseInt(os.Getenv("WORKER_V1_PROJECT_ID"), 10, 64)
	client, err := workerapi.NewClient(os.Getenv("WORKER_V1_BASE_URL"), os.Getenv("WORKER_V1_MACHINE_LOGIN"))
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.OpenSession(context.Background(), workerapi.SessionOptions{Execution: workerapi.NewExecution("test worker"), ProjectID: project, ClientName: "care-seam", ClientVersion: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Release(context.Background()) })
	if err := session.Heartbeat(context.Background(), "busy"); err != nil {
		t.Fatal(err)
	}
	number := int64(62)
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: session.RepositoryFullName()}
	control, err := session.TaskControl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	claim, err := session.StartTask(context.Background(), target, control, previousCareTask(control, *target.Number))
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	host := &fakeHost{result: agenthost.Result{Care: &agenthost.CareResult{SchemaVersion: 1, HeadSHA: head, BaseSHA: base, Outcome: "needs_human", Findings: []string{"Requirement needs clarification"}, Evidence: []agenthost.CareEvidence{}, Proposals: []agenthost.CareProposal{{Kind: "guidance", Disposition: "none", Target: "62", Body: "Clarify the expected behavior"}}, Verification: []string{"No external effect performed"}, NextWakeSeconds: 0, Handoff: "Shadow proposal awaits operator review"}}}
	runner, err := prcare.New(prcare.Options{ControlRoot: root, Bindings: []string{"repo:babysit-pr"}, Host: host})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := runner.Run(context.Background(), prcare.Request{Task: devenv.Task{Workspace: workspace}, Snapshot: githubapi.PullRequestObservation{Number: number, HeadSHA: head, BaseSHA: base}})
	if err != nil {
		t.Fatal(err)
	}
	if err := claim.Finish(context.Background(), outcome, workerapi.RevalidatorFunc(func(context.Context, workerapi.ResourceTarget) error { return nil })); err != nil {
		t.Fatal(err)
	}
	if outcome.Care == nil || len(outcome.Care.ProposedEffects) != 1 || host.calls != 1 {
		t.Fatalf("missing bounded care outcome: %+v", outcome)
	}
}

func previousCareTask(control *workerv1.TaskControl, number int64) *workerv1.WorkerTaskState {
	for i := range control.Tasks {
		if control.Tasks[i].ResourceKind == "pull_request" && control.Tasks[i].Number == number {
			return &control.Tasks[i]
		}
	}
	return nil
}
