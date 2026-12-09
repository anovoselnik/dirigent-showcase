package agenthost_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// fakeProvider writes a provider CLI that reports version, records its
// arguments and prompt in state, runs body, and returns a result whose summary
// names the version that ran.
func fakeProvider(t *testing.T, path, version, state, body string) {
	t.Helper()
	script := `#!/bin/sh
if [ "${1:-}" = --version ]; then echo 'VERSION'; exit 0; fi
set -eu
printf '%s\n' "$@" > 'STATE/arguments'
output=""
session=11111111-1111-4111-8111-111111111111
while [ "$#" -gt 0 ]; do
 case "$1" in
 --output-last-message) shift; output="$1" ;;
 --session-id) shift; session="$1" ;;
 esac
 shift
done
cat > 'STATE/prompt'
BODY
data='{"schema_version":2,"summary":"ran VERSION","description":{"title":"Issue implementation","why":"Required.","changes":["Implement the requested behavior.","Cover it with regression tests."],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":true}'
if [ -n "$output" ]; then
 printf '{"type":"thread.started","thread_id":"%s"}\n' "$session"
 printf '%s' "$data" > "$output"
else
 printf '{"type":"result","session_id":"%s","structured_output":%s}\n' "$session" "$data"
fi
`
	script = strings.NewReplacer("VERSION", version, "STATE", state, "BODY", body).Replace(script)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// Write and rename, as an installer replaces a running executable.
	staged := path + ".new"
	if err := os.WriteFile(staged, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
}

// loginPath makes the developer's login shell put directories first on PATH.
func loginPath(t *testing.T, home string, directories ...string) {
	t.Helper()
	profile := "export PATH=" + strings.Join(directories, ":") + ":$PATH\n"
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte(profile), 0600); err != nil {
		t.Fatal(err)
	}
}

func hostFor(provider string) agenthost.Host {
	if provider == "codex" {
		return agenthost.Codex{Timeout: time.Minute}
	}
	return agenthost.Claude{Timeout: time.Minute}
}

func runTurn(t *testing.T, host agenthost.Host, workspace string) (agenthost.Result, agenthost.Installation) {
	t.Helper()
	var resolved agenthost.Installation
	result, err := host.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement this explicit issue.", Resolved: func(installation agenthost.Installation) { resolved = installation }})
	if err != nil {
		t.Fatal(err)
	}
	return result, resolved
}

// An upgrade replaces the provider in place or a version manager selects
// another one; the next turn runs whatever the developer's shell finds then,
// with no setup rerun, file edit or restart.
func TestEachTurnRunsTheProviderTheDevelopersShellFindsThen(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			home := developerHome(t)
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
			loginPath(t, home, first)
			host := hostFor(provider)
			executable := filepath.Join(first, provider)
			fakeProvider(t, executable, "1.0.0", root, "")
			result, resolved := runTurn(t, host, workspace)
			if result.Summary != "ran 1.0.0" || resolved.Path != executable || resolved.Version != "1.0.0" || resolved.Provider != provider {
				t.Fatalf("first turn %q %+v", result.Summary, resolved)
			}
			fakeProvider(t, executable, "2.0.0", root, "")
			result, resolved = runTurn(t, host, workspace)
			if result.Summary != "ran 2.0.0" || resolved.Path != executable || resolved.Version != "2.0.0" {
				t.Fatalf("replaced provider not used: %q %+v", result.Summary, resolved)
			}
			fakeProvider(t, filepath.Join(second, provider), "3.0.0", root, "")
			loginPath(t, home, second)
			result, resolved = runTurn(t, host, workspace)
			if result.Summary != "ran 3.0.0" || resolved.Path != filepath.Join(second, provider) {
				t.Fatalf("provider moved on PATH not used: %q %+v", result.Summary, resolved)
			}
		})
	}
}

// A version-manager shim runs like any other executable, and selects the
// version the workspace configures.
func TestTurnRunsTheProviderThroughAVersionManagerShim(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			home := developerHome(t)
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			os.WriteFile(filepath.Join(workspace, ".provider-version"), []byte("2.0.0\n"), 0600)
			installs := filepath.Join(home, ".local/share/mise/installs", provider)
			fakeProvider(t, filepath.Join(installs, "1.0.0", provider), "1.0.0", root, "")
			fakeProvider(t, filepath.Join(installs, "2.0.0", provider), "2.0.0", root, "")
			shims := filepath.Join(home, ".local/share/mise/shims")
			os.MkdirAll(shims, 0700)
			shim := filepath.Join(shims, provider)
			os.WriteFile(shim, []byte("#!/bin/sh\nexec '"+installs+"'/\"$(cat .provider-version)\"/"+provider+" \"$@\"\n"), 0700)
			loginPath(t, home, shims)
			result, resolved := runTurn(t, hostFor(provider), workspace)
			if result.Summary != "ran 2.0.0" || resolved.Path != shim || resolved.Version != "2.0.0" {
				t.Fatalf("shim: %q %+v", result.Summary, resolved)
			}
		})
	}
}

