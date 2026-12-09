package agenthost_test

import (
	"bytes"
	"context"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
)

const careJSON = `{"schema_version":1,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","base_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","outcome":"blocked","findings":["Current checks failed"],"evidence":[],"proposed_effects":[],"verification":[],"next_wake_seconds":60,"handoff":"Inspect current-head checks"}`

const reviewJSON = `{"schema_version":1,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","base_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","conclusion":"findings","summary":"Reviewed the change","findings":[{"path":"feature.go","line":3,"severity":"blocking","category":"correctness","body":"Empty input panics"}],"spec_evidence":[{"reference":"spec:issue-1","summary":"Implemented"}],"confirmations":[]}`

func TestImplementationRepairExplainsPublicationBlockerConflict(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			root := testenv.TempDir(t)
			workspace := filepath.Join(root, "workspace")
			if err := os.Mkdir(workspace, 0700); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(root, "provider-fixture")
			script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
repair=0
output=""
session=11111111-1111-4111-8111-111111111111
while [ "$#" -gt 0 ]; do
 case "$1" in
 resume) repair=1 ;;
 --resume) repair=1; shift; session="$1" ;;
 --session-id) shift; session="$1" ;;
 --output-last-message) shift; output="$1" ;;
 esac
 shift
done
prompt=$(cat)
publication=true
if [ "$repair" = 1 ]; then
 case "$prompt" in
  *"agent proposed publication with unresolved blockers"*) publication=false ;;
 esac
fi
data='{"schema_version":2,"summary":"Implementation needs a decision","description":{"title":"Implement issue","why":"A product decision is required.","changes":["Preserve the implementation.","Keep the decision explicit."],"reviewer_notes":[]},"findings":[],"blockers":["Need a product decision"],"propose_publication":'"$publication"'}'
if [ -n "$output" ]; then
 printf '{"type":"thread.started","thread_id":"%s"}\n' "$session"
 printf '%s' "$data" > "$output"
else
 printf '{"type":"result","session_id":"%s","structured_output":%s}\n' "$session" "$data"
fi
`
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			var host agenthost.Host = agenthost.Codex{Executable: binary, Timeout: time.Minute}
			if provider == "claude" {
				host = agenthost.Claude{Executable: binary, Timeout: time.Minute}
			}
			var activity []string
			result, err := host.Run(context.Background(), agenthost.Request{
				Task: devenv.Task{Workspace: workspace}, Prompt: "Implement the issue", Activity: func(message string) { activity = append(activity, message) },
			})
			if err != nil || result.ProposePublication || len(result.Blockers) != 1 || result.Blockers[0] != "Need a product decision" {
				t.Fatalf("repair lost the blocker or failed to correct the contradiction: result=%+v err=%v", result, err)
			}
			if !strings.Contains(strings.Join(activity, "\n"), "agent proposed publication with unresolved blockers") {
				t.Fatalf("local activity omitted the validation failure: %v", activity)
			}
		})
	}
}

func TestProvidersRepairOnceInSamePrivateSessionAndStartFreshNextGeneration(t *testing.T) {
	for _, run := range []struct{ provider, mode string }{{"codex", "care"}, {"claude", "care"}, {"codex", "review"}, {"claude", "review"}} {
		provider, mode := run.provider, run.mode
		for _, secondInvalid := range []bool{false, true} {
			t.Run(provider+"_"+mode+map[bool]string{false: "_repaired", true: "_invalid_twice"}[secondInvalid], func(t *testing.T) {
				root := testenv.TempDir(t)
				workspace := filepath.Join(root, "workspace")
				os.Mkdir(workspace, 0700)
				binary := filepath.Join(root, "provider-fixture")
				payload := careJSON
				if mode == "review" {
					payload = reviewJSON
				}
				if secondInvalid {
					payload = `{}`
				}
				script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
repair=0
output=""
session=""
while [ "$#" -gt 0 ]; do
 case "$1" in
 resume) repair=1 ;;
 --resume) repair=1; shift; session="$1" ;;
 --session-id) shift; session="$1" ;;
 --output-last-message) shift; output="$1" ;;
 11111111-1111-4111-8111-111111111111) session="$1" ;;
 esac
 shift
done
cat >/dev/null
test -z "${DIRIGENT_GITHUB_TOKEN:-}"
provider_home="$(dirname "$0")"
if [ "$repair" = 0 ]; then
 echo TRACE_INITIAL
 if [ -n "$output" ]; then session=11111111-1111-4111-8111-111111111111; fi
 printf '%s' "$session" > "$provider_home/frozen-session"
 data='{}'
else
 echo TRACE_REPAIR
 test "$session" = "$(cat "$provider_home/frozen-session")"
 data='PAYLOAD'
fi
if [ -n "$output" ]; then
 printf '{"type":"thread.started","thread_id":"%s"}\n' "$session"
 printf '%s' "$data" > "$output"
else
 printf '{"type":"result","session_id":"%s","structured_output":%s}\n' "$session" "$data"
fi
`
				script = strings.ReplaceAll(script, "PAYLOAD", payload)
				os.WriteFile(binary, []byte(script), 0700)
				var host agenthost.Host = agenthost.Codex{Executable: binary, Timeout: time.Minute}
				if provider == "claude" {
					host = agenthost.Claude{Executable: binary, Timeout: time.Minute}
				}
				t.Setenv("DIRIGENT_GITHUB_TOKEN", "controller-secret")
				var output bytes.Buffer
				for pass := 1; pass <= 2; pass++ {
					result, err := host.Run(context.Background(), agenthost.Request{Mode: mode, Task: devenv.Task{Workspace: workspace}, Prompt: "Bounded current generation", Output: &output})
					if secondInvalid {
						var failure *agenthost.ProviderFailure
						if !errors.As(err, &failure) || failure.Code != "schema_invalid_after_repair" {
							t.Fatalf("failure=%v", err)
						}
					} else if mode == "review" && (err != nil || result.Review == nil || result.Review.Conclusion != "findings" || len(result.Review.Findings) != 1) {
						t.Fatalf("result=%+v err=%v", result, err)
					} else if mode == "care" && (err != nil || result.Care == nil || result.Care.Outcome != "blocked") {
						t.Fatalf("result=%+v err=%v", result, err)
					}
				}
				if strings.Count(output.String(), "TRACE_INITIAL") != 2 || strings.Count(output.String(), "TRACE_REPAIR") != 2 {
					t.Fatalf("session lifecycle: %s", output.String())
				}
			})
		}
	}
}

