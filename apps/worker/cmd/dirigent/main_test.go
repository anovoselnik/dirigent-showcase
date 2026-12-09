package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestClassifyObservationFailure(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		category workerapi.FailureCategory
		code     string
	}{
		{name: "stale resource", err: fmt.Errorf("wrapped: %w", githubapi.ErrStaleResource), category: workerapi.FailureProvider, code: "stale_observed_baseline"},
		{name: "cancelled", err: fmt.Errorf("wrapped: %w", context.Canceled), category: workerapi.FailureNetwork, code: "observation_cancelled"},
		{name: "deadline exceeded", err: context.DeadlineExceeded, category: workerapi.FailureNetwork, code: "observation_cancelled"},
		{name: "permission denied", err: &githubapi.HTTPFailure{Status: 403}, category: workerapi.FailurePermissionDenied, code: "github_permission_denied"},
		{name: "rate limited", err: &githubapi.HTTPFailure{Status: 403, Transient: true}, category: workerapi.FailureGitHub, code: "github_rate_limited"},
		{name: "server unavailable", err: &githubapi.HTTPFailure{Status: 503, Transient: true}, category: workerapi.FailureGitHub, code: "observation_failed"},
		{name: "GitHub failure", err: errors.New("authentication failed"), category: workerapi.FailureGitHub, code: "observation_failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			category, code := classifyObservationFailure(test.err)
			if category != test.category || code != test.code {
				t.Fatalf("classification = %s/%s, want %s/%s", category, code, test.category, test.code)
			}
		})
	}
}

func TestStatusUsesTheMachineLoginAndRendersCoordinatorHealth(t *testing.T) {
	const secret = testMachineLogin
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests++
		if request.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("request did not use the machine login")
		}
		response.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(request.URL.Path, "/heartbeats") {
			_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","accepted_at":"2026-09-04T08:00:00Z","coordinator_status":{"connectivity":"connected","webhook_delivery":"degraded","repository_monitoring":"waiting","detail":"github_rate_limited; retry scheduled"}}`))
			return
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["execution"] != nil {
			t.Errorf("status session registered an execution run: %#v", body)
		}
		response.WriteHeader(http.StatusCreated)
		_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","project_id":59,"protocol_version":"2026-12-04.1","development_mode":"observation_only","branch_update":{"strategy":"manual","conflicts":"manual","max_attempts":0,"timeout_seconds":0,"owned_pull_requests":[]},"publication":{"readiness":"ready"},"coordinator_status":{"connectivity":"connected","webhook_delivery":"degraded","repository_monitoring":"waiting","detail":"github_rate_limited; retry scheduled"}}`))
	}))
	defer server.Close()
	useMachineLogins(t, &memoryMachineLogins{logins: map[string]string{server.URL: secret}})

	var output bytes.Buffer
	err := run(
		context.Background(),
		[]string{"worker", "status", "--api-origin", server.URL, "--project-id", "59", "--client-version", "0.2.0"},
		strings.NewReader(""),
		&output,
	)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 1 || !strings.Contains(output.String(), "Coordinator connected; webhook delivery degraded; repository monitoring waiting: github_rate_limited; retry scheduled") {
		t.Fatalf("requests = %d, output = %q", requests, output.String())
	}
}
