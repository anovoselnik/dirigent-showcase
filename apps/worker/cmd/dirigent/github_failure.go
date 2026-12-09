package main

import (
	"errors"
	"net/http"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// githubRequestFailure classifies a rejected GitHub request by status and keeps
// its bounded cause, so the task outcome names the failing request. Transient
// server failures stay unclassified and retry through the caller's policy.
func githubRequestFailure(err error) (workerapi.Failure, bool) {
	var failure *githubapi.HTTPFailure
	if !errors.As(err, &failure) {
		return workerapi.Failure{}, false
	}
	cause := failure.Cause()
	switch {
	case failure.RateLimited():
		return workerapi.Failure{Category: workerapi.FailureGitHub, Code: "github_rate_limited", Message: "GitHub rate limited " + cause,
			Action: "Wait for the GitHub rate limit to reset; Dirigent retries automatically"}, true
	case failure.Transient:
		return workerapi.Failure{}, false
	case failure.Status == http.StatusUnauthorized:
		return workerapi.Failure{Category: workerapi.FailurePermissionDenied, Code: "github_authentication_failed", Message: "GitHub rejected the credential for " + cause,
			Action: "Reconnect the GitHub App installation or refresh the worker's GitHub credential, then reconcile again"}, true
	case failure.Status == http.StatusForbidden:
		action := "Grant the GitHub App installation access to this repository and the permission this endpoint needs, then reconcile again"
		if failure.Permission != "" {
			action = "Grant the GitHub App the " + failure.Permission + " permission, approve the updated installation permissions, and reconcile again"
		}
		return workerapi.Failure{Category: workerapi.FailurePermissionDenied, Code: "github_permission_denied", Message: "GitHub denied " + cause, Action: action}, true
	case failure.Status == http.StatusNotFound:
		return workerapi.Failure{Category: workerapi.FailurePermissionDenied, Code: "github_resource_not_found", Message: "GitHub resource missing or inaccessible: " + cause,
			Action: "Confirm the resource still exists and the GitHub App installation can access it, then reconcile again"}, true
	case failure.Status == http.StatusUnprocessableEntity:
		return workerapi.Failure{Category: workerapi.FailureSafetyCheckFailed, Code: "github_request_rejected", Message: "GitHub rejected " + cause,
			Action: "Resolve the rejection GitHub reported, such as branch protection or request validation, then reconcile again"}, true
	default:
		return workerapi.Failure{Category: workerapi.FailurePermissionDenied, Code: "github_request_failed", Message: "GitHub request failed: " + cause,
			Action: "Resolve the GitHub response for this request, then reconcile again"}, true
	}
}

// githubRejection classifies a GitHub client error the coordinator passed
// through while minting credentials for a task. GitHub refuses every retry of
// that request, so the task stops with GitHub's own status and reason.
func githubRejection(err error) (*scheduler.ExecutionFailure, bool) {
	reason, refused := workerapi.Refusal(err)
	var api *workerapi.APIError
	if !refused || !errors.As(err, &api) || api.Code != workerv1.GithubRejected {
		return nil, false
	}
	return &scheduler.ExecutionFailure{Cause: err, Failure: workerapi.Failure{Category: workerapi.FailurePermissionDenied, Code: "github_rejected", Message: reason, Permanent: true,
		Action: "Resolve what GitHub reported for the GitHub App installation, such as approving newly requested permissions, then request the task again"}}, true
}

// githubUnavailable defers PR care after GitHub kept failing transiently (5xx,
// 408 or rate limit) through the request's own bounded retries. The task waits
// for a short recheck, or the provider's reset, without spending a retry or
// reporting a local cause. A provider wait reports its quota and reset in one
// message instead of the underlying response.
func githubUnavailable(err error) (*scheduler.ExecutionFailure, bool) {
	var failure *githubapi.HTTPFailure
	if !errors.As(err, &failure) || !failure.Transient {
		return nil, false
	}
	var wait *githubapi.RateLimitWait
	if errors.As(err, &wait) {
		classified := workerapi.Failure{Category: workerapi.FailureGitHub, Code: "github_unavailable", Message: wait.Summary(),
			Action: "No action needed; Dirigent rechecks the PR after GitHub's requested delay"}
		if wait.QuotaWait() {
			classified.Code = "github_rate_limited"
			classified.Action = "Wait for the GitHub rate limit to reset; Dirigent retries automatically"
		}
		return &scheduler.ExecutionFailure{Cause: err, AvailableAt: observationRetry(err), Failure: classified}, true
	}
	classified, ok := githubRequestFailure(err)
	if !ok {
		classified = workerapi.Failure{Category: workerapi.FailureGitHub, Code: "github_unavailable", Message: "GitHub was temporarily unavailable: " + failure.Cause(),
			Action: "No action needed; Dirigent rechecks the PR shortly"}
	}
	return &scheduler.ExecutionFailure{Cause: err, AvailableAt: observationRetry(err), Failure: classified}, true
}
