package githubapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestCommentExecutorRechecksMutatesAndRecoversByStableMarker(t *testing.T) {
	requests := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests = append(requests, request.Method+" "+request.URL.Path+" "+request.Header.Get("Authorization"))
		response.Header().Set("Content-Type", "application/json")
		switch request.Method + " " + request.URL.Path {
		case "GET /repos/acme/effects/issues/65":
			_, _ = response.Write([]byte(`{"number":65,"state":"open","title":"Implement","body":"Bounded spec","updated_at":"2026-09-04T09:00:00Z","labels":[{"name":"dirigent:ready"}]}`))
		case "POST /repos/acme/effects/issues/65/comments":
			_, _ = response.Write([]byte(`{"id":7654,"node_id":"IC_7654"}`))
		case "GET /repos/acme/effects/issues/65/comments":
			_, _ = response.Write([]byte(`[{"id":7654,"body":"Question\n\n<!-- dirigent-effect:33333333-3333-4333-8333-333333333333 -->"}]`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()

	executor, err := NewCommentExecutor(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	target := workerapi.ResourceTarget{
		Repository: "acme/effects", Kind: "issue", Number: pointer(int64(65)),
		ObservedBaseline: "issue:65:a2fa096cd7ce7c3204700dbaa70417b49fd935f33daf642199ea7aa6a959b01e",
	}
	authorization := workerapi.EffectAuthorization{
		Token: "intent-token", ExpiresAt: time.Now().Add(time.Minute), Repository: "acme/effects", Permission: "issues:write",
	}
	if err := executor.Recheck(context.Background(), target, authorization); err != nil {
		t.Fatal(err)
	}
	identity, err := executor.CreateComment(context.Background(), workerapi.CommentMutation{
		Target: target, Body: "Question\n\n<!-- dirigent-effect:33333333-3333-4333-8333-333333333333 -->", Authorization: authorization,
	})
	if err != nil || identity != "github-comment:7654" {
		t.Fatalf("identity=%q err=%v", identity, err)
	}
	recovered, found, err := executor.FindComment(context.Background(), workerapi.CommentInspection{
		Target: target, Marker: "<!-- dirigent-effect:33333333-3333-4333-8333-333333333333 -->",
		Authorization: workerapi.EffectAuthorization{
			Token: "short-lived-recovery-token", ExpiresAt: time.Now().Add(time.Minute),
			Repository: "acme/effects", Permission: "issues:read",
		},
	})
	if err != nil || !found || recovered != identity {
		t.Fatalf("identity=%q found=%v err=%v", recovered, found, err)
	}
	joined := strings.Join(requests, "\n")
	if !strings.Contains(joined, "GET /repos/acme/effects/issues/65 Bearer intent-token") ||
		!strings.Contains(joined, "POST /repos/acme/effects/issues/65/comments Bearer intent-token") ||
		!strings.Contains(joined, "GET /repos/acme/effects/issues/65/comments Bearer short-lived-recovery-token") {
		t.Fatalf("unexpected authorization boundaries:\n%s", joined)
	}
}

func TestCommentExecutorClassifiesOnlyConclusiveProviderRejectionsAsDefinite(t *testing.T) {
	for _, testCase := range []struct {
		status       int
		wantDefinite bool
	}{
		{status: http.StatusForbidden, wantDefinite: true},
		{status: http.StatusInternalServerError, wantDefinite: false},
	} {
		t.Run(http.StatusText(testCase.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
				response.WriteHeader(testCase.status)
				_, _ = response.Write([]byte(`{"message":"provider response"}`))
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
					Token: "intent-token", ExpiresAt: time.Now().Add(time.Minute),
					Repository: "acme/effects", Permission: "issues:write",
				},
			})
			var definite *workerapi.DefiniteProviderError
			if errors.As(err, &definite) != testCase.wantDefinite {
				t.Fatalf("error=%#v definite=%v", err, definite)
			}
		})
	}
}
