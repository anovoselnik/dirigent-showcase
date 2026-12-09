package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/pelletier/go-toml/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
)

type setupFixture struct {
	root, origin string
	mutations    int
	repository   string
	labels       map[string]bool
	permission   bool
	appToken     bool
	mode         string
	refuseWorker bool
	logins       *memoryMachineLogins
	// connect answers a repository connection request; nil connects project 37.
	connect     func(request map[string]any) (int, any)
	connections []map[string]any
	revoked     bool
	readRefused bool
	browser     int
}

func newSetupFixture(t *testing.T) *setupFixture {
	t.Helper()
	f := &setupFixture{root: testenv.TempDir(t), repository: "acme/widget", labels: map[string]bool{}, permission: true, mode: "observation_only", logins: &memoryMachineLogins{}}
	t.Setenv(githubapi.TokenEnvironmentVariable, "test-github-credential")
	useMachineLogins(t, f.logins)
	previousBrowser := openBrowser
	openBrowser = func(context.Context, string) error { f.browser++; return nil }
	t.Cleanup(func() { openBrowser = previousBrowser })
	for _, args := range [][]string{{"init", f.root}, {"-C", f.root, "remote", "add", "origin", "git@github.com:acme/widget.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	t.Chdir(f.root)
	rails := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+testMachineLogin || f.revoked {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "unauthenticated", "message": "Machine login is invalid or was revoked; run `dirigent login`", "request_id": "request-1", "retryable": false}})
			return
		}
		if r.URL.Path == "/worker/v1/repository-connections" {
			var request map[string]any
			json.NewDecoder(r.Body).Decode(&request)
			f.connections = append(f.connections, request)
			status, body := 200, any(map[string]any{"protocol_version": "2026-12-04.1", "status": "connected", "project": map[string]any{"id": 37, "name": "widget", "created": len(f.connections) == 1, "organization": map[string]any{"id": 1, "name": "Acme", "slug": "acme"}, "repository": request["repository"], "development_mode": f.mode}})
			if f.connect != nil {
				status, body = f.connect(request)
			}
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(body)
			return
		}
		if r.URL.Path == "/worker/v1/github/read-authorization" && f.readRefused {
			w.WriteHeader(403)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "github_app_required", "message": "GitHub App read access is not available for this project", "action_url": "https://github.com/apps/dirigent/installations/new", "request_id": "request-1", "retryable": false}})
			return
		}
		if r.URL.Path == "/worker/v1/github/read-authorization" {
			json.NewEncoder(w).Encode(map[string]any{"project_id": 37, "repository": f.repository, "repository_id": "123", "token": "test-github-credential", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": map[string]string{"contents": "read", "issues": "read", "pull_requests": "read", "checks": "read", "actions": "read", "administration": "read"}})
			return
		}
		if r.URL.Path != "/worker/v1/sessions" {
			t.Errorf("unexpected Rails request: %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var request struct {
			ClientName string `json:"client_name"`
		}
		json.NewDecoder(r.Body).Decode(&request)
		if f.refuseWorker && request.ClientName == "dirigent-engine" {
			w.WriteHeader(403)
			return
		}
		response := map[string]any{"session_id": "11111111-1111-4111-8111-111111111111", "project_id": int64(37), "protocol_version": "2026-12-04.1", "repository": map[string]string{"provider_id": "123", "full_name": f.repository, "normalized_full_name": f.repository, "default_branch": "main"}, "development_mode": f.mode, "branch_update": map[string]any{"strategy": "rebase", "conflicts": "agent", "max_attempts": 3, "timeout_seconds": 600, "owned_pull_requests": []int64{}}, "publication": map[string]string{"readiness": "ready"}}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(rails.Close)
	f.origin = rails.URL
	f.logins.SaveMachineLogin(f.origin, testMachineLogin)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer test-github-credential" {
			t.Error("missing scoped GitHub access")
		}
		if r.Method == http.MethodPost {
			f.mutations++
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			f.labels[body["name"]] = true
			w.WriteHeader(201)
			return
		}
		if strings.Contains(r.URL.Path, "/labels/") {
			if !f.labels[strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/labels/")] {
				w.WriteHeader(404)
			}
			return
		}
		if r.URL.Path == "/repos/acme/widget/branches" {
			if r.URL.Query().Get("per_page") != "1" {
				t.Error("branch access probe must be bounded")
			}
			if !f.permission {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			io.WriteString(w, `[]`)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"full_name": "acme/widget", "permissions": map[string]bool{"pull": f.permission && !f.appToken, "push": !f.appToken}})
	}))
	t.Cleanup(github.Close)
	previous := setupGitHubOrigin
	setupGitHubOrigin = github.URL
	t.Cleanup(func() { setupGitHubOrigin = previous })
	return f
}

