package workerapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

func TestClientReconnectsWithReusedSessionOptionsAfterHeartbeatFailure(t *testing.T) {
	sessions, heartbeats := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/worker/v1/sessions":
			sessions++
			var body workerv1.SessionRequest
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if body.ProtocolVersion != workerv1.CurrentProtocolVersion {
				t.Errorf("unexpected protocol revision: %q", body.ProtocolVersion)
			}
			response.WriteHeader(http.StatusCreated)
			_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","project_id":59,"protocol_version":"2026-12-04.1","development_mode":"observation_only","branch_update":{"strategy":"manual","conflicts":"manual","max_attempts":0,"timeout_seconds":0,"owned_pull_requests":[]},"publication":{"readiness":"ready"}}`))
		case "/worker/v1/sessions/11111111-1111-4111-8111-111111111111/heartbeats":
			heartbeats++
			if heartbeats == 1 {
				response.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","accepted_at":"2026-09-04T08:00:00Z"}`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "project-credential")
	if err != nil {
		t.Fatal(err)
	}
	options := SessionOptions{Execution: NewExecution("test worker"),
		ProjectID:     59,
		ClientName:    "dirigent-engine",
		ClientVersion: "0.2.0",
	}
	for attempt := 1; attempt <= 3; attempt++ {
		session, err := client.OpenSession(context.Background(), options)
		if err != nil {
			t.Fatalf("session attempt %d: %v", attempt, err)
		}
		err = session.Heartbeat(context.Background(), workerv1.HealthStateIdle)
		if attempt == 1 {
			var statusError *HTTPStatusError
			if !errors.As(err, &statusError) || statusError.Status != http.StatusServiceUnavailable {
				t.Fatalf("expected temporary heartbeat failure, got %v", err)
			}
		} else if err != nil {
			t.Fatalf("heartbeat after reconnect %d: %v", attempt, err)
		}
	}
	if sessions != 3 || heartbeats != 3 {
		t.Fatalf("requests: sessions=%d heartbeats=%d, want 3 each", sessions, heartbeats)
	}
}

func TestClientAuthenticatesAndReportsOnlyBoundedHealth(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests++
		if got := request.Header.Get("Authorization"); got != "Bearer project-credential" {
			t.Errorf("authorization = %q", got)
		}
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/worker/v1/sessions":
			var body map[string]any
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["project_id"] != float64(59) || body["client_name"] != "dirigent-go" {
				t.Errorf("unexpected session request: %#v", body)
			}
			response.WriteHeader(http.StatusCreated)
			_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","project_id":59,"protocol_version":"2026-12-04.1","development_mode":"observation_only","branch_update":{"strategy":"manual","conflicts":"manual","max_attempts":0,"timeout_seconds":0,"owned_pull_requests":[]},"publication":{"readiness":"ready"}}`))
		case "/worker/v1/sessions/11111111-1111-4111-8111-111111111111/heartbeats":
			var body map[string]any
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body) != 1 || body["health_state"] != "busy" {
				t.Errorf("heartbeat was not bounded: %#v", body)
			}
			_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","accepted_at":"2026-09-04T08:00:00Z"}`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL, "project-credential")
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.OpenSession(context.Background(), SessionOptions{Execution: NewExecution("test worker"),
		ProjectID:     59,
		ClientName:    "dirigent-go",
		ClientVersion: "0.2.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if session.ProjectID() != 59 {
		t.Fatalf("project ID = %d", session.ProjectID())
	}
	if err := session.Heartbeat(context.Background(), workerv1.HealthStateBusy); err != nil {
		t.Fatal(err)
	}
	if err := session.Heartbeat(context.Background(), workerv1.HealthState("overloaded")); err == nil {
		t.Fatal("out-of-contract heartbeat was accepted")
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2", requests)
	}
}

func TestClientReturnsSafeVersionedErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		response.WriteHeader(http.StatusUnauthorized)
		_, _ = response.Write([]byte(`{"error":{"code":"unauthenticated","message":"Machine login is invalid or was revoked; run dirigent login","request_id":"revoked","retryable":false}}`))
	}))
	defer server.Close()

	client, err := NewClient(server.URL, "revoked-credential")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.OpenSession(context.Background(), SessionOptions{Execution: NewExecution("test worker"),
		ProjectID:     59,
		ClientName:    "dirigent-go",
		ClientVersion: "0.2.0",
	})
	apiError, ok := err.(*APIError)
	if !ok || apiError.Code != "unauthenticated" || apiError.RequestID != "revoked" || !errors.Is(err, ErrSignedOut) {
		t.Fatalf("unexpected error: %#v", err)
	}
}

