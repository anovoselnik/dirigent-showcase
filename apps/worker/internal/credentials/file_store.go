package credentials

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type FileStore struct {
	directory      string
	repositoryRoot string
}

func NewFileStore() (*FileStore, error) {
	configDirectory, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("locate user configuration directory: %w", err)
	}
	directory := filepath.Join(configDirectory, "dirigent", "credentials")
	workingDirectory, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("locate working directory: %w", err)
	}
	repositoryRoot := findRepositoryRoot(workingDirectory)
	if err := ensureOutsideRepository(directory, repositoryRoot); err != nil {
		return nil, err
	}
	return &FileStore{directory: directory, repositoryRoot: repositoryRoot}, nil
}

// write replaces the secret at path atomically, readable only by its owner.
func (store *FileStore) write(path, secret string) error {
	if err := os.MkdirAll(store.directory, 0o700); err != nil {
		return fmt.Errorf("create credential directory: %w", err)
	}
	if err := ensureOutsideRepository(store.directory, store.repositoryRoot); err != nil {
		return err
	}
	if err := os.Chmod(store.directory, 0o700); err != nil {
		return fmt.Errorf("protect credential directory: %w", err)
	}

	temporary, err := os.CreateTemp(store.directory, ".credential-*")
	if err != nil {
		return fmt.Errorf("create temporary credential: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)

	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return fmt.Errorf("protect temporary credential: %w", err)
	}
	if _, err := temporary.WriteString(secret + "\n"); err != nil {
		temporary.Close()
		return fmt.Errorf("write temporary credential: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("sync temporary credential: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary credential: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("activate credential: %w", err)
	}
	return os.Chmod(path, 0o600)
}

func read(path string) (string, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSuffix(string(contents), "\n")
	if secret == "" {
		return "", errors.New("stored credential is empty")
	}
	return secret, nil
}

func normalizedOrigin(apiOrigin string) (string, error) {
	origin, err := url.Parse(apiOrigin)
	if err != nil || origin.Host == "" || (origin.Scheme != "https" && origin.Scheme != "http") {
		return "", errors.New("API origin must be an absolute HTTP(S) URL")
	}
	origin.Path = strings.TrimRight(origin.Path, "/")
	origin.RawQuery = ""
	origin.Fragment = ""
	return origin.String(), nil
}

func findRepositoryRoot(start string) string {
	current := start
	for {
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
		current = parent
	}
}

func pathWithin(path, parent string) bool {
	resolvedPath, pathErr := resolveExistingPath(path)
	resolvedParent, parentErr := resolveExistingPath(parent)
	if pathErr != nil || parentErr != nil {
		return false
	}
	relative, err := filepath.Rel(resolvedParent, resolvedPath)
	return err == nil && relative != ".." &&
		!strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func ensureOutsideRepository(path, repositoryRoot string) error {
	if repositoryRoot == "" {
		return nil
	}
	resolvedPath, err := resolveExistingPath(path)
	if err != nil {
		return fmt.Errorf("resolve credential directory: %w", err)
	}
	resolvedRepository, err := resolveExistingPath(repositoryRoot)
	if err != nil {
		return fmt.Errorf("resolve repository root: %w", err)
	}
	if pathWithin(resolvedPath, resolvedRepository) {
		return errors.New("user configuration directory must be outside the repository")
	}
	return nil
}

func resolveExistingPath(path string) (string, error) {
	return resolvePath(path, 0)
}

func resolvePath(path string, links int) (string, error) {
	if links > 64 {
		return "", errors.New("too many credential directory symlinks")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	current := absolute
	var missing []string
	for {
		resolved, resolveErr := filepath.EvalSymlinks(current)
		if resolveErr == nil {
			for index := len(missing) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, missing[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(resolveErr) {
			return "", resolveErr
		}
		// EvalSymlinks cannot resolve a link whose destination does not exist
		// yet. Follow it before rebuilding the missing directory suffix.
		if info, err := os.Lstat(current); err == nil && info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(current)
			if err != nil {
				return "", err
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(current), target)
			}
			resolved, err := resolvePath(target, links+1)
			if err != nil {
				return "", err
			}
			for index := len(missing) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, missing[index])
			}
			return resolved, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", resolveErr
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}
