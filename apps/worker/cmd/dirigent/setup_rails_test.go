package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// Run by Rails' browser system test against its real HTTP server: the machine
// signs in once with dirigent login (confirmed in the browser), then setup
// connects the repository with no browser and no code, and the engine opens
// its session. The only provider replaced here is GitHub; login, browser
// auth, worker auth, repository connection and policy writes
// all use production paths.
func TestLoginAndSetupRailsSeam(t *testing.T) {
	origin := os.Getenv("DIRIGENT_SETUP_TEST_ORIGIN")
	if origin == "" {
		t.Skip("Rails browser seam only")
	}
	// Git must act on root, never on a repository named by the caller's
	// environment, for these commands and the journey's.
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	root := t.TempDir()
	testenv.ConfigDir(t, t.TempDir())
	t.Setenv(githubapi.TokenEnvironmentVariable, "test-github")
	t.Chdir(root)
	useMachineLogins(t, &memoryMachineLogins{})
	for _, args := range [][]string{{"init", root}, {"-C", root, "remote", "add", "origin", "https://github.com/acme/first.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	journey := os.Getenv("DIRIGENT_JOURNEY_TEST") == "1"
	setupArgs := []string{"--api-origin", origin}
	if journey {
		setupJourneyProvider(t)
		j := &journeyFixture{t: t, root: root}
		j.git(root, "checkout", "-b", "main")
		os.WriteFile(filepath.Join(root, "README"), []byte("healthy baseline\n"), 0600)
		j.git(root, "add", "README")
		j.git(root, "commit", "-m", "Fresh repository")
		setupArgs = append(setupArgs, "--verify", "grep -q healthy README; test ! -f feature.txt || grep -q implemented feature.txt")
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-github" {
			t.Error("GitHub credential missing")
		}
		if strings.Contains(r.URL.Path, "branches") {
			fmt.Fprint(w, "[]")
			return
		}
		fmt.Fprint(w, `{"full_name":"acme/first","permissions":{"pull":true}}`)
	}))
	defer github.Close()
	previousOrigin, previousBrowser := setupGitHubOrigin, openBrowser
	setupGitHubOrigin = github.URL
	browserVisits := 0
	openBrowser = func(context.Context, string) error { browserVisits++; return errors.New("headless test") }
	defer func() { setupGitHubOrigin = previousOrigin; openBrowser = previousBrowser }()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// The Rails test reads the login code from this output and confirms it.
	if err := loginCommand(ctx, []string{"--api-origin", origin}, os.Stdout); err != nil {
		t.Fatal(err)
	}
	visitsAtLogin := browserVisits
	if err := repositoryCommand(ctx, "setup", setupArgs, strings.NewReader(""), os.Stdout); err != nil {
		t.Fatal(err)
	}
	if err := repositoryCommand(ctx, "status", nil, strings.NewReader(""), os.Stdout); err != nil {
		t.Fatal(err)
	}
	if err := repositoryCommand(ctx, "setup", nil, strings.NewReader(""), os.Stdout); err != nil {
		t.Fatal(err)
	}
	if browserVisits != visitsAtLogin {
		t.Fatalf("setup opened the browser %d times", browserVisits-visitsAtLogin)
	}
	if journey {
		runSetupMaintainedJourney(t, root)
	}
}
