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

func TestConnectRepositoryReturnsTheProjectChoicesOrTheCoordinatorsRefusal(t *testing.T) {
	var answer func(http.ResponseWriter, map[string]any)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/worker/v1/repository-connections" || r.Header.Get("Authorization") != "Bearer dgm_v1_login" {
			t.Errorf("unexpected request %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		answer(w, body)
	}))
	defer server.Close()
	acme := map[string]any{"id": 1, "name": "Acme", "slug": "acme"}

	answer = func(w http.ResponseWriter, body map[string]any) {
		if body["repository"] != "acme/widget" || body["project_id"] != float64(37) || body["organization"] != nil || body["protocol_version"] != string(workerv1.CurrentProtocolVersion) {
			t.Errorf("request = %v", body)
		}
		json.NewEncoder(w).Encode(map[string]any{"protocol_version": workerv1.CurrentProtocolVersion, "status": "connected", "project": map[string]any{"id": 37, "name": "widget", "created": false, "organization": acme, "repository": "acme/widget", "development_mode": "automatic"}})
	}
	connection, err := ConnectRepository(context.Background(), server.URL, "dgm_v1_login", "acme/widget", 37, "")
	if err != nil || connection.Project == nil || connection.Project.ID != 37 || connection.Project.Organization.Slug != "acme" || connection.Project.DevelopmentMode != "automatic" {
		t.Fatalf("connected = %+v %v", connection, err)
	}

	answer = func(w http.ResponseWriter, body map[string]any) {
		json.NewEncoder(w).Encode(map[string]any{"protocol_version": workerv1.CurrentProtocolVersion, "status": "choice_required", "choices": []any{
			map[string]any{"organization": acme, "project_id": 37, "project_name": "widget"},
			map[string]any{"organization": map[string]any{"id": 2, "name": "Beta", "slug": "beta"}},
		}})
	}
	connection, err = ConnectRepository(context.Background(), server.URL, "dgm_v1_login", "acme/widget", 0, "")
	if err != nil || connection.Project != nil || len(connection.Choices) != 2 || connection.Choices[0].ProjectID != 37 || connection.Choices[1].Organization.Slug != "beta" {
		t.Fatalf("choices = %+v %v", connection, err)
	}

	answer = func(w http.ResponseWriter, body map[string]any) {
		w.WriteHeader(422)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "github_app_required", "message": "Install the GitHub App for acme.", "request_id": "r", "retryable": false, "action_url": "https://github.com/apps/dirigent/installations/new"}})
	}
	_, err = ConnectRepository(context.Background(), server.URL, "dgm_v1_login", "acme/widget", 0, "")
	var api *APIError
	if !errors.As(err, &api) || api.Code != workerv1.GithubAppRequired || api.ActionURL != "https://github.com/apps/dirigent/installations/new" {
		t.Fatalf("app refusal = %#v", err)
	}
	if refusal, refused := Refusal(err); !refused || refusal != "Install the GitHub App for acme. https://github.com/apps/dirigent/installations/new" {
		t.Fatalf("refusal = %q %v", refusal, refused)
	}

	answer = func(w http.ResponseWriter, body map[string]any) {
		w.WriteHeader(401)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "unauthenticated", "message": "Machine login is invalid or was revoked; run `dirigent login`", "request_id": "r", "retryable": false}})
	}
	if _, err := ConnectRepository(context.Background(), server.URL, "dgm_v1_login", "acme/widget", 0, ""); !errors.Is(err, ErrSignedOut) {
		t.Fatalf("signed out = %v", err)
	}
}
