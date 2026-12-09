package agenthost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

func TestResolveInstallationUsesTheDevelopersPathAndReportsVersion(t *testing.T) {
	root := testenv.TempDir(t)
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	os.MkdirAll(first, 0700)
	os.MkdirAll(second, 0700)
	// A relative PATH entry would resolve against the workspace; it is skipped.
	workspace := filepath.Join(root, "workspace")
	os.MkdirAll(filepath.Join(workspace, "bin"), 0700)
	os.WriteFile(filepath.Join(workspace, "bin/claude"), []byte("#!/bin/sh\necho 9.9.9 (from workspace)\n"), 0700)
	os.WriteFile(filepath.Join(first, "claude"), []byte("not executable"), 0600)
	os.WriteFile(filepath.Join(second, "claude"), []byte("#!/bin/sh\ntest \"$1\" = --version && test \"$(pwd -P)\" = \"$EXPECTED_DIR\" && printf '\\n2.1.0 (Claude Code)\\nmore\\n'\n"), 0700)
	environment := []string{"PATH=bin:" + first + ":" + second, "EXPECTED_DIR=" + workspace}
	found, err := ResolveInstallation(context.Background(), "claude", "", environment, workspace)
	if err != nil || found.Path != filepath.Join(second, "claude") || found.Version != "2.1.0 (Claude Code)" || found.Provider != "claude" {
		t.Fatalf("%+v %v", found, err)
	}
	if found.String() != "claude "+filepath.Join(second, "claude")+" (2.1.0 (Claude Code))" {
		t.Fatalf("health text %q", found.String())
	}
	// A provider that cannot report a version still runs.
	os.WriteFile(filepath.Join(second, "claude"), []byte("#!/bin/sh\nexit 3\n"), 0700)
	if found, err := ResolveInstallation(context.Background(), "claude", "", environment, workspace); err != nil || found.Version != "version unknown" {
		t.Fatalf("%+v %v", found, err)
	}
	var failure *ProviderFailure
	if _, err := ResolveInstallation(context.Background(), "codex", "", environment, workspace); !errors.As(err, &failure) || failure.Code != "prerequisite_unavailable" {
		t.Fatalf("missing provider: %v", err)
	}
}

func TestLoginFileFollowsTheDevelopersConfigurationDirectory(t *testing.T) {
	for _, c := range []struct {
		provider    string
		environment []string
		want        string
	}{
		{"claude", []string{"HOME=/home/dev"}, "/home/dev/.claude/.credentials.json"},
		{"claude", []string{"HOME=/home/dev", "CLAUDE_CONFIG_DIR=/config/claude"}, "/config/claude/.credentials.json"},
		{"codex", []string{"HOME=/home/dev"}, "/home/dev/.codex/auth.json"},
		{"codex", []string{"HOME=/home/dev", "CODEX_HOME=/config/codex"}, "/config/codex/auth.json"},
		{"codex", nil, ""},
	} {
		if got := LoginFile(c.provider, c.environment); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.provider, c.environment, got, c.want)
		}
	}
}

func TestProviderProbeFailuresAreBoundedAndRedacted(t *testing.T) {
	root := testenv.TempDir(t)
	executable := filepath.Join(root, "codex")
	os.WriteFile(executable, []byte("#!/bin/sh\necho secret-provider-value\nexit 1\n"), 0700)
	err := ProbeCodex(context.Background(), Codex{Executable: executable})
	if err == nil || strings.Contains(err.Error(), "secret-provider-value") {
		t.Fatalf("provider failure %v", err)
	}
	os.WriteFile(executable, []byte("#!/bin/sh\ntest \"$1\" = --version && exit 0\nsleep 30\n"), 0700)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	err = ProbeCodex(ctx, Codex{Executable: executable})
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("unbounded: %v", err)
	}
	if err := ProbeCodex(context.Background(), Codex{Executable: filepath.Join(root, "absent")}); err == nil || !strings.Contains(err.Error(), "Codex executable missing") {
		t.Fatalf("missing executable: %v", err)
	}
}

func TestProviderProbeRunsWithTheDevelopersLoginAndWithholdsDirigentCredentials(t *testing.T) {
	root := testenv.TempDir(t)
	bin := filepath.Join(root, "bin")
	os.MkdirAll(bin, 0700)
	home := filepath.Join(root, "home")
	os.MkdirAll(filepath.Join(home, ".codex"), 0700)
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(home, ".codex/auth.json"), []byte(`{"access_token":"provider-only-secret"}`), 0600)
	t.Setenv("DIRIGENT_GITHUB_TOKEN", "controller-secret")
	t.Setenv("SHELL", "/bin/bash")
	// The login shell, not the engine, puts the provider on PATH.
	os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("export GH_TOKEN=developer-token\nexport PATH="+bin+":$PATH\n"), 0600)
	script := `#!/bin/sh
set -eu
if [ "$1" = --version ]; then echo codex-cli 1.0; exit 0; fi
test -z "${DIRIGENT_GITHUB_TOKEN:-}"
test "${GH_TOKEN:-}" = developer-token
test -z "${CODEX_HOME:-}"
test -r "$HOME/.codex/auth.json"
output=""
skip_git=0
while [ "$#" -gt 0 ]; do
 if [ "$1" = "--output-last-message" ]; then shift; output="$1"; fi
 if [ "$1" = "--skip-git-repo-check" ]; then skip_git=1; fi
 shift
done
test "$skip_git" = 1
cat >/dev/null
printf '%s' '{"schema_version":2,"summary":"Probe","description":{"title":"Probe","why":"Provider probe complete.","changes":[],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":false}' > "$output"
`
	os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700)
	if err := ProbeCodex(context.Background(), Codex{}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeProbeRunsAndReportsUsageLimitsAndFailedLogins(t *testing.T) {
	root := testenv.TempDir(t)
	t.Setenv("DIRIGENT_GITHUB_TOKEN", "controller-secret")
	script := `#!/bin/sh
set -eu
if [ "$1" = --version ]; then exit 0; fi
test -z "${DIRIGENT_GITHUB_TOKEN:-}"
model=""
while [ "$#" -gt 0 ]; do
 case "$1" in
 --session-id) shift; session="$1" ;;
 --model) shift; model="$1" ;;
 esac
 shift
done
test "$model" = claude-opus-5-5
cat >/dev/null
OUTCOME
printf '{"type":"result","session_id":"%s","structured_output":{"schema_version":2,"summary":"Probe","description":{"title":"Probe","why":"Provider probe complete.","changes":[],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":false}}\n' "$session"
`
	executable := filepath.Join(root, "claude")
	write := func(outcome string) {
		os.WriteFile(executable, []byte(strings.Replace(script, "OUTCOME", outcome, 1)), 0700)
	}
	host := Claude{Executable: executable, Model: "claude-opus-5-5"}
	write("")
	if err := ProbeClaude(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	write(`printf '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"},"session_id":"%s"}\n' "$session"; exit 1`)
	if err := ProbeClaude(context.Background(), host); err == nil || !strings.Contains(err.Error(), "Claude usage limit reached") {
		t.Fatalf("usage limit not distinct: %v", err)
	}
	write(`printf '{"type":"result","is_error":true,"api_error_status":401,"result":"Failed to authenticate","session_id":"%s"}\n' "$session"; exit 1`)
	if err := ProbeClaude(context.Background(), host); err == nil || !strings.Contains(err.Error(), "Claude authentication expired or missing") || !strings.Contains(err.Error(), "claude login") {
		t.Fatalf("failed login not distinct: %v", err)
	}
}
