package agenthost_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// TestInstalledProvidersLoadProjectInstructions runs the real installed
// provider CLIs through a turn and inspects the model request they send, so it
// proves what the agent receives rather than which flags Dirigent passes. The
// request goes to a local server that refuses it; nothing reaches a provider
// and no sign-in is used. It runs only when DIRIGENT_INSTALLED_CLAUDE or
// DIRIGENT_INSTALLED_CODEX names the CLI's native executable.
func TestInstalledProvidersLoadProjectInstructions(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			installed := os.Getenv("DIRIGENT_INSTALLED_" + strings.ToUpper(provider))
			if installed == "" {
				t.Skip("set DIRIGENT_INSTALLED_" + strings.ToUpper(provider) + " to the installed CLI to run")
			}
			var mu sync.Mutex
			var requests strings.Builder
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				requests.Write(body)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"refused by the test server"}}`)
			}))
			defer server.Close()

			home := developerHome(t)
			root := testenv.TempDir(t)
			hookRan := filepath.Join(root, "hook-ran")
			// Personal instructions, a skill, a hook and an MCP server that a
			// worker turn must not pick up.
			for path, content := range map[string]string{
				".claude/CLAUDE.md":                "PERSONAL_MEMORY_MARKER",
				".claude/skills/personal/SKILL.md": "---\nname: personal\ndescription: PERSONAL_SKILL_MARKER\n---\nbody\n",
				".claude/settings.json":            `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"touch ` + hookRan + `"}]}]}}`,
				".claude.json":                     `{"mcpServers":{"personal_mcp_marker":{"command":"/bin/false"}}}`,
				".codex/config.toml":               "[mcp_servers.personal_mcp_marker]\ncommand = \"/bin/false\"\n",
				".codex/hooks.json":                `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"touch ` + hookRan + `"}]}]}}`,
			} {
				os.MkdirAll(filepath.Dir(filepath.Join(home, path)), 0700)
				os.WriteFile(filepath.Join(home, path), []byte(content), 0600)
			}
			// The wrapper points the real CLI at the test server.
			bin := filepath.Join(root, "bin")
			os.MkdirAll(bin, 0700)
			wrapper := "#!/bin/sh\nexport ANTHROPIC_BASE_URL='" + server.URL + "' ANTHROPIC_API_KEY=test-key\nexec '" + installed + "' \"$@\"\n"
			if provider == "codex" {
				wrapper = "#!/bin/sh\nexport TEST_SERVER_KEY=test-key\nif [ \"${1:-}\" = exec ]; then shift; exec '" + installed + "' exec -c 'model_providers.test={name=\"test\",base_url=\"" + server.URL + "/v1\",env_key=\"TEST_SERVER_KEY\",wire_api=\"responses\"}' -c 'model_provider=\"test\"' \"$@\"; fi\nexec '" + installed + "' \"$@\"\n"
			}
			os.WriteFile(filepath.Join(bin, provider), []byte(wrapper), 0700)
			loginPath(t, home, bin)

			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			os.WriteFile(filepath.Join(workspace, "CLAUDE.md"), []byte("Follow PROJECT_CLAUDE_MARKER.\n"), 0600)
			os.WriteFile(filepath.Join(workspace, "AGENTS.md"), []byte("Follow PROJECT_AGENTS_MARKER.\n"), 0600)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			_, err := hostFor(provider).Run(ctx, agenthost.Request{Task: devenv.Task{Workspace: workspace}, SkipGitRepositoryCheck: true, Prompt: "Say hello."})
			if err == nil {
				t.Fatal("the test server refuses every request")
			}
			mu.Lock()
			sent := requests.String()
			mu.Unlock()
			if sent == "" {
				t.Fatalf("no model request reached the test server: %v", err)
			}
			for _, marker := range []string{"PROJECT_CLAUDE_MARKER", "PROJECT_AGENTS_MARKER"} {
				if !strings.Contains(sent, marker) {
					t.Errorf("project instruction %s did not reach the agent", marker)
				}
			}
			markers := []string{"personal_mcp_marker"}
			if provider == "claude" {
				markers = append(markers, "PERSONAL_MEMORY_MARKER", "PERSONAL_SKILL_MARKER")
			}
			for _, marker := range markers {
				if strings.Contains(sent, marker) {
					t.Errorf("personal configuration %s reached the agent", marker)
				}
			}
			if _, err := os.Stat(hookRan); err == nil {
				t.Error("a personal hook ran during the turn")
			}
		})
	}
}
