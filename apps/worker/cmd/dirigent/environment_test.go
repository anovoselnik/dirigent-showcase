package main

import (
	"context"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/agenthost"
)

// developerShell gives the test its own home and login shell, whose PATH
// starts with bin, so provider resolution finds the fixtures there and never
// the developer's installed providers or sign-in.
func developerShell(t *testing.T, bin string) string {
	t.Helper()
	home := testenv.TempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	// Login shells may put version-manager directories under the data home
	// on PATH; this one holds no providers.
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local/share"))
	t.Setenv("MISE_DATA_DIR", filepath.Join(home, ".local/share/mise"))
	t.Setenv("PATH", withoutProviders(os.Getenv("PATH")))
	// The profile sets PATH outright, so directories that system startup files
	// add cannot bring an installed provider back.
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("export PATH='"+bin+string(os.PathListSeparator)+os.Getenv("PATH")+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return home
}

// withoutProviders drops PATH entries holding an installed provider CLI, so a
// test can never reach the developer's real claude or codex.
func withoutProviders(path string) string {
	var kept []string
	for _, directory := range filepath.SplitList(path) {
		installed := false
		for _, name := range []string{"claude", "codex"} {
			if _, err := os.Stat(filepath.Join(directory, name)); err == nil {
				installed = true
			}
		}
		if !installed {
			kept = append(kept, directory)
		}
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

// fixtureProvider is a provider CLI that only reports its version.
func fixtureProvider(t *testing.T, bin, name, version string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n[ \"${1:-}\" = --version ] && echo '"+version+"'\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestSetupDoctorProbeBeforeReadinessAndRecordNoInstallation(t *testing.T) {
	f := newSetupFixture(t)
	if out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37"); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	path := filepath.Join(f.root, ".dirigent/config.toml")
	shared, _ := os.ReadFile(path)
	localPath := filepath.Join(f.root, ".dirigent/config.local.toml")
	os.WriteFile(localPath, []byte("[implementation]\nproviders = [{name = 'codex'}]\n"), 0600)
	localBefore, _ := os.ReadFile(localPath)
	f.mode = "automatic"
	bin := testenv.TempDir(t)
	home := developerShell(t, bin)
	fixtureProvider(t, bin, "codex", "codex-cli 1.2.3")
	previous := probeLocalCodex
	defer func() { probeLocalCodex = previous }()
	calls := 0
	fail := true
	probeLocalCodex = func(context.Context, agenthost.Codex) error {
		calls++
		if fail {
			return errors.New("fixture provider unavailable")
		}
		return nil
	}
	out, err := f.run("setup", "")
	if err == nil || strings.Contains(out, "authentication and execution verified") {
		t.Fatalf("claimed readiness before probe: %s %v", out, err)
	}
	fail = false
	for _, command := range []string{"setup", "setup", "doctor"} {
		out, err = f.run(command, "")
		if err != nil || !strings.Contains(out, "Codex authentication and execution verified") || !strings.Contains(out, "Codex: "+filepath.Join(bin, "codex")+" (codex-cli 1.2.3)") {
			t.Fatalf("%s: %s %v", command, out, err)
		}
	}
	if calls != 4 {
		t.Fatalf("expected probe on every setup/doctor: %d", calls)
	}
	// Every slow step is announced before it runs, so a long one is not
	// mistaken for a hang.
	previousIndex := -1
	for _, line := range []string{"Checking the developer environment for Codex...", "Codex: ", "Checking Codex authentication and execution...", "Codex authentication and execution verified", "Checking the engine session...", "Checking GitHub access and labels...", "PR branch updates:"} {
		index := strings.Index(out, line)
		if index <= previousIndex {
			t.Fatalf("%q not announced in order:\n%s", line, out)
		}
		previousIndex = index
	}
	// Nothing about the installation is recorded, so an upgrade needs no rerun.
	localAfter, _ := os.ReadFile(localPath)
	after, _ := os.ReadFile(path)
	if string(shared) != string(after) || string(localBefore) != string(localAfter) {
		t.Fatalf("setup recorded the provider installation:\n%s\n%s", after, localAfter)
	}
	if strings.Contains(out, home) {
		t.Fatal("private values printed")
	}
}

func TestSetupDoctorProbeOnlyConfiguredProviders(t *testing.T) {
	f := newSetupFixture(t)
	if out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37"); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	f.mode = "automatic"
	localPath := filepath.Join(f.root, ".dirigent/config.local.toml")
	os.WriteFile(localPath, []byte("[implementation]\nproviders = [{name = 'claude', model = 'claude-opus-5-5'}]\n"), 0600)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "engine-token")
	t.Setenv("ANTHROPIC_API_KEY", "")
	// Only Claude is installed: no Codex installation or probe may be required.
	bin := testenv.TempDir(t)
	developerShell(t, bin)
	fixtureProvider(t, bin, "claude", "2.1.0 (Claude Code)")
	previousCodex, previousClaude := probeLocalCodex, probeLocalClaude
	defer func() { probeLocalCodex, probeLocalClaude = previousCodex, previousClaude }()
	probeLocalCodex = func(context.Context, agenthost.Codex) error {
		t.Error("Codex probed although only Claude is configured")
		return nil
	}
	var models []string
	probeLocalClaude = func(_ context.Context, host agenthost.Claude) error {
		models = append(models, host.Model)
		if host.OAuthToken != "engine-token" || host.Executable != "" {
			t.Errorf("unexpected Claude host: %+v", host)
		}
		return nil
	}
	for _, command := range []string{"setup", "doctor"} {
		out, err := f.run(command, "")
		if err != nil || !strings.Contains(out, "Claude Code (model claude-opus-5-5) authentication and execution verified") || !strings.Contains(out, "Claude Code: "+filepath.Join(bin, "claude")+" (2.1.0 (Claude Code))") || strings.Contains(out, "Codex") {
			t.Fatalf("%s: %s %v", command, out, err)
		}
	}
	// Automatic care inherits the implementation order, so one probe covers both.
	if len(models) != 2 || models[0] != "claude-opus-5-5" {
		t.Fatalf("Claude probes: %v", models)
	}
	os.Remove(filepath.Join(bin, "claude"))
	if out, err := f.run("doctor", ""); err == nil || !strings.Contains(out+err.Error(), "Claude Code missing") {
		t.Fatalf("missing Claude Code not reported: %s %v", out, err)
	}
}

func TestSetupDoctorProbeReviewProviders(t *testing.T) {
	f := newSetupFixture(t)
	if out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37"); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	f.mode = "automatic"
	os.WriteFile(filepath.Join(f.root, ".dirigent/config.local.toml"), []byte("[care]\nreview_providers = [{name = 'codex', model = 'review-model'}]\n"), 0600)
	bin := testenv.TempDir(t)
	developerShell(t, bin)
	fixtureProvider(t, bin, "claude", "2.1.0 (Claude Code)")
	fixtureProvider(t, bin, "codex", "codex-cli 0.50.0")
	previousCodex, previousClaude := probeLocalCodex, probeLocalClaude
	defer func() { probeLocalCodex, probeLocalClaude = previousCodex, previousClaude }()
	var codex []string
	probeLocalCodex = func(_ context.Context, host agenthost.Codex) error {
		codex = append(codex, host.Model)
		return nil
	}
	probeLocalClaude = func(context.Context, agenthost.Claude) error { return nil }
	for _, command := range []string{"setup", "doctor"} {
		out, err := f.run(command, "")
		if err != nil || !strings.Contains(out, "(model review-model) authentication and execution verified") {
			t.Fatalf("%s: %s %v", command, out, err)
		}
		if command == "doctor" && !strings.Contains(out, "  care.review_providers: .dirigent/config.local.toml\n") {
			t.Fatalf("review provider source missing:\n%s", out)
		}
	}
	if len(codex) != 2 || codex[0] != "review-model" {
		t.Fatalf("review provider probes: %v", codex)
	}
	os.Remove(filepath.Join(bin, "codex"))
	if out, err := f.run("doctor", ""); err == nil || !strings.Contains(out+err.Error(), "Codex") {
		t.Fatalf("missing review provider not reported: %s %v", out, err)
	}
}

func TestDoctorReportsSettingSourcesAndProjectCommands(t *testing.T) {
	f := newSetupFixture(t)
	if out, err := f.run("setup", "", "--api-origin", f.origin, "--project-id", "37", "--setup", "bin/setup-worktree", "--verify", "git diff --check"); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	os.WriteFile(filepath.Join(f.root, ".dirigent/config.local.toml"), []byte("[implementation]\ntimeout_seconds = 1234\n"), 0600)
	f.mode = "automatic"
	bin := testenv.TempDir(t)
	home := developerShell(t, bin)
	fixtureProvider(t, bin, "claude", "2.1.0 (Claude Code)")
	previous := probeLocalClaude
	defer func() { probeLocalClaude = previous }()
	probeLocalClaude = func(context.Context, agenthost.Claude) error { return nil }
	out, err := f.run("doctor", "")
	if err != nil {
		t.Fatalf("%s %v", out, err)
	}
	for _, line := range []string{
		"  implementation.providers: default\n",
		"  implementation.timeout_seconds: .dirigent/config.local.toml\n",
		"  care.providers: project session (inherits implementation.providers)\n",
		"  care.review_providers: default (inherits care.providers)\n",
		"  care.review_skill: default\n",
		"Claude Code: " + filepath.Join(bin, "claude") + " (2.1.0 (Claude Code))\n",
		"Setup command (each fresh execution workspace): bin/setup-worktree\n",
		"Verify command (before publication): git diff --check\n",
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("missing %q in doctor output:\n%s", line, out)
		}
	}
	if strings.Contains(out, "1234") || strings.Contains(out, home) || strings.Contains(out, "toolchain") || strings.Contains(out, "environment:") || strings.Contains(out, "executable:") {
		t.Fatalf("doctor printed setting values or removed settings: %s", out)
	}
}
