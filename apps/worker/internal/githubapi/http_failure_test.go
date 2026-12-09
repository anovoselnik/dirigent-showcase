package githubapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestHTTPFailureKeepsBoundedCauseForEachStatus(t *testing.T) {
	for _, fixture := range []struct {
		name        string
		status      int
		headers     map[string]string
		body        string
		transient   bool
		rateLimited bool
		message     string
		permission  string
	}{
		{name: "unauthorized", status: 401, body: `{"message":"Bad credentials"}`, message: "Bad credentials"},
		{name: "forbidden", status: 403, headers: map[string]string{"X-Accepted-GitHub-Permissions": "checks=read"}, body: `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest"}`, message: "Resource not accessible by integration", permission: "checks=read"},
		{name: "not found", status: 404, body: `{"message":"Not Found"}`, message: "Not Found"},
		{name: "unprocessable", status: 422, body: `{"message":"Validation Failed","errors":[{"field":"body"}]}`, message: "Validation Failed"},
		{name: "rate limited", status: 429, headers: map[string]string{"Retry-After": "1"}, body: `{"message":"API rate limit exceeded"}`, transient: true, rateLimited: true, message: "API rate limit exceeded"},
		{name: "secondary rate limit", status: 403, body: `{"message":"You have exceeded a secondary rate limit"}`, transient: true, rateLimited: true, message: "You have exceeded a secondary rate limit"},
		{name: "server error", status: 502, body: `<html>bad gateway</html>`, transient: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
				for key, value := range fixture.headers {
					response.Header().Set(key, value)
				}
				response.WriteHeader(fixture.status)
				_, _ = response.Write([]byte(fixture.body))
			}))
			defer server.Close()
			revalidator, err := NewRevalidator(server.URL+"/api/v3", "read-only")
			if err != nil {
				t.Fatal(err)
			}
			var annotations []checkAnnotation
			err = revalidator.getWithQuery(context.Background(), []string{"repos", "acme", "private-repo", "check-runs", "4242", "annotations"}, nil, &annotations)
			var failure *HTTPFailure
			if !errors.As(err, &failure) {
				t.Fatalf("error = %v", err)
			}
			if failure.Status != fixture.status || failure.Method != "GET" || failure.Endpoint != "repos/{owner}/{repo}/check-runs/{id}/annotations" ||
				failure.Message != fixture.message || failure.Permission != fixture.permission || failure.Transient != fixture.transient || failure.RateLimited() != fixture.rateLimited {
				t.Fatalf("failure = %+v", failure)
			}
			if cause := failure.Cause(); !strings.Contains(failure.Error(), "GET repos/{owner}/{repo}/check-runs/{id}/annotations returned HTTP") || strings.Contains(cause, "acme") || strings.Contains(cause, "4242") || strings.Contains(cause, "docs.github.com") || strings.Contains(cause, "html") {
				t.Fatalf("cause = %q", cause)
			}
		})
	}
}

func TestHTTPFailureRedactsCredentialsAndRawProviderOutput(t *testing.T) {
	const token = "ghs_installationSecret123"
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("X-Accepted-GitHub-Permissions", "checks=read; token="+token)
		response.WriteHeader(http.StatusForbidden)
		_, _ = response.Write([]byte(`{"message":"denied for ` + token + ` and github_pat_otherSecret\nBearer abc.def at https://example.test/?sig=signed ` + strings.Repeat("x", 400) + `","raw_output":"provider-only-detail"}`))
	}))
	defer server.Close()
	provider, err := NewIssueProvider(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	var issue struct{}
	_, err = provider.request(context.Background(), "POST", "/repos/acme/repo/issues/7/labels?secret=query", token, map[string]string{"body": "request-body-secret"}, &issue)
	var failure *HTTPFailure
	if !errors.As(err, &failure) || failure.Status != http.StatusForbidden || failure.Method != "POST" || failure.Endpoint != "repos/{owner}/{repo}/issues/{number}/labels" {
		t.Fatalf("failure = %+v err = %v", failure, err)
	}
	text := err.Error()
	for _, leaked := range []string{token, "installationSecret", "github_pat_otherSecret", "abc.def", "sig=signed", "request-body-secret", "provider-only-detail", "secret=query", "acme", "\n"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("failure leaked %q: %s", leaked, text)
		}
	}
	if failure.Permission != "" || len([]rune(failure.Message)) > maximumFailureMessageRunes || !strings.HasPrefix(failure.Message, "denied for [REDACTED]") {
		t.Fatalf("unbounded or unredacted failure: %+v", failure)
	}
}

