package agenthost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
)

// developerHome gives the test its own home and login shell, so provider
// turns read and write sign-ins there and never in the developer's.
func developerHome(t *testing.T) string {
	t.Helper()
	home := testenv.TempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local/share"))
	t.Setenv("MISE_DATA_DIR", filepath.Join(home, ".local/share/mise"))
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	return home
}

// writeLogin stores a provider sign-in where the provider keeps it in home.
func writeLogin(t *testing.T, home, provider, content string) string {
	t.Helper()
	path := agenthost.LoginFile(provider, []string{"HOME=" + home})
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAgentTurnRunsInTheWorkspaceWithTheDevelopersEnvironment(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	source := filepath.Join(root, "checkout")
	os.Mkdir(workspace, 0700)
	os.Mkdir(source, 0700)
	home := filepath.Join(root, "home")
	os.Mkdir(home, 0700)
	// The login shell's startup files supply what a terminal would have.
	os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("export DEVELOPER_TOOL=from-login-shell\nexport GH_TOKEN=developer-token\n"), 0600)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("DIRIGENT_GITHUB_TOKEN", "controller-token")
	executable := filepath.Join(root, "claude-fixture")
	script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
while [ "$#" -gt 0 ]; do
 case "$1" in
 --settings) shift; settings="$1" ;;
 --session-id) shift; session="$1" ;;
 esac
 shift
done
cat >/dev/null
test "$(pwd -P)" = "$DIRIGENT_WORKSPACE"
test "$DIRIGENT_SOURCE_CHECKOUT" = "` + source + `"
test "$DIRIGENT_TASK_ID" = task-17
test "$DEVELOPER_TOOL" = from-login-shell
test "$GH_TOKEN" = developer-token
test -z "${DIRIGENT_GITHUB_TOKEN:-}"
printf '%s' "$settings" > settings.json
printf '{"type":"result","session_id":"%s","structured_output":{"schema_version":2,"summary":"Implemented","description":{"title":"Issue implementation","why":"Required.","changes":["Implement the requested behavior.","Cover it with regression tests."],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":true}}\n' "$session"
`
	os.WriteFile(executable, []byte(script), 0700)
	host := agenthost.Claude{Executable: executable, Timeout: time.Minute}
	var output bytes.Buffer
	if _, err := host.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace, Source: source, TaskID: "task-17"}, Prompt: "Implement this explicit issue.", Output: &output}); err != nil {
		t.Fatalf("%v %s", err, output.String())
	}
	// Claude adds no sandbox of its own around the turn.
	data, _ := os.ReadFile(filepath.Join(workspace, "settings.json"))
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil || settings["sandbox"] != nil {
		t.Fatalf("Claude turn still configures a sandbox: %s %v", data, err)
	}
}

func TestCodexTurnDisablesItsOwnSandbox(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	executable := filepath.Join(root, "codex-fixture")
	script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
printf '%s\n' "$@" > arguments.txt
while [ "$#" -gt 0 ]; do
 case "$1" in
 --output-last-message) shift; output="$1" ;;
 esac
 shift
done
cat >/dev/null
printf '%s' '{"schema_version":2,"summary":"Implemented","description":{"title":"Issue implementation","why":"Required.","changes":["Implement the requested behavior.","Cover it with regression tests."],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":true}' > "$output"
`
	os.WriteFile(executable, []byte(script), 0700)
	if _, err := (agenthost.Codex{Executable: executable, Timeout: time.Minute}).Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement this explicit issue."}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(workspace, "arguments.txt"))
	if !strings.Contains(string(data), `sandbox_mode="danger-full-access"`) || strings.Contains(string(data), "network_access") {
		t.Fatalf("Codex turn keeps its own sandbox: %s", data)
	}
}

