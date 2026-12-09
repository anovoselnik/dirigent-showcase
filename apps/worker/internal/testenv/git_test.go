package testenv_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// A repository location inherited from the test process never redirects a
// fixture Git command away from its -C directory.
func TestGitEnvIgnoresInheritedRepositoryLocation(t *testing.T) {
	elsewhere := testenv.Checkout(t)
	t.Setenv("GIT_DIR", filepath.Join(elsewhere, ".git"))
	t.Setenv("GIT_WORK_TREE", elsewhere)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(elsewhere, ".git", "index"))
	fixture := testenv.Checkout(t)
	cmd := exec.Command("git", "-C", fixture, "rev-parse", "--absolute-git-dir")
	cmd.Env = testenv.GitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse: %v %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != filepath.Join(fixture, ".git") {
		t.Fatalf("fixture Git used %s, want %s", got, filepath.Join(fixture, ".git"))
	}
}
