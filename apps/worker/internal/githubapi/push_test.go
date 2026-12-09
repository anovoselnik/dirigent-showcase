package githubapi

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestPublicationPushUsesExpectedHeadAndNeverRewritesHistory(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	tree := filepath.Join(root, "tree")
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(root, "init", "--bare", remote)
	git(root, "clone", remote, tree)
	git(tree, "checkout", "-b", "main")
	os.WriteFile(filepath.Join(tree, "file"), []byte("base"), 0600)
	git(tree, "add", ".")
	git(tree, "commit", "-m", "base")
	base := git(tree, "rev-parse", "HEAD")
	git(tree, "push", "origin", "main")
	os.WriteFile(filepath.Join(tree, "file"), []byte("implementation"), 0600)
	git(tree, "commit", "-am", "implementation")
	head := git(tree, "rev-parse", "HEAD")
	publication := workerapi.Publication{Branch: "dirigent/issue-48", BaseSHA: base, HeadSHA: head}
	auth := workerapi.EffectAuthorization{Repository: "acme/repo", Permission: "publication:write", Token: "fixture", ExpiresAt: time.Now().Add(time.Minute)}
	auth.Check = func(context.Context) error { return errors.New("revoked before push") }
	if err := pushPublication(context.Background(), tree, "acme/repo", remote, publication, auth); err == nil {
		t.Fatal("revoked authority pushed")
	}
	if got := git(remote, "for-each-ref", "--format=%(refname)", "refs/heads/dirigent/issue-48"); got != "" {
		t.Fatal("revoked push created branch")
	}
	auth.Check = func(context.Context) error { return nil }
	if err := pushPublication(context.Background(), tree, "acme/repo", remote, publication, auth); err != nil {
		t.Fatal(err)
	}
	if got := git(remote, "rev-parse", "refs/heads/dirigent/issue-48"); got != head {
		t.Fatal(got)
	}
	if err := pushPublication(context.Background(), tree, "acme/repo", remote, publication, auth); err != nil {
		t.Fatal("idempotent push", err)
	}
	// An independently advanced remote head invalidates the expected head.
	git(tree, "checkout", "-b", "independent", base)
	os.WriteFile(filepath.Join(tree, "other"), []byte("independent"), 0600)
	git(tree, "add", ".")
	git(tree, "commit", "-m", "independent")
	other := git(tree, "rev-parse", "HEAD")
	git(tree, "push", "origin", "independent")
	git(remote, "update-ref", "refs/heads/dirigent/issue-48", other)
	git(tree, "checkout", "--detach", head)
	if err := pushPublication(context.Background(), tree, "acme/repo", remote, publication, auth); err == nil {
		t.Fatal("overwrote unexpectedly advanced branch")
	}
	publication.ExpectedHead = other
	if err := pushPublication(context.Background(), tree, "acme/repo", remote, publication, auth); err == nil {
		t.Fatal("rewrote divergent branch history")
	}
	if got := git(remote, "rev-parse", "refs/heads/dirigent/issue-48"); got != other {
		t.Fatal("remote changed", got)
	}
	publication.Branch = "main"
	if err := pushPublication(context.Background(), tree, "acme/repo", remote, publication, auth); err == nil {
		t.Fatal("published nonowned branch")
	}
}

func TestFailedPublicationPushNamesGitCause(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "tree")
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", tree}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	exec.Command("git", "init", "-q", tree).Run()
	git("commit", "-q", "--allow-empty", "-m", "base")
	head := git("rev-parse", "HEAD")
	token := "ghs_fixturesecret"
	auth := workerapi.EffectAuthorization{Repository: "acme/repo", Permission: "publication:write", Token: token, ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
	// The remote path embeds the token to prove Git output is redacted.
	remote := filepath.Join(root, "missing-"+token+".git")
	err := pushPublication(context.Background(), tree, "acme/repo", remote, workerapi.Publication{Branch: "dirigent/issue-48", BaseSHA: head, HeadSHA: head}, auth)
	if err == nil || !strings.Contains(err.Error(), "at git ls-remote") || !strings.Contains(err.Error(), "does not appear to be a git repository") || strings.Contains(err.Error(), token) {
		t.Fatalf("push failure lacks a redacted Git cause: %v", err)
	}
}

func TestMaintenancePushToExplicitNonManagedBranchIsOnlyFastForward(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	tree := filepath.Join(root, "tree")
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(root, "init", "--bare", remote)
	git(root, "clone", remote, tree)
	git(tree, "checkout", "-b", "feature")
	os.WriteFile(filepath.Join(tree, "file"), []byte("base"), 0600)
	git(tree, "add", ".")
	git(tree, "commit", "-m", "base")
	base := git(tree, "rev-parse", "HEAD")
	git(tree, "push", "origin", "feature")
	os.WriteFile(filepath.Join(tree, "file"), []byte("repair"), 0600)
	git(tree, "commit", "-am", "repair")
	head := git(tree, "rev-parse", "HEAD")
	git(tree, "checkout", "-b", "main", base)
	os.WriteFile(filepath.Join(tree, "main-only"), []byte("new base"), 0600)
	git(tree, "add", ".")
	git(tree, "commit", "-m", "advance base independently")
	currentBase := git(tree, "rev-parse", "HEAD")
	git(tree, "checkout", "feature")
	p := workerapi.Maintenance{Branch: "feature", BaseSHA: currentBase, ExpectedHead: base, HeadSHA: head, Body: "Verified repair", ShadowEvidenceSHA: strings.Repeat("d", 64)}
	auth := workerapi.EffectAuthorization{Repository: "acme/repo", Permission: "repair:write", Token: "controller-only", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return errors.New("revoked") }}
	if err := pushMaintenance(context.Background(), tree, "acme/repo", remote, p, auth); err == nil {
		t.Fatal("revoked repair pushed")
	}
	auth.Check = func(context.Context) error { return nil }
	if err := pushMaintenance(context.Background(), tree, "acme/repo", remote, p, auth); err != nil {
		t.Fatal(err)
	}
	if got := git(remote, "rev-parse", "refs/heads/feature"); got != head {
		t.Fatal("repair missing", got)
	}
	git(tree, "checkout", "--detach", base)
	os.WriteFile(filepath.Join(tree, "other"), []byte("divergent"), 0600)
	git(tree, "add", ".")
	git(tree, "commit", "-m", "divergent")
	p.ExpectedHead = head
	p.HeadSHA = git(tree, "rev-parse", "HEAD")
	if err := pushMaintenance(context.Background(), tree, "acme/repo", remote, p, auth); err == nil {
		t.Fatal("rewrote a non-managed branch")
	}
	if got := git(remote, "rev-parse", "refs/heads/feature"); got != head {
		t.Fatal("remote history changed", got)
	}
}