func TestSetupAndDoctorUseRailsReadAccessWithoutGitHubEnvironment(t *testing.T) {
	f := newSetupFixture(t)
	t.Setenv(githubapi.TokenEnvironmentVariable, "")
	f.appToken = true
	if out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37"); err != nil {
		t.Fatalf("setup: %s %v", out, err)
	}
	if out, err := f.run("doctor", ""); err != nil {
		t.Fatalf("doctor: %s %v", out, err)
	}
	if f.mutations != 0 {
		t.Fatal("broker setup wrote to GitHub")
	}
	data, err := os.ReadFile(filepath.Join(f.root, ".dirigent", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "credential") || strings.Contains(string(data), "token") {
		t.Fatal("persisted read authority")
	}
}
func (f *setupFixture) run(command, input string, options ...string) (string, error) {
	args := []string{command}
	args = append(args, options...)
	var out bytes.Buffer
	err := run(context.Background(), args, strings.NewReader(input), &out)
	return out.String(), err
}
func TestSetupFromSubdirectoryAndIdempotency(t *testing.T) {
	f := newSetupFixture(t)
	sub := filepath.Join(f.root, "src", "nested")
	os.MkdirAll(sub, 0755)
	t.Chdir(sub)
	out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, testMachineLogin) {
		t.Fatal("secret output")
	}
	path := filepath.Join(f.root, ".dirigent", "config.toml")
	data, _ := os.ReadFile(path)
	edited := append(data, []byte("\n# team policy\n")...)
	os.WriteFile(path, edited, 0644)
	out, err = f.run("setup", "")
	if err != nil || !strings.Contains(out, "No control-root changes") {
		t.Fatalf("rerun: %s %v", out, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(edited) {
		t.Fatal("policy overwritten")
	}
	for _, command := range []string{"status", "doctor"} {
		if out, err := f.run(command, ""); err != nil {
			t.Fatalf("%s: %s %v", command, out, err)
		}
	}
	filepath.Walk(filepath.Join(f.root, ".dirigent"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() {
			data, _ := os.ReadFile(path)
			if strings.Contains(string(data), testMachineLogin) || info.Mode()&0111 != 0 {
				t.Errorf("secret or executable in %s", path)
			}
		}
		return nil
	})
}

func TestSetupWithRepositoryScopedAppToken(t *testing.T) {
	f := newSetupFixture(t)
	f.appToken = true // Installation tokens do not represent a user's repository role.
	if _, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("doctor", ""); err != nil {
		t.Fatal(err)
	}
	if f.mutations != 0 {
		t.Fatal("read-only setup mutated GitHub")
	}
	f.permission = false
	if _, err := f.run("doctor", ""); err == nil {
		t.Fatal("metadata visibility alone must not establish content access")
	}
}
func TestSetupRefusesAProjectBoundToAnotherRepository(t *testing.T) {
	f := newSetupFixture(t)
	f.repository = "acme/other"
	_, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37")
	if err == nil || !strings.Contains(err.Error(), "origin mismatch") {
		t.Fatalf("mismatch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, ".dirigent")); !os.IsNotExist(err) {
		t.Fatal("wrote mismatched setup")
	}
	f.repository = "acme/widget"
	if _, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("doctor", ""); err != nil {
		t.Fatal(err)
	}
}
func TestSetupMutationRequiresConfirmation(t *testing.T) {
	for _, mode := range []string{"headless-refuse", "headless-allow", "interactive-decline", "interactive-confirm"} {
		t.Run(mode, func(t *testing.T) {
			f := newSetupFixture(t)
			p := controlroot.Default(f.origin, 37, "acme/widget")
			p.Labels = []string{"dirigent:ready"}
			if _, err := controlroot.Write(f.root, p); err != nil {
				t.Fatal(err)
			}
			previous := interactiveInput
			interactiveInput = func(_ io.Reader) bool { return strings.HasPrefix(mode, "interactive") }
			t.Cleanup(func() { interactiveInput = previous })
			options := []string{}
			input := "n\n"
			allowed := mode == "headless-allow" || mode == "interactive-confirm"
			if mode == "headless-allow" {
				options = append(options, "--allow-github-mutations")
			}
			if mode == "interactive-confirm" {
				input = "y\n"
			}
			out, err := f.run("setup", input, options...)
			if !strings.Contains(out, "Proposed GitHub change") {
				t.Fatal("missing preview")
			}
			if allowed && (err != nil || f.mutations != 1) {
				t.Fatalf("confirmed: %v, mutations %d", err, f.mutations)
			}
			if !allowed && (err == nil || f.mutations != 0) {
				t.Fatalf("unconfirmed: %v, mutations %d", err, f.mutations)
			}
		})
	}
}
func TestDoctorFailuresDoNotExposeSecrets(t *testing.T) {
	f := newSetupFixture(t)
	p := controlroot.Default(f.origin, 37, "acme/widget")
	controlroot.Write(f.root, p)
	f.logins.DeleteMachineLogin(f.origin)
	if _, err := f.run("doctor", ""); err == nil || !strings.Contains(err.Error(), "run `dirigent login --api-origin "+f.origin+"`") {
		t.Fatalf("missing: %v", err)
	}
	f.logins.SaveMachineLogin(f.origin, testMachineLogin)
	f.permission = false
	if _, err := f.run("doctor", ""); err == nil || !strings.Contains(err.Error(), "permission") {
		t.Fatalf("permissions: %v", err)
	}
	p.Dependencies = []string{"nonexistent-dirigent-test-dependency"}
	data, _ := toml.Marshal(p)
	os.WriteFile(filepath.Join(f.root, ".dirigent", "config.toml"), data, 0644)
	if _, err := f.run("doctor", ""); err == nil || !strings.Contains(err.Error(), "missing dependency") {
		t.Fatalf("dependency: %v", err)
	}
}

func TestDiagnosticsRejectEditedOriginAndInvalidPolicy(t *testing.T) {
	f := newSetupFixture(t)
	if _, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37"); err != nil {
		t.Fatal(err)
	}
	exec.Command("git", "-C", f.root, "remote", "set-url", "origin", "https://github.com/acme/other").Run()
	for _, command := range []string{"setup", "status", "doctor"} {
		if _, err := f.run(command, ""); err == nil || !strings.Contains(err.Error(), "origin mismatch") {
			t.Fatalf("%s mismatch: %v", command, err)
		}
	}
	os.WriteFile(filepath.Join(f.root, ".dirigent", "config.toml"), []byte("project_credential = 'project-secret'"), 0644)
	for _, command := range []string{"setup", "status", "doctor"} {
		out, err := f.run(command, "")
		if err == nil || !strings.Contains(err.Error(), "invalid") || strings.Contains(out+err.Error(), "project-secret") {
			t.Fatalf("%s invalid policy: %s %v", command, out, err)
		}
	}
}

func TestDoctorBundleWorksOfflineBeforeSetup(t *testing.T) {
	f := newSetupFixture(t)
	t.Setenv(githubapi.TokenEnvironmentVariable, "")
	path := filepath.Join(testenv.TempDir(t), "diagnostic.json")
	output, err := f.run("doctor", "", "--bundle", path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "Redacted diagnostic bundle") || f.mutations != 0 {
		t.Fatalf("unexpected doctor behavior: %s", output)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), f.root) || strings.Contains(string(data), f.origin) {
		t.Fatal("disclosed repository or connection path")
	}
	if _, err := f.run("setup", "", "--bundle", filepath.Join(testenv.TempDir(t), "no.json")); err == nil {
		t.Fatal("accepted bundle in setup")
	}
}