func TestHTTPFailureReportsWritesAndCILogReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch {
		case strings.HasSuffix(request.URL.Path, "/comments"):
			response.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = response.Write([]byte(`{"message":"Validation Failed"}`))
		case strings.HasSuffix(request.URL.Path, "/jobs"):
			_, _ = response.Write([]byte(`{"jobs":[{"id":77,"head_sha":"` + strings.Repeat("b", 40) + `","conclusion":"failure"}]}`))
		default:
			response.WriteHeader(http.StatusForbidden)
			_, _ = response.Write([]byte(`{"message":"Must have admin rights to Repository."}`))
		}
	}))
	defer server.Close()
	executor, err := NewCommentExecutor(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	number := int64(65)
	_, err = executor.CreateComment(context.Background(), workerapi.CommentMutation{
		Target: workerapi.ResourceTarget{Repository: "acme/effects", Kind: "issue", Number: &number},
		Body:   "Question\n\n<!-- dirigent-effect:33333333-3333-4333-8333-333333333333 -->",
		Authorization: workerapi.EffectAuthorization{
			Token: "intent-token", ExpiresAt: time.Now().Add(time.Minute), Repository: "acme/effects", Permission: "issues:write",
		},
	})
	var definite *workerapi.DefiniteProviderError
	var failure *HTTPFailure
	if !errors.As(err, &definite) || !errors.As(err, &failure) || failure.Endpoint != "repos/{owner}/{repo}/issues/{number}/comments" || failure.Method != "POST" || failure.Message != "Validation Failed" {
		t.Fatalf("write failure = %+v err = %v", failure, err)
	}

	target := workerapi.ResourceTarget{Repository: "acme/effects", Kind: "pull_request", Number: &number}
	run := workflowRun{ID: 9, Attempt: 1, HeadSHA: strings.Repeat("b", 40)}
	logs, err := (&MaintenanceProvider{Root: server.URL}).failedJobLogs(context.Background(), target, run, "read-only", 3)
	if logs != nil || !errors.As(err, &failure) || failure.Status != http.StatusForbidden || failure.Endpoint != "repos/{owner}/{repo}/actions/jobs/{id}/logs" || failure.Message != "Must have admin rights to Repository." {
		t.Fatalf("log failure = %+v err = %v", failure, err)
	}
}

func TestTemplateEndpointNeverEchoesRepositoryContent(t *testing.T) {
	root, _ := url.Parse("https://api.github.com")
	for path, want := range map[string]string{
		"/repos/acme/repo/pulls/12":                            "repos/{owner}/{repo}/pulls/{number}",
		"/repos/acme/repo/git/ref/heads/feature%2Fsecret-name": "repos/{owner}/{repo}/git/ref/heads/{ref}",
		"/repos/acme/repo/branches/feature/secret/protection":  "repos/{owner}/{repo}/branches/{branch}/protection",
		"/repos/acme/repo/commits/" + strings.Repeat("a", 40):  "repos/{owner}/{repo}/commits/{sha}",
		"/repos/acme/repo/compare/main...feature":              "repos/{owner}/{repo}/compare/{basehead}",
		"/repos/acme/repo/labels/dirigent:watch":               "repos/{owner}/{repo}/labels/{name}",
		"/repos/acme/repo/actions/runs/9/attempts/2/jobs":      "repos/{owner}/{repo}/actions/runs/{id}/attempts/{attempt}/jobs",
		"/repos/acme/repo/actions/runs/9/rerun-failed-jobs":    "repos/{owner}/{repo}/actions/runs/{id}/rerun-failed-jobs",
		"/graphql": "graphql",
	} {
		target, _ := url.Parse("https://api.github.com" + path)
		if got := templateEndpoint(root, target); got != want {
			t.Fatalf("%s templated as %s, want %s", path, got, want)
		}
	}
	redirect, _ := url.Parse("https://storage.example/logs/secret?sig=1")
	if got := templateEndpoint(root, redirect); got != "{redirect}" {
		t.Fatalf("redirect templated as %s", got)
	}
}
