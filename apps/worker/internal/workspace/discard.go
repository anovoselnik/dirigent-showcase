package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DiscardIssue removes only controller-named scratch. The caller must hold
// execution ownership and have stopped every process using this attempt.
// Neither workspace records nor the worktree's .git file direct deletion.
func (m *Manager) DiscardIssue(ctx context.Context, number int64) error {
	return m.Discard(ctx, Resource{Kind: "issue", Number: number})
}

func (m *Manager) Discard(ctx context.Context, resource Resource) error {
	key, err := resource.key()
	if err != nil {
		return err
	}
	if err := m.checkDirectories(); err != nil {
		return err
	}
	lock, err := acquire(ctx, filepath.Join(m.base, "locks", key+".lock"), false)
	if err != nil {
		return err
	}
	defer lock.Close()
	shared, err := acquire(ctx, filepath.Join(m.base, "locks", "repository.lock"), true)
	if err != nil {
		return err
	}
	defer shared.Close()
	root, err := os.OpenRoot(m.base)
	if err != nil {
		return err
	}
	defer root.Close()
	// Root.RemoveAll never follows a symlink, including a replaced intermediate
	// directory. Each operation is safe to repeat after a process interruption.
	for _, path := range []string{"trees/" + key, "scratch/" + key} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := root.RemoveAll(path); err != nil {
			return err
		}
	}
	if err := m.unregister(map[string]bool{key: true}); err != nil {
		return err
	}
	return root.RemoveAll("records/" + key + ".json")
}

// registrations maps each workspace key to the developer repository's
// worktree administrative directories that point at that workspace. Only an
// exact pointer into this control root's trees identifies one of ours.
func (m *Manager) registrations() (map[string][]string, error) {
	administrative := filepath.Join(m.repository, "worktrees")
	entries, err := os.ReadDir(administrative)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trees := filepath.Join(m.base, "trees") + string(filepath.Separator)
	found := map[string][]string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(administrative, entry.Name(), "gitdir"))
		if err != nil {
			continue
		}
		pointer := filepath.Clean(strings.TrimSpace(string(data)))
		key, ok := strings.CutPrefix(pointer, trees)
		if !ok || filepath.Base(pointer) != ".git" {
			continue
		}
		key = filepath.Dir(key)
		if strings.ContainsRune(key, filepath.Separator) {
			continue
		}
		found[key] = append(found[key], entry.Name())
	}
	return found, nil
}

// unregister removes the developer repository's registrations of keys. Root
// removal never follows a symlink.
func (m *Manager) unregister(keys map[string]bool) error {
	found, err := m.registrations()
	if err != nil || len(found) == 0 {
		return err
	}
	root, err := os.OpenRoot(filepath.Join(m.repository, "worktrees"))
	if err != nil {
		return err
	}
	defer root.Close()
	for key, names := range found {
		if !keys[key] {
			continue
		}
		for _, name := range names {
			if err := root.RemoveAll(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// DiscardAttempts runs at startup after process recovery, including when the
// interrupted issue has since closed or lost eligibility.
func (m *Manager) DiscardAttempts(ctx context.Context) error {
	resources := map[Resource]bool{}
	pattern := regexp.MustCompile(`^(issue|pull_request)-([1-9][0-9]*)(?:\.json)?$`)
	registered, err := m.registrations()
	if err != nil {
		return err
	}
	names := []string{}
	for key := range registered {
		names = append(names, key)
	}
	for _, directory := range []string{"trees", "records", "scratch"} {
		entries, err := os.ReadDir(filepath.Join(m.base, directory))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
	}
	for _, name := range names {
		if match := pattern.FindStringSubmatch(name); match != nil {
			var number int64
			if _, err := fmt.Sscan(match[2], &number); err == nil {
				resources[Resource{Kind: match[1], Number: number}] = true
			}
		}
	}
	for resource := range resources {
		if err := m.Discard(ctx, resource); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) IssueScratch(number int64) (string, error) {
	return m.Scratch(Resource{Kind: "issue", Number: number})
}

func (m *Manager) Scratch(resource Resource) (string, error) {
	key, err := resource.key()
	if err != nil {
		return "", err
	}
	for _, path := range []string{filepath.Join(m.base, "scratch"), filepath.Join(m.base, "scratch", key)} {
		if err := directory(path); err != nil {
			return "", err
		}
	}
	return filepath.Join(m.base, "scratch", key), nil
}

// RecoveryDirectory is the developer repository, where publication recovery
// can run Git without a workspace.
func (m *Manager) RecoveryDirectory(ctx context.Context, origin string) (string, error) {
	if err := m.checkDirectories(); err != nil {
		return "", err
	}
	return m.repository, nil
}
