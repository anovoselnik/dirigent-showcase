package agenthost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
)

// Installation is a provider CLI as the developer's environment resolves it
// when a turn starts. Nothing about it is recorded between turns, so an
// upgrade, a reinstall or a version-manager switch takes effect on the next
// turn.
type Installation struct {
	Provider, Path, Version string
}

func (i Installation) String() string {
	return i.Provider + " " + i.Path + " (" + i.Version + ")"
}

// versionTimeout bounds the version query, which runs before every turn.
const versionTimeout = 10 * time.Second

// ResolveInstallation finds command (the provider's name when empty) on the
// PATH of environment, as the developer's shell in dir would, and asks it for
// its version there. A version-manager shim is run like any other executable,
// so it selects the version configured for dir.
func ResolveInstallation(ctx context.Context, provider, command string, environment []string, dir string) (Installation, error) {
	if command == "" {
		command = provider
	}
	path, err := lookPath(command, environment)
	if err != nil {
		return Installation{}, &ProviderFailure{Provider: provider, Code: "prerequisite_unavailable"}
	}
	return Installation{Provider: provider, Path: path, Version: providerVersion(ctx, path, environment, dir)}, nil
}

// lookPath resolves command against the PATH in environment rather than the
// engine's own, which may come from a minimal login service.
func lookPath(command string, environment []string) (string, error) {
	if strings.Contains(command, "/") {
		if !filepath.IsAbs(command) {
			return "", exec.ErrNotFound
		}
		return command, executableFile(command)
	}
	for _, directory := range filepath.SplitList(environmentValue(environment, "PATH")) {
		// An empty or relative entry would resolve against the workspace.
		if !filepath.IsAbs(directory) {
			continue
		}
		candidate := filepath.Join(directory, command)
		if executableFile(candidate) == nil {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func executableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode().Perm()&0111 == 0 {
		return exec.ErrNotFound
	}
	return nil
}

// environmentValue is the last value of name, which is the one a process sees.
func environmentValue(environment []string, name string) string {
	value := ""
	for _, entry := range environment {
		if key, rest, ok := strings.Cut(entry, "="); ok && key == name {
			value = rest
		}
	}
	return value
}

// providerVersion reports the first line of `path --version`, or "version
// unknown". A provider that cannot report its version may still run a turn.
func providerVersion(ctx context.Context, path string, environment []string, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	output := &boundedOutput{limit: 4096}
	cmd := exec.Command(path, "--version")
	cmd.Dir = dir
	cmd.Env = environment
	cmd.Stdout = output
	cmd.Stderr = io.Discard
	if taskprocess.Run(ctx, cmd) != nil {
		return "version unknown"
	}
	for _, line := range strings.Split(output.String(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if len(line) > 200 {
				line = line[:200]
			}
			return line
		}
	}
	return "version unknown"
}

type boundedOutput struct {
	bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		_, _ = b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// ProbeCodex validates login and execution with one turn in a disposable empty
// workspace.
func ProbeCodex(ctx context.Context, host Codex) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	host.Timeout = 30 * time.Second
	return probeProvider(ctx, "Codex", "run codex login", host)
}

// ProbeClaude applies the same disposable readiness turn to Claude.
// Claude starts more slowly than Codex, so its bound is 60 seconds.
func ProbeClaude(ctx context.Context, host Claude) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	host.Timeout = 60 * time.Second
	return probeProvider(ctx, "Claude", "run claude login, or provide CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY to the worker", host)
}

func probeProvider(ctx context.Context, name, login string, host Host) error {
	workspace, err := os.MkdirTemp("", "dirigent-provider-probe-")
	if err != nil {
		return errors.New("cannot create disposable provider probe")
	}
	defer os.RemoveAll(workspace)
	result, err := host.Run(ctx, Request{Task: devenv.Task{Workspace: workspace}, SkipGitRepositoryCheck: true, Output: io.Discard, Prompt: readinessPrompt})
	var failure *ProviderFailure
	if errors.As(err, &failure) {
		switch failure.Code {
		case "usage_limited":
			return fmt.Errorf("%s; wait for the reset or configure another provider, then rerun setup; provider output withheld", UsageLimitSummary(name, failure.ResetAt))
		case "unauthenticated":
			return fmt.Errorf("%s; %s, then rerun setup; provider output withheld", AuthenticationSummary(name), login)
		case "request_invalid":
			return fmt.Errorf("%s rejected the probe request as invalid (%s); correct the configured model or update Dirigent, then rerun setup", name, failure.Message)
		case "prerequisite_unavailable":
			return fmt.Errorf("%s executable missing; install %s so your login shell finds it on PATH, then rerun setup", name, strings.ToLower(name))
		}
	}
	if err != nil || result.ProposePublication || len(result.Blockers) > 0 {
		return fmt.Errorf("%s authentication/execution probe failed or timed out; %s, check provider connectivity and the configured model, and rerun setup; provider output withheld", name, login)
	}
	return nil
}
