package githubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/httpclient"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

const maximumEffectResponseBytes = 2 << 20

type CommentExecutor struct {
	apiRoot *url.URL
	client  *http.Client
}

func NewCommentExecutor(apiRoot string) (*CommentExecutor, error) {
	root, err := url.Parse(apiRoot)
	if err != nil || root.Scheme == "" || root.Host == "" {
		return nil, errors.New("GitHub API root must be an absolute URL")
	}
	return &CommentExecutor{apiRoot: root, client: httpclient.New(0)}, nil
}

func (executor *CommentExecutor) Recheck(
	ctx context.Context,
	target workerapi.ResourceTarget,
	authorization workerapi.EffectAuthorization,
) error {
	if err := validateMutationAuthorization(target, authorization); err != nil {
		return err
	}
	revalidator := &Revalidator{apiRoot: executor.apiRoot, token: authorization.Token, client: executor.client}
	return revalidator.Revalidate(ctx, target)
}

func (executor *CommentExecutor) CreateComment(
	ctx context.Context,
	mutation workerapi.CommentMutation,
) (string, error) {
	if err := validateMutationAuthorization(mutation.Target, mutation.Authorization); err != nil {
		return "", err
	}
	if mutation.Body == "" || !strings.Contains(mutation.Body, "<!-- dirigent-effect:") {
		return "", errors.New("comment effect requires its stable intent marker")
	}
	endpoint, err := executor.commentEndpoint(mutation.Target)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]string{"body": mutation.Body})
	if err != nil {
		return "", fmt.Errorf("encode GitHub comment: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build GitHub comment request: %w", err)
	}
	executor.authorize(request, mutation.Authorization.Token)
	request.Header.Set("Content-Type", "application/json")
	var responseBody struct {
		ID int64 `json:"id"`
	}
	if err := executor.performJSON(request, &responseBody); err != nil {
		return "", err
	}
	if responseBody.ID < 1 {
		return "", errors.New("GitHub returned an invalid comment identity")
	}
	return "github-comment:" + strconv.FormatInt(responseBody.ID, 10), nil
}

func (executor *CommentExecutor) FindComment(
	ctx context.Context,
	inspection workerapi.CommentInspection,
) (string, bool, error) {
	if inspection.Marker == "" || !strings.HasPrefix(inspection.Marker, "<!-- dirigent-effect:") {
		return "", false, errors.New("effect marker is invalid")
	}
	if err := validateInspectionAuthorization(inspection.Target, inspection.Authorization); err != nil {
		return "", false, err
	}
	endpoint, err := executor.commentEndpoint(inspection.Target)
	if err != nil {
		return "", false, err
	}
	for page := 1; page <= 10; page++ {
		pageEndpoint := *endpoint
		query := pageEndpoint.Query()
		query.Set("per_page", "100")
		query.Set("page", strconv.Itoa(page))
		pageEndpoint.RawQuery = query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, pageEndpoint.String(), nil)
		if err != nil {
			return "", false, fmt.Errorf("build GitHub recovery request: %w", err)
		}
		executor.authorize(request, inspection.Authorization.Token)
		var comments []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		}
		if err := executor.performJSON(request, &comments); err != nil {
			return "", false, err
		}
		for _, comment := range comments {
			if comment.ID > 0 && strings.Contains(comment.Body, inspection.Marker) {
				return "github-comment:" + strconv.FormatInt(comment.ID, 10), true, nil
			}
		}
		if len(comments) < 100 {
			return "", false, nil
		}
	}
	return "", false, errors.New("GitHub comment recovery exceeded its bounded search")
}

func (executor *CommentExecutor) commentEndpoint(target workerapi.ResourceTarget) (*url.URL, error) {
	owner, name, ok := strings.Cut(target.Repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || target.Number == nil || *target.Number < 1 {
		return nil, errors.New("comment target must identify one repository issue or pull request")
	}
	if target.Kind != "issue" && target.Kind != "pull_request" {
		return nil, errors.New("comment target kind is unsupported")
	}
	endpoint := *executor.apiRoot
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + "/repos/" + url.PathEscape(owner) + "/" +
		url.PathEscape(name) + "/issues/" + strconv.FormatInt(*target.Number, 10) + "/comments"
	return &endpoint, nil
}

func (executor *CommentExecutor) authorize(request *http.Request, token string) {
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
}

func (executor *CommentExecutor) performJSON(request *http.Request, destination any) error {
	response, err := executor.client.Do(request)
	if err != nil {
		return fmt.Errorf("perform GitHub comment request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		if response.StatusCode == 429 || (response.StatusCode == 403 && (response.Header.Get("Retry-After") != "" || response.Header.Get("X-RateLimit-Remaining") == "0")) {
			return &workerapi.RetryableProviderError{Err: errors.New("GitHub rate limited the request before acceptance")}
		}
		if response.StatusCode == http.StatusRequestTimeout || response.StatusCode >= http.StatusInternalServerError {
			return fmt.Errorf("perform GitHub comment request: ambiguous status %d", response.StatusCode)
		}
		return &workerapi.DefiniteProviderError{
			Code: "github_http_" + strconv.Itoa(response.StatusCode),
			Err:  newHTTPFailure(executor.apiRoot, response),
		}
	}
	if destination == nil {
		return nil
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, maximumEffectResponseBytes+1))
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("decode GitHub comment response: %w", err)
	}
	return nil
}

func validateInspectionAuthorization(target workerapi.ResourceTarget, authorization workerapi.EffectAuthorization) error {
	return validateEffectAuthorization(target, authorization, "issues:read", "inspection")
}

func validateMutationAuthorization(target workerapi.ResourceTarget, authorization workerapi.EffectAuthorization) error {
	return validateEffectAuthorization(target, authorization, "issues:write", "mutation")
}

func validateEffectAuthorization(
	target workerapi.ResourceTarget,
	authorization workerapi.EffectAuthorization,
	permission string,
	purpose string,
) error {
	if authorization.Token == "" || !authorization.ExpiresAt.After(time.Now()) {
		return fmt.Errorf("GitHub effect %s authorization is missing or expired", purpose)
	}
	if authorization.Repository != target.Repository || authorization.Permission != permission {
		return fmt.Errorf("GitHub effect %s authorization does not match the target", purpose)
	}
	return nil
}
