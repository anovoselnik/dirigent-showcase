package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// A running engine captures its configuration once. Editing any control-root
// input refuses both the next implementation turn and the next maintenance
// pass instead of partially reloading execution settings.
func TestConfigurationChangeRefusesNextImplementationTurnAndMaintenancePass(t *testing.T) {
	for _, file := range []string{"config.toml", "config.local.toml"} {
		t.Run(file, func(t *testing.T) {
			root := testenv.TempDir(t)
			t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
			t.Setenv("ANTHROPIC_API_KEY", "")
			bin := testenv.TempDir(t)
			developerShell(t, bin)
			workspace := filepath.Join(root, "workspace")
			os.Mkdir(workspace, 0700)
			turns := filepath.Join(workspace, "turns")
			os.WriteFile(filepath.Join(bin, "claude"), []byte(`#!/bin/sh
[ "${1:-}" = --version ] && exit 0
set -eu
while [ "$#" -gt 0 ]; do
 case "$1" in
 --session-id) shift; session="$1" ;;
 esac
 shift
done
cat >/dev/null
echo turn >> `+turns+`
printf '{"type":"result","session_id":"%s","structured_output":{"schema_version":2,"summary":"Implemented","description":{"title":"Issue implementation","why":"The issue requires the requested behavior.","changes":["Implement the requested behavior.","Cover it with regression tests."],"reviewer_notes":[]},"findings":[],"blockers":[],"propose_publication":true}}\n' "$session"
`), 0700)

			policy := controlroot.Default("https://rails.example", 37, "acme/widget")
			policy.Verify = "git diff --check"
			if _, err := controlroot.Write(root, policy); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(root, ".dirigent/config.local.toml"), []byte("[care]\ntimeout_seconds = 300\n"), 0600)
			loaded, err := controlroot.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			loaded.Implementation.Providers = []controlroot.ProviderPolicy{{Name: "claude", Model: "claude-opus-5-5"}}
			running, err := effectiveDevelopmentPolicy(loaded, "automatic")
			if err != nil {
				t.Fatal(err)
			}
			care := workerv1.CarePolicy{}
			task := running
			task.Care.Maintenance = centralMaintenance(care, true)
			maintenance := maintenancePolicyCheck(root, task, care)
			host, err := newIssueAgent(root, running)
			if err != nil {
				t.Fatal(err)
			}
			turn := func() error {
				_, err := host.Run(context.Background(), agenthost.Request{Task: devenv.Task{Workspace: workspace}, Prompt: "Implement issue #1.", CheckBaseline: func(context.Context) error { return nil }})
				return err
			}
			if err := maintenance(); err != nil {
				t.Fatalf("unchanged configuration refused maintenance: %v", err)
			}
			if err := turn(); err != nil {
				t.Fatalf("unchanged configuration refused implementation: %v", err)
			}

			path := filepath.Join(root, ".dirigent", file)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			change := "\n# changed\n"
			if file == "config.local.toml" {
				// Comments are not configuration; change an execution setting.
				change = "\n[implementation]\ntimeout_seconds = 600\n"
			}
			if err := os.WriteFile(path, append(data, change...), 0600); err != nil {
				t.Fatal(err)
			}
			if err := maintenance(); err == nil || !strings.Contains(err.Error(), "restart required") {
				t.Fatalf("maintenance proceeded after %s changed: %v", file, err)
			}
			if err := turn(); err == nil || !strings.Contains(err.Error(), "restart required") {
				t.Fatalf("implementation proceeded after %s changed: %v", file, err)
			}
			if log, _ := os.ReadFile(turns); strings.Count(string(log), "turn") != 1 {
				t.Fatalf("agent invoked after %s changed: %q", file, log)
			}
		})
	}
}
