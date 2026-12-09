package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (lease *Lease) Path() string { return lease.state.Path }

// Commit is controller-owned and runs only while the resource lease is held.
// It records exactly the workspace's current tree, excluding ignored files, as
// one commit on the last controller head. Commits an agent made in the
// workspace are not part of its history. It never commits in the user's
// checkout or performs a remote mutation.
func (lease *Lease) Commit(ctx context.Context, message string) (string, error) {
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.lock == nil {
		return "", errors.New("workspace lease has been released")
	}
	if strings.TrimSpace(message) == "" || len(message) > 200 {
		return "", errors.New("commit message must be bounded")
	}
	// A worktree's pointer must still refer to this checkout's registration.
	directory, err := git(ctx, lease.state.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil || !strings.HasPrefix(resolved, filepath.Join(lease.manager.repository, "worktrees")+string(filepath.Separator)) {
		return "", ErrPreserved
	}
	// The registration must point back at this workspace, not a sibling's.
	if pointer, err := os.ReadFile(filepath.Join(resolved, "gitdir")); err != nil || filepath.Clean(strings.TrimSpace(string(pointer))) != filepath.Join(lease.state.Path, ".git") {
		return "", ErrPreserved
	}
	if _, err := git(ctx, lease.state.Path, "add", "--all"); err != nil {
		return "", err
	}
	// An ignored file staged with --force would otherwise be published.
	// Files the parent already tracks stay; they are not new.
	ignored, err := git(ctx, lease.state.Path, "ls-files", "--cached", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	for _, path := range strings.Split(ignored, "\x00") {
		if path == "" {
			continue
		}
		if _, err := git(ctx, lease.state.Path, "cat-file", "-e", lease.head+":"+path); err == nil {
			continue
		}
		if _, err := git(ctx, lease.state.Path, "rm", "--cached", "--quiet", "--", path); err != nil {
			return "", err
		}
	}
	tree, err := git(ctx, lease.state.Path, "write-tree")
	if err != nil {
		return "", err
	}
	parent, err := git(ctx, lease.state.Path, "rev-parse", lease.head+"^{tree}")
	if err != nil {
		return "", err
	}
	if tree == parent {
		return "", errors.New("implementation produced no changes")
	}
	commit, err := git(ctx, lease.state.Path, "-c", "user.name=Dirigent", "-c", "user.email=dirigent@users.noreply.github.com", "-c", "commit.gpgSign=false", "commit-tree", tree, "-p", lease.head, "-m", message)
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, lease.state.Path, "update-ref", "--no-deref", "HEAD", commit); err != nil {
		return "", err
	}
	lease.head = commit
	return commit, nil
}

// CheckBaseline permits provider fallback only while the prepared workspace is
// still exactly at its initial clean head, or exactly at resumed progress.
// Ignored test/build output is retained but does not invalidate source
// verification. It never resets provider work.
func (lease *Lease) CheckBaseline(ctx context.Context) error {
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.lock == nil {
		return ErrPreserved
	}
	head, err := git(ctx, lease.state.Path, "rev-parse", "HEAD")
	if err != nil || head != lease.state.Head {
		return ErrPreserved
	}
	if lease.resumed != nil {
		patch, _, err := lease.changes(ctx)
		if err != nil || !bytes.Equal(patch, lease.resumed) {
			return ErrPreserved
		}
		return nil
	}
	status, err := git(ctx, lease.state.Path, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "" {
		return ErrPreserved
	}
	return nil
}

// CheckHead permits a controller-created commit while requiring no further
// source changes before an action against its published head.
func (l *Lease) CheckHead(ctx context.Context, head string) error {
	actual, err := git(ctx, l.Path(), "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	status, err := git(ctx, l.Path(), "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return err
	}
	if actual != head || status != "" {
		return errors.New("workspace differs from the action head")
	}
	return nil
}

// ReviewedChange returns the pull request's diff against its merge base with
// base and the identity of that reviewed change. The identity is Git's stable
// patch ID, so a clean rebase or base merge keeps it.
func (lease *Lease) ReviewedChange(ctx context.Context, base string) (diff []byte, identity string, err error) {
	return ReviewedChange(ctx, lease.Path(), base, "HEAD")
}

// ReviewedChange returns the diff of head against its merge base with base in
// the repository at path, and the identity of that reviewed change.
func ReviewedChange(ctx context.Context, path, base, head string) (diff []byte, identity string, err error) {
	mergeBase, err := git(ctx, path, "merge-base", base, head)
	if err != nil {
		return nil, "", err
	}
	var out bytes.Buffer
	if err := gitOutput(ctx, path, &out, "diff", "--no-color", "--no-ext-diff", "--no-renames", mergeBase, head); err != nil {
		return nil, "", err
	}
	diff = out.Bytes()
	var patch bytes.Buffer
	if err := gitInput(ctx, path, bytes.NewReader(diff), &patch, "patch-id", "--stable"); err != nil {
		return nil, "", err
	}
	id, _, _ := strings.Cut(strings.TrimSpace(patch.String()), " ")
	return diff, fmt.Sprintf("%x", sha256.Sum256([]byte("reviewed-change\x00"+id))), nil
}

// RepairChange returns the diff from since, the head an earlier review was
// published on, to HEAD when HEAD descends from it: what the repair changed.
// It reports false when since is unknown here or the branch was rewritten.
func (lease *Lease) RepairChange(ctx context.Context, since string) ([]byte, bool, error) {
	if since == "" {
		return nil, false, nil
	}
	if _, err := git(ctx, lease.Path(), "cat-file", "-e", since+"^{commit}"); err != nil {
		return nil, false, nil
	}
	if _, err := git(ctx, lease.Path(), "merge-base", "--is-ancestor", since, "HEAD"); err != nil {
		return nil, false, nil
	}
	var out bytes.Buffer
	if err := gitOutput(ctx, lease.Path(), &out, "diff", "--no-color", "--no-ext-diff", "--no-renames", since, "HEAD"); err != nil {
		return nil, false, err
	}
	return out.Bytes(), true, nil
}
