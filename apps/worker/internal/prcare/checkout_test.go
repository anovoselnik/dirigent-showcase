package prcare_test

import (
	"os/exec"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// initCheckout makes path the developer's checkout that execution workspaces
// are worktrees of.
func initCheckout(t *testing.T, path string) {
	t.Helper()
	cmd := exec.Command("git", "init", "--quiet", path)
	cmd.Env = testenv.GitEnv()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, output)
	}
}