func TestBoundedImplementationTurnValidatesOutputAndKeepsDirigentCredentialsOut(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.MkdirAll(filepath.Join(workspace, ".git"), 0700)
			executable := filepath.Join(root, provider+"-fixture")
			// Both providers edit the workspace, never see Dirigent's own
			// credentials, and receive the implementation schema.
			script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
output=""
schema=""
model=""
while [ "$#" -gt 0 ]; do
 case "$1" in
 --output-last-message) shift; output="$1" ;;
 --output-schema) shift; schema=$(cat "$1") ;;
 --json-schema) shift; schema="$1" ;;
 --model) shift; model="$1" ;;
 --session-id) shift; session="$1" ;;
 esac
 shift
done
test -z "${DIRIGENT_GITHUB_TOKEN:-}"
test "$model" = implementation-model
case "$schema" in *'"propose_publication"'*) ;; *) exit 7 ;; esac
cat >/dev/null
echo implemented > change.txt
data=PAYLOAD
if [ -n "$output" ]; then
 printf '%s' "$data" > "$output"
else
 printf '{"type":"result","session_id":"%s","structured_output":%s}\n' "$session" "$data"
fi
`
			valid := `'{"schema_version":2,"summary":"Implemented","description":{"title":"Issue implementation","why":"The issue requires the requested behavior.","changes":["Implement the requested behavior.","Cover it with regression tests."],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":true}'`
			os.WriteFile(executable, []byte(strings.Replace(script, "PAYLOAD", valid, 1)), 0700)
			var host agenthost.Host = agenthost.Codex{Executable: executable, Model: "implementation-model", Timeout: time.Minute}
			if provider == "claude" {
				host = agenthost.Claude{Executable: executable, Model: "implementation-model", Timeout: time.Minute}
			}
			t.Setenv("DIRIGENT_GITHUB_TOKEN", "controller-token")
			result, err := host.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement this explicit issue."})
			if err != nil || !result.ProposePublication || len(result.Description.Changes) != 2 {
				t.Fatalf("%+v %v", result, err)
			}
			if data, err := os.ReadFile(filepath.Join(workspace, "change.txt")); err != nil || string(data) != "implemented\n" {
				t.Fatalf("workspace edit missing: %q %v", data, err)
			}
			// Output outside the implementation schema never becomes a result.
			os.WriteFile(executable, []byte(strings.Replace(script, "PAYLOAD", `'{"schema_version":2,"summary":"Implemented"}'`, 1)), 0700)
			var failure *agenthost.ProviderFailure
			if result, err := host.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement this explicit issue."}); !errors.As(err, &failure) || result.Summary != "" {
				t.Fatalf("invalid implementation output accepted: %v", err)
			}
		})
	}
}

func TestLimitWarningDuringASuccessfulTurnIsNotAFailure(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	executable := filepath.Join(root, "claude-fixture")
	script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
while [ "$#" -gt 0 ]; do
 if [ "$1" = --session-id ]; then shift; session="$1"; fi
 shift
done
cat >/dev/null
printf '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"},"session_id":"%s"}\n' "$session"
printf '{"type":"result","session_id":"%s","structured_output":{"schema_version":2,"summary":"Implemented","description":{"title":"Issue implementation","why":"The issue requires the requested behavior.","changes":["Implement the requested behavior.","Cover it with regression tests."],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":true}}\n' "$session"
`
	os.WriteFile(executable, []byte(script), 0700)
	result, err := (agenthost.Claude{Executable: executable, Timeout: time.Minute}).Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement this explicit issue."})
	if err != nil || !result.ProposePublication {
		t.Fatalf("successful turn failed on a limit event: %+v %v", result, err)
	}
}

