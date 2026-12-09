package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func reviewReadyPublicationPolicy() workerv1.ProjectPublicationPolicy {
	return workerv1.ProjectPublicationPolicy{Readiness: workerv1.ProjectPublicationPolicyReadinessReady}
}

func TestAutomaticEngineSelectsIssuesOnlyWithExplicitPolicy(t *testing.T) {
	root := testenv.TempDir(t)
	for _, args := range [][]string{{"init", root}, {"-C", root, "remote", "add", "origin", "git@github.com:acme/widget.git"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", output, err)
		}
	}
	bin := testenv.TempDir(t)
	developerShell(t, bin)
	os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 1\n"), 0700)
	engine, err := localengine.Open(localengine.Options{Root: filepath.Join(root, ".dirigent"), Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	client, err := workerapi.NewClient("https://rails.example", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	p := controlroot.Default("https://rails.example", 37, "acme/widget")
	p.Implementation = controlroot.ImplementationPolicy{Enabled: true, Providers: []controlroot.ProviderPolicy{{Name: "codex"}}, TimeoutSeconds: 600}
	for _, automatic := range []bool{false, true} {
		p.Implementation.Automatic = automatic
		options, err := engineSchedulerOptions(client, p, engine, root, reviewReadyPublicationPolicy())
		if err != nil {
			t.Fatal(err)
		}
		if options.NextIssue == nil || options.NextCare == nil {
			t.Fatalf("automatic=%v lost issue or PR selection", automatic)
		}
	}
	// Project authority replaces local execution booleans.
	p.Implementation.Enabled, p.Implementation.Automatic = false, false
	for _, mode := range []string{"automatic", "supervised", "observation_only"} {
		effective, err := effectiveDevelopmentPolicy(p, mode)
		if err != nil {
			t.Fatal(err)
		}
		options, err := engineSchedulerOptions(client, effective, engine, root, reviewReadyPublicationPolicy())
		if err != nil {
			t.Fatal(err)
		}
		if (options.NextIssue != nil) != (mode != "observation_only") {
			t.Fatalf("%s issue selection mismatch", mode)
		}
	}
	p.Implementation.Enabled, p.Implementation.Automatic = true, true
	os.Remove(filepath.Join(bin, "codex"))
	if _, err := engineSchedulerOptions(client, p, engine, root, reviewReadyPublicationPolicy()); err == nil || !strings.Contains(err.Error(), "Codex missing") {
		t.Fatalf("automatic engine started without its provider: %v", err)
	}
	if !strings.Contains(installations.String(), "codex missing from PATH") {
		t.Fatalf("health keeps a provider that is gone: %s", installations.String())
	}
}

type issueRunnerFunc func(context.Context, reconcile.Claim) (workerapi.Outcome, error)

func (f issueRunnerFunc) Run(ctx context.Context, c reconcile.Claim) (workerapi.Outcome, error) {
	return f(ctx, c)
}

type issueLoaderFunc func(context.Context, workerapi.ResourceTarget) (githubapi.IssueSnapshot, error)

func (f issueLoaderFunc) LoadIssue(ctx context.Context, target workerapi.ResourceTarget) (githubapi.IssueSnapshot, error) {
	return f(ctx, target)
}

func TestSettledIssueResultRequiresCurrentIneligibility(t *testing.T) {
	loads := 0
	loader := issueLoaderFunc(func(context.Context, workerapi.ResourceTarget) (githubapi.IssueSnapshot, error) {
		loads++
		return githubapi.IssueSnapshot{}, &githubapi.IssueIneligible{Reason: "closed"}
	})
	result := settledIssueResult(loader, &githubapi.IssueIneligible{Reason: "closed"})
	if result.Outcome.Summary == "" || len(result.Outcome.Evidence) != 1 {
		t.Fatalf("missing no-work outcome: %+v", result.Outcome)
	}
	if err := result.Revalidator.Revalidate(context.Background(), workerapi.ResourceTarget{}); err != nil || loads != 1 {
		t.Fatalf("ineligibility revalidation: %v loads=%d", err, loads)
	}

	result = settledIssueResult(issueLoaderFunc(func(context.Context, workerapi.ResourceTarget) (githubapi.IssueSnapshot, error) {
		return githubapi.IssueSnapshot{Number: 48}, nil
	}), &githubapi.IssueIneligible{Reason: "closed"})
	if err := result.Revalidator.Revalidate(context.Background(), workerapi.ResourceTarget{}); !errors.Is(err, githubapi.ErrStaleResource) {
		t.Fatalf("reselected issue was settled: %v", err)
	}
}

func TestScheduledIssueDefersVerifiedCompletionToScheduler(t *testing.T) {
	checks := 0
	verifier := workerapi.RevalidatorFunc(func(context.Context, workerapi.ResourceTarget) error { checks++; return nil })
	runner := issueRunnerFunc(func(ctx context.Context, c reconcile.Claim) (workerapi.Outcome, error) {
		outcome := workerapi.Outcome{Summary: "Draft PR published and verified"}
		return outcome, c.Finish(ctx, outcome, verifier)
	})
	// No usable transport: an early call to the embedded claim's Finish fails.
	result, err := executeScheduledIssue(context.Background(), runner, &workerapi.TaskAttempt{})
	if err != nil || checks != 0 || result.Revalidator == nil || result.Outcome.Summary == "" {
		t.Fatalf("completion was not deferred: %+v %v checks=%d", result, err, checks)
	}
	if err := result.Revalidator.Revalidate(context.Background(), workerapi.ResourceTarget{}); err != nil || checks != 1 {
		t.Fatal("scheduler lost the publication revalidator")
	}
}

func TestScheduledIssuePreservesNeedsHumanHandoffWithoutRetryLoop(t *testing.T) {
	runner := issueRunnerFunc(func(context.Context, reconcile.Claim) (workerapi.Outcome, error) {
		return workerapi.Outcome{Handoff: &workerapi.Handoff{Summary: "Verification failed in preserved workspace"}}, &reconcile.NeedsHuman{Reason: "Verification failed"}
	})
	result, err := executeScheduledIssue(context.Background(), runner, &workerapi.TaskAttempt{})
	var failure *scheduler.ExecutionFailure
	if !errors.As(err, &failure) || failure.Failure.Category != workerapi.FailureNeedsHuman || result.Outcome.Handoff == nil {
		t.Fatalf("lost classified handoff: %+v %v", result, err)
	}
	if failure.Failure.Action != "Verification failed" || failure.Failure.Verification != "not_run" {
		t.Fatalf("lost structured blocker: %+v", failure.Failure)
	}
}

func TestUnclassifiedAutomaticIssueFailureKeepsPreparationCauseLocal(t *testing.T) {
	cause := errors.New("credential helper socket disappeared")
	err := automaticIssueFailure(cause, "preparation")
	var failure *scheduler.ExecutionFailure
	if !errors.As(err, &failure) || failure.Failure.Code != "issue_execution_failed" || failure.Failure.Stage != "preparation" || failure.Failure.Verification != "not_run" || !errors.Is(err, cause) {
		t.Fatalf("unclassified preparation failure lost: %+v", err)
	}
}

func TestTimedOutTurnWithPreservedProgressStaysRetryable(t *testing.T) {
	timeout := &agenthost.TurnTimedOut{Provider: "claude"}
	err := automaticIssueFailure(&reconcile.StageError{Stage: "agent", Err: &reconcile.TimedOut{Files: 6, Err: timeout}}, "agent")
	var failure *scheduler.ExecutionFailure
	if !errors.As(err, &failure) || failure.Failure.Category != workerapi.FailureProvider || failure.Failure.Code != "agent_turn_timed_out" || !strings.Contains(failure.Failure.Message, "6 changed files preserved") || failure.Failure.Stage != "agent" {
		t.Fatalf("preserved timeout failure: %+v", err)
	}
	// Without preserved progress a timeout fails as before.
	err = automaticIssueFailure(timeout, "agent")
	if !errors.As(err, &failure) || failure.Failure.Code != "issue_execution_failed" {
		t.Fatalf("timeout without progress: %+v", err)
	}
}

func TestImplementationAgentFallsBackFromUsageLimitedCodexToClaude(t *testing.T) {
	root := testenv.TempDir(t)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	bin := testenv.TempDir(t)
	developerShell(t, bin)
	claude := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
model=""
while [ "$#" -gt 0 ]; do
 case "$1" in
 --session-id) shift; session="$1" ;;
 --model) shift; model="$1" ;;
 esac
 shift
done
test "$model" = claude-opus-5-5
cat >/dev/null
echo implemented > change.txt
printf '{"type":"result","session_id":"%s","structured_output":{"schema_version":2,"summary":"Implemented by Claude","description":{"title":"Issue implementation","why":"The issue requires the requested behavior.","changes":["Implement the requested behavior.","Cover it with regression tests."],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":true}}\n' "$session"
`
	os.WriteFile(filepath.Join(bin, "claude"), []byte(claude), 0700)
	policy := controlroot.Default("https://rails.example", 37, "acme/widget")
	policy.Implementation = controlroot.ImplementationPolicy{Enabled: true, Providers: []controlroot.ProviderPolicy{{Name: "claude", Model: "claude-opus-5-5"}}, TimeoutSeconds: 60}
	// A Claude-only project needs no Codex installation or login.
	if _, err := newIssueAgent(root, policy); err != nil {
		t.Fatalf("Claude-only implementation required Codex: %v", err)
	}
	os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\ncat >/dev/null\necho '{\"type\":\"turn.failed\",\"error\":{\"message\":\"You'\"'\"'ve hit your usage limit.\"}}'\nexit 1\n"), 0700)
	policy.Implementation.Providers = []controlroot.ProviderPolicy{{Name: "codex"}, {Name: "claude", Model: "claude-opus-5-5"}}
	host, err := newIssueAgent(root, policy)
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	var started []string
	agent := reportedAgent{Host: host, started: func(name string) { started = append(started, name) }}
	result, err := agent.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement issue #1.", CheckBaseline: func(context.Context) error { return nil }})
	if err != nil || result.Summary != "Implemented by Claude" || len(started) != 2 || started[0] != "codex" || started[1] != "claude" {
		t.Fatalf("result=%+v started=%v err=%v", result, started, err)
	}
	// A usage-limited provider is skipped until it can run again.
	started = nil
	result, err = agent.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement issue #1.", CheckBaseline: func(context.Context) error { return nil }})
	if err != nil || result.Summary != "Implemented by Claude" || len(started) != 1 || started[0] != "claude" {
		t.Fatalf("usage-limited provider rerun: result=%+v started=%v err=%v", result, started, err)
	}
	// Once the first provider has changed the workspace, fallback is refused.
	os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\ncat >/dev/null\nexit 1\n"), 0700)
	if host, err = newIssueAgent(root, policy); err != nil {
		t.Fatal(err)
	}
	agent = reportedAgent{Host: host, started: func(name string) { started = append(started, name) }}
	started = nil
	_, err = agent.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement issue #1.", CheckBaseline: func(context.Context) error { return errors.New("dirty") }})
	var blocked *agenthost.FallbackBlocked
	if !errors.As(err, &blocked) || len(started) != 1 {
		t.Fatalf("fallback from a changed baseline: started=%v err=%v", started, err)
	}
	// An upgraded Claude Code runs on the next turn without a restart, and
	// worker health shows the installation the turn used.
	os.WriteFile(filepath.Join(bin, "claude"), []byte(strings.Replace(strings.Replace(claude, "Implemented by Claude", "Implemented by upgraded Claude", 1), `[ "${1:-}" = --version ] && exit 0`, `[ "${1:-}" = --version ] && echo '9.9.9 (Claude Code)' && exit 0`, 1)), 0700)
	result, err = agent.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement issue #1.", Provider: "claude"})
	if err != nil || result.Summary != "Implemented by upgraded Claude" || !strings.Contains(installations.String(), "claude "+filepath.Join(bin, "claude")+" (9.9.9 (Claude Code))") {
		t.Fatalf("upgraded Claude Code not used: %+v %v %s", result, err, installations.String())
	}
	if failure := agentFailure(&agenthost.ProviderFailure{Provider: "codex", Code: "usage_limited"}); failure == nil || failure.Failure.Code != "provider_usage_limited" || !strings.Contains(failure.Failure.Message, "usage limit reached (reset time not reported)") || time.Until(failure.AvailableAt) < 14*time.Minute || time.Until(failure.AvailableAt) > agenthost.UsageLimitBackoff {
		t.Fatalf("usage limit not reported distinctly with bounded backoff: %+v", failure)
	}
	reset := time.Now().Add(36 * time.Hour).Truncate(time.Minute)
	if failure := agentFailure(&agenthost.ProviderFailure{Provider: "codex", Code: "usage_limited", ResetAt: reset}); failure == nil || !failure.AvailableAt.Equal(reset) || !strings.Contains(failure.Failure.Message, "resets "+reset.Local().Format("2006-01-02 15:04")) {
		t.Fatalf("usage limit wait ignored the provider reset: %+v", failure)
	}
	// A failed login is a worker-wide wait that spends no retry budget.
	if failure := agentFailure(&agenthost.ProviderFailure{Provider: "claude", Code: "unauthenticated"}); failure == nil || failure.Failure.Code != "provider_unauthenticated" || failure.Unauthenticated != "claude" || failure.AvailableAt.IsZero() || !strings.Contains(failure.Failure.Message, "claude authentication expired or missing") {
		t.Fatalf("failed login not reported distinctly as a wait: %+v", failure)
	}
}
