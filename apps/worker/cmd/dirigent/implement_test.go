package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/reconcile"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestTaskOutputStreamsWorkspaceCommandIntoJournal(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Secrets: []string{"provider-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	cursor := engine.Snapshot().Cursor
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = devenv.Run(ctx, devenv.Task{Workspace: testenv.TempDir(t)}, "printf 'provider-secret output\\n'", taskOutput{engine: engine, taskID: "provider-turn"})
	if err != nil {
		t.Fatalf("provider output interrupted its process: %v", err)
	}
	replay, err := localengine.Call(ctx, root, localengine.Request{Version: 1, Method: "replay", Cursor: cursor})
	if err != nil || len(replay.Events) != 1 {
		t.Fatalf("output replay: %+v, %v", replay, err)
	}
	event := replay.Events[0]
	if event.Kind != localengine.Agent || event.State != "running" || event.TaskID != "provider-turn" || event.Message != "[REDACTED] output\n" {
		t.Fatalf("provider output event: %+v", event)
	}
}

func TestSupervisedImplementationPreservesContextReadRetries(t *testing.T) {
	for _, fixture := range []struct {
		err      error
		category workerapi.FailureCategory
	}{
		{&githubapi.HTTPFailure{Status: 429, Transient: true}, workerapi.FailureGitHub},
		{&githubapi.HTTPFailure{Status: 503, Transient: true}, workerapi.FailureGitHub},
		{&githubapi.HTTPFailure{Status: 403, Transient: true}, workerapi.FailureGitHub},
		{&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, workerapi.FailureNetwork},
		{&net.DNSError{Err: "no such host", Name: "invalid.example", IsNotFound: true}, workerapi.FailureInvalidConfiguration},
		{&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, workerapi.FailureNetwork},
		{&net.DNSError{Err: "temporary resolver failure", IsTemporary: true}, workerapi.FailureNetwork},
		{io.ErrUnexpectedEOF, workerapi.FailureNetwork},
		{&reconcile.NeedsHuman{Reason: "missing specification context"}, workerapi.FailureNeedsHuman},
		{githubapi.ErrStaleResource, workerapi.FailureSafetyCheckFailed},
	} {
		category, _ := classifyImplementationFailure(fixture.err)
		if category != fixture.category {
			t.Fatalf("%v: category=%s want=%s", fixture.err, category, fixture.category)
		}
	}
}

func TestSupervisedFailuresReportTheExecutionStageForDurableBudgets(t *testing.T) {
	for _, stage := range []string{"agent", "verification", "commit", "snapshot", "recovery"} {
		err := &reconcile.StageError{Stage: stage, Err: errors.New("interrupted action")}
		failure := implementationFailure(err, "Failed current attempt")
		if failure.Stage != stage {
			t.Fatalf("lost %s stage: %+v", stage, failure)
		}
	}
	failure := implementationFailure(&reconcile.NeedsHuman{Stage: "verification", Verification: "failed", Reason: "repair failing check", Code: "verification_failed"}, "Failed current attempt")
	if failure.Stage != "verification" || failure.Verification != "failed" || failure.Code != "verification_failed" {
		t.Fatalf("lost execution failure evidence: %+v", failure)
	}
}
