package workerapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
)

// ReadTokenSource keeps short-lived observation authority only in memory.
// Renewal failures stop reads instead of falling back to expired or ambient credentials.
type ReadTokenSource struct {
	client     *Client
	projectID  int64
	repository string
	lock       chan struct{}
	token      string
	expiresAt  time.Time
	now        func() time.Time
}

func NewReadTokenSource(client *Client, projectID int64, repository string) *ReadTokenSource {
	return &ReadTokenSource{client: client, projectID: projectID, repository: repository, now: time.Now, lock: make(chan struct{}, 1)}
}

func (source *ReadTokenSource) Token(ctx context.Context) (string, error) {
	select {
	case source.lock <- struct{}{}:
		defer func() { <-source.lock }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if source.token != "" && source.expiresAt.After(source.now().Add(5*time.Minute)) {
		return source.token, nil
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	source.client.sessionMu.RLock()
	session := source.client.latestSession
	source.client.sessionMu.RUnlock()
	if session == nil {
		return "", errors.New("open a policy or execution session before requesting GitHub credentials")
	}
	response, err := source.client.transport.CreateGithubReadAuthorizationWithResponse(bounded, workerv1.CreateGithubReadAuthorizationJSONRequestBody{SessionId: session.response.SessionId})
	if errors.Is(err, ErrSignedOut) {
		return "", err
	}
	if err != nil {
		return "", errors.New("Rails GitHub read authorization request failed")
	}
	if response.JSON200 == nil {
		return "", firstAPIError(response.StatusCode(), "GitHub read authorization", response.JSON400, response.JSON401, response.JSON403, response.JSON422, response.JSON503)
	}
	// Validate the original JSON so unknown permissions cannot disappear during decoding.
	var raw any
	if json.Unmarshal(response.Body, &raw) != nil || validateComponent("GithubReadAuthorizationResponse", raw) != nil {
		return "", errors.New("invalid GitHub read authorization response")
	}
	auth := response.JSON200
	now := source.now()
	if auth.ProjectId != source.projectID || auth.Repository != source.repository ||
		strings.ContainsAny(auth.Token, " \t\r\n") ||
		!auth.ExpiresAt.After(now.Add(5*time.Minute)) || auth.ExpiresAt.After(now.Add(time.Hour+30*time.Second)) {
		return "", errors.New("GitHub read authorization identity or lifetime mismatch")
	}
	source.token, source.expiresAt = auth.Token, auth.ExpiresAt
	return source.token, nil
}

// Invalidate forgets a token rejected by GitHub without discarding a newer
// token another reader may already have minted.
func (source *ReadTokenSource) Invalidate(rejected string) {
	source.lock <- struct{}{}
	defer func() { <-source.lock }()
	if source.token == rejected {
		source.token = ""
		source.expiresAt = time.Time{}
	}
}
