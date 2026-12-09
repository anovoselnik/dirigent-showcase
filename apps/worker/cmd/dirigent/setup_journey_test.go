package main

import (
	"context"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// setupJourneyProvider is a machine with only Claude Code signed in: no Codex
// login exists, and no provider is configured anywhere.
func setupJourneyProvider(t *testing.T) {
	t.Helper()
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	bin := testenv.TempDir(t)
	developerShell(t, bin)
	fixtureProvider(t, bin, "claude", "2.1.0 (Claude Code)")
	priorCodex, priorClaude := probeLocalCodex, probeLocalClaude
	probeLocalCodex = func(context.Context, agenthost.Codex) error {
		t.Error("Codex probed although no provider is configured")
		return nil
	}
	probeLocalClaude = func(_ context.Context, host agenthost.Claude) error {
		if host.Model != "claude-opus-5-5" {
			t.Errorf("default Claude model = %q", host.Model)
		}
		return nil
	}
	t.Cleanup(func() { probeLocalCodex, probeLocalClaude = priorCodex, priorClaude })
}

// executable commits a setup script, since a fresh workspace has only
// committed files.
func executable(t *testing.T, path string) {
	t.Helper()
	commitScript(t, path, "#!/bin/sh\nexit 0\n")
}

func commitScript(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0700)
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(filepath.Dir(path))
	for _, args := range [][]string{{"add", path}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "Add " + filepath.Base(path)}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
}

// Setup proposes the project's own setup script and no verify command, and
// detects nothing else about the repository.
func TestSetupProposesTheProjectSetupScriptAndNoVerifyCommand(t *testing.T) {
	for name, scripts := range map[string][]string{
		"setup-worktree": {"bin/setup-worktree", "bin/setup"},
		"setup":          {"bin/setup"},
		"neither":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newSetupFixture(t)
			f.mode = "automatic"
			setupJourneyProvider(t)
			for _, script := range scripts {
				executable(t, filepath.Join(f.root, script))
			}
			// An uncommitted script would be missing from a fresh workspace.
			if name == "neither" {
				os.MkdirAll(filepath.Join(f.root, "bin"), 0700)
				os.WriteFile(filepath.Join(f.root, "bin/setup-worktree"), []byte("#!/bin/sh\n"), 0700)
			}
			// Layouts Dirigent once detected now change nothing.
			os.WriteFile(filepath.Join(f.root, "go.mod"), []byte("module example.test/fresh"), 0600)
			os.WriteFile(filepath.Join(f.root, "Gemfile"), []byte("source 'https://rubygems.org'"), 0600)
			out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37")
			if err != nil || !strings.Contains(out, "Setup ready for automatic") {
				t.Fatal(out, err)
			}
			p, err := controlroot.Load(f.root)
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if len(scripts) > 0 {
				want = scripts[0]
			}
			if p.Setup != want || p.Verify != "" {
				t.Fatalf("proposed setup %q verify %q, want setup %q and no verify", p.Setup, p.Verify, want)
			}
			if !strings.Contains(out, "Verify command (before publication): none; CI checks gate published changes") {
				t.Fatalf("missing verify command not explained: %s", out)
			}
			if strings.Contains(out, setupServicesRule) != (want != "") {
				t.Fatalf("services rule shown %v with setup %q: %s", strings.Contains(out, setupServicesRule), want, out)
			}
			effective, err := effectiveDevelopmentPolicy(p, "automatic")
			if err != nil || !effective.Implementation.Automatic || effective.Care.Mode != "maintenance" {
				t.Fatalf("automatic development blocked without a verify command: %+v %v", effective, err)
			}
			if _, err := os.Stat(filepath.Join(f.root, ".dirigent/config.local.toml")); !os.IsNotExist(err) {
				t.Fatal("setup recorded machine environment settings")
			}
		})
	}
}

// railsSetup ends like the bin/setup Rails generates: it starts the
// development server unless told not to.
const railsSetup = `#!/usr/bin/env ruby
FileUtils.chdir APP_ROOT do
  system! "bin/rails db:prepare"

  unless ARGV.include?("--skip-server")
    puts "\n== Starting development server =="
    exec "bin/dev"
  end
end
`

// A Rails bin/setup would hold every task in setup by starting the server.
func TestSetupProposesRailsSetupWithoutTheServer(t *testing.T) {
	for _, script := range []string{"bin/setup", "bin/setup-worktree"} {
		t.Run(script, func(t *testing.T) {
			f := newSetupFixture(t)
			commitScript(t, filepath.Join(f.root, "bin/setup"), railsSetup)
			want := "bin/setup --skip-server"
			// A worktree script that runs bin/setup passes its own flags.
			if script == "bin/setup-worktree" {
				commitScript(t, filepath.Join(f.root, script), "#!/bin/sh\nexec bin/setup --skip-server\n")
				want = script
			}
			out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37")
			if err != nil {
				t.Fatal(out, err)
			}
			p, err := controlroot.Load(f.root)
			if err != nil || p.Setup != want {
				t.Fatalf("proposed setup %q, want %q: %v", p.Setup, want, err)
			}
		})
	}
}

