// Package controlroot owns repository policy, never executable or credential storage.
package controlroot

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type ImplementationPolicy struct {
	Enabled        bool             `toml:"enabled"`
	Automatic      bool             `toml:"automatic,omitempty"`
	Providers      []ProviderPolicy `toml:"providers,omitempty"`
	TimeoutSeconds int              `toml:"timeout_seconds"`
}

// ProviderPolicy is one entry in an explicit provider order. Providers run
// serially; a later entry runs only from an unchanged pre-effect baseline.
type ProviderPolicy struct {
	Name  string `toml:"name"`
	Model string `toml:"model,omitempty"`
}

// DefaultProviders is the provider order of a repository that configures none:
// Claude with Opus 5.5, for implementation and care alike.
func DefaultProviders() []ProviderPolicy {
	return []ProviderPolicy{{Name: "claude", Model: "claude-opus-5-5"}}
}

// ProviderOrder is care's explicit order, defaulting like implementation.
func (c CarePolicy) ProviderOrder() []ProviderPolicy {
	if len(c.Providers) > 0 {
		return c.Providers
	}
	return DefaultProviders()
}

// ReviewProviderOrder is the provider order of PR review passes, defaulting to
// care's order so review needs no configuration of its own.
func (c CarePolicy) ReviewProviderOrder() []ProviderPolicy {
	if len(c.ReviewProviders) > 0 {
		return c.ReviewProviders
	}
	return c.ProviderOrder()
}

// DefaultReviewSkill is the bundled Review workflow.
const DefaultReviewSkill = "builtin:review-pr"

// ReviewSkillBinding is the Review workflow binding of PR review passes: the
// bundled workflow unless an explicit user: or repo: binding replaces it.
func (c CarePolicy) ReviewSkillBinding() string {
	if c.ReviewSkill != "" {
		return c.ReviewSkill
	}
	return DefaultReviewSkill
}

func validReviewSkill(binding string) bool {
	return binding == "user:review-pr" || binding == "repo:review-pr" || binding == DefaultReviewSkill
}

func validateProviders(field string, providers []ProviderPolicy) error {
	if len(providers) > 2 {
		return fmt.Errorf("%s allows at most two providers", field)
	}
	seen := map[string]bool{}
	for _, provider := range providers {
		if (provider.Name != "codex" && provider.Name != "claude") || seen[provider.Name] || len(provider.Model) > 128 {
			return fmt.Errorf("%s requires distinct codex/claude names and bounded models", field)
		}
		seen[provider.Name] = true
	}
	return nil
}

// Implementation turns may outlast care turns for repositories whose
// verification is slow; implementation defaults to 900 seconds.
const (
	MaximumImplementationTimeoutSeconds = 3600
	MaximumCareTimeoutSeconds           = 1800
)

type CarePolicy struct {
	BranchUpdate        BranchUpdatePolicy `toml:"branch_update,omitempty"`
	Maintenance         MaintenancePolicy  `toml:"maintenance,omitempty"`
	AllowedPullRequests []int64            `toml:"allowed_pull_requests,omitempty"`
	Providers           []ProviderPolicy   `toml:"providers,omitempty"`
	// ReviewProviders and ReviewSkill configure PR review passes; repair
	// passes keep Providers and Skill.
	ReviewProviders []ProviderPolicy `toml:"review_providers,omitempty"`
	Mode            string           `toml:"mode"`
	Skill           string           `toml:"skill"`
	ReviewSkill     string           `toml:"review_skill,omitempty"`
	TimeoutSeconds  int              `toml:"timeout_seconds"`
}

type Policy struct {
	ConfigurationFingerprint string               `toml:"-"`
	LocalExecution           bool                 `toml:"-"`
	DevelopmentMode          string               `toml:"-"`
	Sources                  map[string]string    `toml:"-"`
	Care                     CarePolicy           `toml:"care,omitempty"`
	Implementation           ImplementationPolicy `toml:"implementation,omitempty"`
	SchemaVersion            int                  `toml:"schema_version"`
	APIOrigin                string               `toml:"api_origin"`
	ProjectID                int64                `toml:"project_id"`
	Repository               string               `toml:"repository"`
	Dependencies             []string             `toml:"dependencies"`
	Skills                   []string             `toml:"skills"`
	Labels                   []string             `toml:"labels"`
	// Setup and Verify are the project's own shell commands. Setup runs once
	// in each fresh execution workspace; Verify checks a change before
	// publication. Without Verify, CI is the only gate.
	Setup  string `toml:"setup,omitempty"`
	Verify string `toml:"verify,omitempty"`
	// MaxOpenPullRequests stops automatic intake of new issues while this many
	// Dirigent pull requests await merge. Zero means no limit.
	MaxOpenPullRequests int `toml:"max_open_pull_requests,omitempty"`
}

