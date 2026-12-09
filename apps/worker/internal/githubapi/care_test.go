package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestCareContextReadsLinkedSpecAndFencesBase(t *testing.T) {
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	currentBase := base
	requirements := "Required behavior"
	issueReads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("care attempted mutation")
		}
		if strings.HasPrefix(r.URL.Path, "/repos/acme/repo/issues/") {
			issueReads++
		}
		var payload any
		switch r.URL.Path {
		case "/repos/acme/repo/issues/48":
			payload = map[string]any{"number": 48, "title": "Resolved spec", "body": requirements + "\nParent spec: #30\nPlanning: #29", "state": "open"}
		case "/repos/acme/repo/issues/30":
			payload = map[string]any{"number": 30, "title": "Parent PRD", "body": "Parent constraints; incidental child #99 is not declared context", "state": "open"}
		case "/repos/acme/repo/issues/29":
			payload = map[string]any{"number": 29, "title": "Planning", "body": "Planning constraints\nParent spec: #30", "state": "open"}
		case "/repos/acme/repo/pulls/44":
			payload = map[string]any{"number": 44, "state": "open", "updated_at": "2026-09-07T00:00:00Z", "head": map[string]string{"sha": head, "ref": "feature"}, "base": map[string]string{"sha": currentBase, "ref": "main"}}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(payload)
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	number := int64(44)
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo", ObservedBaseline: "pull_request:44:" + head}
	contextText, err := observer.CareContext(context.Background(), target, "Closes #48")
	if err != nil || issueReads != 3 || !strings.Contains(contextText.Text, "Required behavior") || !strings.Contains(contextText.Text, "Parent constraints") || !strings.Contains(contextText.Text, "Planning constraints") || len(contextText.References) != 3 {
		t.Fatalf("context %+v err=%v", contextText, err)
	}
	requirements = "New acceptance criterion"
	revised, err := observer.CareContext(context.Background(), target, "Closes #48")
	if err != nil || revised.RequirementsDigest == contextText.RequirementsDigest {
		t.Fatalf("changed issue requirements kept identity: %v", err)
	}
	if err := observer.RevalidateCare(context.Background(), target, head, base); err != nil {
		t.Fatal(err)
	}
	currentBase = strings.Repeat("c", 40)
	if err := observer.RevalidateCare(context.Background(), target, head, base); err == nil {
		t.Fatal("base drift was accepted")
	}
}

func TestDeclaredSpecLinksRejectUnsupportedSourcesAndIgnoreIncidentalMentions(t *testing.T) {
	for _, fixture := range []struct {
		body  string
		root  bool
		count int
		valid bool
	}{
		{"Closes #48", true, 1, true},
		{"## Parent\n\nhttps://github.com/acme/repo/issues/30", false, 1, true},
		{"Parent PRD: #30\nPlanning: #29", false, 2, true},
		{"## Planning\n\n- #29\n- #30\n\n## Other\nIncidental #99", false, 2, true},
		{"Incidental child #99 and specification prose", false, 0, true},
		{"Planning: https://example.com/private-plan", false, 0, false},
		{"Planning: #29 and https://example.com/missing-plan", false, 0, false},
		{"Planning: [plan](docs/plan.md)", false, 0, false},
	} {
		refs, err := declaredSpecLinks(fixture.body, "acme", "repo", fixture.root)
		if (err == nil) != fixture.valid || err == nil && len(refs) != fixture.count {
			t.Fatalf("body=%q refs=%v err=%v", fixture.body, refs, err)
		}
	}
}