func TestSetupAcceptsProjectCommandsAsFlagsOrAnswers(t *testing.T) {
	t.Run("flags", func(t *testing.T) {
		f := newSetupFixture(t)
		executable(t, filepath.Join(f.root, "bin/setup-worktree"))
		out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37", "--setup", "", "--verify", "doppler run -- bundle exec rspec")
		if err != nil {
			t.Fatal(out, err)
		}
		p, err := controlroot.Load(f.root)
		if err != nil || p.Setup != "" || p.Verify != "doppler run -- bundle exec rspec" {
			t.Fatalf("flags not saved: %+v %v", p, err)
		}
		if out, err := f.run("setup", "", "--verify", "doppler run -- bundle exec rspec"); err != nil {
			t.Fatal("matching rerun refused", out, err)
		}
		if out, err := f.run("setup", "", "--verify", "make test"); err == nil || !strings.Contains(err.Error(), "edit .dirigent/config.toml") {
			t.Fatalf("rerun replaced the committed verify command: %s %v", out, err)
		}
		if out, err := f.run("doctor", "", "--verify", "make test"); err == nil {
			t.Fatalf("doctor accepted a setup option: %s", out)
		}
	})
	t.Run("answers", func(t *testing.T) {
		f := newSetupFixture(t)
		executable(t, filepath.Join(f.root, "bin/setup"))
		previous := interactiveInput
		interactiveInput = func(io.Reader) bool { return true }
		t.Cleanup(func() { interactiveInput = previous })
		out, err := f.run("setup", "\nbin/rails test\n", "--api-origin", f.origin, "--project-id", "37")
		if err != nil || !strings.Contains(out, "Enter accepts [bin/setup]") || !strings.Contains(out, "Enter accepts [none]") {
			t.Fatal(out, err)
		}
		p, err := controlroot.Load(f.root)
		if err != nil || p.Setup != "bin/setup" || p.Verify != "bin/rails test" {
			t.Fatalf("answers not saved: %+v %v", p, err)
		}
	})
}

func TestGuidedSetupKeepsConnectionButNeverClaimsBlockedExecutionReady(t *testing.T) {
	for _, failure := range []string{"authority", "probe"} {
		t.Run(failure, func(t *testing.T) {
			f := newSetupFixture(t)
			f.mode = "automatic"
			setupJourneyProvider(t)
			if failure == "probe" {
				probeLocalClaude = func(context.Context, agenthost.Claude) error {
					return errors.New("provider unavailable")
				}
			}
			f.refuseWorker = failure == "authority"
			out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37")
			if err == nil || strings.Contains(out, "Setup ready") {
				t.Fatal(out, err)
			}
			if _, err := controlroot.Load(f.root); err != nil {
				t.Fatal("failed setup lost proven connection", err)
			}
		})
	}
}

func TestGuidedObservationDoesNotAdoptAuthorityOrRequireProvider(t *testing.T) {
	f := newSetupFixture(t)
	f.mode = "observation_only"
	out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37")
	if err != nil || !strings.Contains(out, "Publication and maintenance are disabled") || strings.Contains(out, "automatic development:") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(filepath.Join(f.root, ".dirigent/config.local.toml")); !os.IsNotExist(err) {
		t.Fatal("observation recorded execution settings")
	}
}

// The coordinator deadline must not become a deadline on interactive prompts.
func TestSetupSessionBoundsCoordinatorRequest(t *testing.T) {
	prior := http.DefaultTransport
	defer func() { http.DefaultTransport = prior }()
	parent := context.Background()
	http.DefaultTransport = setupDeadlineTransport(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) <= 29*time.Second || time.Until(deadline) > 30*time.Second {
			t.Fatalf("unbounded coordinator request: %v %v", deadline, ok)
		}
		return nil, context.DeadlineExceeded
	})
	client, err := workerapi.NewClient("http://setup.invalid", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openSetupSession(parent, client, workerapi.SessionOptions{Execution: workerapi.NewExecution("test worker"), ProjectID: 37, ClientName: "setup-test", ClientVersion: "test"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("coordinator timeout not returned: %v", err)
	}
	if _, ok := parent.Deadline(); ok || parent.Err() != nil {
		t.Fatal("setup context bounded or cancelled")
	}
}

type setupDeadlineTransport func(*http.Request) (*http.Response, error)

func (f setupDeadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