// SchemaVersion is the config.toml schema this build reads.
const SchemaVersion = 3

// persistedPolicy is the complete schema for config.toml. Runtime authority is
// composed from the Rails project session and cannot be stored in the checkout.
// Machine-specific execution settings live in config.local.toml.
type persistedPolicy struct {
	SchemaVersion int      `toml:"schema_version"`
	APIOrigin     string   `toml:"api_origin"`
	ProjectID     int64    `toml:"project_id"`
	Repository    string   `toml:"repository"`
	Dependencies  []string `toml:"dependencies"`
	Skills        []string `toml:"skills"`
	Labels        []string `toml:"labels"`
	Setup         string   `toml:"setup,omitempty"`
	Verify        string   `toml:"verify,omitempty"`
	// A pointer tells an explicit zero, which is invalid, from omission.
	MaxOpenPullRequests *int `toml:"max_open_pull_requests,omitempty"`
}

func (p persistedPolicy) runtime() Policy {
	return Policy{SchemaVersion: p.SchemaVersion, APIOrigin: p.APIOrigin, ProjectID: p.ProjectID, Repository: p.Repository, Dependencies: p.Dependencies, Skills: p.Skills, Labels: p.Labels, Setup: p.Setup, Verify: p.Verify, MaxOpenPullRequests: openLimit(p.MaxOpenPullRequests)}
}

// openLimit maps an omitted max_open_pull_requests to no limit and an explicit
// zero to an invalid value, so Validate rejects it.
func openLimit(limit *int) int {
	if limit == nil {
		return 0
	}
	if *limit == 0 {
		return -1
	}
	return *limit
}

func persisted(p Policy) persistedPolicy {
	return persistedPolicy{SchemaVersion: p.SchemaVersion, APIOrigin: p.APIOrigin, ProjectID: p.ProjectID, Repository: p.Repository, Dependencies: p.Dependencies, Skills: p.Skills, Labels: p.Labels, Setup: p.Setup, Verify: p.Verify, MaxOpenPullRequests: limitSetting(p.MaxOpenPullRequests)}
}

func limitSetting(limit int) *int {
	if limit == 0 {
		return nil
	}
	return &limit
}

func Default(origin string, project int64, repository string) Policy {
	return Policy{SchemaVersion: SchemaVersion, APIOrigin: origin, ProjectID: project, Repository: repository, Dependencies: []string{"git"}, Skills: []string{}, Labels: []string{}}
}

// MaximumOpenPullRequests bounds max_open_pull_requests.
const MaximumOpenPullRequests = 100

// maximumCommand bounds a configured shell command.
const maximumCommand = 8 << 10

func validateCommand(key, command string) error {
	if len(command) > maximumCommand || strings.ContainsRune(command, 0) || command != "" && strings.TrimSpace(command) == "" {
		return fmt.Errorf("%s must be a nonblank shell command of at most 8 KiB", key)
	}
	return nil
}

const ignoreRules = `# Dirigent local data; policy, skills and prompts may be committed.
/credentials/
/state/
/workspaces/
/logs/
/locks/
/runtime/
/config.local.toml
*.key
*.pem
.env*
`

func Discover(start string) (string, error) {
	out, err := exec.Command("git", "-C", start, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", errors.New("not inside a Git working repository; run dirigent setup from your project checkout")
	}
	return strings.TrimSpace(string(out)), nil
}

var repositoryPattern = regexp.MustCompile(`^[a-z0-9_.-]+/[a-z0-9_.-]+$`)

func NormalizeOrigin(origin string) (string, error) {
	if strings.HasPrefix(origin, "git@github.com:") {
		origin = "ssh://git@github.com/" + strings.TrimPrefix(origin, "git@github.com:")
	}
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Host, "github.com") || (u.Scheme != "https" && u.Scheme != "ssh") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("origin must identify a GitHub repository using HTTPS or SSH")
	}
	name := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), ".git"))
	if !repositoryPattern.MatchString(name) {
		return "", errors.New("invalid GitHub repository origin")
	}
	return name, nil
}

