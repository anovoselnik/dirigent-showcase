package githubapi

import (
	"context"
	"crypto/sha256"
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

var ErrStaleResource = errors.New("claimed resource no longer matches its observed baseline")

var errGitHubResponseTooLarge = errors.New("current GitHub resource exceeds the response size limit")

const maximumGitHubResponseBytes = 4 * 1024 * 1024

type Revalidator struct {
	apiRoot     *url.URL
	token       string
	tokenSource ReadTokenSource
	client      *http.Client
}

type ReadTokenSource interface {
	Token(context.Context) (string, error)
	Invalidate(string)
}

type resourceResponse struct {
	Number int64  `json:"number"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Head   struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func NewRevalidator(apiRoot, token string) (*Revalidator, error) {
	root, err := url.Parse(apiRoot)
	if err != nil || root.Scheme == "" || root.Host == "" {
		return nil, errors.New("GitHub API root must be an absolute URL")
	}
	if token == "" {
		return nil, errors.New("GitHub token must not be empty")
	}
	return &Revalidator{apiRoot: root, token: token, client: httpclient.New(30 * time.Second)}, nil
}

func NewRevalidatorWithTokenSource(apiRoot string, source ReadTokenSource) (*Revalidator, error) {
	if source == nil {
		return nil, errors.New("GitHub read token source is required")
	}
	revalidator, err := NewRevalidator(apiRoot, "renewable")
	if err != nil {
		return nil, err
	}
	revalidator.token = ""
	revalidator.tokenSource = source
	return revalidator, nil
}

func (revalidator *Revalidator) Revalidate(ctx context.Context, target workerapi.ResourceTarget) error {
	owner, name, ok := strings.Cut(target.Repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return errors.New("repository identity must be owner/name")
	}

	switch target.Kind {
	case "pull_request", "issue":
		if target.Number == nil || *target.Number < 1 {
			return errors.New("resource number must be positive")
		}
		endpoint := "issues"
		if target.Kind == "pull_request" {
			endpoint = "pulls"
		}
		var current resourceResponse
		if err := revalidator.get(ctx, []string{"repos", owner, name, endpoint, strconv.FormatInt(*target.Number, 10)}, &current); err != nil {
			return err
		}
		if current.Number != *target.Number {
			return ErrStaleResource
		}
		baseline, err := normalizedBaseline(target.Kind, current)
		if err != nil {
			return err
		}
		if baseline != target.ObservedBaseline {
			return ErrStaleResource
		}
		return nil
	case "repository":
		var repository struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := revalidator.get(ctx, []string{"repos", owner, name}, &repository); err != nil {
			return err
		}
		if repository.DefaultBranch == "" || (target.DefaultBranch != "" && repository.DefaultBranch != target.DefaultBranch) {
			return ErrStaleResource
		}
		// A startup baseline is a coordinator trigger rather than provider state.
		// Fetching and validating the repository/default branch makes the startup
		// conclusion current; repository:<sha> baselines additionally fence the head.
		if strings.HasPrefix(target.ObservedBaseline, "startup:") {
			return nil
		}
		if !strings.HasPrefix(target.ObservedBaseline, "repository:") {
			return ErrStaleResource
		}
		var commit struct {
			SHA string `json:"sha"`
		}
		if err := revalidator.get(ctx, []string{"repos", owner, name, "commits", repository.DefaultBranch}, &commit); err != nil {
			return err
		}
		if "repository:"+strings.ToLower(commit.SHA) != target.ObservedBaseline {
			return ErrStaleResource
		}
		return nil
	default:
		return fmt.Errorf("unsupported resource kind %q", target.Kind)
	}
}

func (revalidator *Revalidator) get(ctx context.Context, segments []string, destination any) error {
	return revalidator.getWithQuery(ctx, segments, nil, destination)
}

func (revalidator *Revalidator) getWithQuery(ctx context.Context, segments []string, query url.Values, destination any) error {
	endpoint := *revalidator.apiRoot
	path := strings.TrimSuffix(endpoint.EscapedPath(), "/")
	for _, segment := range segments {
		path += "/" + url.PathEscape(segment)
	}
	// Path holds decoded text; RawPath preserves escaped branch names as one
	// segment. Storing escapes in Path encodes '%' again (slash -> %252F).
	endpoint.Path, _ = url.PathUnescape(path)
	endpoint.RawPath = path
	endpoint.RawQuery = query.Encode()
	return retryTransientRead(ctx, func() error { return revalidator.getOnce(ctx, endpoint, destination) })
}

// TransientReadBackoff bounds the retries of one read-only GitHub request after
// a transient failure (5xx, 408 or a short rate limit) before its caller sees it.
var TransientReadBackoff = []time.Duration{time.Second, 3 * time.Second, 6 * time.Second}

// retryTransientRead repeats a read-only GitHub request after a transient
// failure. A provider wait longer than the next delay ends the retries, so the
// caller defers until the provider's reset instead of polling it early.
func retryTransientRead(ctx context.Context, read func() error) error {
	for attempt := 0; ; attempt++ {
		err := read()
		var failure *HTTPFailure
		if err == nil || attempt >= len(TransientReadBackoff) || !errors.As(err, &failure) || !failure.Transient {
			return err
		}
		delay := TransientReadBackoff[attempt]
		var provider interface{ RetryAt() time.Time }
		if errors.As(err, &provider) && time.Until(provider.RetryAt()) > delay {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

func (revalidator *Revalidator) getOnce(ctx context.Context, endpoint url.URL, destination any) error {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := revalidator.readToken(ctx)
		if err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return fmt.Errorf("build GitHub revalidation request: %w", err)
		}
		request.Header.Set("Accept", "application/vnd.github+json")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		err = revalidator.performJSON(request, destination)
		var failure *HTTPFailure
		if attempt == 0 && revalidator.tokenSource != nil && errors.As(err, &failure) && (failure.Status == http.StatusUnauthorized || failure.Status == http.StatusForbidden) {
			revalidator.tokenSource.Invalidate(token)
			continue
		}
		return err
	}
	return errors.New("GitHub read authorization retry exhausted")
}

func (revalidator *Revalidator) performJSON(request *http.Request, destination any) error {
	response, err := revalidator.client.Do(request)
	if err != nil {
		return fmt.Errorf("fetch current GitHub resource: %w", err)
	}
	defer response.Body.Close()
	if err := responseRateLimit(revalidator.apiRoot, response); err != nil {
		return err
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return newHTTPFailure(revalidator.apiRoot, response)
	}
	contents, err := io.ReadAll(io.LimitReader(response.Body, maximumGitHubResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read current GitHub resource: %w", err)
	}
	if len(contents) > maximumGitHubResponseBytes {
		return errGitHubResponseTooLarge
	}
	if err := json.Unmarshal(contents, destination); err != nil {
		return fmt.Errorf("decode current GitHub resource: %w", err)
	}
	return nil
}

func (revalidator *Revalidator) readToken(ctx context.Context) (string, error) {
	if revalidator.tokenSource != nil {
		return revalidator.tokenSource.Token(ctx)
	}
	return revalidator.token, nil
}

// normalizedBaseline identifies only what an attempt depends on, so activity
// that changes nothing the attempt used cannot discard its work. A pull request
// is its head: comments, labels, bot reviews and check runs move updated_at
// without moving the code. Its base and the feedback care considered are
// compared where they are observed. An issue is its specification. Either one
// stops matching when it is closed or, for an issue, no longer selected.
func normalizedBaseline(kind string, resource resourceResponse) (string, error) {
	if resource.State != "open" ||
		(kind == "issue" && !hasReadyLabel(resource)) {
		return fmt.Sprintf("%s:%d:closed_or_unselected", kind, resource.Number), nil
	}
	if kind == "pull_request" {
		sha := strings.ToLower(resource.Head.SHA)
		if (len(sha) < 40 || len(sha) > 64) || strings.Trim(sha, "0123456789abcdef") != "" {
			return "", errors.New("GitHub pull request head SHA is invalid")
		}
		return fmt.Sprintf("pull_request:%d:%s", resource.Number, sha), nil
	}
	return issueBaseline(resource.Number, resource.Title, resource.Body), nil
}

// issueBaseline identifies an issue by the specification an attempt implements.
func issueBaseline(number int64, title, body string) string {
	return fmt.Sprintf("issue:%d:%x", number, sha256.Sum256([]byte(title+"\x00"+body)))
}

func hasReadyLabel(resource resourceResponse) bool {
	for _, label := range resource.Labels {
		if label.Name == "dirigent:ready" {
			return true
		}
	}
	return false
}
