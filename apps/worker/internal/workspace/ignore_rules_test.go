package workspace_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// Setup and the workspace manager each protect the control root; alternating
// them must settle after the first run instead of growing the ignore file.
func TestSetupAndWorkspaceIgnoreRulesSettleAfterFirstRun(t *testing.T) {
	for name, initial := range map[string]string{
		"empty":      "",
		"user rules": "custom-cache/\n!workspaces/\n",
		"complete":   "# Dirigent local data; policy, skills and prompts may be committed.\n/credentials/\n/state/\n/workspaces/\n/logs/\n/locks/\n/runtime/\n/config.local.toml\n*.key\n*.pem\n.env*\n",
	} {
		for _, managerFirst := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				checkout := testenv.Checkout(t)
				root := filepath.Join(checkout, ".dirigent")
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, ".gitignore")
				write(t, path, initial)
				protect := func() {
					t.Helper()
					steps := []func() error{
						func() error { return controlroot.PrepareLocalIgnore(checkout) },
						func() error { _, err := workspace.New(workspace.Options{Root: root}); return err },
					}
					if managerFirst {
						steps[0], steps[1] = steps[1], steps[0]
					}
					for _, step := range steps {
						if err := step(); err != nil {
							t.Fatal(err)
						}
					}
				}
				protect()
				first, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for range 3 {
					protect()
					again, _ := os.ReadFile(path)
					if string(again) != string(first) {
						t.Fatalf("ignore file grew on rerun:\n%s\n---\n%s", first, again)
					}
				}
				if name == "complete" && string(first) != initial {
					t.Fatalf("complete rules were rewritten:\n%s", first)
				}
			})
		}
	}
}
