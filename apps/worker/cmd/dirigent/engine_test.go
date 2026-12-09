package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestDetachedEngineSurvivesClientExitAndRecoversFromKill(t *testing.T) {
	testenv.TimingBudget(t)
	binary := filepath.Join(testenv.TempDir(t), "dirigent")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %s %v", out, err)
	}
	root, err := os.MkdirTemp("", "dgt-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	for _, args := range [][]string{{"init", root}, {"-C", root, "remote", "add", "origin", "git@github.com:acme/widget.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	heartbeats := make(chan struct{}, 16)
	server := httptest.NewServer(engineTestCoordinator(t, heartbeats, nil))
	defer server.Close()
	storeChildMachineLogin(t, server.URL, "engine-test-secret")
	if _, err := controlroot.Write(root, controlroot.Default(server.URL, 38, "acme/widget")); err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	var starts sync.WaitGroup
	for i := 0; i < 5; i++ {
		starts.Add(1)
		go func() {
			defer starts.Done()
			if out, err := command("start"); err != nil {
				t.Errorf("concurrent start: %s %v", out, err)
			}
		}()
	}
	starts.Wait()
	defer command("stop")
	health := func() localengine.Snapshot {
		t.Helper()
		r, err := localengine.Call(context.Background(), filepath.Join(root, ".dirigent"), localengine.Request{Version: 1, Method: "health"})
		if err != nil {
			t.Fatal(err)
		}
		return *r.Snapshot
	}
	select {
	case <-heartbeats:
	case <-time.After(5 * time.Second):
		t.Fatal("engine did not report versioned health")
	}
	first := health()
	if pgid, err := syscall.Getpgid(first.PID); err != nil || pgid != first.PID {
		t.Fatalf("detached process group: %d %v", pgid, err)
	}
	if out, err := command("start"); err != nil {
		t.Fatalf("repeat start: %s %v", out, err)
	}
	if health().PID != first.PID {
		t.Fatal("repeated start replaced engine")
	}
	deadlinePolicy := time.Now().Add(5 * time.Second)
	for !strings.Contains(health().Detail, "development: observation_only") && time.Now().Before(deadlinePolicy) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(health().Detail, "development: observation_only") {
		t.Fatal("effective project behavior missing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	attach := exec.CommandContext(ctx, binary, "attach")
	attach.Dir = root
	if err := attach.Start(); err != nil {
		t.Fatal(err)
	}
	cancel()
	attach.Wait()
	if health().PID != first.PID {
		t.Fatal("client exit stopped engine")
	}
	if out, err := command("pause"); err != nil {
		t.Fatalf("pause: %s %v", out, err)
	}
	evidence := filepath.Join(root, ".dirigent/workspaces/pr-38/evidence.txt")
	if err := os.MkdirAll(filepath.Dir(evidence), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidence, []byte("unpushed work"), 0600); err != nil {
		t.Fatal(err)
	}
	service := exec.Command(binary, "service", "run")
	service.Dir = root
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	// One goroutine owns Wait; the stop check and the cleanup both read its
	// result, since a second Wait on the same command is a data race.
	serviceDone := make(chan struct{})
	var serviceErr error
	go func() { serviceErr = service.Wait(); close(serviceDone) }()
	defer func() { service.Process.Kill(); <-serviceDone }()
	time.Sleep(100 * time.Millisecond)
	if err := syscall.Kill(first.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := localengine.Call(context.Background(), filepath.Join(root, ".dirigent"), localengine.Request{Version: 1, Method: "health"})
		if err == nil && r.Snapshot.PID != first.PID {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	recovered := health()
	deadlinePolicy = time.Now().Add(5 * time.Second)
	for !strings.Contains(health().Detail, "development: observation_only") && time.Now().Before(deadlinePolicy) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(health().Detail, "development: observation_only") {
		t.Fatal("restart lost negotiated project behavior")
	}
	if recovered.PID == first.PID || !recovered.Paused {
		t.Fatalf("crash recovery: %+v", recovered)
	}
	if data, err := os.ReadFile(evidence); err != nil || string(data) != "unpushed work" {
		t.Fatalf("execution evidence lost: %v", err)
	}
	if out, err := command("status"); err != nil || !strings.Contains(out, "acme/widget") {
		t.Fatalf("status: %s %v", out, err)
	}
	if out, err := command("stop"); err != nil {
		t.Fatalf("stop: %s %v", out, err)
	}
	select {
	case <-serviceDone:
		if serviceErr != nil {
			t.Fatalf("service stop: %v", serviceErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("service restarted intentional stop")
	}
	if out, err := command("service", "run"); err != nil || !strings.Contains(out, "intentionally stopped") {
		t.Fatalf("login stop persistence: %s %v", out, err)
	}
	if _, err := localengine.Call(context.Background(), filepath.Join(root, ".dirigent"), localengine.Request{Version: 1, Method: "health"}); !engineAbsent(err) {
		t.Fatalf("login resurrected stop: %v", err)
	}
	foreground := exec.Command(binary, "start", "--foreground")
	foreground.Dir = root
	if err := foreground.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { foreground.Process.Kill(); foreground.Wait() }()
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := localengine.Call(context.Background(), filepath.Join(root, ".dirigent"), localengine.Request{Version: 1, Method: "health"})
		if err == nil && r.Snapshot.PID == foreground.Process.Pid {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !health().Paused {
		t.Fatal("explicit restart lost pause")
	}
	if health().PID != foreground.Process.Pid {
		t.Fatal("headless mode did not own foreground process")
	}
	if err := foreground.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := foreground.Wait(); err != nil {
		t.Fatalf("graceful foreground shutdown: %v", err)
	}
}

// A login shell slower than any ordinary startup step must not fail a detached
// start: the engine reports the probe step and its longer budget, and records
// the step in its activity log before the shell starts.
func TestDetachedStartWaitsForSlowDeveloperEnvironmentProbe(t *testing.T) {
	binary := filepath.Join(testenv.TempDir(t), "dirigent")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %s %v", out, err)
	}
	root, err := os.MkdirTemp("", "dgt-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	for _, args := range [][]string{{"init", root}, {"-C", root, "remote", "add", "origin", "git@github.com:acme/widget.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	var rejectSessions atomic.Bool
	rejectSessions.Store(true)
	server := httptest.NewServer(engineTestCoordinator(t, make(chan struct{}, 1), &rejectSessions))
	defer server.Close()
	storeChildMachineLogin(t, server.URL, "engine-test-secret")
	if _, err := controlroot.Write(root, controlroot.Default(server.URL, 38, "acme/widget")); err != nil {
		t.Fatal(err)
	}
	home := testenv.TempDir(t)
	if runtime.GOOS == "darwin" {
		home = os.Getenv("HOME") // The configuration directory lives there.
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	const probe = 30 * time.Second
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(fmt.Sprintf("sleep %d\n", int(probe/time.Second))), 0600); err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), probe+60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := command("start", "--detach")
	if err == nil || !strings.Contains(out, "while opening the coordinator session") {
		t.Fatalf("failed start does not name its step: %s %v", out, err)
	}

	rejectSessions.Store(false)
	began := time.Now()
	if out, err := command("start", "--detach"); err != nil {
		t.Fatalf("slow login shell failed detached start: %s %v", out, err)
	}
	defer command("stop")
	if elapsed := time.Since(began); elapsed < probe {
		t.Fatalf("start returned after %s, before the login shell finished", elapsed)
	}
	r, err := localengine.Call(context.Background(), filepath.Join(root, ".dirigent"), localengine.Request{Version: 1, Method: "health"})
	if err != nil {
		t.Fatalf("engine not running after detached start: %v", err)
	}
	if r.Snapshot.State == "startup_failed" {
		t.Fatalf("engine state: %+v", r.Snapshot)
	}
	logs, err := os.ReadDir(filepath.Join(root, ".dirigent/logs"))
	if err != nil {
		t.Fatal(err)
	}
	var journal strings.Builder
	for _, entry := range logs {
		data, _ := os.ReadFile(filepath.Join(root, ".dirigent/logs", entry.Name()))
		journal.Write(data)
	}
	probeEntry := strings.Index(journal.String(), developerEnvironmentStep)
	recovery := strings.Index(journal.String(), "Cleaning abandoned task attempts")
	if probeEntry < 0 || recovery < probeEntry {
		t.Fatalf("activity log lacks the probe step before recovery:\n%s", journal.String())
	}
}

// engineTestCoordinator answers an engine's session, task and heartbeat
// requests the way Rails does for an observation-only project. While
// rejectSessions is set, it refuses to open sessions.
func engineTestCoordinator(t *testing.T, heartbeats chan struct{}, rejectSessions *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer engine-test-secret" {
			t.Error("missing machine login")
		}
		if strings.HasSuffix(r.URL.Path, "/release") {
			w.WriteHeader(204)
			return
		}
		switch r.URL.Path {
		case "/worker/v1/sessions/11111111-1111-4111-8111-111111111111/tasks":
			json.NewEncoder(w).Encode(map[string]any{"repository": "acme/widget", "default_branch": "main", "development_mode": "observation_only", "publication": map[string]string{"readiness": "ready"}, "dependencies": []any{}, "tasks": []any{}, "care_policy": map[string]any{"excluded_authors": []string{}, "excluded_labels": []string{}, "allowed_kinds": []string{}, "pull_requests": []int64{}, "authors": []string{}, "labels": []string{}, "branches": []string{}, "bot_logins": []string{}, "shadow_evidence_sha256": "", "branch_update": map[string]any{"strategy": "manual", "conflicts": "manual", "max_attempts": 0, "timeout_seconds": 0, "owned_pull_requests": []int64{}}}})
		case "/worker/v1/github/read-authorization":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/worker/v1/sessions":
			if rejectSessions != nil && rejectSessions.Load() {
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "forbidden", "message": "project access revoked"}})
				return
			}
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"session_id": "11111111-1111-4111-8111-111111111111", "project_id": 38, "protocol_version": "2026-12-04.1", "development_mode": "observation_only", "branch_update": map[string]any{"strategy": "manual", "conflicts": "manual", "max_attempts": 0, "timeout_seconds": 0, "owned_pull_requests": []int64{}}, "publication": map[string]string{"readiness": "ready"}, "repository": map[string]string{"provider_id": "123", "full_name": "acme/widget", "normalized_full_name": "acme/widget", "default_branch": "main"}})
		case "/worker/v1/sessions/11111111-1111-4111-8111-111111111111/heartbeats":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["health_state"] == nil || body["capacity"] != nil {
				t.Error("non-allowlisted remote health publication")
			}
			select {
			case heartbeats <- struct{}{}:
			default:
			}
			json.NewEncoder(w).Encode(map[string]any{"session_id": "11111111-1111-4111-8111-111111111111", "project_id": 38, "accepted_at": time.Now().UTC().Format(time.RFC3339)})
		default:
			t.Errorf("unexpected publication: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
}

func TestEngineHealthExplainsContractIncompatibility(t *testing.T) {
	root, err := os.MkdirTemp("", "dgt-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	engine, err := localengine.Open(localengine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		w.Write([]byte(`{"session_id":"11111111-1111-4111-8111-111111111111","project_id":38,"protocol_version":"v2"}`))
	}))
	defer server.Close()
	client, err := workerapi.NewClient(server.URL, "project-secret")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker, err := newEngineScheduler(client, controlroot.Default(server.URL, 38, "acme/widget"), engine, testenv.TempDir(t), reviewReadyPublicationPolicy())
		if err != nil {
			t.Error(err)
			return
		}
		_ = worker.Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		snapshot := engine.Snapshot()
		if snapshot.State == "update_required" && strings.Contains(snapshot.Detail, "update") {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("incompatible health: %+v", engine.Snapshot())
}

// Commands and agent turns run with the developer's environment and home, so
// the journal redacts the machine login, provider tokens and logins, and
// GitHub tokens wherever they appear.
func TestEngineSecretsCoverMachineLoginProviderAndGitHubTokens(t *testing.T) {
	home := testenv.TempDir(t)
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, ".claude"), 0700)
	os.WriteFile(filepath.Join(home, ".claude/.credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"claude-login-token"}}`), 0600)
	// Codex keeps its login in the configuration directory the developer's
	// shell names.
	os.MkdirAll(filepath.Join(home, "codex-config"), 0700)
	os.WriteFile(filepath.Join(home, "codex-config/auth.json"), []byte(`{"tokens":{"access_token":"codex-login-token"}}`), 0600)
	// The developer's shell exports a token the engine's environment lacks.
	// Only the login shell finds gh, whose login holds another token.
	tools := filepath.Join(home, "tools")
	os.MkdirAll(tools, 0700)
	os.WriteFile(filepath.Join(tools, "gh"), []byte("#!/bin/sh\ntest \"$1 $2\" = 'auth token' && echo gh-login-token\n"), 0700)
	os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("export GITHUB_TOKEN=shell-github-token\nexport CODEX_HOME='"+filepath.Join(home, "codex-config")+"'\nexport PATH=\""+tools+":$PATH\"\n"), 0600)
	t.Setenv("SHELL", "/bin/bash")
	for name, value := range map[string]string{"DIRIGENT_GITHUB_TOKEN": "controller-github-token", "GH_TOKEN": "developer-gh-token", "CLAUDE_CODE_OAUTH_TOKEN": "claude-oauth-token", "ANTHROPIC_API_KEY": "anthropic-key", "OPENAI_API_KEY": "openai-key"} {
		t.Setenv(name, value)
	}
	engine, err := localengine.Open(localengine.Options{Root: testenv.TempDir(t), Secrets: engineSecrets(context.Background(), testenv.TempDir(t), "machine-login")})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	for _, secret := range []string{"machine-login", "dgm_v1_unconfiguredMachineLogin", "controller-github-token", "developer-gh-token", "shell-github-token", "gh-login-token", "claude-oauth-token", "anthropic-key", "openai-key", "claude-login-token", "codex-login-token"} {
		if redacted := engine.Redact("output " + secret + " end"); strings.Contains(redacted, secret) {
			t.Fatalf("journal keeps %s: %q", secret, redacted)
		}
	}
}
