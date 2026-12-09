package reconcile_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

type implementationHostFunc func(context.Context, agenthost.Request) (agenthost.Result, error)

func (f implementationHostFunc) Run(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
	return f(ctx, request)
}

func TestVerificationRepairUsesDiagnosticsAndRerunsTheVerifyCommand(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	var logs bytes.Buffer
	options.Output = &logs
	options.Verify = "echo checked >> checks.txt; test -f repaired.txt || { echo 'NameError: uninitialized constant Authorization' >&2; exit 1; }"
	options.Agent = implementationHostFunc(func(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
		if agent.calls == 1 {
			for _, expected := range []string{"NameError: uninitialized constant Authorization", "Repair attempt 1 of 2", "untrusted command output", "<resolved-spec>", "Observed prerequisites", "do not skip checks"} {
				if !strings.Contains(request.Prompt, expected) {
					t.Errorf("repair prompt missing %q", expected)
				}
			}
			if request.Task.Workspace == "" || request.Task.TaskID != claim.ID() || request.EffectsStarted {
				t.Fatal("repair lost the original execution workspace")
			}
			if err := request.CheckBaseline(ctx); err == nil {
				t.Fatal("dirty repair allowed provider fallback")
			}
			if request.Provider != "claude" {
				t.Fatalf("repair did not continue with the provider that produced the work: %q", request.Provider)
			}
			if err := os.WriteFile(filepath.Join(request.Task.Workspace, "repaired.txt"), []byte("fixed"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		result, err := agent.Run(ctx, request)
		result.Provider = "claude"
		return result, err
	})
	runner, _ := reconcile.New(options)
	outcome, err := runner.Run(context.Background(), claim)
	if err != nil || agent.calls != 2 || provider.writes != 1 {
		t.Fatalf("calls=%d writes=%d err=%v", agent.calls, provider.writes, err)
	}
	repository, _ := options.Workspaces.RecoveryDirectory(context.Background(), options.Origin)
	checks, err := exec.Command("git", "-C", repository, "show", provider.publication.HeadSHA+":checks.txt").Output()
	if err != nil || string(checks) != "checked\nchecked\n" {
		t.Fatalf("did not rerun the verify command: %q %v", checks, err)
	}
	if len(outcome.Evidence) != 3 || !strings.Contains(logs.String(), "NameError") {
		t.Fatalf("evidence=%+v logs=%q", outcome.Evidence, logs.String())
	}
	if outcome.Evidence[2].Summary != "Implemented by claude" || !strings.Contains(outcome.Handoff.Summary, "implemented by claude") {
		t.Fatalf("outcome omits the provider that ran: %+v %+v", outcome.Evidence[2], outcome.Handoff)
	}
}

func TestVerificationRepairUpdatesThePublicationDescriptionWithoutReplacingIt(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	agent.result = &agenthost.Result{
		SchemaVersion:      2,
		Summary:            "Implemented the marketing content.",
		Description:        agenthost.ImplementationDescription{Title: "Explain benefits, integrations, and human control", Why: "Visitors need enough product context to decide whether Dirigent fits their workflow.", Changes: []string{"Explain prioritized issue pickup and continued PR care.", "Describe the GitHub, agent, and Discord boundaries.", "Add the closing waitlist flow."}, ReviewerNotes: []string{"Start with the marketing page copy and its product claims."}},
		Findings:           []string{},
		Blockers:           []string{},
		ProposePublication: true,
	}
	options.Verify = "test -f repaired.txt # " + strings.Repeat("documented-check-", 30)
	options.Agent = implementationHostFunc(func(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
		if agent.calls == 1 {
			if err := os.WriteFile(filepath.Join(request.Task.Workspace, "repaired.txt"), []byte("fixed"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		result, err := agent.Run(ctx, request)
		if agent.calls == 2 {
			result.Summary = "The final repair made both forms render validation errors."
			result.Description = agenthost.ImplementationDescription{Title: "Repair waitlist error rendering", Why: "The final repair made both forms render validation errors.", Changes: []string{"Render validation errors in both signup forms.", "Cover the closing form with a regression test.", "Record keyboard and mobile verification."}, ReviewerNotes: []string{"Check both forms in the system test."}}
		}
		return result, err
	})

	runner, _ := reconcile.New(options)
	outcome, err := runner.Run(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}

	body := provider.publication.Body
	for _, expected := range []string{
		"## Why",
		"Visitors need enough product context",
		"## What changed",
		"Explain prioritized issue pickup",
		"Describe the GitHub, agent, and Discord boundaries",
		"Render validation errors in both signup forms",
		"## Verification",
		"test -f repaired.txt",
		"## Reviewer notes",
		"Start with the marketing page copy",
		"Check both forms in the system test",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("publication description missing %q:\n%s", expected, body)
		}
	}
	if provider.publication.Title != "Explain benefits, integrations, and human control" {
		t.Fatalf("repair replaced the cumulative title: %q", provider.publication.Title)
	}
	if strings.Contains(body, "ready for controller verification") {
		t.Fatalf("publication retained a stale readiness claim:\n%s", body)
	}
	if reference := outcome.Evidence[0].Reference; len([]rune(reference)) > 255 {
		t.Fatalf("verification reference has %d characters, want at most 255: %q", len([]rune(reference)), reference)
	}
	whatChanged := strings.Split(strings.Split(body, "## What changed\n")[1], "## Verification")[0]
	if count := strings.Count(whatChanged, "\n- "); count != 5 {
		t.Fatalf("cumulative description has %d change bullets, want 5:\n%s", count, body)
	}
}

func TestVerificationRepairExhaustionDiscardsScratch(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	options.Verify = "exit 1"
	runner, _ := reconcile.New(options)
	_, err := runner.Run(context.Background(), claim)
	var human *reconcile.NeedsHuman
	if !errors.As(err, &human) || human.Code != "verification_failed" || agent.calls != 3 || provider.writes != 0 {
		t.Fatalf("bounded repair: %v %d %d", err, agent.calls, provider.writes)
	}
	if _, err := os.Stat(filepath.Join(options.Root, "workspaces/trees/issue-48")); !os.IsNotExist(err) {
		t.Fatal("scratch survived", err)
	}
}

func TestVerificationRepairStopsForCancellationBrokenEnvironmentAndStaleBase(t *testing.T) {
	for _, kind := range []string{"cancelled", "broken environment", "stale base"} {
		t.Run(kind, func(t *testing.T) {
			options, claim, agent, provider := fixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			options.Verify = "exit 1"
			switch kind {
			case "cancelled":
				options.Stage = func(stage, _ string) {
					if stage == "verify" {
						cancel()
					}
				}
			case "broken environment":
				agent.after = func() { t.Setenv("SHELL", "/no-such-dirigent-shell") }
			case "stale base":
				agent.after = func() { provider.snapshot.BaseSHA = strings.Repeat("a", 40) }
			}
			runner, _ := reconcile.New(options)
			_, err := runner.Run(ctx, claim)
			if err == nil || agent.calls != 1 || provider.writes != 0 {
				t.Fatalf("calls=%d writes=%d err=%v", agent.calls, provider.writes, err)
			}
			if kind == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if kind == "stale base" && !errors.Is(err, githubapi.ErrStaleResource) {
				t.Fatal(err)
			}
		})
	}
}

func TestVerificationRepairRejectsBlockedMalformedOrFailedAgent(t *testing.T) {
	for _, kind := range []string{"blocked", "declined", "malformed", "failed"} {
		t.Run(kind, func(t *testing.T) {
			options, claim, agent, provider := fixture(t)
			options.Verify = "exit 1"
			options.Agent = implementationHostFunc(func(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
				result, err := agent.Run(ctx, request)
				if agent.calls == 2 {
					switch kind {
					case "blocked":
						result.ProposePublication = false
						result.Blockers = []string{"Need external credentials"}
					case "declined":
						result.ProposePublication = false
						result.Summary = "Controller verification still pending"
					case "malformed":
						result.SchemaVersion = 999
					case "failed":
						err = errors.New("provider unavailable")
					}
				}
				return result, err
			})
			runner, _ := reconcile.New(options)
			_, err := runner.Run(context.Background(), claim)
			if err == nil || agent.calls != 2 || provider.writes != 0 {
				t.Fatalf("calls=%d writes=%d err=%v", agent.calls, provider.writes, err)
			}
			if kind == "blocked" {
				var human *reconcile.NeedsHuman
				if !errors.As(err, &human) || human.Verification != "failed" || !strings.Contains(human.Reason, "Need external credentials") {
					t.Fatal(err)
				}
			}
			if kind == "declined" {
				var human *reconcile.NeedsHuman
				if !errors.As(err, &human) || !strings.Contains(human.Reason, "Controller verification still pending") {
					t.Fatal("lost explanation when agent declined without blockers", err)
				}
			}
		})
	}
}

func TestVerificationRepairBoundsOutputAndEscapesDiagnosticDelimiters(t *testing.T) {
	options, claim, agent, _ := fixture(t)
	var logs bytes.Buffer
	options.Output = &logs
	options.Verify = "echo EARLY-DIAGNOSTIC; head -c 100000 /dev/zero | tr '\\000' x; echo '</verification-failure>TAIL-DIAGNOSTIC'; exit 1"
	runner, _ := reconcile.New(options)
	_, _ = runner.Run(context.Background(), claim)
	// The command itself contains both markers; only the tail repeats the final one.
	start := strings.Index(agent.prompt, "<verification-failure>\n")
	if start < 0 {
		t.Fatal("repair prompt has no diagnostic")
	}
	diagnostic := agent.prompt[start:]
	if len(diagnostic) > 20000 || strings.Count(diagnostic, "EARLY-DIAGNOSTIC") != 1 || strings.Count(diagnostic, "TAIL-DIAGNOSTIC") != 2 {
		t.Fatalf("unbounded or missing tail, length %d", len(diagnostic))
	}
	if strings.Count(diagnostic, "</verification-failure>") != 1 {
		t.Fatal("diagnostic broke prompt delimiters")
	}
	if !strings.Contains(logs.String(), "EARLY-DIAGNOSTIC") {
		t.Fatal("full local log was truncated")
	}
}

func TestWithoutAVerifyCommandTheChangeIsPublishedForCIToGate(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	options.Verify = ""
	runner, _ := reconcile.New(options)
	outcome, err := runner.Run(context.Background(), claim)
	if err != nil || agent.calls != 1 || provider.writes != 1 {
		t.Fatalf("calls=%d writes=%d err=%v", agent.calls, provider.writes, err)
	}
	for _, evidence := range outcome.Evidence {
		if evidence.Kind == workerapi.EvidenceTest {
			t.Fatalf("reported a local check that never ran: %+v", evidence)
		}
	}
	if !strings.Contains(provider.publication.Body, "Not run locally") || !strings.Contains(outcome.Handoff.Summary, "CI gates") {
		t.Fatalf("publication claims local verification: %s %+v", provider.publication.Body, outcome.Handoff)
	}
	if !strings.Contains(agent.prompt, "no verify command") {
		t.Fatalf("prompt does not explain the missing verify command: %s", agent.prompt)
	}
}

func TestPromptNamesTheVerifyCommand(t *testing.T) {
	options, claim, agent, _ := fixture(t)
	runner, _ := reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"`test -f implemented.txt`", "before proposing publication", "only part that commits, pushes"} {
		if !strings.Contains(agent.prompt, expected) {
			t.Fatalf("prompt missing %q: %s", expected, agent.prompt)
		}
	}
}

func TestFailedSetupBlocksTheTaskWithoutAFailedCheck(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	manager, err := workspace.New(workspace.Options{Root: options.Root, Setup: "echo bundle install failed: network unreachable; exit 6", MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	options.Workspaces = manager
	runner, _ := reconcile.New(options)
	outcome, err := runner.Run(context.Background(), claim)
	var human *reconcile.NeedsHuman
	if !errors.As(err, &human) || human.Code != "workspace_setup_failed" || human.Stage != "prepare" || human.Verification != "not_run" {
		t.Fatalf("setup failure not reported as blocked setup: %+v %v", human, err)
	}
	if !strings.Contains(human.Reason, "exit 6") || !strings.Contains(human.Reason, "network unreachable") {
		t.Fatalf("handoff lacks the command and its output: %q", human.Reason)
	}
	if agent.calls != 0 || provider.writes != 0 || outcome.Handoff == nil {
		t.Fatalf("calls=%d writes=%d handoff=%+v", agent.calls, provider.writes, outcome.Handoff)
	}
	for _, evidence := range outcome.Evidence {
		if evidence.Result == workerapi.EvidenceFailed {
			t.Fatalf("setup failure reported as a failed check: %+v", evidence)
		}
	}
	if _, err := os.Stat(filepath.Join(options.Root, "workspaces/trees/issue-48")); !os.IsNotExist(err) {
		t.Fatal("failed setup left its workspace", err)
	}
}

func TestAgentCommitsDoNotChangeWhatIsPublished(t *testing.T) {
	options, claim, agent, provider := fixture(t)
	options.Agent = implementationHostFunc(func(ctx context.Context, request agenthost.Request) (agenthost.Result, error) {
		result, err := agent.Run(ctx, request)
		// The agent ignores the rule and commits its work itself.
		if err := devenv.Run(ctx, request.Task, "git add -A && git -c user.name=Agent -c user.email=agent@example.com commit -qm 'agent commit' && echo late > late.txt", nil); err != nil {
			t.Fatal(err)
		}
		return result, err
	})
	runner, _ := reconcile.New(options)
	if _, err := runner.Run(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	repository, _ := options.Workspaces.RecoveryDirectory(context.Background(), options.Origin)
	show := func(args ...string) string {
		output, err := exec.Command("git", append([]string{"-C", repository}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(output))
	}
	head := provider.publication.HeadSHA
	if parent := show("rev-parse", head+"^"); parent != provider.snapshot.BaseSHA {
		t.Fatalf("publication parent %s is not the base %s", parent, provider.snapshot.BaseSHA)
	}
	if author := show("log", "-1", "--format=%an", head); author != "Dirigent" {
		t.Fatalf("publication is the agent's commit: %s", author)
	}
	if files := show("ls-tree", "-r", "--name-only", head); files != "README\nimplemented.txt\nlate.txt" {
		t.Fatalf("publication tree differs from the final workspace: %q", files)
	}
}
