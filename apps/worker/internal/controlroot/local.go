package controlroot

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
)

type localImplementation struct {
	Providers      *[]ProviderPolicy `toml:"providers,omitempty"`
	TimeoutSeconds *int              `toml:"timeout_seconds,omitempty"`
}
type localCare struct {
	Providers       *[]ProviderPolicy `toml:"providers,omitempty"`
	ReviewProviders *[]ProviderPolicy `toml:"review_providers,omitempty"`
	Skill           *string           `toml:"skill,omitempty"`
	ReviewSkill     *string           `toml:"review_skill,omitempty"`
	TimeoutSeconds  *int              `toml:"timeout_seconds,omitempty"`
}
type localPolicy struct {
	Implementation localImplementation `toml:"implementation,omitempty"`
	Care           localCare           `toml:"care,omitempty"`
}

func readLocal(root string) (localPolicy, []byte, error) {
	var local localPolicy
	if err := safePath(root, "config.local.toml"); err != nil {
		return local, nil, err
	}
	// Read through the directory descriptor with the same no-follow,
	// regular-file and size bounds as the writer, so a FIFO cannot block and a
	// swapped path cannot be read after the symlink check.
	fd, err := unix.Open(filepath.Join(root, ".dirigent"), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return local, nil, nil
	}
	if err != nil {
		return local, nil, errors.New("cannot safely read .dirigent/config.local.toml")
	}
	defer unix.Close(fd)
	return readLocalAt(fd)
}
func decodeLocal(data []byte) (localPolicy, error) {
	var local localPolicy
	return local, decodeStrict(data, &local, localFile, explainLocal)
}

// validate rejects local values the worker would otherwise drop or replace with
// a default. Omitted keys keep shared defaults; explicit ones must be usable.
func (local localPolicy) validate() error {
	for index, providers := range []*[]ProviderPolicy{local.Implementation.Providers, local.Care.Providers, local.Care.ReviewProviders} {
		key := []string{"implementation.providers", "care.providers", "care.review_providers"}[index]
		if providers == nil {
			continue
		}
		if len(*providers) == 0 {
			return localError(key, "must list at least one provider; omit it to use the default")
		}
		if err := validateProviders(key, *providers); err != nil {
			return fmt.Errorf("invalid %s: %w", localFile, err)
		}
	}
	if t := local.Implementation.TimeoutSeconds; t != nil && (*t < 1 || *t > MaximumImplementationTimeoutSeconds) {
		return localError("implementation.timeout_seconds", "must be 1–3600 seconds; omit it to use the default")
	}
	if t := local.Care.TimeoutSeconds; t != nil && (*t < 1 || *t > MaximumCareTimeoutSeconds) {
		return localError("care.timeout_seconds", "must be 1–1800 seconds; omit it to use the default")
	}
	if s := local.Care.Skill; s != nil && *s != "user:babysit-pr" && *s != "repo:babysit-pr" && *s != "builtin:babysit-pr" {
		return localError("care.skill", "must be user:babysit-pr, repo:babysit-pr or builtin:babysit-pr; omit it to use the default")
	}
	if s := local.Care.ReviewSkill; s != nil && !validReviewSkill(*s) {
		return localError("care.review_skill", "must be user:review-pr, repo:review-pr or builtin:review-pr; omit it to use the default")
	}
	return nil
}

func localError(key, problem string) error {
	return fmt.Errorf("invalid %s: %s %s (values withheld)", localFile, key, problem)
}

func applyLocalSnapshot(p *Policy, local localPolicy, present bool) error {
	if err := local.validate(); err != nil {
		return err
	}
	p.LocalExecution = present
	if local.Implementation.Providers != nil {
		p.Implementation.Providers = *local.Implementation.Providers
		p.SetSource("implementation.providers", SourceLocal)
	}
	if local.Implementation.TimeoutSeconds != nil {
		p.Implementation.TimeoutSeconds = *local.Implementation.TimeoutSeconds
		p.SetSource("implementation.timeout_seconds", SourceLocal)
	}
	if local.Care.Providers != nil {
		p.Care.Providers = *local.Care.Providers
		p.SetSource("care.providers", SourceLocal)
	}
	if local.Care.ReviewProviders != nil {
		p.Care.ReviewProviders = *local.Care.ReviewProviders
		p.SetSource("care.review_providers", SourceLocal)
	}
	if local.Care.ReviewSkill != nil {
		p.Care.ReviewSkill = *local.Care.ReviewSkill
		p.SetSource("care.review_skill", SourceLocal)
	}
	if local.Care.Skill != nil {
		p.Care.Skill = *local.Care.Skill
		p.SetSource("care.skill", SourceLocal)
	}
	if local.Care.TimeoutSeconds != nil {
		p.Care.TimeoutSeconds = *local.Care.TimeoutSeconds
		p.SetSource("care.timeout_seconds", SourceLocal)
	}
	return nil
}

func readLocalAt(directory int) (localPolicy, []byte, error) {
	var local localPolicy
	fd, err := unix.Openat(directory, "config.local.toml", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return local, nil, nil
	}
	if err != nil {
		return local, nil, errors.New("cannot safely read .dirigent/config.local.toml")
	}
	file := os.NewFile(uintptr(fd), "config.local.toml")
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return local, nil, errors.New("config.local.toml must be a regular file smaller than 1 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return local, nil, errors.New("cannot read bounded config.local.toml")
	}
	local, err = decodeLocal(data)
	return local, data, err
}

func configurationFingerprint(shared, local []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(append(append(append([]byte{}, shared...), 0), local...)))
}

// CheckUnchanged refuses partial reloads. Captured policy remains immutable.
func (p Policy) CheckUnchanged(root string) error {
	if p.ConfigurationFingerprint == "" {
		return nil
	}
	if safePath(root, "config.toml") != nil {
		return errors.New("configuration changed; restart the worker after correcting policy")
	}
	shared, err := os.ReadFile(filepath.Join(root, ".dirigent/config.toml"))
	if err != nil {
		return errors.New("configuration unavailable; restart the worker after correcting policy")
	}
	_, local, err := readLocal(root)
	if err != nil || p.ConfigurationFingerprint != configurationFingerprint(shared, local) {
		return errors.New("configuration changed; restart required before another agent turn")
	}
	return nil
}
