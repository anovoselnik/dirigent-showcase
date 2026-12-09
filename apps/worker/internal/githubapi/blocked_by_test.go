package githubapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestBlockedByReferences(t *testing.T) {
	for name, scenario := range map[string]struct {
		body string
		want []int64
	}{
		"template section": {"## What to build\n\nSee #100.\n\n## Blocked by\n\n- #229 (reason)\n- #230, see owner/other#5\n\n## Notes\n\n- #300", []int64{229, 230}},
		"none":             {"## Blocked by\n\nNone - can start immediately", nil},
		"inline line":      {"**Blocked by:** #12 and #13", []int64{12, 13}},
		"list item":        {"- Blocked by #7", []int64{7}},
		"code fence":       {"## Blocked by\n```\n- #9\n```", nil},
		"unrelated list":   {"## Tasks\n- #44 follow-up", nil},
		"depends on only":  {"Depends on: issue:5 merged", nil},
	} {
		if got := BlockedByReferences(scenario.body); !reflect.DeepEqual(got, scenario.want) {
			t.Errorf("%s: got %v, want %v", name, got, scenario.want)
		}
	}
}

func TestMarkdownBlockedByListWithoutNativeDependenciesIsReported(t *testing.T) {
	native := []any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/issues/232/dependencies/blocked_by":
			json.NewEncoder(w).Encode(native)
		case "/repos/owner/repo/issues/229", "/repos/owner/repo/issues/231":
			json.NewEncoder(w).Encode(map[string]any{"number": 229, "state": "closed", "state_reason": "completed"})
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	provider, _ := NewIssueProvider(server.URL, "read-token")
	number := int64(232)
	target := workerapi.ResourceTarget{Repository: "owner/repo", Kind: "issue", Number: &number}
	control := &workerv1.TaskControl{DefaultBranch: "main"}
	body := "## What to build\n\nThe slice.\n\n## Blocked by\n\n- #229 (needs the schema)\n- #230 (needs the API)\n- #231\n"

	unsupported, err := provider.CheckIssuePrerequisites(context.Background(), target, body, control)
	if err != nil || !reflect.DeepEqual(unsupported, []int64{229, 230, 231}) {
		t.Fatalf("markdown list without native dependencies: %v %v", unsupported, err)
	}
	if err := provider.CheckPrerequisites(context.Background(), target, body, control); err != nil {
		t.Fatalf("markdown list must stay advisory: %v", err)
	}

	// Honoured forms cover their numbers; only the remainder is reported.
	native = []any{map[string]any{"number": 229}}
	unsupported, err = provider.CheckIssuePrerequisites(context.Background(), target, "Depends on: issue:231 succeeded\n"+body, control)
	if err != nil || !reflect.DeepEqual(unsupported, []int64{230}) {
		t.Fatalf("honoured prerequisites still reported: %v %v", unsupported, err)
	}
}