func TestProviderCancellationStopsBoundedTurn(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	binary := filepath.Join(root, "codex-fixture")
	os.WriteFile(binary, []byte("#!/bin/sh\n[ \"${1:-}\" = --version ] && exit 0\nsleep 30 &\nwait\n"), 0700)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := (agenthost.Codex{Executable: binary, Timeout: time.Minute}).Run(ctx, agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Bounded work"})
	var timedOut *agenthost.TurnTimedOut
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timedOut) || time.Since(start) > 2*time.Second {
		t.Fatalf("cancellation err=%v elapsed=%s", err, time.Since(start))
	}
}

func TestProviderTurnTimeoutKeepsLastAssistantMessage(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	binary := filepath.Join(root, "codex-fixture")
	os.WriteFile(binary, []byte(`#!/bin/sh
[ "${1:-}" = --version ] && exit 0
cat >/dev/null
printf '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"Started the parser"}}\n'
printf '{"type":"item.completed","item":{"id":"b","type":"agent_message","text":"Parser written; tests remain"}}\n'
sleep 30 &
wait
`), 0700)
	_, err := (agenthost.Codex{Executable: binary, Timeout: 500 * time.Millisecond}).Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Bounded work"})
	var timedOut *agenthost.TurnTimedOut
	if !errors.As(err, &timedOut) || !errors.Is(err, context.DeadlineExceeded) || timedOut.Provider != "codex" || timedOut.Summary != "Parser written; tests remain" {
		t.Fatalf("turn timeout err=%#v", err)
	}
}

func TestProviderAuthenticationIsRedactedFromActivityAndStructuredOutput(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	writeLogin(t, developerHome(t), "claude", `{"oauth":{"accessToken":"file-provider-secret"}}`)
	binary := filepath.Join(root, "claude-fixture")
	payload := strings.Replace(careJSON, "Inspect current-head checks", "file-provider-secret and live-provider-secret and rotated-provider-secret", 1)
	script := `#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
while [ "$#" -gt 0 ]; do
 if [ "$1" = "--session-id" ]; then shift; session="$1"; fi
 shift
done
cat >/dev/null
printf 'live-provider-'
printf 'secret\n'
cat "$HOME/.claude/.credentials.json"
printf '\n'
printf '{"accessToken":"rotated-provider-secret"}' > "$HOME/.claude/.credentials.json"
cat "$HOME/.claude/.credentials.json"
printf '\n'
printf '{"type":"result","session_id":"%s","structured_output":PAYLOAD}\n' "$session"
`
	os.WriteFile(binary, []byte(strings.Replace(script, "PAYLOAD", payload, 1)), 0700)
	var output bytes.Buffer
	result, err := (agenthost.Claude{Executable: binary, APIKey: "live-provider-secret", Timeout: time.Minute}).Run(context.Background(), agenthost.Request{Mode: "care", Task: devenv.Task{Workspace: workspace}, Prompt: "Current generation", Output: &output})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"live-provider-secret", "file-provider-secret", "rotated-provider-secret"} {
		if strings.Contains(output.String(), secret) || strings.Contains(result.Care.Handoff, secret) {
			t.Fatalf("provider authentication leaked: %s %+v", output.String(), result)
		}
	}
}

// An oversized prompt fails before the provider starts, naming its size and
// the limit rather than the turn timeout.
func TestProviderRejectsOversizedPromptWithItsSize(t *testing.T) {
	root := testenv.TempDir(t)
	workspace := filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	binary := filepath.Join(root, "codex-fixture")
	started := filepath.Join(root, "started")
	os.WriteFile(binary, []byte("#!/bin/sh\ntouch '"+started+"'\nexit 1\n"), 0700)
	prompt := strings.Repeat("x", agenthost.MaximumPromptBytes+1)
	_, err := (agenthost.Codex{Executable: binary, Timeout: time.Hour}).Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: prompt})
	if err == nil || !strings.Contains(err.Error(), "131073 bytes") || !strings.Contains(err.Error(), "131072 byte limit") || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("oversized prompt error: %v", err)
	}
	if _, statErr := os.Stat(started); !os.IsNotExist(statErr) {
		t.Fatal("provider started for an oversized prompt")
	}
	if err := agenthost.CheckPrompt(prompt[:agenthost.MaximumPromptBytes]); err != nil {
		t.Fatalf("prompt at the limit rejected: %v", err)
	}
}