func Origin(root string) (string, error) {
	out, err := exec.Command("git", "-C", root, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", errors.New("missing Git origin; configure origin for the Rails project's GitHub repository")
	}
	return NormalizeOrigin(strings.TrimSpace(string(out)))
}

func (p Policy) Validate() error {
	if err := p.Care.BranchUpdate.Validate(); err != nil {
		return err
	}
	if len(p.Care.AllowedPullRequests) > 100 {
		return errors.New("care.allowed_pull_requests exceeds 100")
	}
	for _, number := range p.Care.AllowedPullRequests {
		if number < 1 {
			return errors.New("care.allowed_pull_requests requires positive PR numbers")
		}
	}
	if p.Care.Mode == "maintenance" && len(p.Care.AllowedPullRequests) == 0 && !p.Care.Maintenance.AutomaticOwned {
		return errors.New("maintenance requires Automatic development or explicit care.allowed_pull_requests")
	}
	if err := validateProviders("care.providers", p.Care.Providers); err != nil {
		return err
	}
	if err := validateProviders("care.review_providers", p.Care.ReviewProviders); err != nil {
		return err
	}
	if p.Care.ReviewSkill != "" && !validReviewSkill(p.Care.ReviewSkill) {
		return errors.New("care.review_skill must be user:review-pr, repo:review-pr or builtin:review-pr")
	}

	if p.Care.Mode != "" && p.Care.Mode != "disabled" && p.Care.Mode != "maintenance" {
		return errors.New("care.mode must be disabled or maintenance")
	}
	if p.Care.Mode == "maintenance" && (p.Care.Skill != "user:babysit-pr" && p.Care.Skill != "repo:babysit-pr" && p.Care.Skill != "builtin:babysit-pr" || p.Care.TimeoutSeconds < 1 || p.Care.TimeoutSeconds > MaximumCareTimeoutSeconds) {
		return errors.New("PR care requires an explicit babysit-pr source and a 1–1800 second timeout")
	}

	if p.Care.Mode == "maintenance" {
		if err := p.Care.Maintenance.Validate(); err != nil {
			return err
		}
	}
	if p.Implementation.Automatic && !p.Implementation.Enabled {
		return errors.New("automatic implementation requires implementation.enabled")
	}
	if err := validateProviders("implementation.providers", p.Implementation.Providers); err != nil {
		return err
	}
	if p.Implementation.Enabled && (len(p.Implementation.Providers) == 0 || p.Implementation.TimeoutSeconds < 1 || p.Implementation.TimeoutSeconds > MaximumImplementationTimeoutSeconds) {
		return errors.New("enabled implementation requires implementation.providers and a 1–3600 second timeout")
	}
	if err := validateCommand("setup", p.Setup); err != nil {
		return err
	}
	if err := validateCommand("verify", p.Verify); err != nil {
		return err
	}
	if p.MaxOpenPullRequests < 0 || p.MaxOpenPullRequests > MaximumOpenPullRequests {
		return fmt.Errorf("max_open_pull_requests must be 1–%d; omit it for no limit", MaximumOpenPullRequests)
	}

	if p.SchemaVersion != SchemaVersion {
		return fmt.Errorf("schema_version must be %d", SchemaVersion)
	}
	if err := ValidateAPIOrigin(p.APIOrigin); err != nil {
		return err
	}
	if p.ProjectID < 1 || !repositoryPattern.MatchString(p.Repository) {
		return errors.New("policy requires positive project_id and lowercase owner/repository")
	}
	for _, label := range p.Labels {
		if strings.TrimSpace(label) == "" || len(label) > 50 || strings.ContainsAny(label, "\r\n") {
			return errors.New("invalid required label in policy")
		}
	}
	return nil
}

// ValidateAPIOrigin accepts an HTTPS Rails origin, or HTTP on loopback only.
func ValidateAPIOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return errors.New("api_origin must be an HTTPS Rails origin (HTTP allowed only on loopback), without credentials, path, query or fragment")
	}
	return nil
}

func safePath(root, name string) error {
	for _, path := range []string{filepath.Join(root, ".dirigent"), filepath.Join(root, ".dirigent", name)} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return errors.New("cannot inspect control root")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("control root and policy files must not be symbolic links")
		}
	}
	return nil
}

