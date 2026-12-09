package reconcile_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
)

type scriptedAgent struct {
	prompts []string
	turns   []func(agenthost.Request) (agenthost.Result, error)
}

func (a *scriptedAgent) Run(_ context.Context, r agenthost.Request) (agenthost.Result, error) {
	a.prompts = append(a.prompts, r.Prompt)
	turn := a.turns[0]
	a.turns = a.turns[1:]
	return turn(r)
}

func implemented(r agenthost.Request) (agenthost.Result, error) {
	if err := os.WriteFile(filepath.Join(r.Task.Workspace, "implemented.txt"), []byte("verified change"), 0600); err != nil {
		return agenthost.Result{}, err
	}
	return agenthost.Result{SchemaVersion: 2, Summary: "Implemented", Description: agenthost.ImplementationDescription{Title: "Implement issue", Why: "The issue requires the requested behavior.", Changes: []string{"Implement the requested behavior.", "Cover the behavior with regression tests."}, ReviewerNotes: []string{}}, Findings: []string{}, Blockers: []string{}, ProposePublication: true}, nil
}

func TestTimedOutTurnWithChangesResumesNextAttempt(t *testing.T) {
	options, claim, _, provider := fixture(t)
	var resumedFiles map[string]string
	agent := &scriptedAgent{turns: []func(agenthost.Request) (agenthost.Result, error){
		func(r agenthost.Request) (agenthost.Result, error) {
			os.WriteFile(filepath.Join(r.Task.Workspace, "README"), []byte("edited base"), 0600)
			os.MkdirAll(filepath.Join(r.Task.Workspace, "pkg"), 0700)
			os.WriteFile(filepath.Join(r.Task.Workspace, "pkg", "partial.go"), []byte("package pkg\n"), 0600)
			return agenthost.Result{}, &agenthost.TurnTimedOut{Provider: "claude", Summary: "Wrote pkg/partial.go; suites remain"}
		},
		func(r agenthost.Request) (agenthost.Result, error) {
			resumedFiles = map[string]string{}
			for _, name := range []string{"README", "pkg/partial.go"} {
				data, _ := os.ReadFile(filepath.Join(r.Task.Workspace, name))
				resumedFiles[name] = string(data)
			}
			return implemented(r)
		},
	}}
	options.Agent = agent
	runner, err := reconcile.New(options)
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.Run(context.Background(), claim)
	var timedOut *reconcile.TimedOut
	if !errors.As(err, &timedOut) || timedOut.Files != 2 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed-out turn err=%v", err)
	}
	snapshot, err := reconcile.LoadResume(options.Root, 48)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	if !slices.Equal(snapshot.Files, []string{"README", "pkg/partial.go"}) || snapshot.Summary != "Wrote pkg/partial.go; suites remain" || snapshot.Provider != "claude" || snapshot.BaseSHA != provider.snapshot.BaseSHA || !strings.Contains(string(snapshot.Patch), "partial.go") {
		t.Fatalf("snapshot=%+v", snapshot)
	}

	outcome, err := runner.Run(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	if resumedFiles["README"] != "edited base" || resumedFiles["pkg/partial.go"] != "package pkg\n" {
		t.Fatalf("resumed workspace=%v", resumedFiles)
	}
	prompt := agent.prompts[1]
	if strings.Contains(agent.prompts[0], "Resumed attempt") || !strings.Contains(prompt, "Resumed attempt") || !strings.Contains(prompt, "Files already changed:\n- README\n- pkg/partial.go") || !strings.Contains(prompt, "Wrote pkg/partial.go; suites remain") {
		t.Fatalf("resume prompt=%s", prompt)
	}
	if outcome.Handoff == nil || !strings.Contains(outcome.Handoff.Summary, "resumed from a timed-out attempt with 2 changed files") {
		t.Fatalf("handoff=%+v", outcome.Handoff)
	}
	if snapshot, err := reconcile.LoadResume(options.Root, 48); err != nil || snapshot != nil {
		t.Fatalf("consumed snapshot remains: %+v %v", snapshot, err)
	}
}

func TestTimedOutTurnWithoutChangesStartsFresh(t *testing.T) {
	options, claim, _, _ := fixture(t)
	agent := &scriptedAgent{turns: []func(agenthost.Request) (agenthost.Result, error){
		func(agenthost.Request) (agenthost.Result, error) {
			return agenthost.Result{}, &agenthost.TurnTimedOut{Provider: "codex", Summary: "Still reading"}
		},
		implemented,
	}}
	options.Agent = agent
	runner, _ := reconcile.New(options)
	_, err := runner.Run(context.Background(), claim)
	var timedOut *reconcile.TimedOut
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timedOut) {
		t.Fatalf("timed-out turn without changes err=%v", err)
	}
	if _, err := os.Stat(reconcile.ResumePath(options.Root, 48)); !os.IsNotExist(err) {
		t.Fatalf("snapshot recorded without changes: %v", err)
	}
	outcome, err := runner.Run(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(agent.prompts[1], "Resumed attempt") || strings.Contains(outcome.Handoff.Summary, "resumed") {
		t.Fatalf("fresh attempt reported a resume: %s", outcome.Handoff.Summary)
	}
}

