package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// fixedMachineLogin signs this process in to every coordinator.
type fixedMachineLogin string

func (fixedMachineLogin) SaveMachineLogin(string, string) error { return nil }
func (login fixedMachineLogin) LoadMachineLogin(string) (string, error) {
	return string(login), nil
}
func (fixedMachineLogin) DeleteMachineLogin(string) error { return nil }

// executionCoordinator serves only session registration and release; any task
// request, claim or control read means startup proceeded toward claiming work.
func executionCoordinator(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var unexpected []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/worker/v1/sessions":
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"session_id": "11111111-1111-4111-8111-111111111111", "project_id": 38, "protocol_version": "2026-12-04.1", "development_mode": "supervised", "branch_update": map[string]any{"strategy": "manual", "conflicts": "manual", "max_attempts": 0, "timeout_seconds": 0, "owned_pull_requests": []int64{}}, "publication": map[string]string{"readiness": "ready"}, "repository": map[string]string{"provider_id": "123", "full_name": "acme/widget", "normalized_full_name": "acme/widget", "default_branch": "main"}})
		case strings.HasSuffix(r.URL.Path, "/release"):
			w.WriteHeader(204)
		default:
			mu.Lock()
			unexpected = append(unexpected, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, unexpected...)
	}
}

func executionRoot(t *testing.T, origin, local string) string {
	t.Helper()
	root := testenv.TempDir(t)
	for _, args := range [][]string{{"init", "-q", root}, {"-C", root, "remote", "add", "origin", "git@github.com:acme/widget.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	if _, err := controlroot.Write(root, controlroot.Default(origin, 38, "acme/widget")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".dirigent/config.local.toml"), []byte(local), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

// An unsupported shared schema, or an invalid local setting, stops startup
// before any claim or workspace.
func TestStartupRejectsInvalidConfigurationBeforeClaimingWork(t *testing.T) {
	previous := newMachineLoginStore
	newMachineLoginStore = func() (machineLoginStore, error) { return fixedMachineLogin("execution-check-secret"), nil }
	t.Cleanup(func() { newMachineLoginStore = previous })
	t.Setenv("XDG_CACHE_HOME", testenv.TempDir(t))
	for _, fixture := range []struct {
		name, shared, local, want string
	}{
		{"unsupported schema", "schema_version = 2\n", "", "schema_version must be 3"},
		{"unknown local setting", "", "[implementation]\nunknown = '/private-value'\n", "implementation.unknown"},
	} {
		for _, entry := range []string{"start", "implement"} {
			t.Run(fixture.name+"/"+entry, func(t *testing.T) {
				server, unexpected := executionCoordinator(t)
				root := executionRoot(t, server.URL, fixture.local)
				if fixture.shared != "" {
					path := filepath.Join(root, ".dirigent/config.toml")
					data, _ := os.ReadFile(path)
					os.WriteFile(path, []byte(strings.Replace(string(data), "schema_version = 3\n", fixture.shared, 1)), 0644)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				var err error
				if entry == "start" {
					err = runEngine(ctx, root, io.Discard)
				} else {
					t.Chdir(root)
					err = implementIssue(ctx, []string{"7"}, strings.NewReader(""), io.Discard)
				}
				if err == nil || !strings.Contains(err.Error(), fixture.want) {
					t.Fatalf("startup error = %v; want %q", err, fixture.want)
				}
				if strings.Contains(err.Error(), "/private-") {
					t.Fatalf("configured value disclosed: %v", err)
				}
				if requests := unexpected(); len(requests) > 0 {
					t.Fatalf("startup proceeded toward claiming work: %v", requests)
				}
				if _, err := os.Stat(filepath.Join(root, ".dirigent/workspaces")); !os.IsNotExist(err) {
					t.Fatalf("workspace state created before configuration validation: %v", err)
				}
			})
		}
	}
}