func TestProviderUsageLimitAndFailedLoginAreReportedDistinctly(t *testing.T) {
	for name, fixture := range map[string]struct {
		provider, code, events string
		exit                   int
	}{
		"claude_oauth_expired":  {"claude", "unauthenticated", `{"type":"result","is_error":true,"result":"Failed to authenticate: OAuth session expired and could not be refreshed","session_id":"SESSION"}`, 1},
		"claude_auth_message":   {"claude", "unauthenticated", `{"type":"assistant","error":"authentication_failed","session_id":"SESSION"}` + "\n" + `{"type":"result","is_error":true,"session_id":"SESSION"}`, 0},
		"claude_auth_status":    {"claude", "unauthenticated", `{"type":"result","is_error":true,"api_error_status":401,"session_id":"SESSION"}`, 0},
		"claude_not_logged_in":  {"claude", "unauthenticated", `Not logged in · Please run /login`, 1},
		"codex_refresh_expired": {"codex", "unauthenticated", `{"type":"turn.failed","error":{"message":"Your access token could not be refreshed because your refresh token has expired. Please log out and sign in again."}}`, 1},
		"claude_other_result":   {"claude", "request_failed", `{"type":"result","is_error":true,"result":"API Error: 500 Internal server error","session_id":"SESSION"}`, 0},
		"codex":                 {"codex", "usage_limited", `{"type":"thread.started","thread_id":"11111111-1111-4111-8111-111111111111"}` + "\n" + `{"type":"error","message":"You've hit your usage limit. Try again later."}` + "\n" + `{"type":"turn.failed","error":{"message":"You've hit your usage limit. Try again later."}}`, 1},
		"claude_rejected":       {"claude", "usage_limited", `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"},"session_id":"SESSION"}` + "\n" + `{"type":"result","is_error":true,"session_id":"SESSION"}`, 1},
		"claude_assistant":      {"claude", "usage_limited", `{"type":"assistant","error":"rate_limit","session_id":"SESSION"}` + "\n" + `{"type":"result","is_error":true,"session_id":"SESSION"}`, 0},
		"claude_api_status":     {"claude", "usage_limited", `{"type":"result","is_error":true,"api_error_status":429,"session_id":"SESSION"}`, 0},
		"codex_other_error":     {"codex", "process_failed", `{"type":"error","message":"stream disconnected before completion"}`, 1},
		"claude_warning":        {"claude", "request_failed", `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning"},"session_id":"SESSION"}` + "\n" + `{"type":"result","is_error":true,"session_id":"SESSION"}`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			executable := filepath.Join(root, "provider-fixture")
			script := "#!/bin/sh\n[ \"${1:-}\" = --version ] && exit 0\nwhile [ \"$#\" -gt 0 ]; do\n if [ \"$1\" = --session-id ]; then shift; session=\"$1\"; fi\n shift\ndone\ncat >/dev/null\ncat <<'EOF' | sed \"s/SESSION/$session/g\"\n" + fixture.events + "\nEOF\nexit " + string(rune('0'+fixture.exit)) + "\n"
			os.WriteFile(executable, []byte(script), 0700)
			var host agenthost.Host = agenthost.Codex{Executable: executable, Timeout: time.Minute}
			if fixture.provider == "claude" {
				host = agenthost.Claude{Executable: executable, Timeout: time.Minute}
			}
			_, err := host.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement this explicit issue."})
			var failure *agenthost.ProviderFailure
			if !errors.As(err, &failure) || failure.Code != fixture.code || failure.Provider != fixture.provider {
				t.Fatalf("want %s failure: %v", fixture.code, err)
			}
		})
	}
}