func TestCareContextBoundsSpecificationBytes(t *testing.T) {
	for _, fixture := range []struct {
		name, spec string
		wantError  bool
	}{
		{"large specification", strings.Repeat("s", 44<<10), false},
		{"oversized specification bundle", strings.Repeat("s", 48<<10), true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/repo/issues/48":
					json.NewEncoder(w).Encode(map[string]any{"number": 48, "title": "Parent", "body": fixture.spec, "state": "open"})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			observer, _ := NewObserver(server.URL, "read-only")
			number := int64(44)
			result, err := observer.CareContext(context.Background(), workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo"}, "Closes #48")
			if fixture.wantError {
				if !errors.Is(err, ErrIncompleteCareSpec) || result.Text != "" {
					t.Fatalf("expected closed failure, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var payload struct {
				Issues []specIssue `json:"resolved_issues"`
			}
			if err := json.Unmarshal([]byte(result.Text), &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.Issues) != 1 || payload.Issues[0].Body != fixture.spec || len(result.Text) > 48<<10 {
				t.Fatal("specification truncated or budget exceeded")
			}
		})
	}
}

func TestCareContextBoundsLinkedReadsAndFailsClosed(t *testing.T) {
	for _, fixture := range []struct {
		name, body string
		reads      int
	}{
		{"depth", "Closes #1", 4},
		{"count", "Planning: #1 #2 #3 #4 #5 #6 #7 #8 #9", 8},
		{"unsupported nested", "Closes #1", 1},
		{"cycle", "Closes #1", 2},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || !strings.HasPrefix(r.URL.Path, "/repos/acme/repo/issues/") {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
					return
				}
				reads++
				number, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/repos/acme/repo/issues/"))
				body := "Constraints"
				switch fixture.name {
				case "depth":
					body = fmt.Sprintf("Parent: #%d", number+1)
				case "unsupported nested":
					body = "Planning: #2 and [required design](docs/design.md)"
				case "cycle":
					body = fmt.Sprintf("Parent: #%d", 3-number)
				}
				json.NewEncoder(w).Encode(map[string]any{"number": number, "title": "Source", "body": body, "state": "open"})
			}))
			defer server.Close()
			observer, _ := NewObserver(server.URL, "read-only")
			number := int64(44)
			result, err := observer.CareContext(context.Background(), workerapi.ResourceTarget{Kind: "pull_request", Number: &number, Repository: "acme/repo"}, fixture.body)
			if !errors.Is(err, ErrIncompleteCareSpec) || result.Text != "" || reads != fixture.reads {
				t.Fatalf("result=%+v err=%v reads=%d want=%d", result, err, reads, fixture.reads)
			}
		})
	}
}

func TestCareFinalFenceRejectsRemovedWatchLabel(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	watched := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		labels := []map[string]string{}
		if watched {
			labels = append(labels, map[string]string{"name": "dirigent:watch"})
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "labels": labels, "head": map[string]string{"sha": head, "ref": "feature/fix"}, "base": map[string]string{"sha": base, "ref": "main"}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: pointer(int64(61)), Repository: "acme/repo", WatchedBranch: "feature/fix", ObservedBaseline: "pull_request:61:" + head}
	if err := observer.RevalidateCare(context.Background(), target, head, base); err != nil {
		t.Fatal(err)
	}
	watched = false
	if err := observer.RevalidateCare(context.Background(), target, head, base); !errors.Is(err, ErrStaleResource) {
		t.Fatalf("removed label accepted at final fence: %v", err)
	}
}

func TestCareRevalidatesAuthoritativeIssueAfterDescriptionChanges(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	body := "Edited description\n\nCloses owner/repo#48"
	linked := int64(48)
	queried := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer renewable-read" {
			t.Error("care did not use renewable read authorization")
		}
		switch r.URL.Path {
		case "/repos/owner/repo/pulls/91":
			json.NewEncoder(w).Encode(map[string]any{"number": 91, "state": "open", "updated_at": "2026-09-07T00:00:00Z", "head": map[string]string{"sha": head, "ref": "feature-999"}, "base": map[string]string{"sha": base, "ref": "main"}})
		case "/graphql":
			queried++
			json.NewEncoder(w).Encode(issueLinkResponse(body, "main", "owner/repo", linked))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "unused")
	observer.revalidator.tokenSource = testReadTokenSource{token: func(context.Context) (string, error) { return "renewable-read", nil }}
	number, origin := int64(91), int64(48)
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: &number, OriginatingIssueNumber: &origin, Repository: "owner/repo", ObservedBaseline: "pull_request:91:" + head}
	if err := observer.RevalidateCare(context.Background(), target, head, base); err != nil {
		t.Fatal(err)
	}
	body = "Human removed the closing reference"
	if err := observer.RevalidateCareHead(context.Background(), target, head, base); err == nil {
		t.Fatal("care accepted removed closing line")
	}
	body = "Closes owner/repo#48"
	linked = 999
	if err := observer.RevalidateCare(context.Background(), target, head, base); err == nil {
		t.Fatal("care accepted inferred branch issue")
	}
	target.OriginatingIssueNumber = nil
	if err := observer.RevalidateCare(context.Background(), target, head, base); err != nil {
		t.Fatal("unrelated adopted PR required invented issue link", err)
	}
	if queried != 3 {
		t.Fatalf("queries=%d", queried)
	}
}
