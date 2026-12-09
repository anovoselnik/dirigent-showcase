package main

import (
	"errors"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// checkoutFailure reports a failure the developer fixes in their own
// checkout or shell: an unreadable developer environment, or a fetch from
// origin that Git refused, with its cause. Dirigent fetches with the
// developer's own Git credentials, so a terminal in the checkout fails alike.
func checkoutFailure(err error) (*scheduler.ExecutionFailure, bool) {
	var environment *devenv.EnvironmentError
	if errors.As(err, &environment) {
		return &scheduler.ExecutionFailure{Cause: err, Failure: workerapi.Failure{Category: workerapi.FailureInvalidConfiguration, Code: "developer_environment_unreadable", Message: environment.Error(),
			Action: "Make the login shell start cleanly in the checkout, then reconcile again"}}, true
	}
	var failed *workspace.FetchFailed
	if !errors.As(err, &failed) {
		return nil, false
	}
	failure := workerapi.Failure{Message: failed.Error()}
	switch failed.Cause {
	case workspace.FetchAuthentication:
		failure.Category, failure.Code = workerapi.FailurePermissionDenied, "repository_fetch_unauthenticated"
		failure.Action = "Make git fetch work in a terminal in the checkout with your own credential helper, SSH key or agent, then reconcile again"
	case workspace.FetchHostKey:
		failure.Category, failure.Code = workerapi.FailureInvalidConfiguration, "repository_host_key_untrusted"
		failure.Action = "Check the Git host's key against its published fingerprints, then connect once with ssh in a terminal to trust it, or replace a changed key in ~/.ssh/known_hosts only after checking the new key the same way; then reconcile again"
	case workspace.FetchNotFound:
		failure.Category, failure.Code = workerapi.FailureInvalidConfiguration, "repository_not_found"
		failure.Action = "Check the checkout's origin URL and that your Git credentials can read the repository, then reconcile again"
	case workspace.FetchNetwork:
		failure.Category, failure.Code = workerapi.FailureNetwork, "repository_unreachable"
		failure.Action = "Check the network connection to the Git host; Dirigent retries"
	case workspace.FetchTimedOut:
		failure.Category, failure.Code = workerapi.FailureNetwork, "repository_fetch_timed_out"
		failure.Action = "Run git fetch in a terminal in the checkout and make the credential available without an approval, for example by unlocking the keyring or SSH agent; Dirigent retries"
	default:
		failure.Category, failure.Code = workerapi.FailureSafetyCheckFailed, "repository_fetch_failed"
		failure.Action = "Run git fetch in a terminal in the checkout to see Git's full message, then reconcile again"
	}
	return &scheduler.ExecutionFailure{Cause: err, Failure: failure}, true
}

// remoteFailure reports a branch update ls-remote or push that could not reach
// the Git host. The update repeats on a later pass from the PR's current head.
func remoteFailure(err error) (*scheduler.ExecutionFailure, bool) {
	var failed *githubapi.RemoteFailed
	if !errors.As(err, &failed) || !failed.Unreachable() {
		return nil, false
	}
	return &scheduler.ExecutionFailure{Cause: err, Failure: workerapi.Failure{Category: workerapi.FailureNetwork, Code: "repository_unreachable", Message: failed.Error(),
		Action: "Check the network connection to the Git host; Dirigent retries"}}, true
}