// The turn signs in with the developer's own login, in place: a token the CLI
// refreshes during one turn is what the next turn and the developer see.
func TestTurnUsesTheDevelopersSignInInPlace(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			home := developerHome(t)
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			login := writeLogin(t, home, provider, `{"access_token":"token-0"}`)
			bin := filepath.Join(root, "bin")
			loginPath(t, home, bin)
			// Each turn checks it sees the previous turn's refresh, then
			// refreshes again.
			body := `test -z "${CLAUDE_CONFIG_DIR:-}${CODEX_HOME:-}"
current=$(cat '` + login + `')
expected=$(cat '` + root + `/expected')
test "$current" = "$expected"
next=$(( $(cat '` + root + `/turns') + 1 ))
echo "$next" > '` + root + `/turns'
printf '{"access_token":"token-%s"}' "$next" > '` + login + `'`
			os.WriteFile(filepath.Join(root, "expected"), []byte(`{"access_token":"token-0"}`), 0600)
			os.WriteFile(filepath.Join(root, "turns"), []byte("0\n"), 0600)
			fakeProvider(t, filepath.Join(bin, provider), "1.0.0", root, body)
			host := hostFor(provider)
			runTurn(t, host, workspace)
			os.WriteFile(filepath.Join(root, "expected"), []byte(`{"access_token":"token-1"}`), 0600)
			runTurn(t, host, workspace)
			if data, _ := os.ReadFile(login); string(data) != `{"access_token":"token-2"}` {
				t.Fatalf("developer's login not refreshed in place: %s", data)
			}
		})
	}
}

// Tokens in the engine's environment take precedence over the developer's
// sign-in and over tokens the developer's shell exports.
func TestEngineClaudeTokensTakePrecedence(t *testing.T) {
	home := developerHome(t)
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	bin := filepath.Join(root, "bin")
	os.WriteFile(filepath.Join(home, ".profile"), []byte("export PATH="+bin+":$PATH\nexport ANTHROPIC_API_KEY=shell-key\nexport CLAUDE_CODE_OAUTH_TOKEN=shell-token\n"), 0600)
	fakeProvider(t, filepath.Join(bin, "claude"), "1.0.0", root, `test "$ANTHROPIC_API_KEY" = engine-key
test "$CLAUDE_CODE_OAUTH_TOKEN" = engine-token`)
	runTurn(t, agenthost.Claude{OAuthToken: "engine-token", APIKey: "engine-key", Timeout: time.Minute}, workspace)
}

