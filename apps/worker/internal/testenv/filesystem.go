// Package testenv supplies private, native filesystem fixtures for integration tests.
package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TempDir keeps Unix socket fixtures below native path limits and resolves the
// /var and /tmp aliases used by macOS before applying workspace safety checks.
func TempDir(t testing.TB) string {
	t.Helper()
	parent := ""
	if runtime.GOOS == "darwin" {
		parent = "/private/tmp"
	}
	path, err := os.MkdirTemp(parent, "dg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(path) })
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// ConfigDir uses the platform's actual UserConfigDir convention. XDG variables
// do not override ~/Library/Application Support on macOS.
func ConfigDir(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Setenv("XDG_CONFIG_HOME", path)
		return
	}
	home := TempDir(t)
	library := filepath.Join(home, "Library")
	if err := os.Mkdir(library, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(library, "Application Support")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
}

// Checkout returns an empty Git repository standing in for the developer's
// checkout. Execution workspaces are its worktrees; Dirigent fetches what
// they need into it.
func Checkout(t testing.TB) string {
	t.Helper()
	path := TempDir(t)
	cmd := exec.Command("git", "init", "--quiet", path)
	cmd.Env = GitEnv()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, output)
	}
	return path
}
