package workspace_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// developerHome gives the developer a home of their own: a login profile that
// puts ~/bin on PATH, as a terminal would, and a global Git configuration.
// The engine's own environment is the login service's: a bare PATH and no
// SSH agent. XDG_DATA_HOME keeps version-manager wrappers that a system
// profile adds from it out of the login shell.
func developerHome(t *testing.T, profile, gitconfig string) string {
	t.Helper()
	home := testenv.TempDir(t)
	if err := os.Mkdir(filepath.Join(home, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".bash_profile"), "export PATH=\"$HOME/bin:$PATH\"\n"+profile)
	write(t, filepath.Join(home, ".gitconfig"), gitconfig)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local/share"))
	return home
}

func executable(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

// bareRepository serves origin's history as <dir>/private.git.
func bareRepository(t *testing.T, origin string) string {
	t.Helper()
	dir := testenv.TempDir(t)
	git(t, dir, "clone", "--quiet", "--bare", origin, "private.git")
	return dir
}

// privateServer serves repositories in dir over Git's smart HTTP protocol to
// one user only.
func privateServer(t *testing.T, dir string) *httptest.Server {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: path, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, Stderr: io.Discard}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "developer" || password != "s3cret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func prepare(t *testing.T, origin, head string) (*workspace.Lease, error) {
	t.Helper()
	return prepareIn(t, testenv.Checkout(t), origin, head)
}

func prepareIn(t *testing.T, checkout, origin, head string) (*workspace.Lease, error) {
	t.Helper()
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(checkout, ".dirigent"), MinimumFreeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := manager.Prepare(context.Background(), workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 9}, Origin: origin, Branch: "dirigent/issue-9", Head: head})
	if err == nil {
		t.Cleanup(func() { lease.Close() })
	}
	return lease, err
}

// helper answers with the developer's password from a credential helper the
// engine finds only on the login shell's PATH.
const helper = "#!/bin/sh\ntest \"$1\" = get || exit 0\necho username=developer\necho password=%s\n"

func TestFetchUsesTheDevelopersCredentialHelperAndRewrites(t *testing.T) {
	origin, head := repository(t)
	server := privateServer(t, bareRepository(t, origin))
	// Global hooks are part of the developer's configuration, but none run
	// for Dirigent's own Git commands.
	home := developerHome(t, "", "[url \""+server.URL+"/\"]\n\tinsteadOf = https://git.example.test/\n[credential]\n\thelper = example\n[core]\n\thooksPath = ~/hooks\n")
	executable(t, filepath.Join(home, "bin/git-credential-example"), strings.Replace(helper, "%s", "s3cret", 1))
	os.Mkdir(filepath.Join(home, "hooks"), 0700)
	executable(t, filepath.Join(home, "hooks/reference-transaction"), "#!/bin/sh\ntouch \"$HOME/hook-ran\"\n")

	lease, err := prepare(t, "https://git.example.test/private.git", head)
	if err != nil {
		t.Fatalf("fetch with the developer's credential helper: %v", err)
	}
	if got := git(t, lease.Path(), "rev-parse", "HEAD"); got != head {
		t.Fatalf("head = %s", got)
	}
	if _, err := os.Stat(filepath.Join(home, "hook-ran")); !os.IsNotExist(err) {
		t.Fatalf("a hook ran for Dirigent's fetch: %v", err)
	}
}

func TestFetchUsesTheDevelopersSSHConfigurationAndAgent(t *testing.T) {
	for _, scenario := range []struct {
		name string
		// profile is the login shell's startup; engine is the agent the
		// engine itself inherited.
		profile          string
		engine, relative bool
	}{
		{name: "login service, agent named by the login shell", profile: "export SSH_AUTH_SOCK=\"$HOME/agent.sock\"\n"},
		{name: "shell, agent inherited by the engine", engine: true},
		{name: "shell, login shell started its own agent that the probe stopped", profile: "export SSH_AUTH_SOCK=\"$HOME/stopped-agent.sock\"\n", engine: true},
		{name: "ssh command relative to the checkout", engine: true, relative: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			origin, head := repository(t)
			repositories := bareRepository(t, origin)
			ssh := "~/bin/developer-ssh"
			if scenario.relative {
				ssh = "./bin/developer-ssh"
			}
			home := developerHome(t, scenario.profile, "[core]\n\tsshCommand = "+ssh+"\n[ssh]\n\tvariant = simple\n")
			agent, err := net.Listen("unix", filepath.Join(home, "agent.sock"))
			if err != nil {
				t.Fatal(err)
			}
			defer agent.Close()
			if scenario.engine {
				t.Setenv("SSH_AUTH_SOCK", filepath.Join(home, "agent.sock"))
			}
			// The developer's ssh serves the repository locally and records
			// the agent and prompt settings it was given.
			script := "#!/bin/sh\necho \"$SSH_AUTH_SOCK $SSH_ASKPASS_REQUIRE $GIT_TERMINAL_PROMPT\" > \"$HOME/ssh-ran\"\ncd '" + repositories + "' || exit 1\neval \"exec git ${2#git-}\"\n"
			checkout := testenv.Checkout(t)
			if scenario.relative {
				os.Mkdir(filepath.Join(checkout, "bin"), 0700)
				executable(t, filepath.Join(checkout, "bin/developer-ssh"), script)
			} else {
				executable(t, filepath.Join(home, "bin/developer-ssh"), script)
			}

			if _, err := prepareIn(t, checkout, "git@git.example.test:private.git", head); err != nil {
				t.Fatalf("fetch with the developer's SSH configuration: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(home, "ssh-ran"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(data)); got != filepath.Join(home, "agent.sock")+" force 0" {
				t.Fatalf("ssh ran with %q", got)
			}
		})
	}
}