// Each provider loads its own instruction file from the repository; the turn
// keeps that loading on and gives the agent the other file as well. The
// developer's personal settings, hooks, MCP servers and plugins stay off, and
// the turn never asks for permission.
func TestProjectInstructionsReachTheAgent(t *testing.T) {
	for _, c := range []struct {
		name, provider, claude, agents string
		companion, nested              string
	}{
		{"claude both", "claude", "Use CLAUDE_MARKER.", "Use AGENTS_MARKER.", "AGENTS_MARKER", ""},
		{"codex both", "codex", "Use CLAUDE_MARKER.", "Use AGENTS_MARKER.", "CLAUDE_MARKER", ""},
		{"claude imports agents", "claude", "@AGENTS.md\nUse CLAUDE_MARKER.", "Use AGENTS_MARKER.", "", ""},
		{"claude mentions agents in code", "claude", "Run `@AGENTS.md` and @AGENTS.md.example\n```\n@AGENTS.md\n```\nUse CLAUDE_MARKER.", "Use AGENTS_MARKER.", "AGENTS_MARKER", ""},
		{"same file", "codex", "Use SHARED_MARKER.", "Use SHARED_MARKER.\n", "", ""},
		{"claude agents only", "claude", "", "Use AGENTS_MARKER.", "", ""},
		{"codex claude only", "codex", "Use CLAUDE_MARKER.", "", "", ""},
		// Claude loads .claude/CLAUDE.md as its own file and then skips AGENTS.md.
		{"claude nested memory", "claude", "", "Use AGENTS_MARKER.", "AGENTS_MARKER", "Use NESTED_MARKER."},
		// An import in .claude/CLAUDE.md resolves inside .claude.
		{"claude nested memory imports its own agents", "claude", "", "Use AGENTS_MARKER.", "AGENTS_MARKER", "@AGENTS.md\nUse NESTED_MARKER."},
		{"claude nested memory imports root agents", "claude", "", "Use AGENTS_MARKER.", "", "@../AGENTS.md\nUse NESTED_MARKER."},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := developerHome(t)
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			if c.claude != "" {
				os.WriteFile(filepath.Join(workspace, "CLAUDE.md"), []byte(c.claude), 0600)
			}
			if c.nested != "" {
				os.Mkdir(filepath.Join(workspace, ".claude"), 0700)
				os.WriteFile(filepath.Join(workspace, ".claude/CLAUDE.md"), []byte(c.nested), 0600)
			}
			if c.agents != "" {
				os.WriteFile(filepath.Join(workspace, "AGENTS.md"), []byte(c.agents), 0600)
			}
			bin := filepath.Join(root, "bin")
			loginPath(t, home, bin)
			fakeProvider(t, filepath.Join(bin, c.provider), "1.0.0", root, "")
			runTurn(t, hostFor(c.provider), workspace)
			prompt, _ := os.ReadFile(filepath.Join(root, "prompt"))
			for _, marker := range []string{"CLAUDE_MARKER", "AGENTS_MARKER", "SHARED_MARKER"} {
				if strings.Contains(string(prompt), marker) != (marker == c.companion) {
					t.Fatalf("prompt carries the wrong instruction files (want only %q):\n%s", c.companion, prompt)
				}
			}
			data, _ := os.ReadFile(filepath.Join(root, "arguments"))
			arguments := strings.Split(strings.TrimSpace(string(data)), "\n")
			if c.provider == "claude" {
				// --safe-mode and an empty --setting-sources drop CLAUDE.md.
				// Project settings load it; user settings stay off.
				sources := arguments[slices.Index(arguments, "--setting-sources")+1]
				if slices.Contains(arguments, "--safe-mode") || sources != "project" {
					t.Fatalf("Claude project instructions suppressed: %q", arguments)
				}
				settings := arguments[slices.Index(arguments, "--settings")+1]
				mcp := arguments[slices.Index(arguments, "--mcp-config")+1]
				if !slices.Contains(arguments, "--strict-mcp-config") || mcp != `{"mcpServers":{}}` || settings != `{"disableAllHooks":true}` {
					t.Fatalf("personal MCP servers or hooks enabled: %q", arguments)
				}
				if !slices.Contains(arguments, "--dangerously-skip-permissions") || slices.Contains(arguments, "dontAsk") {
					t.Fatalf("Claude turn can stop for permission: %q", arguments)
				}
				return
			}
			for _, required := range []string{"--ignore-user-config", "--ignore-rules", `project_doc_fallback_filenames=["CLAUDE.md"]`, "features.hooks=false", "features.plugins=false", "features.apps=false", `approval_policy="never"`, `sandbox_mode="danger-full-access"`} {
				if !slices.Contains(arguments, required) {
					t.Fatalf("Codex turn lacks %s: %q", required, arguments)
				}
			}
			for _, argument := range arguments {
				if strings.HasPrefix(argument, "project_doc_max_bytes") {
					t.Fatalf("Codex project instructions suppressed: %q", arguments)
				}
			}
		})
	}
}

func TestLongCompanionInstructionsAreBounded(t *testing.T) {
	t.Run("identical excerpts", func(t *testing.T) {
		home := developerHome(t)
		root := testenv.TempDir(t)
		workspace := filepath.Join(root, "workspace")
		os.Mkdir(workspace, 0700)
		prefix := "START " + strings.Repeat("x", 40<<10)
		os.WriteFile(filepath.Join(workspace, "CLAUDE.md"), []byte(prefix+" CLAUDE_END"), 0600)
		os.WriteFile(filepath.Join(workspace, "AGENTS.md"), []byte(prefix+" AGENTS_END"), 0600)
		bin := filepath.Join(root, "bin")
		loginPath(t, home, bin)
		fakeProvider(t, filepath.Join(bin, "claude"), "1.0.0", root, "")
		runTurn(t, hostFor("claude"), workspace)
		prompt, _ := os.ReadFile(filepath.Join(root, "prompt"))
		if !strings.Contains(string(prompt), "read the file for the rest") {
			t.Fatal("files that differ after the excerpt were treated as identical")
		}
	})

	home := developerHome(t)
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	os.WriteFile(filepath.Join(workspace, "CLAUDE.md"), []byte("Use CLAUDE_MARKER."), 0600)
	os.WriteFile(filepath.Join(workspace, "AGENTS.md"), []byte("START "+strings.Repeat("x", 40<<10)+" END_MARKER"), 0600)
	bin := filepath.Join(root, "bin")
	loginPath(t, home, bin)
	fakeProvider(t, filepath.Join(bin, "claude"), "1.0.0", root, "")
	runTurn(t, hostFor("claude"), workspace)
	prompt, _ := os.ReadFile(filepath.Join(root, "prompt"))
	if !strings.Contains(string(prompt), "START") || strings.Contains(string(prompt), "END_MARKER") || !strings.Contains(string(prompt), "read the file for the rest") || len(prompt) > 40<<10 {
		t.Fatalf("companion instructions not bounded: %d bytes", len(prompt))
	}
}
