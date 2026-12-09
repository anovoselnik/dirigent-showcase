package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

func TestFailedFetchReachesTheTaskWithItsCause(t *testing.T) {
	for cause, want := range map[workspace.FetchCause]struct {
		category workerapi.FailureCategory
		code     string
	}{
		workspace.FetchAuthentication: {workerapi.FailurePermissionDenied, "repository_fetch_unauthenticated"},
		workspace.FetchHostKey:        {workerapi.FailureInvalidConfiguration, "repository_host_key_untrusted"},
		workspace.FetchNotFound:       {workerapi.FailureInvalidConfiguration, "repository_not_found"},
		workspace.FetchNetwork:        {workerapi.FailureNetwork, "repository_unreachable"},
		workspace.FetchTimedOut:       {workerapi.FailureNetwork, "repository_fetch_timed_out"},
		workspace.FetchOther:          {workerapi.FailureSafetyCheckFailed, "repository_fetch_failed"},
	} {
		fetch := &workspace.FetchFailed{Origin: "git@github.com:acme/private.git", Cause: cause, Detail: "git's reason", Err: errors.New("exit status 128")}
		err := fmt.Errorf("prepare: %w", fetch)
		var failure *scheduler.ExecutionFailure
		if !errors.As(automaticIssueFailure(err, "preparation"), &failure) || failure.Failure.Category != want.category || failure.Failure.Code != want.code || failure.Failure.Permanent ||
			!strings.Contains(failure.Failure.Message, "git's reason") || failure.Failure.Action == "" || failure.Failure.Stage != "preparation" {
			t.Fatalf("%s: %+v", cause, failure)
		}
		if supervised := implementationFailure(err, err.Error()); supervised.Category != want.category || supervised.Code != want.code || supervised.Action != failure.Failure.Action {
			t.Fatalf("%s supervised: %+v", cause, supervised)
		}
	}
}

func TestUnreadableDeveloperEnvironmentReachesTheTaskAsConfiguration(t *testing.T) {
	err := fmt.Errorf("prepare: %w", &devenv.EnvironmentError{Shell: "/bin/zsh", Dir: "/work/app", Err: errors.New("exit status 1")})
	var failure *scheduler.ExecutionFailure
	if !errors.As(automaticIssueFailure(err, "preparation"), &failure) || failure.Failure.Code != "developer_environment_unreadable" || !strings.Contains(failure.Failure.Message, "/bin/zsh") {
		t.Fatalf("%+v", failure)
	}
}

// A branch update ls-remote or push that could not reach the Git host is a
// retried network failure; any other refusal keeps its own classification.
func TestUnreachableBranchUpdatePushReachesTheTaskAsNetwork(t *testing.T) {
	err := fmt.Errorf("apply: %w", &githubapi.RemoteFailed{Operation: "push", Cause: workspace.FetchNetwork, Detail: "Could not resolve host: github.com", Err: errors.New("exit status 128")})
	var failure *scheduler.ExecutionFailure
	if !errors.As(careFailure(err), &failure) || failure.Failure.Category != workerapi.FailureNetwork || failure.Failure.Code != "repository_unreachable" || failure.Failure.Permanent || !strings.Contains(failure.Failure.Message, "Could not resolve host") {
		t.Fatalf("%+v", failure)
	}
	refused := &githubapi.RemoteFailed{Operation: "push", Cause: workspace.FetchOther, Detail: "pre-receive hook declined", Err: errors.New("exit status 1")}
	if _, ok := remoteFailure(refused); ok {
		t.Fatal("refused push classified as unreachable")
	}
}