func TestFailedFetchReportsItsCause(t *testing.T) {
	origin, head := repository(t)
	server := privateServer(t, bareRepository(t, origin))
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unreachable := "http://" + closed.Addr().String() + "/"
	closed.Close()
	for _, scenario := range []struct {
		name, origin, password string
		cause                  workspace.FetchCause
	}{
		{name: "rejected credential", origin: "https://git.example.test/private.git", password: "wrong", cause: workspace.FetchAuthentication},
		{name: "no credential and no prompt", origin: "https://git.example.test/private.git", cause: workspace.FetchAuthentication},
		{name: "missing repository", origin: "https://git.example.test/missing.git", password: "s3cret", cause: workspace.FetchNotFound},
		{name: "missing local repository", origin: filepath.Join(t.TempDir(), "missing"), cause: workspace.FetchNotFound},
		{name: "unreachable host", origin: "https://unreachable.example.test/private.git", cause: workspace.FetchNetwork},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			gitconfig := "[url \"" + server.URL + "/\"]\n\tinsteadOf = https://git.example.test/\n[url \"" + unreachable + "\"]\n\tinsteadOf = https://unreachable.example.test/\n"
			if scenario.password != "" {
				gitconfig += "[credential]\n\thelper = example\n"
			}
			home := developerHome(t, "", gitconfig)
			executable(t, filepath.Join(home, "bin/git-credential-example"), strings.Replace(helper, "%s", scenario.password, 1))
			_, err := prepare(t, scenario.origin, head)
			var failed *workspace.FetchFailed
			if !errors.As(err, &failed) || failed.Cause != scenario.cause {
				t.Fatalf("fetch failure = %v, want cause %s", err, scenario.cause)
			}
			if !strings.Contains(err.Error(), scenario.origin) || failed.Detail == "" || strings.Contains(failed.Detail, "askpass") {
				t.Fatalf("failure does not name the origin and Git's reason: %v", err)
			}
		})
	}
}

// hangingGit is a developer git that never returns, with a child of its own
// in its process group, as a credential helper or ssh waiting for an
// approval would be. It writes the child's pid to ~/child.pid once started.
func hangingGit(t *testing.T) string {
	t.Helper()
	home := developerHome(t, "", "")
	executable(t, filepath.Join(home, "bin/git"), "#!/bin/sh\nsleep 300 &\necho $! > \"$HOME/child.pid.tmp\"\nmv \"$HOME/child.pid.tmp\" \"$HOME/child.pid\"\nwait\n")
	return home
}

func prepareWithin(t *testing.T, ctx context.Context, limit time.Duration, head string) error {
	t.Helper()
	checkout := testenv.Checkout(t)
	manager, err := workspace.New(workspace.Options{Root: filepath.Join(checkout, ".dirigent"), MinimumFreeBytes: 1, FetchTimeout: limit})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := manager.Prepare(ctx, workspace.Request{Resource: workspace.Resource{Kind: "issue", Number: 9}, Origin: "https://git.example.test/private.git", Branch: "dirigent/issue-9", Head: head})
	if err == nil {
		lease.Close()
	}
	return err
}

// stoppedChild waits briefly for the hanging git's child to be gone.
func stoppedChild(t *testing.T, home string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "child.pid"))
	if err != nil {
		t.Fatalf("the hanging git did not start its child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the fetch's child %d outlived it", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFetchThatOutlivesItsLimitIsStoppedAndReportedAsTimedOut(t *testing.T) {
	_, head := repository(t)
	home := hangingGit(t)
	started := time.Now()
	err := prepareWithin(t, context.Background(), 500*time.Millisecond, head)
	var failed *workspace.FetchFailed
	if !errors.As(err, &failed) || failed.Cause != workspace.FetchTimedOut || failed.Limit != 500*time.Millisecond {
		t.Fatalf("fetch failure = %v, want cause %s", err, workspace.FetchTimedOut)
	}
	if !strings.Contains(err.Error(), "within its 500ms limit") || !strings.Contains(err.Error(), "credential helper or SSH agent may be waiting for an approval") {
		t.Fatalf("failure does not name the limit and the likely wait: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("the fetch was stopped only after %s", elapsed)
	}
	stoppedChild(t, home)
}

func TestFetchCancelledByItsTaskIsReportedAsStopped(t *testing.T) {
	_, head := repository(t)
	home := hangingGit(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(home, "child.pid")); err == nil {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	err := prepareWithin(t, ctx, time.Minute, head)
	var failed *workspace.FetchFailed
	if err == nil || errors.As(err, &failed) || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("cancelled fetch = %v, want it reported as stopped", err)
	}
	stoppedChild(t, home)
}
