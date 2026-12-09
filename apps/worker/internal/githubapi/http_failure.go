package githubapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

const (
	maximumFailureBodyBytes      = 64 << 10
	maximumFailureMessageRunes   = 200
	maximumFailurePermissionSize = 120
)

// HTTPFailure retains a bounded, redacted cause: status, method, templated
// endpoint and GitHub's short error message. It never retains tokens, request
// bodies, query strings or raw provider output.
type HTTPFailure struct {
	Status    int
	Transient bool
	Method    string
	// Endpoint is templated, for example repos/{owner}/{repo}/pulls/{number}.
	Endpoint string
	// Message is GitHub's JSON error message, bounded and redacted.
	Message string
	// Permission is the GitHub App permission GitHub reports the request needs.
	Permission string
}

func (e *HTTPFailure) Error() string {
	return "GitHub request failed: " + e.Cause()
}

// Cause describes the failed request for task outcomes and local diagnostics.
func (e *HTTPFailure) Cause() string {
	cause := fmt.Sprintf("status %d", e.Status)
	if e.Endpoint != "" {
		cause = fmt.Sprintf("%s %s returned HTTP %d", e.Method, e.Endpoint, e.Status)
	}
	if e.Message != "" {
		cause += ": " + e.Message
	}
	if e.Permission != "" {
		cause += " (requires " + e.Permission + ")"
	}
	return cause
}

// RateLimited reports a primary or secondary GitHub rate limit.
func (e *HTTPFailure) RateLimited() bool {
	return e.Status == http.StatusTooManyRequests || e.Status == http.StatusForbidden && e.Transient
}

func (e *HTTPFailure) Unwrap() error {
	if e.Transient && (e.Status == 403 || e.Status == 429) {
		return &workerapi.RetryableProviderError{Err: errors.New(e.Error())}
	}
	return nil
}

// newHTTPFailure classifies a GitHub response relative to its API root. Only
// non-success responses are decoded, and only their short JSON message is kept.
func newHTTPFailure(root *url.URL, response *http.Response) *HTTPFailure {
	failure := &HTTPFailure{Status: response.StatusCode}
	token := ""
	if request := response.Request; request != nil {
		failure.Method = request.Method
		failure.Endpoint = templateEndpoint(root, request.URL)
		token = strings.TrimSpace(strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer "))
	}
	if response.StatusCode >= http.StatusMultipleChoices && response.Body != nil {
		var body struct {
			Message string `json:"message"`
		}
		data, _ := io.ReadAll(io.LimitReader(response.Body, maximumFailureBodyBytes))
		if json.Unmarshal(data, &body) == nil {
			failure.Message = boundedFailureText(body.Message, token)
		}
		failure.Permission = acceptedPermissions(response.Header.Get("X-Accepted-GitHub-Permissions"))
	}
	status := response.StatusCode
	secondary := status == http.StatusForbidden && (response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(failure.Message), "rate limit"))
	failure.Transient = status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError || secondary
	return failure
}

var failureSecretPattern = regexp.MustCompile(`(?i)(?:bearer\s+\S+|(?:dgm_v1_|gh[pousr]_|github_pat_|v1\.)[a-z0-9_\-]+|(?:token|password|secret|api_key)\s*[=:]\s*[^\s,;]+|https?://\S+)`)

// boundedFailureText keeps one printable line of provider text without secrets.
func boundedFailureText(value, token string) string {
	if token != "" {
		value = strings.ReplaceAll(value, token, "[REDACTED]")
	}
	value = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(value, ""))
	value = failureSecretPattern.ReplaceAllString(strings.Join(strings.Fields(value), " "), "[REDACTED]")
	if runes := []rune(value); len(runes) > maximumFailureMessageRunes {
		value = string(runes[:maximumFailureMessageRunes-1]) + "…"
	}
	return value
}

// acceptedPermissions keeps GitHub's permission names such as "checks=read".
func acceptedPermissions(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > maximumFailurePermissionSize || strings.Trim(value, "abcdefghijklmnopqrstuvwxyz_=;, ") != "" {
		return ""
	}
	return value
}

var endpointWords = map[string]bool{
	"access_tokens": true, "actions": true, "annotations": true, "app": true, "attempts": true, "blocked_by": true,
	"branches": true, "check-runs": true, "check-suites": true, "collaborators": true, "comments": true, "commits": true,
	"compare": true, "contents": true, "dependencies": true, "events": true, "git": true, "graphql": true, "heads": true,
	"installation": true, "installations": true, "issues": true, "jobs": true, "labels": true, "logs": true, "merge": true,
	"merges": true, "permission": true, "protection": true, "pulls": true, "reactions": true, "ref": true, "refs": true,
	"repos": true, "requested_reviewers": true, "rerun": true, "rerun-failed-jobs": true, "reviews": true, "rules": true,
	"runs": true, "status": true, "statuses": true, "timeline": true, "update-branch": true, "user": true,
}

// templateEndpoint replaces owner, repository, numbers, SHAs, refs and names so
// the endpoint identifies the request shape without repository content.
func templateEndpoint(root *url.URL, target *url.URL) string {
	if target == nil {
		return ""
	}
	path := target.EscapedPath()
	if root != nil {
		// Signed storage redirects carry their own credentials; never echo them.
		if target.Host != "" && root.Host != "" && target.Host != root.Host {
			return "{redirect}"
		}
		path = strings.TrimPrefix(path, strings.TrimSuffix(root.EscapedPath(), "/"))
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	templated := make([]string, 0, len(segments))
	previous := ""
	for index, segment := range segments {
		value := segment
		switch {
		case index == 1 && segments[0] == "repos":
			value = "{owner}"
		case index == 2 && segments[0] == "repos":
			value = "{repo}"
		case endpointWords[segment]:
		case isDecimal(segment):
			switch previous {
			case "issues", "pulls":
				value = "{number}"
			case "attempts":
				value = "{attempt}"
			default:
				value = "{id}"
			}
		case isHexSHA(segment):
			value = "{sha}"
		default:
			switch previous {
			case "compare":
				value = "{basehead}"
			case "labels":
				value = "{name}"
			case "branches":
				value = "{branch}"
			default:
				value = "{ref}"
			}
		}
		// Branch names may span several segments; keep one placeholder.
		if value == "{ref}" && len(templated) > 0 && (templated[len(templated)-1] == "{ref}" || templated[len(templated)-1] == "{branch}") {
			continue
		}
		templated = append(templated, value)
		previous = segment
	}
	return strings.Join(templated, "/")
}

func isDecimal(value string) bool {
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}

func isHexSHA(value string) bool {
	return len(value) >= 40 && len(value) <= 64 && strings.Trim(strings.ToLower(value), "0123456789abcdef") == ""
}