// The Codex fixture is the error recorded on 2026-10-25, when every care turn
// was refused within seconds and then retried as a failed process.
func TestProviderRejectedRequestIsReportedWithItsMessage(t *testing.T) {
	codexRejection := `{"type":"thread.started","thread_id":"11111111-1111-4111-8111-111111111111"}` + "\n" +
		`{"type":"error","message":"{\"type\":\"error\",\"error\":{\"message\":\"Invalid schema for response_format 'codex_output_schema': 'schema.properties.proposed_effects.items.required' is required to include every key in properties. Missing 'disposition'.\",\"type\":\"invalid_request_error\",\"param\":\"text.format.schema\",\"code\":\"invalid_json_schema\"},\"status\":400}"}` + "\n" +
		`{"type":"turn.failed","error":{"message":"{\"type\":\"error\",\"error\":{\"message\":\"Invalid schema for response_format 'codex_output_schema': 'schema.properties.proposed_effects.items.required' is required to include every key in properties. Missing 'disposition'.\",\"type\":\"invalid_request_error\",\"param\":\"text.format.schema\",\"code\":\"invalid_json_schema\"},\"status\":400}"}}`
	for name, fixture := range map[string]struct {
		provider, code, events, message string
		exit                            int
	}{
		"codex_schema":      {"codex", "request_invalid", codexRejection, "HTTP 400: Invalid schema for response_format 'codex_output_schema': 'schema.properties.proposed_effects.items.required' is required to include every key in properties. Missing 'disposition'.", 1},
		"codex_secret":      {"codex", "request_invalid", `{"type":"turn.failed","error":{"message":"unexpected status 400 Bad Request: {\"error\":{\"message\":\"Unknown model for key fixture-provider-secret\",\"type\":\"invalid_request_error\"}}"}}`, "HTTP 400: Unknown model for key [REDACTED]", 1},
		"claude_status":     {"claude", "request_invalid", `{"type":"result","is_error":true,"api_error_status":404,"result":"API Error: 404 {\"type\":\"error\",\"error\":{\"type\":\"not_found_error\",\"message\":\"model: claude-missing\"}}","session_id":"SESSION"}`, "HTTP 404: model: claude-missing", 0},
		"claude_assistant":  {"claude", "request_invalid", `{"type":"assistant","error":"invalid_request","message":{"content":[{"type":"text","text":"API Error: 400 {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"output schema is invalid\"}}"}]},"session_id":"SESSION"}` + "\n" + `{"type":"result","is_error":true,"session_id":"SESSION"}`, "HTTP 400: output schema is invalid", 1},
		"codex_after_work":  {"codex", "process_failed", `{"type":"item.completed","item":{"type":"agent_message","text":"Inspecting the repository"}}` + "\n" + `{"type":"turn.failed","error":{"message":"{\"error\":{\"message\":\"context window exceeded\",\"type\":\"invalid_request_error\"},\"status\":400}"}}`, "", 1},
		"claude_after_work": {"claude", "request_failed", `{"type":"assistant","message":{"content":[{"type":"text","text":"Inspecting the repository"}]},"session_id":"SESSION"}` + "\n" + `{"type":"result","is_error":true,"api_error_status":400,"result":"API Error: 400 prompt is too long","session_id":"SESSION"}`, "", 0},
		"codex_server":      {"codex", "process_failed", `{"type":"turn.failed","error":{"message":"{\"error\":{\"message\":\"The server had an error\",\"type\":\"server_error\"},\"status\":500}"}}`, "", 1},
		"codex_tool_output": {"codex", "process_failed", `{"type":"thread.started","thread_id":"11111111-1111-4111-8111-111111111111"}` + "\n" + `Stripe::InvalidRequestError: {"error":{"type":"invalid_request_error","message":"No such customer"},"status":400}`, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			home := developerHome(t)
			writeLogin(t, home, "codex", `{"access_token":"fixture-provider-secret"}`)
			writeLogin(t, home, "claude", `{"access_token":"fixture-provider-secret"}`)
			executable := filepath.Join(root, "provider-fixture")
			script := "#!/bin/sh\n[ \"${1:-}\" = --version ] && exit 0\nwhile [ \"$#\" -gt 0 ]; do\n if [ \"$1\" = --session-id ]; then shift; session=\"$1\"; fi\n shift\ndone\ncat >/dev/null\ncat <<'EOF' | sed \"s/SESSION/$session/g\"\n" + fixture.events + "\nEOF\nexit " + string(rune('0'+fixture.exit)) + "\n"
			os.WriteFile(executable, []byte(script), 0700)
			var host agenthost.Host = agenthost.Codex{Executable: executable, Timeout: time.Minute}
			if fixture.provider == "claude" {
				host = agenthost.Claude{Executable: executable, Timeout: time.Minute}
			}
			_, err := host.Run(context.Background(), agenthost.Request{Mode: "care", Task: devenv.Task{Workspace: workspace}, Prompt: "One bounded care pass"})
			var failure *agenthost.ProviderFailure
			if !errors.As(err, &failure) || failure.Code != fixture.code || failure.Message != fixture.message || failure.RequestInvalid() != (fixture.code == "request_invalid") {
				t.Fatalf("want %s %q: %v %+v", fixture.code, fixture.message, err, failure)
			}
		})
	}
}