func TestStaleResumeSnapshotIsDroppedForFreshAttempt(t *testing.T) {
	options, claim, _, provider := fixture(t)
	stale := reconcile.ResumeSnapshot{Issue: 48, BaseSHA: provider.snapshot.BaseSHA, Files: []string{"missing.txt"}, Patch: []byte("diff --git a/missing.txt b/missing.txt\n--- a/missing.txt\n+++ b/missing.txt\n@@ -1 +1 @@\n-old\n+new\n")}
	data, _ := json.Marshal(stale)
	os.MkdirAll(filepath.Dir(reconcile.ResumePath(options.Root, 48)), 0700)
	if err := os.WriteFile(reconcile.ResumePath(options.Root, 48), data, 0600); err != nil {
		t.Fatal(err)
	}
	agent := &scriptedAgent{turns: []func(agenthost.Request) (agenthost.Result, error){implemented}}
	options.Agent = agent
	runner, _ := reconcile.New(options)
	outcome, err := runner.Run(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(agent.prompts[0], "Resumed attempt") || strings.Contains(outcome.Handoff.Summary, "resumed") {
		t.Fatalf("stale snapshot resumed: %s", agent.prompts[0])
	}
	if _, err := os.Stat(reconcile.ResumePath(options.Root, 48)); !os.IsNotExist(err) {
		t.Fatalf("stale snapshot kept: %v", err)
	}
}

func TestVerifyThatCannotRunKeepsTheWorkspaceAndTheNextAttemptResumes(t *testing.T) {
	options, claim, _, provider := fixture(t)
	shell := os.Getenv("SHELL")
	var resumed string
	agent := &scriptedAgent{turns: []func(agenthost.Request) (agenthost.Result, error){
		func(r agenthost.Request) (agenthost.Result, error) {
			result, err := implemented(r)
			result.Provider, result.Summary = "claude", "Implemented and verified locally"
			// The controller's own verify step then cannot start the developer shell.
			t.Setenv("SHELL", "/no-such-dirigent-shell")
			return result, err
		},
		func(r agenthost.Request) (agenthost.Result, error) {
			data, _ := os.ReadFile(filepath.Join(r.Task.Workspace, "implemented.txt"))
			resumed = string(data)
			return implemented(r)
		},
	}}
	options.Agent = agent
	runner, _ := reconcile.New(options)
	_, err := runner.Run(context.Background(), claim)
	var human *reconcile.NeedsHuman
	if !errors.As(err, &human) || human.Code != "verification_failed" || !strings.Contains(human.Reason, "could not run") || len(agent.prompts) != 1 || provider.writes != 0 {
		t.Fatalf("err=%v turns=%d writes=%d", err, len(agent.prompts), provider.writes)
	}
	tree := filepath.Join(options.Root, "workspaces/trees/issue-48")
	if data, err := os.ReadFile(filepath.Join(tree, "implemented.txt")); err != nil || string(data) != "verified change" {
		t.Fatalf("finished work was discarded: %q %v", data, err)
	}
	if !strings.Contains(human.Reason, tree) {
		t.Fatalf("handoff does not name the kept workspace: %s", human.Reason)
	}
	snapshot, err := reconcile.LoadResume(options.Root, 48)
	if err != nil || snapshot == nil || snapshot.Reason != reconcile.ResumeVerificationUnavailable || !slices.Equal(snapshot.Files, []string{"implemented.txt"}) || snapshot.Provider != "claude" {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}

	t.Setenv("SHELL", shell)
	outcome, err := runner.Run(context.Background(), claim)
	if err != nil || provider.writes != 1 {
		t.Fatalf("retry err=%v writes=%d", err, provider.writes)
	}
	if resumed != "verified change" || !strings.Contains(agent.prompts[1], "could not run the verify command") {
		t.Fatalf("retry did not continue the kept work: %q %s", resumed, agent.prompts[1])
	}
	if !strings.Contains(outcome.Handoff.Summary, "resumed from an attempt whose verification could not run") {
		t.Fatalf("handoff=%+v", outcome.Handoff)
	}
}
