package workerapi

import (
	"context"
	"encoding/json"
	"fmt"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func readAuthorizationBody(now time.Time) map[string]any {
	return map[string]any{"project_id": 38, "repository": "acme/widget", "repository_id": "123", "token": "ghs_read_secret",
		"expires_at": now.Add(time.Hour).Format(time.RFC3339), "permissions": map[string]any{"contents": "read", "issues": "read", "pull_requests": "read", "checks": "read", "actions": "read", "administration": "read"}}
}

func TestReadAuthorizationDoesNotFollowCredentialRedirects(t *testing.T) {
	var forwarded atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Store(true) }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	client, _ := NewClient(origin.URL, "project-secret")
	client.latestSession = &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	source := NewReadTokenSource(client, 38, "acme/widget")
	if token, err := source.Token(context.Background()); err == nil || token != "" || forwarded.Load() {
		t.Fatal("followed or accepted a credential redirect")
	}
}

func TestReadAuthorizationInvalidatesOnlyRejectedCachedToken(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body := readAuthorizationBody(now)
		body["token"] = fmt.Sprintf("read-%d", calls.Add(1))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(body)
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-secret")
	client.latestSession = &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	source := NewReadTokenSource(client, 38, "acme/widget")
	first, err := source.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	source.Invalidate("another-token")
	stillFirst, _ := source.Token(context.Background())
	if stillFirst != first || calls.Load() != 1 {
		t.Fatal("unrelated rejection discarded current authorization")
	}
	source.Invalidate(first)
	second, err := source.Token(context.Background())
	if err != nil || second == first || calls.Load() != 2 {
		t.Fatalf("replacement token=%q err=%v calls=%d", second, err, calls.Load())
	}
}

func TestReadAuthorizationRenewsOnceAcrossConcurrentReadersBeyond24Hours(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Now().UTC().Truncate(time.Second).UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/worker/v1/github/read-authorization" || r.Header.Get("Authorization") != "Bearer project-secret" {
			t.Error("incorrect broker request")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["session_id"] == nil {
			t.Error("caller supplied authority")
		}
		payload := readAuthorizationBody(now())
		payload["token"] = fmt.Sprintf("ghs_read_secret_%d", calls.Add(1))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(payload)
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-secret")
	client.latestSession = &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	source := NewReadTokenSource(client, 38, "acme/widget")
	source.now = now
	for hour := 0; hour < 28; hour++ {
		var readers sync.WaitGroup
		for range 16 {
			readers.Go(func() {
				token, err := source.Token(context.Background())
				if err != nil || token != fmt.Sprintf("ghs_read_secret_%d", hour+1) {
					t.Errorf("token renewal: %q %v", token, err)
				}
			})
		}
		readers.Wait()
		if calls.Load() != int32(hour+1) {
			t.Fatal("duplicate refresh")
		}
		clock.Add(int64(56 * time.Minute))
	}
}

func TestReadAuthorizationWaiterCanCancelDuringAnotherRefresh(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-secret")
	client.latestSession = &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	source := NewReadTokenSource(client, 38, "acme/widget")
	done := make(chan struct{})
	go func() { defer close(done); source.Token(context.Background()) }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	waiter := make(chan error, 1)
	go func() { _, err := source.Token(ctx); waiter <- err }()
	select {
	case err := <-waiter:
		if err != context.Canceled {
			t.Errorf("cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Error("cancelled reader waited for network refresh")
	}
	close(release)
	<-done
}

func TestReadAuthorizationRejectsChangedAuthorityAndDoesNotUseStaleFallback(t *testing.T) {
	for _, change := range []string{"project", "repository", "write", "admin-write", "missing-admin", "extra", "expiry", "lifetime", "denied"} {
		t.Run(change, func(t *testing.T) {
			var clock atomic.Int64
			clock.Store(time.Now().UTC().Truncate(time.Second).UnixNano())
			now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				body := readAuthorizationBody(now())
				w.Header().Set("Content-Type", "application/json")
				if calls > 1 {
					switch change {
					case "project":
						body["project_id"] = 39
					case "repository":
						body["repository"] = "acme/other"
					case "write":
						body["permissions"].(map[string]any)["contents"] = "write"
					case "admin-write":
						body["permissions"].(map[string]any)["administration"] = "write"
					case "missing-admin":
						delete(body["permissions"].(map[string]any), "administration")
					case "extra":
						body["permissions"].(map[string]any)["deployments"] = "read"
					case "expiry":
						body["expires_at"] = now().Format(time.RFC3339)
					case "lifetime":
						body["expires_at"] = now().Add(2 * time.Hour).Format(time.RFC3339)
					case "denied":
						w.WriteHeader(403)
						fmt.Fprint(w, `{}`)
						return
					}
				}
				json.NewEncoder(w).Encode(body)
			}))
			defer server.Close()
			client, _ := NewClient(server.URL, "project-secret")
			client.latestSession = &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
			source := NewReadTokenSource(client, 38, "acme/widget")
			source.now = now
			if _, err := source.Token(context.Background()); err != nil {
				t.Fatal(err)
			}
			clock.Add(int64(56 * time.Minute))
			token, err := source.Token(context.Background())
			if err == nil || token != "" || strings.Contains(err.Error(), "ghs_read_secret") {
				t.Fatalf("unsafe renewal result: %q %v", token, err)
			}
		})
	}
}

func TestReadAuthorizationReportsGitHubRejectionAsPermanentWithItsReason(t *testing.T) {
	reason := "GitHub rejected the request (HTTP 422): The permissions requested are not granted to this installation."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(422)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "github_rejected", "message": reason, "request_id": "request-1", "retryable": false}})
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, "project-secret")
	client.latestSession = &Session{client: client, response: workerv1.SessionResponse{SessionId: uuid.New()}}
	_, err := NewReadTokenSource(client, 38, "acme/widget").Token(context.Background())
	refusal, refused := Refusal(err)
	if !refused || refusal != reason {
		t.Fatalf("GitHub rejection lost its status and reason: %q %v", refusal, err)
	}
	for _, other := range []error{&APIError{Code: workerv1.TemporarilyUnavailable, Message: "GitHub authorization is temporarily unavailable", Retryable: true}, &HTTPStatusError{Status: 503}, nil} {
		if _, refused := Refusal(other); refused {
			t.Fatalf("retryable failure reported as a refusal: %v", other)
		}
	}
}