func TestRejectionMessageIsRedactedBeforeItIsBounded(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	writeLogin(t, developerHome(t), "codex", `{"access_token":"fixture-provider-secret"}`)
	executable := filepath.Join(root, "provider-fixture")
	// The credential starts just before the 500-rune bound and ends after it.
	message := "Unknown model " + strings.Repeat("x", 466) + " fixture-provider-secret was rejected"
	event := `{"type":"turn.failed","error":{"message":"{\"error\":{\"message\":\"` + message + `\",\"type\":\"invalid_request_error\"},\"status\":400}"}}`
	os.WriteFile(executable, []byte("#!/bin/sh\n[ \"${1:-}\" = --version ] && exit 0\ncat >/dev/null\ncat <<'EOF'\n"+event+"\nEOF\nexit 1\n"), 0700)
	_, err := agenthost.Codex{Executable: executable, Timeout: time.Minute}.Run(context.Background(), agenthost.Request{Mode: "care", Task: devenv.Task{Workspace: workspace}, Prompt: "One bounded care pass"})
	var failure *agenthost.ProviderFailure
	if !errors.As(err, &failure) || !failure.RequestInvalid() {
		t.Fatalf("want a rejected request: %v", err)
	}
	if strings.Contains(failure.Message, "fixture-pro") || !strings.Contains(failure.Message, "[REDACTE") || len([]rune(failure.Message)) > 500 {
		t.Fatalf("credential fragment survived the bound: %d runes %q", len([]rune(failure.Message)), failure.Message)
	}
}

// A rejection of the schema-repair call follows a turn that already worked, so
// it may not repeat on a fresh attempt and must stay retryable.
func TestRejectedSchemaRepairIsNotARefusalOfTheFirstRequest(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	executable := filepath.Join(root, "provider-fixture")
	script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
repair=0
output=""
while [ "$#" -gt 0 ]; do
 case "$1" in
 resume) repair=1 ;;
 --output-last-message) shift; output="$1" ;;
 esac
 shift
done
cat >/dev/null
if [ "$repair" = 1 ]; then
 printf '%s\n' '{"type":"turn.failed","error":{"message":"{\"error\":{\"message\":\"context window exceeded\",\"type\":\"invalid_request_error\"},\"status\":400}"}}'
 exit 1