func Load(root string) (Policy, error) {
	stored := persistedPolicy{}
	p := stored.runtime()
	if err := safePath(root, "config.toml"); err != nil {
		return p, err
	}
	data, err := os.ReadFile(filepath.Join(root, ".dirigent", "config.toml"))
	if os.IsNotExist(err) {
		return p, errors.New("missing .dirigent/config.toml; run dirigent setup --api-origin <Rails URL> --project-id <ID>")
	}
	if err != nil {
		return p, errors.New("cannot read .dirigent/config.toml")
	}
	if err := decodeStrict(data, &stored, sharedFile, explainShared); err != nil {
		return p, err
	}
	p = stored.runtime()
	local, localData, err := readLocal(root)
	if err != nil {
		return p, err
	}
	// Apply and fingerprint the same immutable inputs. Re-reading overrides
	// here could activate different settings from the startup snapshot.
	p.ConfigurationFingerprint = configurationFingerprint(data, localData)
	if err := applyLocalSnapshot(&p, local, localData != nil); err != nil {
		return p, err
	}
	return p, p.Validate()
}

// Write creates policy once and only appends missing ignore rules on reruns.
func Write(root string, p Policy) ([]string, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	for _, name := range []string{"config.toml", ".gitignore"} {
		if err := safePath(root, name); err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(root, ".dirigent")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	var changes []string
	data, err := toml.Marshal(persisted(p))
	if err != nil {
		return nil, err
	}
	created, err := createPolicy(dir, data)
	if err != nil {
		return changes, err
	}
	if created {
		changes = append(changes, "created .dirigent/config.toml")
	}
	ignorePath := filepath.Join(dir, ".gitignore")
	existing, err := os.ReadFile(ignorePath)
	if err != nil && !os.IsNotExist(err) {
		return changes, err
	}
	updated := string(appendIgnoreRules(existing))
	if updated != string(existing) {
		if err := os.WriteFile(ignorePath, []byte(updated), 0644); err != nil {
			return changes, err
		}
		changes = append(changes, "updated .dirigent/.gitignore: appended protective rules for credentials/, state/, workspaces/, logs/, locks/, runtime/, config.local.toml, *.key, *.pem and .env*")
	}
	return changes, nil
}

func (p Policy) CheckDependencies(root string) error {
	origin, err := Origin(root)
	if err != nil {
		return err
	}
	if origin != p.Repository {
		return errors.New("origin mismatch: Git origin differs from .dirigent/config.toml; restore the intended origin or perform fresh setup for this project")
	}
	for _, dependency := range append([]string{"git"}, p.Dependencies...) {
		if strings.ContainsAny(dependency, "/\\\r\n") || dependency == "" {
			return errors.New("dependencies must be executable names on PATH")
		}
		path, err := exec.LookPath(dependency)
		if err != nil {
			return fmt.Errorf("missing dependency %q; install it on PATH", dependency)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return errors.New("cannot resolve dependency executable")
		}
		absolute, _ := filepath.Abs(resolved)
		relative, _ := filepath.Rel(root, absolute)
		if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return errors.New("configured executables must be installed outside the repository")
		}
	}
	return nil
}

func (p Policy) CheckLocal(root string) error {
	if err := p.CheckDependencies(root); err != nil {
		return err
	}
	_, err := ResolveSkills(root, p.Skills)
	return err
}

// Publish a complete, synced policy without overwriting a concurrent setup or
// an operator edit. Readers see either no configuration or one complete file.
func createPolicy(dir string, data []byte) (bool, error) {
	file, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return false, errors.New("cannot stage configuration; check control-root permissions")
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err = file.Chmod(0644); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if err != nil {
		return false, errors.New("cannot persist configuration; check free disk space and permissions")
	}
	if err = file.Close(); err != nil {
		return false, errors.New("cannot finish configuration")
	}
	if err = os.Link(file.Name(), filepath.Join(dir, "config.toml")); os.IsExist(err) {
		return false, nil
	} else if err != nil {
		return false, errors.New("cannot publish configuration atomically; use a local filesystem supporting hard links")
	}
	directory, err := os.Open(dir)
	if err != nil {
		return true, errors.New("configuration created but directory durability could not be verified")
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return true, errors.New("configuration created but directory sync failed; check filesystem health")
	}
	return true, nil
}
