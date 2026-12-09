package githubapi

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestBranchUpdatePublicationFences(t *testing.T) {
	for _, strategy := range []string{"merge", "rebase"} {
		for _, scenario := range []string{"success", "collaborator", "target-moved", "wrong-permission", "lost-ack"} {
			t.Run(strategy+"/"+scenario, func(t *testing.T) {
				root := t.TempDir()
				remote := filepath.Join(root, "remote.git")
				tree := filepath.Join(root, "tree")
				git := func(dir string, args ...string) string {
					t.Helper()
					cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
					cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("%v: %s %v", args, out, err)
					}
					return strings.TrimSpace(string(out))
				}
				git(root, "init", "--bare", remote)
				git(root, "clone", remote, tree)
				git(tree, "checkout", "-b", "release/test")
				os.WriteFile(filepath.Join(tree, "base"), []byte("base"), 0600)
				git(tree, "add", ".")
				git(tree, "commit", "-m", "base")
				git(tree, "checkout", "-b", "feature")
				os.WriteFile(filepath.Join(tree, "feature"), []byte("feature"), 0600)
				git(tree, "add", ".")
				git(tree, "commit", "-m", "feature")
				expected := git(tree, "rev-parse", "HEAD")
				git(tree, "push", "origin", "feature")
				git(tree, "checkout", "release/test")
				os.WriteFile(filepath.Join(tree, "target"), []byte("target"), 0600)
				git(tree, "add", ".")
				git(tree, "commit", "-m", "target")
				base := git(tree, "rev-parse", "HEAD")
				git(tree, "push", "origin", "release/test")
				git(tree, "checkout", "feature")
				if strategy == "merge" {
					git(tree, "merge", "--no-edit", "release/test")
				} else {
					git(tree, "rebase", "release/test")
				}
				head := git(tree, "rev-parse", "HEAD")
				p := workerapi.Maintenance{UpdateStrategy: strategy, UpdatePolicy: strings.Repeat("e", 64), Branch: "feature", BaseRef: "release/test", BaseSHA: base, ExpectedHead: expected, HeadSHA: head, Body: "Verified branch update", ShadowEvidenceSHA: strings.Repeat("d", 64)}
				permission := "update:write"
				if strategy == "rebase" {
					permission = "rewrite:write"
				}
				auth := workerapi.EffectAuthorization{Repository: "acme/repo", Permission: permission, Token: "fixture", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
				switch scenario {
				case "collaborator":
					git(remote, "update-ref", "refs/heads/feature", base)
				case "target-moved":
					git(remote, "update-ref", "refs/heads/release/test", expected)
				case "wrong-permission":
					auth.Permission = "repair:write"
				}
				err := pushBranchUpdate(context.Background(), tree, "acme/repo", remote, p, auth)
				if scenario == "collaborator" || scenario == "target-moved" || scenario == "wrong-permission" {
					if err == nil {
						t.Fatal("stale/unauthorized push succeeded")
					}
					want := expected
					if scenario == "collaborator" {
						want = base
					}
					if got := git(remote, "rev-parse", "feature"); got != want {
						t.Fatalf("overwrote remote %s", got)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := git(remote, "rev-parse", "feature"); got != head {
					t.Fatal("update not published")
				}
				if scenario == "lost-ack" {
					if err := pushBranchUpdate(context.Background(), tree, "acme/repo", remote, p, auth); err != nil {
						t.Fatal("lost acknowledgement recovery", err)
					}
				}
				// A rewrite must remain impossible through the repair push kernel.
				if strategy == "rebase" {
					p.UpdateStrategy = ""
					p.UpdatePolicy = ""
					p.BaseRef = ""
					auth.Permission = "repair:write"
					if err := pushMaintenance(context.Background(), tree, "acme/repo", remote, p, auth); err == nil {
						t.Fatal("repair kernel accepted rewritten history")
					}
				}
			})
		}
	}
}

// An unreachable Git host during ls-remote or push is told apart from a
// refusal, with Git's own message.
func TestBranchUpdatePushReportsAnUnreachableHost(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unreachable := "https://" + closed.Addr().String() + "/remote.git"
	closed.Close()
	for _, scenario := range []string{"ls-remote", "push", "refused"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			remote := filepath.Join(root, "remote.git")
			tree := filepath.Join(root, "tree")
			git := func(dir string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
				cmd.Env = testenv.GitEnv("GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s %v", args, out, err)
				}
				return strings.TrimSpace(string(out))
			}
			git(root, "init", "--bare", remote)
			git(root, "clone", remote, tree)
			git(tree, "checkout", "-b", "release/test")
			os.WriteFile(filepath.Join(tree, "base"), []byte("base"), 0600)
			git(tree, "add", ".")
			git(tree, "commit", "-m", "base")
			git(tree, "checkout", "-b", "feature")
			os.WriteFile(filepath.Join(tree, "feature"), []byte("feature"), 0600)
			git(tree, "add", ".")
			git(tree, "commit", "-m", "feature")
			expected := git(tree, "rev-parse", "HEAD")
			git(tree, "push", "origin", "feature")
			git(tree, "checkout", "release/test")
			os.WriteFile(filepath.Join(tree, "target"), []byte("target"), 0600)
			git(tree, "add", ".")
			git(tree, "commit", "-m", "target")
			base := git(tree, "rev-parse", "HEAD")
			git(tree, "push", "origin", "release/test")
			git(tree, "checkout", "feature")
			git(tree, "merge", "--no-edit", "release/test")
			head := git(tree, "rev-parse", "HEAD")
			target := remote
			switch scenario {
			case "ls-remote":
				target = unreachable
			case "push":
				// ls-remote reaches the host; only the push cannot.
				git(tree, "config", "url."+unreachable+".pushInsteadOf", remote)
			case "refused":
				os.WriteFile(filepath.Join(remote, "hooks/pre-receive"), []byte("#!/bin/sh\necho 'refusing every update' >&2\nexit 1\n"), 0700)
			}
			p := workerapi.Maintenance{UpdateStrategy: "merge", UpdatePolicy: strings.Repeat("e", 64), Branch: "feature", BaseRef: "release/test", BaseSHA: base, ExpectedHead: expected, HeadSHA: head, Body: "Verified branch update", ShadowEvidenceSHA: strings.Repeat("d", 64)}
			auth := workerapi.EffectAuthorization{Repository: "acme/repo", Permission: "update:write", Token: "fixture", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error { return nil }}
			err := pushBranchUpdate(context.Background(), tree, "acme/repo", target, p, auth)
			var failed *RemoteFailed
			if !errors.As(err, &failed) || failed.Detail == "" {
				t.Fatalf("failure lacks Git's cause: %v", err)
			}
			if scenario == "refused" {
				if failed.Unreachable() || failed.Operation != "push" || !strings.Contains(err.Error(), "pre-receive hook declined") {
					t.Fatalf("refusal reported as unreachable: %+v", failed)
				}
				return
			}
			if !failed.Unreachable() || failed.Operation != scenario || !strings.Contains(err.Error(), "the Git host could not be reached") {
				t.Fatalf("unreachable host not recognised: %+v", failed)
			}
			if git(remote, "rev-parse", "refs/heads/feature") != expected {
				t.Fatal("failed push changed the branch")
			}
		})
	}
}
