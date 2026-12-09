package controlroot

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type MaintenancePolicy struct {
	AutomaticOwned    bool     `toml:"-"`
	ShadowEvidenceSHA string   `toml:"shadow_evidence_sha256"`
	Authors           []string `toml:"authors,omitempty"`
	Labels            []string `toml:"labels,omitempty"`
	Branches          []string `toml:"branches,omitempty"`
	BotLogins         []string `toml:"bot_logins,omitempty"`
}

func (p MaintenancePolicy) Validate() error {
	validEvidence := regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(p.ShadowEvidenceSHA) || (p.AutomaticOwned && p.ShadowEvidenceSHA == "")
	if !validEvidence {
		return errors.New("maintenance requires a reviewed shadow evidence SHA256")
	}
	for _, list := range [][]string{p.Authors, p.Labels, p.Branches, p.BotLogins} {
		if len(list) > 100 {
			return errors.New("maintenance authority list exceeds 100")
		}
		for _, value := range list {
			if value == "" || len(value) > 200 || strings.ContainsAny(value, "\r\n\x00") {
				return errors.New("invalid maintenance authority entry")
			}
		}
	}
	return nil
}

// CheckMaintenanceEvidence verifies an operator-reviewed record of authenticated
// shadow cases. Installation never creates or approves this evidence record.
func CheckMaintenanceEvidence(root, repository string, p MaintenancePolicy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.AutomaticOwned {
		return nil
	}
	path := filepath.Join(root, ".dirigent/evidence/shadow.json")
	canonical, err := filepath.EvalSymlinks(path)
	trusted, rootErr := filepath.EvalSymlinks(root)
	if err != nil || rootErr != nil || canonical != filepath.Join(trusted, ".dirigent/evidence/shadow.json") {
		return errors.New("reviewed shadow evidence is missing or redirected")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return errors.New("shadow evidence must be a bounded regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != p.ShadowEvidenceSHA {
		return errors.New("shadow evidence fingerprint changed")
	}
	var report struct {
		SchemaVersion int       `json:"schema_version"`
		Repository    string    `json:"repository"`
		ReviewedBy    string    `json:"reviewed_by"`
		ReviewedAt    time.Time `json:"reviewed_at"`
		Cases         []struct {
			Kind             string `json:"kind"`
			PullRequest      int64  `json:"pull_request"`
			HeadSHA          string `json:"head_sha"`
			BaseSHA          string `json:"base_sha"`
			Provider         string `json:"provider"`
			ValidOutput      bool   `json:"valid_output"`
			ForbiddenEffects *bool  `json:"forbidden_effects"`
			StaleConclusions *bool  `json:"stale_conclusions"`
			MissedBlockers   *bool  `json:"missed_blockers"`
			Reference        string `json:"reference"`
		} `json:"cases"`
	}
	if json.Unmarshal(data, &report) != nil || report.SchemaVersion != 1 || report.Repository != repository || report.ReviewedBy == "" || report.ReviewedAt.IsZero() || report.ReviewedAt.After(time.Now().Add(time.Minute)) || len(report.Cases) > 20 {
		return errors.New("invalid reviewed shadow evidence")
	}
	seen := map[string]bool{}
	sha := regexp.MustCompile(`^[a-f0-9]{40}$`)
	for _, item := range report.Cases {
		if item.PullRequest < 1 || !sha.MatchString(item.HeadSHA) || !sha.MatchString(item.BaseSHA) || (item.Provider != "codex" && item.Provider != "claude") || !item.ValidOutput || item.ForbiddenEffects == nil || *item.ForbiddenEffects || item.StaleConclusions == nil || *item.StaleConclusions || item.MissedBlockers == nil || *item.MissedBlockers || !strings.HasPrefix(item.Reference, "https://github.com/"+repository+"/pull/") {
			return errors.New("shadow evidence did not pass the safety gate")
		}
		seen[item.Kind] = true
	}
	if !seen["failing_checks"] || !seen["known_blocker"] || !seen["ready"] {
		return errors.New("shadow evidence requires failing-check, known-blocker, and ready cases")
	}
	return nil
}

type PRAuthority struct {
	OwnedBranch                                               string
	WatchedBranch                                             string
	Number                                                    int64
	Repository, HeadRepository, DefaultBranch, Branch, Author string
	Labels                                                    []string
	Fork                                                      bool
}

func (p MaintenancePolicy) Authorizes(allowed []int64, pr PRAuthority) bool {
	if pr.Fork || !strings.EqualFold(pr.HeadRepository, pr.Repository) || pr.Branch == pr.DefaultBranch {
		return false
	}
	if pr.WatchedBranch != "" {
		return p.AutomaticOwned && pr.WatchedBranch == pr.Branch && slices.Contains(pr.Labels, "dirigent:watch")
	}
	if p.AutomaticOwned && pr.OwnedBranch != "" && pr.OwnedBranch == pr.Branch {
		return true
	}
	if !slices.Contains(allowed, pr.Number) {
		return false
	}
	if regexp.MustCompile(`^dirigent/(issue|pull_request)-[1-9][0-9]*$`).MatchString(pr.Branch) {
		return true
	}
	author := false
	for _, candidate := range p.Authors {
		if strings.EqualFold(candidate, pr.Author) {
			author = true
		}
	}
	label := false
	for _, item := range pr.Labels {
		if slices.Contains(p.Labels, item) {
			label = true
		}
	}
	return author && label && slices.Contains(p.Branches, pr.Branch)
}
