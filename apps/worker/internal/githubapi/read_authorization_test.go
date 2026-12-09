package githubapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

type testReadTokenSource struct {
	token      func(context.Context) (string, error)
	invalidate func(string)
}

func (source testReadTokenSource) Token(ctx context.Context) (string, error) {
	return source.token(ctx)
}

func (source testReadTokenSource) Invalidate(token string) {
	if source.invalidate != nil {
		source.invalidate(token)
	}
}

func TestObserverObtainsCurrentReadTokenForEachRequest(t *testing.T) {
	var minted, received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != fmt.Sprintf("Bearer read-%d", received.Add(1)) {
			t.Error("observer reused stale read access")
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	observer, err := NewObserverWithTokenSource(server.URL, testReadTokenSource{token: func(context.Context) (string, error) { return fmt.Sprintf("read-%d", minted.Add(1)), nil }})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var body map[string]any
		if err := observer.revalidator.get(context.Background(), []string{"repos", "acme", "widget"}, &body); err != nil {
			t.Fatal(err)
		}
	}
	if received.Load() != 2 || minted.Load() != 2 {
		t.Fatal("missing current authority lookup")
	}
}

func TestObserverDoesNotForwardReadAccessToRedirects(t *testing.T) {
	var forwarded atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Store(true) }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer origin.Close()
	observer, _ := NewObserverWithTokenSource(origin.URL, testReadTokenSource{token: func(context.Context) (string, error) { return "ghs_read", nil }})
	var body map[string]any
	if err := observer.revalidator.get(context.Background(), []string{"repos", "acme", "widget"}, &body); err == nil || forwarded.Load() {
		t.Fatal("followed credential redirect")
	}
}

func TestObserverRefreshesReadAuthorizationRejectedByGitHub(t *testing.T) {
	var current atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer stale" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	source := testReadTokenSource{
		token: func(context.Context) (string, error) {
			if current.Load() == 0 {
				return "stale", nil
			}
			return "fresh", nil
		},
		invalidate: func(token string) {
			if token != "stale" {
				t.Errorf("invalidated %q", token)
			}
			current.Store(1)
		},
	}
	observer, err := NewObserverWithTokenSource(server.URL, source)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := observer.revalidator.get(context.Background(), []string{"repos", "acme", "widget"}, &body); err != nil {
		t.Fatal(err)
	}
}

func TestIssueProviderDoesNotForwardAuthorityToRedirects(t *testing.T) {
	var forwarded atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Store(true) }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	provider, _ := NewIssueProvider(origin.URL, "ghs_read")
	if _, err := provider.request(context.Background(), http.MethodGet, "/repos/acme/widget/issues/1", "ghs_read", nil, nil); err == nil || forwarded.Load() {
		t.Fatal("issue provider followed credential redirect")
	}
}
