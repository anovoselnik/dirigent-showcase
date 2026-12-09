package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestParentSpecChildrenCountsSubIssuesAndDeclaredParents(t *testing.T) {
	reference := func(number int, body, repository string, pr bool) map[string]any {
		issue := map[string]any{"number": number, "body": body, "repository_url": "https://api.github.com/repos/" + repository}
		if pr {
			issue["pull_request"] = map[string]any{}
		}
		return map[string]any{"event": "cross-referenced", "source": map[string]any{"type": "issue", "issue": issue}}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var value any
		switch r.URL.Path {
		case "/repos/owner/repo/issues/268/sub_issues":
			value = []any{map[string]any{"number": 269}, map[string]any{"number": 270}}
		case "/repos/owner/repo/issues/268/timeline":
			value = []any{
				map[string]any{"event": "labeled"},
				reference(270, "## Parent\n\n#268\n", "owner/repo", false),
				reference(373, "## Parent\n\nhttps://github.com/owner/repo/issues/268\n", "owner/repo", false),
				reference(380, "Follow-up to #268, not a slice of it.", "owner/repo", false),
				reference(381, "## Parent\n\n#268\n", "owner/repo", true),
				reference(382, "## Parent\n\n#268\n", "other/repo", false),
				reference(383, "## Parent\n\n#12\n", "owner/repo", false),
			}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(value)
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "read-token")
	children, err := provider.ParentSpecChildren(context.Background(), "owner/repo", 268, 2)
	if err != nil || !reflect.DeepEqual(children, []int64{269, 270, 373}) {
		t.Fatalf("parent children: %v %v", children, err)
	}
	message := (&IssueParentSpec{Number: 268, Children: children}).Error()
	if !strings.Contains(message, "parent spec with 3 child issues") || !strings.Contains(message, "Remove dirigent:ready from #268") {
		t.Fatalf("skip reason is not actionable: %q", message)
	}
}

func TestParentSpecChildrenWithoutSubIssuesReadsOnlyTheTimeline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/owner/repo/issues/12/timeline" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode([]any{})
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "read-token")
	children, err := provider.ParentSpecChildren(context.Background(), "owner/repo", 12, 0)
	if err != nil || len(children) != 0 {
		t.Fatalf("a slice was treated as a parent: %v %v", children, err)
	}
}

func TestParentSpecLookupFailureIsNotReadAsNoChildren(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "read-token")
	children, err := provider.ParentSpecChildren(context.Background(), "owner/repo", 12, 0)
	var parent *IssueParentSpec
	if err == nil || errors.As(err, &parent) || children != nil {
		t.Fatalf("lookup failure was not surfaced: %v %v", children, err)
	}
}
