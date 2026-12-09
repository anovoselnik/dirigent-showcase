package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestIndependentTargetRefFencesUpdateAndReadiness(t *testing.T) {
	for _, mode := range []string{"stale-pr-base", "target-moved", "retargeted", "linear-protection", "force-protection", "policy-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			head, base, stale := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			policy := controlroot.BranchUpdatePolicy{Strategy: "merge"}
			if mode == "force-protection" {
				policy.Strategy = "rebase"
				policy.OwnedPullRequests = []int64{61}
			}
			target := workerapi.ResourceTarget{Kind: "pull_request", Number: pointer(int64(61)), Repository: "acme/repo", DefaultBranch: "main", ObservedBaseline: "pull_request:61:" + head, BaseRef: "release/next", BaseSHA: base, BranchUpdatePolicy: policy.Fingerprint(), BranchOwned: true, BranchUpdateAllowed: true}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// GitHub decodes each URL segment once. A literal %2F in Path
				// means the client sent %252F and looked up a nonexistent branch.
				if strings.Contains(r.URL.Path, "%2F") {
					http.NotFound(w, r)
					return
				}
				switch {
				case strings.Contains(r.URL.Path, "/git/ref/heads/"):
					current := base
					if mode == "target-moved" {
						current = stale
					}
					json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": current}})
				case strings.Contains(r.URL.Path, "/protection"):
					json.NewEncoder(w).Encode(map[string]any{"required_linear_history": map[string]bool{"enabled": mode == "linear-protection"}, "allow_force_pushes": map[string]bool{"enabled": false}})
				case strings.Contains(r.URL.Path, "/rules/branches/"):
					w.Write([]byte("[]"))
				case strings.Contains(r.URL.Path, "/branches/"):
					json.NewEncoder(w).Encode(map[string]bool{"protected": strings.Contains(mode, "protection")})
				default:
					ref := target.BaseRef
					if mode == "retargeted" {
						ref = "release/other"
					}
					// PR metadata intentionally reports yesterday's base in every case.
					json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "head": map[string]any{"sha": head, "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": stale, "ref": ref, "repo": map[string]string{"full_name": "acme/repo"}}})
				}
			}))
			defer server.Close()
			provider := &MaintenanceProvider{Root: server.URL, BranchUpdate: policy, AllowedPullRequests: []int64{61}}
			m := workerapi.Maintenance{UpdateStrategy: policy.Strategy, UpdatePolicy: policy.Fingerprint(), BaseRef: target.BaseRef, BaseSHA: base, ExpectedHead: head, Branch: "dirigent/issue-61"}
			if mode == "policy-mismatch" {
				target.BranchUpdatePolicy = strings.Repeat("e", 64)
			}
			err := provider.BranchUpdatePreflight(context.Background(), target, m, "fixture")
			if mode == "stale-pr-base" {
				if err != nil {
					t.Fatal("trusted stale PR base instead of actual ref", err)
				}
			} else if err == nil {
				t.Fatal("unsafe update passed preflight")
			}
			observer, err := NewObserver(server.URL, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			err = observer.RevalidateCare(context.Background(), target, head, base)
			if mode == "target-moved" || mode == "retargeted" {
				if !errors.Is(err, ErrStaleResource) {
					t.Fatalf("stale readiness %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAppliedUpdateInspectionIgnoresTargetMovementButMutationDoesNot(t *testing.T) {
	head, published, base, moved := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	policy := controlroot.BranchUpdatePolicy{Strategy: "merge"}
	target := workerapi.ResourceTarget{Kind: "pull_request", Number: pointer(int64(61)), Repository: "acme/repo", DefaultBranch: "main", BaseRef: "main", BaseSHA: base}
	actualHead := published
	identity := "acme/repo"
	refReads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/git/ref/") {
			refReads++
			json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": moved}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "head": map[string]any{"sha": actualHead, "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": identity}}, "base": map[string]any{"sha": moved, "ref": "main", "repo": map[string]string{"full_name": "acme/repo"}}})
	}))
	defer server.Close()
	provider := &MaintenanceProvider{Root: server.URL, AllowedPullRequests: []int64{61}}
	m := workerapi.Maintenance{UpdateStrategy: "merge", UpdatePolicy: policy.Fingerprint(), BaseRef: "main", BaseSHA: base, ExpectedHead: head, HeadSHA: published, Branch: "dirigent/issue-61", Body: "Verified branch update", ShadowEvidenceSHA: strings.Repeat("e", 64)}
	provider.Policy.ShadowEvidenceSHA = m.ShadowEvidenceSHA
	if err := provider.Verify(context.Background(), target, m, "github-commit:"+published, "intent", "token"); err != nil {
		t.Fatal(err)
	}
	if refReads != 0 {
		t.Fatal("read-only verification fetched the moving target")
	}
	identity = "fork/repo"
	if err := provider.Verify(context.Background(), target, m, "github-commit:"+published, "intent", "token"); err == nil {
		t.Fatal("inspection accepted changed repository identity")
	}
	identity = "acme/repo"
	actualHead = head
	auth := workerapi.EffectAuthorization{Token: "token", Repository: target.Repository, Permission: "update:write", ExpiresAt: time.Now().Add(time.Minute)}
	if err := provider.RecheckMaintenance(context.Background(), target, m, auth); !errors.Is(err, ErrStaleResource) {
		t.Fatalf("mutation accepted moved target: %v", err)
	}
	if refReads != 1 {
		t.Fatalf("mutation did not read current target: %d", refReads)
	}
}
