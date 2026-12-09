package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/google/uuid"
)

func TestCrossMachineHandoffAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_OWNERSHIP_TEST") == "" {
		t.Skip("requires real Rails process fixture")
	}
	for _, mode := range []string{"clean", "disconnected-retained-token-publication-loss"} {
		t.Run(mode, func(t *testing.T) {
			rails := func(script string, environment ...string) string {
				t.Helper()
				path, _ := filepath.Abs("../../../rails/bin/rails")
				cmd := exec.Command(path, "runner", script)
				cmd.Dir = "../../../rails"
				cmd.Env = append(append(os.Environ(), "RAILS_ENV=test"), environment...)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("handoff fixture: %s %v", out, err)
				}
				return strings.TrimSpace(string(out))
			}
			fixture := strings.Split(rails(`
    parent = Project.find(ENV.fetch("WORKER_V1_PROJECT_ID"))
    suffix = SecureRandom.hex(5)
    project = Project.create!(organization: parent.organization, created_by: parent.created_by, name: "Handoff #{suffix}", development_mode: "automatic")
    binding = project.create_repository_binding!(organization: parent.organization, provider_repository_id: (900_000_000 + SecureRandom.random_number(100_000_000)).to_s, provider_installation_id: "9001", owner: "Dirigent", name: "handoff", full_name: "Dirigent/handoff-#{suffix}", default_branch: "main", private: true, html_url: "https://github.com/Dirigent/handoff-#{suffix}")
    _, login = MachineLogin.issue!(user: parent.created_by, name: "seam #{suffix}")
    puts project.id, login, binding.normalized_full_name
   `), "\n")
			if len(fixture) != 3 {
				t.Fatal("invalid handoff fixture")
			}
			t.Cleanup(func() {
				rails(`
    project = Project.find(ENV.fetch("HANDOFF_PROJECT"))
    project.publications.delete_all
    TaskAttempt.where(task_id: project.tasks.select(:id)).delete_all
    project.tasks.delete_all
    project.resource_monitors.delete_all
    project.worker_sessions.delete_all
    project.destroy!
   `, "HANDOFF_PROJECT="+fixture[0])
			})
			project, _ := strconv.ParseInt(fixture[0], 10, 64)
			client, err := workerapi.NewClient(os.Getenv("WORKER_V1_BASE_URL"), fixture[1])
			if err != nil {
				t.Fatal(err)
			}
			shared := testenv.TempDir(t)
			open := func(machine string) *localengine.Engine {
				t.Helper()
				t.Setenv("XDG_CACHE_HOME", filepath.Join(shared, machine, "cache"))
				if err := os.MkdirAll(filepath.Join(shared, machine), 0700); err != nil {
					t.Fatal(err)
				}
				engine, err := localengine.Open(localengine.Options{ProjectKey: "handoff:" + fixture[0], Root: filepath.Join(shared, machine, "control")})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { engine.Close() })
				return engine
			}
			first, second := open("old-machine"), open("replacement")
			if first.ExecutionIdentity().EngineId == second.ExecutionIdentity().EngineId {
				t.Fatal("machines share an engine identity")
			}
			options := workerapi.SessionOptions{ProjectID: project, ClientName: "handoff-seam", ClientVersion: "test"}
			if _, err := first.Register(context.Background(), client, options); err != nil {
				t.Fatal(err)
			}
			oldRun := first.ExecutionIdentity().RunId.String()
			api := func(path string, payload any, expected int) map[string]any {
				t.Helper()
				body, _ := json.Marshal(payload)
				method := "POST"
				if payload == nil {
					method = "GET"
				}
				req, _ := http.NewRequest(method, os.Getenv("WORKER_V1_BASE_URL")+path, bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+fixture[1])
				req.Header.Set("Content-Type", "application/json")
				response, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				if response.StatusCode != expected {
					data, _ := io.ReadAll(response.Body)
					t.Fatalf("%s returned %d: %s", path, response.StatusCode, data)
				}
				var result map[string]any
				json.NewDecoder(response.Body).Decode(&result)
				return result
			}
			oldPath := "/worker/v1/sessions/" + oldRun
			report := map[string]any{"resource_kind": "issue", "number": 193, "attempt_id": uuid.NewString(), "sequence": 1, "status": "running", "summary": "fresh attempt", "retry_count": 0, "retry_limit": 3}
			api(oldPath+"/task-reports", report, 200)
			token := api(oldPath+"/controller-authorization", map[string]any{}, 200)["token"].(string)
			authorityDir := os.Getenv("WORKER_SEAM_AUTHORITY_DIR")
			revoked := filepath.Join(authorityDir, fmt.Sprintf("%x", sha256.Sum256([]byte(token))))
			marker := "<!-- dirigent-publication:" + uuid.NewString() + " -->"
			var published atomic.Bool
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					if _, err := os.Stat(revoked); err == nil {
						w.WriteHeader(401)
						return
					}
					published.Store(true)
					connection, _, _ := w.(http.Hijacker).Hijack()
					connection.Close()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/pulls") && published.Load() {
					json.NewEncoder(w).Encode([]any{map[string]any{"number": 2193, "body": marker, "head": map[string]any{"ref": "dirigent/issue-193", "repo": map[string]string{"full_name": fixture[2]}}}})
				} else {
					http.NotFound(w, r)
				}
			}))
			defer github.Close()
			os.WriteFile(filepath.Join(authorityDir, "github-url"), []byte(github.URL), 0600)
			if mode != "clean" {
				report["sequence"] = 2
				report["publication"] = map[string]any{"id": uuid.NewString(), "marker": marker, "branch": "dirigent/issue-193", "base_ref": "main", "head_sha": strings.Repeat("a", 40), "expected_head": "", "state": "pending", "issue_completion_state": "awaiting_merge"}
				api(oldPath+"/task-reports", report, 200)
				request, _ := http.NewRequest("POST", github.URL+"/pulls", nil)
				request.Header.Set("Authorization", "Bearer "+token)
				if response, err := http.DefaultClient.Do(request); err == nil {
					response.Body.Close()
					t.Fatal("publication response was not lost")
				}
			}
			rails(`Project.find(ENV.fetch("HANDOFF_PROJECT")).execution_session.update!(last_seen_at: 1.year.ago)`, "HANDOFF_PROJECT="+fixture[0])
			if _, err := second.Register(context.Background(), client, options); err == nil || !strings.Contains(err.Error(), "ownership_conflict") {
				t.Fatalf("heartbeat takeover: %v", err)
			}
			if mode == "clean" {
				if err := first.ExecutionStopped(); err != nil {
					t.Fatal(err)
				}
				if err := client.ReleaseRun(context.Background(), first.ExecutionIdentity().RunId); err != nil {
					t.Fatal(err)
				}
			} else {
				rails(`ExecutionHandoff.release!(session: Project.find(ENV.fetch("HANDOFF_PROJECT")).execution_session)`, "HANDOFF_PROJECT="+fixture[0], "RUBYOPT=-r"+filepath.Join(mustAbs(t, "../../../rails"), "test/support/worker_seam_github.rb"))
			}
			if _, err := os.Stat(revoked); err != nil {
				t.Fatal("old controller token remained usable")
			}
			request, _ := http.NewRequest("POST", github.URL+"/pulls", nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 401 {
				t.Fatal("retained old token published after handoff")
			}
			if _, err := second.Register(context.Background(), client, options); err != nil {
				t.Fatal(err)
			}
			newPath := "/worker/v1/sessions/" + second.ExecutionIdentity().RunId.String()
			control := api(newPath+"/tasks", nil, 200)
			tasks := control["tasks"].([]any)
			if mode == "clean" {
				if tasks[0].(map[string]any)["status"] != "interrupted" {
					t.Fatal("interrupted task was lost")
				}
				oldAttempt := report["attempt_id"]
				report["attempt_id"] = uuid.NewString()
				report["sequence"] = 1
				api(newPath+"/task-reports", report, 200)
				rails(`task = Project.find(ENV.fetch("HANDOFF_PROJECT")).tasks.sole
raise "attempt was resumed" unless task.task_attempts.order(:number).pluck(:public_id, :status) == [[ENV.fetch("HANDOFF_OLD_ATTEMPT"), "interrupted"], [ENV.fetch("HANDOFF_NEW_ATTEMPT"), "running"]]`,
					"HANDOFF_PROJECT="+fixture[0], "HANDOFF_OLD_ATTEMPT="+oldAttempt.(string), "HANDOFF_NEW_ATTEMPT="+report["attempt_id"].(string))
			} else {
				publication := tasks[0].(map[string]any)["publication"].(map[string]any)
				if publication["pull_request_number"] != float64(2193) {
					t.Fatal("replacement missed accepted PR")
				}
			}
			api(oldPath+"/task-reports", report, 403)
			api(oldPath+"/controller-authorization", map[string]any{}, 403)
			api(oldPath+"/task-requests", map[string]any{"resource_kind": "issue", "number": 193, "request_id": uuid.NewString()}, 403)
			api("/worker/v1/github/read-authorization", map[string]any{"session_id": oldRun}, 403)
			if _, err := first.Register(context.Background(), client, options); err == nil {
				t.Fatal("stale run reconnected")
			}
			if err := client.ReleaseRun(context.Background(), second.ExecutionIdentity().RunId); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTransferredIssueAgainstRealRails(t *testing.T) {
	if os.Getenv("WORKER_OWNERSHIP_TEST") == "" {
		t.Skip("requires real Rails process fixture")
	}
	t.Run("clean-new-machine-restarts-interrupted-task", func(t *testing.T) { interruptedIssueJourney(t, "editing", "graceful", "handoff-clean") })
	t.Run("revoke-new-machine-discovers-lost-publication", func(t *testing.T) { interruptedIssueJourney(t, "publication", "hard", "handoff-forced") })
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	result, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
