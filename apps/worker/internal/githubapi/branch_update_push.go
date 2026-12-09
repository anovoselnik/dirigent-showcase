package githubapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
)

// RemoteFailed reports a git ls-remote or push of a branch update that failed,
// with the cause read from Git's own message and the end of that message.
type RemoteFailed struct {
	Operation string
	Cause     workspace.FetchCause
	Detail    string
	Err       error
}

func (e *RemoteFailed) Error() string {
	reason := "branch update " + e.Operation + " failed; intent and workspace retained"
	if e.Unreachable() {
		reason = "branch update " + e.Operation + ": the Git host could not be reached; intent and workspace retained"
	}
	if e.Detail == "" {
		return reason
	}
	return reason + ": " + e.Detail
}
func (e *RemoteFailed) Unwrap() error { return e.Err }

// Unreachable reports that the Git host could not be reached, so the same
// update can be repeated later from the PR's current head.
func (e *RemoteFailed) Unreachable() bool { return e.Cause == workspace.FetchNetwork }

func PushBranchUpdate(ctx context.Context, tree, repository string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
	return pushBranchUpdate(ctx, tree, repository, "https://github.com/"+repository+".git", p, auth)
}

// Separate from guardedPush: a rewrite token can only authorize a recorded
// rebase intent. The normal repair/publication kernel retains both ancestries.
func pushBranchUpdate(ctx context.Context, tree, repository, remote string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
	permission := "update:write"
	if p.UpdateStrategy == "rebase" {
		permission = "rewrite:write"
	}
	if p.Validate() != nil || p.UpdateStrategy == "" || !safeMaintenanceBranch(p.Branch) || !safeMaintenanceBranch(p.BaseRef) || p.Branch == p.BaseRef || auth.Permission != permission || auth.Repository != repository || auth.Token == "" || auth.Check == nil || !auth.ExpiresAt.After(time.Now()) {
		return errors.New("invalid branch update push authority")
	}
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "-C", tree}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LANG=C", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0=AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+auth.Token))}
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		err := taskprocess.Run(ctx, cmd)
		return strings.TrimSpace(output.String()), err
	}
	run := func(args ...string) (string, error) {
		output, err := git(args...)
		if err != nil {
			return "", errors.New("branch update push failed; intent and workspace retained")
		}
		return output, nil
	}
	// remoteRun keeps Git's own message for the commands that reach the Git
	// host, so an unreachable host is told apart from a refusal.
	remoteRun := func(operation string, args ...string) (string, error) {
		output, err := git(args...)
		if err == nil {
			return output, nil
		}
		if ctx.Err() != nil {
			return "", fmt.Errorf("branch update %s stopped: %w", operation, err)
		}
		return "", &RemoteFailed{Operation: operation, Cause: workspace.GitCause(output), Detail: workspace.GitDetail(output), Err: err}
	}
	head, err := run("rev-parse", "HEAD")
	if err != nil || head != p.HeadSHA {
		return errors.New("verified update head changed")
	}
	dirty, err := run("status", "--porcelain")
	if err != nil || dirty != "" {
		return errors.New("verified update tree changed")
	}
	if _, err := run("merge-base", "--is-ancestor", p.BaseSHA, p.HeadSHA); err != nil {
		return errors.New("update does not contain pinned target")
	}
	if p.UpdateStrategy == "merge" {
		if _, err := run("merge-base", "--is-ancestor", p.ExpectedHead, p.HeadSHA); err != nil {
			return errors.New("merge update would rewrite history")
		}
	}
	if err := auth.Check(ctx); err != nil {
		return err
	}
	refs, err := remoteRun("ls-remote", "ls-remote", remote, "refs/heads/"+p.Branch, "refs/heads/"+p.BaseRef)
	if err != nil {
		return err
	}
	heads := map[string]string{}
	for _, line := range strings.Split(refs, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			heads[f[1]] = f[0]
		}
	}
	if heads["refs/heads/"+p.BaseRef] != p.BaseSHA {
		return ErrStaleResource
	}
	if heads["refs/heads/"+p.Branch] == p.HeadSHA {
		return nil
	}
	if heads["refs/heads/"+p.Branch] != p.ExpectedHead {
		return ErrStaleResource
	}
	if !auth.ExpiresAt.After(time.Now()) {
		return errors.New("branch update authorization expired")
	}
	_, err = remoteRun("push", "push", "--porcelain", fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", p.Branch, p.ExpectedHead), remote, p.HeadSHA+":refs/heads/"+p.Branch)
	return err
}
