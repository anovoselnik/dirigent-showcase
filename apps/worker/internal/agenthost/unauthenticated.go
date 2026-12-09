package agenthost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/devenv"
)

// AuthenticationProbeTimeout bounds one disposable authentication probe turn.
const AuthenticationProbeTimeout = time.Minute

const readinessPrompt = "Environment readiness probe in an empty disposable workspace. Do not run tools or modify files. Return schema_version 2, summary 'Provider probe complete', description title/why 'Provider probe complete' with changes/reviewer_notes [], findings/blockers [], propose_publication false."

// Unauthenticated reports an expired or missing provider login. Unlike an
// ordinary failed turn it affects every turn of that provider on this worker.
func (e *ProviderFailure) Unauthenticated() bool { return e.Code == "unauthenticated" }

// AuthenticationSummary is the operator-facing description of a failed login.
func AuthenticationSummary(provider string) string {
	return provider + " authentication expired or missing"
}

// Only unmistakable login wording counts; provider output is never retained.
func authenticationText(text string) bool {
	text = strings.ToLower(text)
	for _, phrase := range []string{"failed to authenticate", "oauth session expired", "oauth token has expired", "not logged in", "please run /login", "invalid api key", "could not be refreshed", "refresh token has expired", "sign in again", "log in again", "401 unauthorized"} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// unauthenticated recognizes a failed login in one structured provider event.
func (e providerEvent) unauthenticated(provider string) bool {
	if provider == "claude" {
		var kind, result string
		_ = json.Unmarshal(e.Error, &kind)
		_ = json.Unmarshal(e.Result, &result)
		failedMessage := e.Type == "assistant" && kind == "authentication_failed"
		failedResult := e.Type == "result" && e.IsError && (e.APIErrorStatus == 401 || authenticationText(result))
		return failedMessage || failedResult
	}
	message, ok := e.codexError()
	return ok && authenticationText(message)
}

// ProbeAuthentication runs one disposable turn with the host's
// current login, so a worker paused on a failed login learns when provider
// turns can run again. It returns the provider's own failure.
func ProbeAuthentication(ctx context.Context, host Host) error {
	ctx, cancel := context.WithTimeout(ctx, AuthenticationProbeTimeout)
	defer cancel()
	workspace, err := os.MkdirTemp("", "dirigent-provider-probe-")
	if err != nil {
		return errors.New("cannot create disposable provider probe")
	}
	defer os.RemoveAll(workspace)
	_, err = host.Run(ctx, Request{Task: devenv.Task{Workspace: workspace}, SkipGitRepositoryCheck: true, Output: io.Discard, Prompt: readinessPrompt})
	return err
}
