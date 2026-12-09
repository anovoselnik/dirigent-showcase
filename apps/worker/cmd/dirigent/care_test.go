package main

import (
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/prcare"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/google/uuid"
)

func TestUnavailableCareSkillKeepsEngineAndObservationSchedulerAvailable(t *testing.T) {
	root := testenv.TempDir(t)
	for _, args := range [][]string{{"init", root}, {"-C", root, "remote", "add", "origin", "https://github.com/acme/repo.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	bin := testenv.TempDir(t)
	developerShell(t, bin)
	os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 1\n"), 0700)
	t.Setenv("DIRIGENT_GITHUB_TOKEN", "read-only")
	engine, err := localengine.Open(localengine.Options{Root: filepath.Join(root, ".dirigent"), Repository: "acme/repo"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	policy := controlroot.Default("http://127.0.0.1:3292", 1, "acme/repo")
	policy.Care = controlroot.CarePolicy{Mode: "maintenance", Skill: "repo:babysit-pr", Providers: []controlroot.ProviderPolicy{{Name: "codex"}}, TimeoutSeconds: 60}
	client, err := workerapi.NewClient(policy.APIOrigin, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newEngineScheduler(client, policy, engine, root, reviewReadyPublicationPolicy()); err != nil {
		t.Fatalf("missing skill stopped scheduler: %v", err)
	}
	run, status, err := newCareExecution(root, policy, engine, nil)
	if err != nil || run == nil || !strings.Contains(status(), "observation remains active") {
		t.Fatalf("care=%v status=%s error=%v", run != nil, status(), err)
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Worker, State: "degraded", Message: status()}); err != nil {
		t.Fatalf("engine controls unavailable: %v", err)
	}
}

func TestCareFailureDisposition(t *testing.T) {
	for _, fixture := range []struct {
		err      error
		category workerapi.FailureCategory
	}{
		{&prcare.SkillUnavailable{Cause: errors.New("removed")}, workerapi.FailureInvalidConfiguration},
		{&agenthost.FallbackBlocked{Cause: errors.New("dirty")}, workerapi.FailureSafetyCheckFailed},
		{&agenthost.ProviderFailure{Provider: "claude", Code: "prerequisite_unavailable"}, workerapi.FailureInvalidConfiguration},
		{&agenthost.ProviderFailure{Provider: "codex", Code: "schema_invalid_after_repair"}, workerapi.FailureSafetyCheckFailed},
		{&prcare.InvalidConclusion{Reason: "missed blocker"}, workerapi.FailureSafetyCheckFailed},
		{&githubapi.HTTPFailure{Status: 403}, workerapi.FailurePermissionDenied},
		{githubapi.ErrIncompleteCareReview, workerapi.FailureSafetyCheckFailed},
		{githubapi.ErrIncompleteCareSpec, workerapi.FailureSafetyCheckFailed},
		{githubapi.ErrStaleResource, workerapi.FailureProvider},
		{&agenthost.ProviderFailure{Provider: "codex", Code: "process_failed"}, workerapi.FailureProvider},
		{&agenthost.ProviderFailure{Provider: "claude", Code: "usage_limited"}, workerapi.FailureProvider},
	} {
		var failure *scheduler.ExecutionFailure
		if !errors.As(careFailure(fixture.err), &failure) || failure.Failure.Category != fixture.category {
			t.Fatalf("error=%v category=%s", failure, fixture.category)
		}
	}
}

func TestRejectedProviderRequestStopsRetriesAndShowsProviderMessage(t *testing.T) {
	rejected := &agenthost.ProviderFailure{Provider: "codex", Code: "request_invalid", Message: "HTTP 400: Invalid schema for response_format 'codex_output_schema'"}
	for name, mapped := range map[string]error{"care": careFailure(rejected), "implementation": automaticIssueFailure(rejected, "agent")} {
		var failure *scheduler.ExecutionFailure
		if !errors.As(mapped, &failure) || !failure.Failure.Permanent || failure.Failure.Code != "provider_request_invalid" || !failure.AvailableAt.IsZero() ||
			failure.Failure.Message != "codex rejected the request as invalid and will not be retried: HTTP 400: Invalid schema for response_format 'codex_output_schema'" {
			t.Fatalf("%s: %+v", name, failure)
		}
	}
	// The reported task is not due again until an operator requests it.
	code := "provider_request_invalid"
	stopped := &workerv1.WorkerTaskState{ResourceKind: "pull_request", Status: "blocked", RetryCount: 3, RetryLimit: 3, FailureCode: &code}
	if taskDue(stopped, &workerv1.RepositoryEventHint{}, true) {
		t.Fatal("rejected request is retried on new activity")
	}
	request := uuid.New()
	stopped.RequestId = &request
	if !taskDue(stopped, nil, false) {
		t.Fatal("an explicit request must run the task again")
	}
	var failure *scheduler.ExecutionFailure
	if !errors.As(careFailure(&agenthost.ProviderFailure{Provider: "codex", Code: "process_failed"}), &failure) || failure.Failure.Permanent {
		t.Fatalf("ordinary process failure became permanent: %+v", failure)
	}
}

func TestGitHubRejectionPassedThroughTheCoordinatorStopsTheTaskWithItsReason(t *testing.T) {
	reason := "GitHub rejected the request (HTTP 422): The permissions requested are not granted to this installation."
	rejected := &workerapi.APIError{Code: workerv1.GithubRejected, Message: reason, RequestID: "request-1"}
	for name, mapped := range map[string]error{"care": careFailure(rejected), "maintenance": maintenanceFailure(rejected), "implementation": automaticIssueFailure(rejected, "publication")} {
		var failure *scheduler.ExecutionFailure
		if !errors.As(mapped, &failure) || !failure.Failure.Permanent || failure.Failure.Code != "github_rejected" || failure.Failure.Message != reason || failure.Failure.Category != workerapi.FailurePermissionDenied {
			t.Fatalf("%s: %+v", name, failure)
		}
	}
	if supervised := implementationFailure(rejected, reason); !supervised.Permanent || supervised.Code != "github_rejected" {
		t.Fatalf("supervised: %+v", supervised)
	}
	unavailable := &workerapi.APIError{Code: workerv1.TemporarilyUnavailable, Message: "GitHub authorization is temporarily unavailable", Retryable: true}
	var failure *scheduler.ExecutionFailure
	if errors.As(careFailure(unavailable), &failure) && failure.Failure.Permanent {
		t.Fatalf("retryable coordinator failure became permanent: %+v", failure)
	}
}

func TestTransientCareReadsRemainRetryable(t *testing.T) {
	for _, err := range []error{&githubapi.HTTPFailure{Status: 429, Transient: true}, &githubapi.HTTPFailure{Status: 503, Transient: true}} {
		var failure *scheduler.ExecutionFailure
		if errors.As(careFailure(err), &failure) && failure.Failure.Category != workerapi.FailureGitHub {
			t.Fatalf("transient read became terminal: %+v", failure)
		}
	}
}
