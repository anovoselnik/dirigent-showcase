package devenv_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// developerMachine installs a home whose interactive shell activates a
// per-directory runtime version, as mise, asdf or nvm do, and returns a
// workspace that selects version 2.0.
func developerMachine(t *testing.T) (home, workspace string) {
	t.Helper()
	root := testenv.TempDir(t)
	home = filepath.Join(root, "home")
	for _, version := range []string{"1.0", "2.0"} {
		bin := filepath.Join(home, "tools", version, "bin")
		if err := os.MkdirAll(bin, 0700); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(bin, "runtime"), []byte("#!/bin/sh\necho runtime "+version+"\n"), 0700)
	}
	rc := `[[ $- != *i* ]] && return
export DEVELOPER_SECRET_STORE=from-rc
if [ -f .tool-version ]; then
  export PATH="$HOME/tools/$(cat .tool-version)/bin:$PATH"
fi
`
	os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0600)
	os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("[ -f ~/.bashrc ] && . ~/.bashrc\n"), 0600)
	workspace = filepath.Join(root, "workspace")
	os.Mkdir(workspace, 0700)
	os.WriteFile(filepath.Join(workspace, ".tool-version"), []byte("2.0\n"), 0600)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	return home, workspace
}

// terminal runs script the way a terminal opened in dir would.
func terminal(t *testing.T, dir, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/bash", "-l", "-i", "-c", script)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "SHELL=/bin/bash"}
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("terminal: %v", err)
	}
	return string(output)
}

func TestCommandMatchesATerminalInItsDirectory(t *testing.T) {
	home, workspace := developerMachine(t)
	script := `runtime; echo "$DEVELOPER_SECRET_STORE"; echo "${ENGINE_SHELL_ONLY:-}"`
	want := terminal(t, workspace, script)
	if want != "runtime 2.0\nfrom-rc\n\n" {
		t.Fatalf("terminal fixture: %q", want)
	}
	for name, path := range map[string]string{
		// The login service starts the engine with a minimal environment.
		"login service": "/usr/bin:/bin",
		// A shell started the engine elsewhere, where another version was active.
		"shell": filepath.Join(home, "tools/1.0/bin") + ":/usr/bin:/bin",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", path)
			t.Setenv("DEVELOPER_SECRET_STORE", "")
			// Exported in the shell that started the engine, not in a new terminal.
			t.Setenv("ENGINE_SHELL_ONLY", "another project's setting")
			var output bytes.Buffer
			if err := devenv.Run(context.Background(), devenv.Task{Workspace: workspace}, script, &output); err != nil {
				t.Fatalf("%v %s", err, output.String())
			}
			if !strings.HasSuffix(output.String(), want) {
				t.Fatalf("command saw %q; a terminal sees %q", output.String(), want)
			}
		})
	}
}

func TestCommandSeesTaskVariablesButNotDirigentCredentials(t *testing.T) {
	home, workspace := developerMachine(t)
	rc, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
	os.WriteFile(filepath.Join(home, ".bashrc"), append(rc, "export GH_TOKEN=developer-token\n"...), 0600)
	t.Setenv("DIRIGENT_GITHUB_TOKEN", "controller-token")
	task := devenv.Task{Workspace: workspace, Source: "/checkout", TaskID: "task-9"}
	var output bytes.Buffer
	script := `printf '%s|%s|%s|%s|%s|%s\n' "$PWD" "$DIRIGENT_WORKSPACE" "$DIRIGENT_SOURCE_CHECKOUT" "$DIRIGENT_TASK_ID" "${DIRIGENT_GITHUB_TOKEN:-}" "$GH_TOKEN"`
	if err := devenv.Run(context.Background(), task, script, &output); err != nil {
		t.Fatalf("%v %s", err, output.String())
	}
	want := workspace + "|" + workspace + "|/checkout|task-9||developer-token\n"
	if !strings.HasSuffix(output.String(), want) {
		t.Fatalf("got %q, want %q", output.String(), want)
	}
}

func TestFailedCommandReportsItsExit(t *testing.T) {
	_, workspace := developerMachine(t)
	var exit *exec.ExitError
	if err := devenv.Run(context.Background(), devenv.Task{Workspace: workspace}, "exit 3", nil); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("exit not reported: %v", err)
	}
	t.Setenv("SHELL", filepath.Join(workspace, "missing-shell"))
	if err := devenv.Run(context.Background(), devenv.Task{Workspace: workspace}, "true", nil); err == nil || errors.As(err, &exit) || !strings.Contains(err.Error(), "developer's environment") {
		t.Fatalf("unusable shell not reported as an environment failure: %v", err)
	}
}

func TestStoppingACommandStopsServicesItStarted(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid unavailable")
	}
	_, workspace := developerMachine(t)
	registry := filepath.Join(testenv.TempDir(t), "processes")
	ctx := taskprocess.WithRegistry(context.Background(), registry)
	// A service started in its own session, like a database a verify command
	// launches, outlives the command unless Dirigent stops it.
	pidFile := filepath.Join(workspace, "service.pid")
	script := `setsid sleep 300 </dev/null >/dev/null 2>&1 & echo $! > service.pid; exit 0`
	if err := devenv.Run(ctx, devenv.Task{Workspace: workspace}, script, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("service started by the command is still running")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSecretsCoverCredentialVariables(t *testing.T) {
	environment := []string{"AWS_SECRET_ACCESS_KEY=aws-secret-value", "GH_TOKEN=gh-token-value", "DATABASE_PASSWORD=database-password", "OPENAI_API_KEY=openai-key-value", "EDITOR=nvim-editor", "PATH=/usr/bin:/bin", "SHORT_TOKEN=1"}
	secrets := strings.Join(devenv.Secrets(environment), "\n")
	for _, value := range []string{"aws-secret-value", "gh-token-value", "database-password", "openai-key-value"} {
		if !strings.Contains(secrets, value) {
			t.Fatalf("credential %s not redacted: %q", value, secrets)
		}
	}
	for _, value := range []string{"nvim-editor", "/usr/bin", "\n1\n"} {
		if strings.Contains("\n"+secrets+"\n", value) {
			t.Fatalf("non-credential %q redacted", value)
		}
	}
}

func TestCancellingTheProbeStopsWhatStartupFilesLaunched(t *testing.T) {
	home, workspace := developerMachine(t)
	// Startup files that launch a background helper and then hang, as a slow
	// version manager hook might.
	rc := `[[ $- != *i* ]] && return
sleep 300 </dev/null >/dev/null 2>&1 &
echo $! > "$HOME/helper.pid"
echo $$ > "$HOME/shell.pid"
sleep 300
`
	os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0600)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := devenv.Environment(ctx, workspace, devenv.Task{})
		done <- err
	}()
	var pids []int
	deadline := time.Now().Add(10 * time.Second)
	for len(pids) < 2 {
		pids = pids[:0]
		for _, name := range []string{"helper.pid", "shell.pid"} {
			data, err := os.ReadFile(filepath.Join(home, name))
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && convErr == nil {
				pids = append(pids, pid)
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("startup files never ran")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled probe: %v", err)
	}
	// Orphans are reaped by init, which may take a moment.
	deadline = time.Now().Add(5 * time.Second)
	for _, pid := range pids {
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("process %d started by the probe is still running", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}
