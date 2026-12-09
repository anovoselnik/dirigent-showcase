package githubapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func PushPublication(ctx context.Context, workspace, repository string, p workerapi.Publication, auth workerapi.EffectAuthorization) error {
	return pushPublication(ctx, workspace, repository, "https://github.com/"+repository+".git", p, auth)
}

func DeletePublicationBranch(ctx context.Context, workspace, repository, branch, head string, auth workerapi.EffectAuthorization) error {
	if !fullSHA(head) || !regexp.MustCompile(`^dirigent/issue-[1-9][0-9]*$`).MatchString(branch) || auth.Repository != repository || auth.Permission != "publication:write" || !auth.ExpiresAt.After(time.Now()) {
		return errors.New("invalid orphan branch deletion authority")
	}
	if auth.Check == nil {
		return errors.New("live publication authority check is required")
	}
	if err := auth.Check(ctx); err != nil {
		return err
	}
	cmd := authorizedGit(workspace, auth, "push", "--porcelain", "--force-with-lease=refs/heads/"+branch+":"+head, "https://github.com/"+repository+".git", ":refs/heads/"+branch)
	if err := taskprocess.Run(ctx, cmd); err != nil {
		return fmt.Errorf("orphan branch deletion was not confirmed; inspect current GitHub branch before retry: %w", err)
	}
	return nil
}
func pushPublication(ctx context.Context, workspace, repository, remote string, p workerapi.Publication, auth workerapi.EffectAuthorization) error {
	if !fullSHA(p.HeadSHA) || !fullSHA(p.BaseSHA) || (p.ExpectedHead != "" && !fullSHA(p.ExpectedHead)) || !regexp.MustCompile(`^dirigent/issue-[1-9][0-9]*$`).MatchString(p.Branch) || auth.Repository != repository || auth.Permission != "publication:write" || !auth.ExpiresAt.After(time.Now()) {
		return errors.New("invalid publication push authority")
	}
	return guardedPush(ctx, workspace, remote, p, p.BaseSHA, auth)
}

// guardedPush is shared by supervised publication and preview PR repair. Both
// callers validate branch authority; this kernel permits only a CAS fast-forward.
func guardedPush(ctx context.Context, workspace, remote string, p workerapi.Publication, requiredAncestor string, auth workerapi.EffectAuthorization) error {
	run := func(args ...string) (string, error) {
		cmd := authorizedGit(workspace, auth, args...)
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		if err := taskprocess.Run(ctx, cmd); err != nil {
			return "", fmt.Errorf("guarded Git publication failed at git %s; workspace and intent retained: %s", args[0], gitDiagnostic(output.String(), auth.Token))
		}
		return strings.TrimSpace(output.String()), nil
	}
	current, err := run("rev-parse", "HEAD")
	if err != nil || current != p.HeadSHA {
		return errors.New("workspace head changed before publication")
	}
	if _, err := run("merge-base", "--is-ancestor", requiredAncestor, p.HeadSHA); err != nil {
		return errors.New("publication does not include the verified repository baseline")
	}
	ancestor := p.ExpectedHead
	if ancestor == "" {
		ancestor = p.BaseSHA
	}
	if _, err := run("merge-base", "--is-ancestor", ancestor, p.HeadSHA); err != nil {
		return errors.New("publication would rewrite branch history")
	}
	ref, err := run("ls-remote", remote, "refs/heads/"+p.Branch)
	if err != nil {
		return err
	}
	head := ""
	if fields := strings.Fields(ref); len(fields) > 0 {
		head = fields[0]
	}
	if head == p.HeadSHA {
		return nil
	}
	if head != p.ExpectedHead {
		return ErrStaleResource
	}
	if auth.Check == nil {
		return errors.New("live publication authority check is required")
	}
	if err := auth.Check(ctx); err != nil {
		return err
	}
	if !auth.ExpiresAt.After(time.Now()) {
		return errors.New("publication authority expired before push")
	}
	// Git's explicit lease makes the old-head check atomic on the server. The
	// ancestry check above permits only a normal fast-forward (or new branch).
	// There is no user-controlled force flag and no history-rewrite path.
	_, err = run("push", "--porcelain", fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", p.Branch, p.ExpectedHead), remote, p.HeadSHA+":refs/heads/"+p.Branch)
	return err
}

// gitDiagnostic keeps the end of Git's output, where remote rejections appear,
// so a failed push names its cause instead of a generic failure.
func gitDiagnostic(output, token string) string {
	if token != "" {
		output = strings.ReplaceAll(output, token, "[REDACTED]")
	}
	output = strings.Join(strings.Fields(output), " ")
	if output == "" {
		return "no Git output"
	}
	if runes := []rune(output); len(runes) > 400 {
		output = "…" + string(runes[len(runes)-400:])
	}
	return output
}

func authorizedGit(workspace string, auth workerapi.EffectAuthorization, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "-C", workspace}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LANG=C", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0=AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+auth.Token))}
	return cmd
}

func PushMaintenance(ctx context.Context, workspace, repository string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
	return pushMaintenance(ctx, workspace, repository, "https://github.com/"+repository+".git", p, auth)
}
func pushMaintenance(ctx context.Context, workspace, repository, remote string, p workerapi.Maintenance, auth workerapi.EffectAuthorization) error {
	if p.Validate() != nil || p.Kind() != "repair_pull_request" || !safeMaintenanceBranch(p.Branch) || auth.Repository != repository || auth.Permission != "repair:write" || auth.Token == "" || !auth.ExpiresAt.After(time.Now()) {
		return errors.New("invalid PR repair push authority")
	}
	return guardedPush(ctx, workspace, remote, workerapi.Publication{Branch: p.Branch, HeadSHA: p.HeadSHA, BaseSHA: p.BaseSHA, ExpectedHead: p.ExpectedHead}, p.ExpectedHead, auth)
}
func safeMaintenanceBranch(branch string) bool {
	return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`).MatchString(branch) && !strings.Contains(branch, "..") && !strings.Contains(branch, "//") && !strings.HasSuffix(branch, "/") && !strings.HasSuffix(branch, ".") && !strings.HasSuffix(branch, ".lock")
}