// With a machine login, a fresh setup connects the repository with no browser
// and no code; a rerun keeps deliberate policy and asks for no connection.
func TestSetupConnectsWithTheMachineLoginWithoutABrowser(t *testing.T) {
	f := newSetupFixture(t)
	previousOrigin := defaultSetupAPIOrigin
	defaultSetupAPIOrigin = f.origin
	defer func() { defaultSetupAPIOrigin = previousOrigin }()
	out, err := f.run("setup", "")
	if err != nil {
		t.Fatal(out, err)
	}
	if f.browser != 0 || strings.Contains(out, "code") {
		t.Fatalf("setup used the browser: %d %s", f.browser, out)
	}
	if len(f.connections) != 1 || f.connections[0]["repository"] != "acme/widget" || f.connections[0]["project_id"] != nil || f.connections[0]["organization"] != nil {
		t.Fatalf("connection requests = %v", f.connections)
	}
	if !strings.Contains(out, `Created project "widget" (#37) in Acme for acme/widget.`) {
		t.Fatalf("created project not reported: %s", out)
	}
	p, err := controlroot.Load(f.root)
	if err != nil || p.ProjectID != 37 || p.APIOrigin != f.origin || p.Repository != "acme/widget" {
		t.Fatalf("policy = %+v %v", p, err)
	}
	policyFile := filepath.Join(f.root, ".dirigent", "config.toml")
	policy, _ := os.ReadFile(policyFile)
	policy = append(policy, []byte("\n# deliberate repository policy\n")...)
	os.WriteFile(policyFile, policy, 0600)
	if out, err := f.run("setup", ""); err != nil || !strings.Contains(out, "No control-root changes") {
		t.Fatal(out, err)
	}
	if current, _ := os.ReadFile(policyFile); !bytes.Equal(current, policy) || len(f.connections) != 1 || f.browser != 0 {
		t.Fatal("rerun reconnected or rewrote policy")
	}
	if strings.Contains(out, testMachineLogin) {
		t.Fatal("machine login exposed")
	}
}

