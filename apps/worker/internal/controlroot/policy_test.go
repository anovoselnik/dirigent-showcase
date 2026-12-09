package controlroot

import (
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverAndIdempotentPolicy(t *testing.T) {
	root := testenv.TempDir(t)
	if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	sub := filepath.Join(root, "src", "nested")
	os.MkdirAll(sub, 0755)
	got, err := Discover(sub)
	if err != nil || got != root {
		t.Fatalf("root %q: %v", got, err)
	}
	p := Default("https://rails.example", 37, "acme/widget")
	changes, err := Write(root, p)
	if err != nil || len(changes) != 2 {
		t.Fatalf("changes %v: %v", changes, err)
	}
	path := filepath.Join(root, ".dirigent", "config.toml")
	original, _ := os.ReadFile(path)
	edited := append(original, []byte("\n# deliberate team policy\n")...)
	os.WriteFile(path, edited, 0644)
	changes, err = Write(root, p)
	if err != nil || len(changes) != 0 {
		t.Fatalf("rerun %v: %v", changes, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(edited) {
		t.Fatal("overwrote policy edits")
	}
	if _, err := Load(root); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"credentials/token", "state/db", "workspaces/a", "logs/a", "locks/a", "runtime/socket", "config.local.toml"} {
		if err := exec.Command("git", "-C", root, "check-ignore", ".dirigent/"+name).Run(); err != nil {
			t.Errorf("not ignored: %s", name)
		}
	}
}

func TestInvalidPolicy(t *testing.T) {
	root := testenv.TempDir(t)
	os.Mkdir(filepath.Join(root, ".dirigent"), 0755)
	for _, content := range []string{"schema_version = 99", "secret = 'never-print-this'", "schema_version = ["} {
		os.WriteFile(filepath.Join(root, ".dirigent", "config.toml"), []byte(content), 0644)
		_, err := Load(root)
		if err == nil || strings.Contains(err.Error(), "never-print-this") {
			t.Fatalf("unsafe validation: %v", err)
		}
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for _, origin := range []string{"git@github.com:Acme/Widget.git", "https://github.com/Acme/Widget.git", "ssh://git@github.com/Acme/Widget"} {
		got, err := NormalizeOrigin(origin)
		if err != nil || got != "acme/widget" {
			t.Fatalf("%q: %q %v", origin, got, err)
		}
	}
	for _, origin := range []string{"https://evil.example/acme/widget", "/local/repo", "https://github.com/acme/widget/extra"} {
		if _, err := NormalizeOrigin(origin); err == nil {
			t.Fatalf("accepted %s", origin)
		}
	}
}

func TestPolicyRejectsUnsafeLocationsAndChecksSkills(t *testing.T) {
	root := testenv.TempDir(t)
	exec.Command("git", "init", root).Run()
	exec.Command("git", "-C", root, "remote", "add", "origin", "https://github.com/acme/widget").Run()
	p := Default("https://rails.example", 37, "acme/widget")
	p.Skills = []string{"repo:review"}
	if err := p.CheckDependencies(root); err != nil {
		t.Fatalf("missing skill blocked independent engine dependencies: %v", err)
	}
	var missing *SkillFailure
	if err := p.CheckLocal(root); !errors.As(err, &missing) || missing.Kind != SkillMissing {
		t.Fatalf("missing skill: %v", err)
	}
	skillDir := filepath.Join(root, ".dirigent", "skills", "review")
	os.MkdirAll(skillDir, 0755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("Review instructions"), 0644)
	if err := p.CheckLocal(root); err != nil {
		t.Fatal(err)
	}
	p.Skills = []string{"repo:../untrusted"}
	if err := p.CheckLocal(root); err == nil {
		t.Fatal("accepted skill traversal")
	}
	p.Skills = nil
	for _, origin := range []string{"https://user:secret@rails.example", "https://rails.example?secret=value", "http://rails.example"} {
		p.APIOrigin = origin
		if err := p.Validate(); err == nil || strings.Contains(err.Error(), "value") {
			t.Fatalf("unsafe origin: %v", err)
		}
	}
	other := testenv.TempDir(t)
	os.Symlink(other, filepath.Join(root, ".dirigent", "config.toml"))
	if _, err := Load(root); err == nil {
		t.Fatal("accepted symlink policy")
	}
}

func TestTaskConcurrencyIsNotConfigurable(t *testing.T) {
	root := testenv.TempDir(t)
	os.Mkdir(filepath.Join(root, ".dirigent"), 0755)
	base := "schema_version = 3\napi_origin = 'https://rails.example'\nproject_id = 40\nrepository = 'acme/widget'\n"
	for _, worker := range []string{"[worker]\nmaxConcurrentTasks = 1\n", "[worker]\nmaxConcurrentTasks = 4\n"} {
		os.WriteFile(filepath.Join(root, ".dirigent/config.toml"), []byte(base+worker), 0644)
		if _, err := Load(root); err == nil {
			t.Fatal("accepted removed concurrency setting")
		}
	}
}

func TestProjectCommandsAreSharedPolicy(t *testing.T) {
	root := testenv.TempDir(t)
	p := Default("https://rails.example", 37, "acme/widget")
	p.Setup, p.Verify = "bin/setup-worktree", "doppler run -- bundle exec rspec"
	if _, err := Write(root, p); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(root)
	if err != nil || loaded.Setup != p.Setup || loaded.Verify != p.Verify {
		t.Fatalf("commands not loaded from config.toml: %+v %v", loaded, err)
	}
	// Both are optional.
	bare := Default("https://rails.example", 37, "acme/widget")
	other := testenv.TempDir(t)
	if _, err := Write(other, bare); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(other, ".dirigent/config.toml"))
	if strings.Contains(string(data), "setup") || strings.Contains(string(data), "verify") {
		t.Fatalf("unset commands written: %s", data)
	}
	if loaded, err := Load(other); err != nil || loaded.Setup != "" || loaded.Verify != "" {
		t.Fatalf("policy without commands rejected: %+v %v", loaded, err)
	}
	for _, invalid := range []string{"   ", "bin/setup\x00"} {
		bare.Setup = invalid
		if err := bare.Validate(); err == nil {
			t.Fatalf("invalid setup command accepted: %q", invalid)
		}
	}
	// A project command is shared, never a machine setting.
	os.WriteFile(filepath.Join(root, ".dirigent/config.local.toml"), []byte("verify = 'true'\n"), 0600)
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "belongs only in .dirigent/config.toml") {
		t.Fatalf("local verify accepted: %v", err)
	}
}

func TestOpenPullRequestLimitIsOptionalSharedPolicy(t *testing.T) {
	root := testenv.TempDir(t)
	os.Mkdir(filepath.Join(root, ".dirigent"), 0755)
	base := "schema_version = 3\napi_origin = 'https://rails.example'\nproject_id = 40\nrepository = 'acme/widget'\n"
	path := filepath.Join(root, ".dirigent/config.toml")
	os.WriteFile(path, []byte(base), 0644)
	if loaded, err := Load(root); err != nil || loaded.MaxOpenPullRequests != 0 {
		t.Fatalf("an omitted limit is not unlimited: %+v %v", loaded, err)
	}
	os.WriteFile(path, []byte(base+"max_open_pull_requests = 3\n"), 0644)
	if loaded, err := Load(root); err != nil || loaded.MaxOpenPullRequests != 3 {
		t.Fatalf("limit not loaded: %+v %v", loaded, err)
	}
	for _, invalid := range []string{"0", "-1", "101"} {
		os.WriteFile(path, []byte(base+"max_open_pull_requests = "+invalid+"\n"), 0644)
		if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "max_open_pull_requests") {
			t.Fatalf("limit %s accepted: %v", invalid, err)
		}
	}
	os.WriteFile(path, []byte(base), 0644)
	os.WriteFile(filepath.Join(root, ".dirigent/config.local.toml"), []byte("max_open_pull_requests = 1\n"), 0600)
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "belongs only in .dirigent/config.toml") {
		t.Fatalf("local limit accepted: %v", err)
	}
}

func TestCurrentPolicyRejectsLocalAuthority(t *testing.T) {
	root := testenv.TempDir(t)
	os.MkdirAll(filepath.Join(root, ".dirigent"), 0700)
	base := "schema_version = 3\napi_origin = 'https://rails.example'\nproject_id = 37\nrepository = 'acme/widget'\n"
	path := filepath.Join(root, ".dirigent/config.toml")
	for _, obsolete := range []string{
		"[implementation]\nenabled = true\nautomatic = true\n",
		"[care]\nmode = 'maintenance'\nallowed_pull_requests = [12]\n",
		"[care.branch_update]\nstrategy = 'rebase'\n",
		"[care.maintenance]\nshadow_evidence_sha256 = 'dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd'\n",
	} {
		os.WriteFile(path, []byte(base+obsolete), 0600)
		if _, err := Load(root); err == nil {
			t.Fatalf("obsolete local authority accepted: %s", obsolete)
		}
	}
}