fi
printf '{"type":"thread.started","thread_id":"11111111-1111-4111-8111-111111111111"}\n'
printf '%s' '{"schema_version":1}' > "$output"
`
	os.WriteFile(executable, []byte(script), 0700)
	_, err := agenthost.Codex{Executable: executable, Timeout: time.Minute}.Run(context.Background(), agenthost.Request{Mode: "care", Task: devenv.Task{Workspace: workspace}, Prompt: "One bounded care pass"})
	var failure *agenthost.ProviderFailure
	if !errors.As(err, &failure) || failure.Code != "process_failed" || failure.RequestInvalid() {
		t.Fatalf("rejected repair call must stay an ordinary failure: %v", err)
	}
}

func TestPublicationTitleMustBeSingleLine(t *testing.T) {
	result := agenthost.Result{
		SchemaVersion: 2,
		Summary:       "Implemented",
		Description: agenthost.ImplementationDescription{
			Title:         "Useful title\nInjected commit body",
			Why:           "The issue requires the requested behavior.",
			Changes:       []string{"Implement the requested behavior.", "Cover it with regression tests."},
			ReviewerNotes: []string{},
		},
		Findings:           []string{},
		Blockers:           []string{},
		ProposePublication: true,
	}
	if err := result.Validate(); err == nil || !strings.Contains(err.Error(), "single-line title") {
		t.Fatalf("multiline publication title accepted: %v", err)
	}
}

func TestCodexShadowFixtureUsesSharedStructuredCareContract(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	binary := filepath.Join(root, "codex-care-fixture")
	payload := `{"schema_version":1,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","base_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","outcome":"blocked","findings":["Current checks failed"],"evidence":[],"proposed_effects":[],"verification":[],"next_wake_seconds":60,"handoff":"Inspect current-head checks"}`
	script := "#!/bin/sh\n[ \"${1:-}\" = --version ] && exit 0\nset -eu\nwhile [ \"$#\" -gt 0 ]; do\n if [ \"$1\" = \"--output-last-message\" ]; then shift; output=\"$1\"; fi\n shift\ndone\ncat >/dev/null\nprintf '%s' '" + payload + "' > \"$output\"\n"
	os.WriteFile(binary, []byte(script), 0700)
	host := agenthost.Codex{Executable: binary, Timeout: time.Minute}
	result, err := host.Run(context.Background(), agenthost.Request{Mode: "care", Task: devenv.Task{Workspace: workspace}, Prompt: "One bounded shadow pass"})
	if err != nil || result.Care == nil || result.Care.Outcome != "blocked" {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	// Missing required zero-valued fields are malformed, even when Go's zero
	// value could otherwise pass typed validation.
	os.WriteFile(binary, []byte(strings.Replace(script, `,"next_wake_seconds":60`, "", 1)), 0700)
	if _, err := host.Run(context.Background(), agenthost.Request{Mode: "care", Task: devenv.Task{Workspace: workspace}, Prompt: "One bounded shadow pass"}); err == nil {
		t.Fatal("missing required next wake accepted")
	}
}

func TestProviderUsageLimitCarriesResetWithoutProviderOutput(t *testing.T) {
	reset := time.Now().Add(49 * time.Hour).Truncate(time.Minute)
	day := reset.Local().Day()
	suffix := "th"
	if day < 11 || day > 13 {
		suffix = map[int]string{1: "st", 2: "nd", 3: "rd"}[day%10]
		if suffix == "" {
			suffix = "th"
		}
	}
	codexMessage := "You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro) or try again at " + reset.Local().Format("Jan 2") + suffix + reset.Local().Format(", 2006 3:04 PM") + "."
	for name, fixture := range map[string]struct{ provider, events string }{
		"codex_event":       {"codex", `{"type":"turn.failed","error":{"message":"` + codexMessage + `"}}`},
		"codex_plain_text":  {"codex", "ERROR: " + codexMessage},
		"codex_legacy":      {"codex", `{"id":"0","msg":{"type":"error","message":"` + codexMessage + `"}}`},
		"claude_rejected":   {"claude", fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d},"session_id":"SESSION"}`, reset.Unix()) + "\n" + `{"type":"result","is_error":true,"session_id":"SESSION"}`},
		"claude_plain_text": {"claude", fmt.Sprintf("Claude AI usage limit reached|%d", reset.Unix())},
	} {
		t.Run(name, func(t *testing.T) {
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			executable := filepath.Join(root, "provider-fixture")
			script := "#!/bin/sh\n[ \"${1:-}\" = --version ] && exit 0\nwhile [ \"$#\" -gt 0 ]; do\n if [ \"$1\" = --session-id ]; then shift; session=\"$1\"; fi\n shift\ndone\ncat >/dev/null\ncat <<'EOF' | sed \"s/SESSION/$session/g\" >&2\n" + fixture.events + "\nEOF\nexit 1\n"
			os.WriteFile(executable, []byte(script), 0700)
			var host agenthost.Host = agenthost.Codex{Executable: executable, Timeout: time.Minute}
			if fixture.provider == "claude" {
				host = agenthost.Claude{Executable: executable, Timeout: time.Minute}
			}
			_, err := host.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement this explicit issue."})
			var failure *agenthost.ProviderFailure
			if !errors.As(err, &failure) || !failure.UsageLimited() || !failure.ResetAt.Equal(reset) {
				t.Fatalf("want usage limit resetting at %s: %#v %v", reset, failure, err)
			}
			if !failure.AvailableAt(time.Now()).Equal(reset) || strings.Contains(err.Error(), "Upgrade") || strings.Contains(err.Error(), "Claude AI") {
				t.Fatalf("usage limit kept provider output or ignored its reset: %v", err)
			}
		})
	}
}