// Without a working machine login, setup stops and says how to sign in.
func TestSetupWithoutAMachineLoginSaysToRunLogin(t *testing.T) {
	for _, state := range []string{"missing", "revoked"} {
		t.Run(state, func(t *testing.T) {
			f := newSetupFixture(t)
			if state == "missing" {
				f.logins.DeleteMachineLogin(f.origin)
			} else {
				f.revoked = true
			}
			_, err := f.run("setup", "", "--api-origin", f.origin)
			if err == nil || !strings.Contains(err.Error(), "run `dirigent login --api-origin "+f.origin+"`") {
				t.Fatalf("signed-out setup: %v", err)
			}
			if f.browser != 0 {
				t.Fatal("setup opened a browser")
			}
			if _, err := os.Stat(filepath.Join(f.root, ".dirigent", "config.toml")); !os.IsNotExist(err) {
				t.Fatal("signed-out setup wrote policy")
			}
		})
	}
}

func choicesConnection(f *setupFixture) func(map[string]any) (int, any) {
	return func(request map[string]any) (int, any) {
		organization := map[string]any{"id": 2, "name": "Beta", "slug": "beta"}
		switch {
		case request["project_id"] == float64(37):
			return 200, map[string]any{"protocol_version": "2026-12-04.1", "status": "connected", "project": map[string]any{"id": 37, "name": "widget", "created": false, "organization": map[string]any{"id": 1, "name": "Acme", "slug": "acme"}, "repository": "acme/widget", "development_mode": f.mode}}
		case request["organization"] == "beta":
			return 200, map[string]any{"protocol_version": "2026-12-04.1", "status": "connected", "project": map[string]any{"id": 37, "name": "widget", "created": true, "organization": organization, "repository": "acme/widget", "development_mode": f.mode}}
		}
		return 200, map[string]any{"protocol_version": "2026-12-04.1", "status": "choice_required", "choices": []any{
			map[string]any{"organization": map[string]any{"id": 1, "name": "Acme", "slug": "acme"}, "project_id": 37, "project_name": "widget"},
			map[string]any{"organization": organization},
		}}
	}
}

