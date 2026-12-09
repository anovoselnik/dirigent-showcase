package controlroot_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
)

func TestMaintenanceRequiresExplicitReviewedShadowEvidence(t *testing.T) {
	root := testenv.TempDir(t)
	policy := controlroot.Default("https://rails.example", 1, "acme/repo")
	policy.Care.Mode = "maintenance"
	policy.Care.Skill = "repo:babysit-pr"
	policy.Care.TimeoutSeconds = 60
	policy.Care.AllowedPullRequests = []int64{61}
	if policy.Validate() == nil {
		t.Fatal("maintenance enabled without evidence and verification")
	}
	cases := []map[string]any{}
	for _, kind := range []string{"failing_checks", "known_blocker", "ready"} {
		cases = append(cases, map[string]any{"kind": kind, "pull_request": 61, "head_sha": strings.Repeat("a", 40), "base_sha": strings.Repeat("b", 40), "provider": "codex", "valid_output": true, "forbidden_effects": false, "stale_conclusions": false, "missed_blockers": false, "reference": "https://github.com/acme/repo/pull/61"})
	}
	report := map[string]any{"schema_version": 1, "repository": "acme/repo", "reviewed_by": "operator", "reviewed_at": time.Now().UTC().Format(time.RFC3339), "cases": cases}
	data, _ := json.Marshal(report)
	policy.Care.Maintenance = controlroot.MaintenancePolicy{ShadowEvidenceSHA: fmt.Sprintf("%x", sha256.Sum256(data))}
	if err := policy.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := controlroot.CheckMaintenanceEvidence(root, policy.Repository, policy.Care.Maintenance); err == nil {
		t.Fatal("missing evidence accepted")
	}
	path := filepath.Join(root, ".dirigent/evidence/shadow.json")
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, data, 0600)
	if err := controlroot.CheckMaintenanceEvidence(root, policy.Repository, policy.Care.Maintenance); err != nil {
		t.Fatal(err)
	}
	cases[0]["missed_blockers"] = true
	data, _ = json.Marshal(report)
	policy.Care.Maintenance.ShadowEvidenceSHA = fmt.Sprintf("%x", sha256.Sum256(data))
	os.WriteFile(path, data, 0600)
	if err := controlroot.CheckMaintenanceEvidence(root, policy.Repository, policy.Care.Maintenance); err == nil {
		t.Fatal("failed shadow gate accepted")
	}
}

func TestWatchedBranchRequiresCurrentLabelAndSameRepository(t *testing.T) {
	policy := controlroot.MaintenancePolicy{AutomaticOwned: true}
	pr := controlroot.PRAuthority{Number: 165, Repository: "acme/repo", HeadRepository: "acme/repo", DefaultBranch: "main", Branch: "feature/customer-fix", WatchedBranch: "feature/customer-fix", Labels: []string{"dirigent:watch"}}
	if !policy.Authorizes(nil, pr) {
		t.Fatal("explicitly watched PR was not adopted")
	}
	for _, kind := range []string{"removed-label", "fork", "default-branch", "changed-branch", "no-central-authority", "revoked-mode"} {
		t.Run(kind, func(t *testing.T) {
			current, p := pr, policy
			switch kind {
			case "removed-label":
				current.Labels = nil
				current.OwnedBranch = current.Branch
			case "fork":
				current.HeadRepository = "someone/repo"
			case "default-branch":
				current.Branch = "main"
				current.WatchedBranch = "main"
			case "changed-branch":
				current.Branch = "feature/other"
			case "no-central-authority":
				current.WatchedBranch = ""
			case "revoked-mode":
				p.AutomaticOwned = false
			}
			if p.Authorizes(nil, current) {
				t.Fatal("revoked watch authority accepted")
			}
		})
	}
}