// After the coordinator refuses the machine login, the client reads the
// stored login again, so a new dirigent login takes effect without a restart.
func TestSignedInClientReadsTheLoginAgainAfterARefusal(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		seen = append(seen, request.Header.Get("Authorization"))
		response.Header().Set("Content-Type", "application/json")
		if request.Header.Get("Authorization") != "Bearer dgm_v1_new" {
			response.WriteHeader(http.StatusUnauthorized)
			_, _ = response.Write([]byte(`{"error":{"code":"unauthenticated","message":"Machine login is invalid or was revoked; run ` + "`dirigent login`" + `","request_id":"revoked","retryable":false}}`))
			return
		}
		response.WriteHeader(http.StatusCreated)
		_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","project_id":59,"protocol_version":"2026-12-04.1","development_mode":"observation_only","branch_update":{"strategy":"manual","conflicts":"manual","max_attempts":0,"timeout_seconds":0,"owned_pull_requests":[]},"publication":{"readiness":"ready"}}`))
	}))
	defer server.Close()
	stored, loads := "dgm_v1_old", 0
	client, err := NewSignedInClient(server.URL, func() (string, error) { loads++; return stored, nil })
	if err != nil {
		t.Fatal(err)
	}
	options := SessionOptions{ProjectID: 59, ClientName: "dirigent-go", ClientVersion: "0.2.0"}
	for range 2 {
		if _, err := client.OpenSession(context.Background(), options); !errors.Is(err, ErrSignedOut) {
			t.Fatalf("revoked login error = %v", err)
		}
	}
	stored = "dgm_v1_new"
	if _, err := client.OpenSession(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	if _, err := client.OpenSession(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	if loads != 3 || len(seen) != 4 || seen[3] != "Bearer dgm_v1_new" {
		t.Fatalf("loads = %d, requests = %v", loads, seen)
	}
	missing, _ := NewSignedInClient(server.URL, func() (string, error) { return "", errors.New("no login stored") })
	if _, err := missing.OpenSession(context.Background(), options); !errors.Is(err, ErrSignedOut) {
		t.Fatalf("missing login error = %v", err)
	}
}

func TestClientRejectsContractInvalidSuccessPayloadsAndOutgoingHealth(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests++
		response.Header().Set("Content-Type", "application/json")
		response.WriteHeader(http.StatusCreated)
		_, _ = response.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","project_id":60,"protocol_version":"2026-12-04.1","development_mode":"observation_only","branch_update":{"strategy":"manual","conflicts":"manual","max_attempts":0,"timeout_seconds":0,"owned_pull_requests":[]},"publication":{"readiness":"ready"}}`))
	}))
	defer server.Close()

	client, err := NewClient(server.URL, "project-credential")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.OpenSession(context.Background(), SessionOptions{Execution: NewExecution("test worker"),
		ProjectID:     59,
		ClientName:    "dirigent-go",
		ClientVersion: "0.2.0",
	})
	if err == nil {
		t.Fatal("cross-project success response was accepted")
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
}

func TestNegotiatedDevelopmentPolicyCannotBeMissingOrUnknown(t *testing.T) {
	for _, mode := range []string{"", "unsupported", "automatic", "supervised", "observation_only", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := map[string]any{"session_id": "11111111-1111-4111-8111-111111111111", "project_id": 140, "protocol_version": "2026-12-04.1", "branch_update": map[string]any{"strategy": "manual", "conflicts": "manual", "max_attempts": 0, "timeout_seconds": 0, "owned_pull_requests": []int64{}}, "publication": map[string]string{"readiness": "ready"}}
				if mode != "" {
					body["development_mode"] = mode
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(body)
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			session, err := client.OpenSession(context.Background(), SessionOptions{Execution: NewExecution("test worker"), ProjectID: 140, ClientName: "policy-aware", ClientVersion: "test"})
			if mode == "" || mode == "unsupported" || mode == "legacy" {
				if !errors.Is(err, ErrContractIncompatible) || session != nil {
					t.Fatalf("invalid negotiated policy accepted: %v", err)
				}
			} else if err != nil || session.DevelopmentMode() != mode {
				t.Fatalf("policy not retained: %v", err)
			}
		})
	}
}