// Where several projects or organizations can take the repository, setup
// lists them: interactively it asks, headless it fails with the flags.
func TestSetupAsksWhichProjectOrOrganizationTakesTheRepository(t *testing.T) {
	t.Run("headless", func(t *testing.T) {
		f := newSetupFixture(t)
		f.connect = choicesConnection(f)
		_, err := f.run("setup", "", "--api-origin", f.origin)
		if err == nil || !strings.Contains(err.Error(), `--project-id 37    project "widget" in Acme`) || !strings.Contains(err.Error(), "--organization beta    a new project in Beta") {
			t.Fatalf("headless choice: %v", err)
		}
		out, err := f.run("setup", "", "--api-origin", f.origin, "--organization", "beta")
		if err != nil || !strings.Contains(out, `Created project "widget" (#37) in Beta`) {
			t.Fatal(out, err)
		}
		if last := f.connections[len(f.connections)-1]; last["organization"] != "beta" {
			t.Fatalf("organization flag not sent: %v", last)
		}
	})
	t.Run("interactive", func(t *testing.T) {
		f := newSetupFixture(t)
		f.connect = choicesConnection(f)
		previous := interactiveInput
		interactiveInput = func(io.Reader) bool { return true }
		t.Cleanup(func() { interactiveInput = previous })
		out, err := f.run("setup", "\n\n1\n", "--api-origin", f.origin)
		if err != nil || !strings.Contains(out, `1) project "widget" (#37) in Acme`) || !strings.Contains(out, "2) a new project in Beta") || !strings.Contains(out, `Connected to existing project "widget" (#37) in Acme`) {
			t.Fatal(out, err)
		}
		if len(f.connections) != 2 || f.connections[1]["project_id"] != float64(37) {
			t.Fatalf("choice not sent: %v", f.connections)
		}
	})
}

// A missing GitHub App installation or GitHub connection is the coordinator's
// answer with a link, never reported as the coordinator being unavailable.
func TestSetupReportsGitHubAppAndConnectionProblemsWithTheirLink(t *testing.T) {
	for code, message := range map[string]string{
		"github_app_required":        "The Dirigent GitHub App is not installed for acme.",
		"github_connection_required": "Workspace Acme has no GitHub connection.",
	} {
		t.Run(code, func(t *testing.T) {
			f := newSetupFixture(t)
			link := "https://github.com/apps/dirigent/installations/new"
			if code == "github_connection_required" {
				link = f.origin + "/integrations/github"
			}
			f.connect = func(map[string]any) (int, any) {
				return 422, map[string]any{"error": map[string]any{"code": code, "message": message, "request_id": "request-1", "retryable": false, "action_url": link}}
			}
			_, err := f.run("setup", "", "--api-origin", f.origin)
			if err == nil || !strings.Contains(err.Error(), message) || !strings.Contains(err.Error(), "Open "+link) || strings.Contains(err.Error(), "unavailable") {
				t.Fatalf("%s: %v", code, err)
			}
		})
	}
}

// A refused GitHub read authorization names the GitHub App and the account,
// not a coordinator outage.
func TestSetupExplainsRefusedGitHubReadAccessAsTheGitHubApp(t *testing.T) {
	f := newSetupFixture(t)
	t.Setenv(githubapi.TokenEnvironmentVariable, "")
	f.readRefused = true
	_, err := f.run("setup", "", "--api-origin", f.origin)
	if err == nil || !strings.Contains(err.Error(), "The Dirigent GitHub App cannot read acme/widget") || !strings.Contains(err.Error(), "Install it for acme") || strings.Contains(err.Error(), "unavailable;") {
		t.Fatalf("refused read access: %v", err)
	}
}
