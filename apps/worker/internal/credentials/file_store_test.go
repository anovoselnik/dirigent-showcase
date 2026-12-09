package credentials

import (
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"testing"
)

func TestFileStoreRejectsConfigurationDirectoryInsideRepository(t *testing.T) {
	repository := testenv.TempDir(t)
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repository)
	testenv.ConfigDir(t, filepath.Join(repository, ".config"))

	if _, err := NewFileStore(); err == nil {
		t.Fatal("configuration directory inside repository was accepted")
	}
}

func TestFileStoreRejectsConfigurationSymlinkResolvingInsideRepository(t *testing.T) {
	repository := testenv.TempDir(t)
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	insideConfig := filepath.Join(repository, ".config")
	if err := os.Mkdir(insideConfig, 0o700); err != nil {
		t.Fatal(err)
	}
	externalRoot := testenv.TempDir(t)
	configLink := filepath.Join(externalRoot, "config-link")
	if err := os.Symlink(insideConfig, configLink); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repository)
	testenv.ConfigDir(t, configLink)

	if _, err := NewFileStore(); err == nil {
		t.Fatal("configuration symlink resolving inside repository was accepted")
	}
}

func TestFileStoreRejectsDanglingConfigurationSymlinkIntoRepository(t *testing.T) {
	repository := testenv.TempDir(t)
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	configLink := filepath.Join(testenv.TempDir(t), "config")
	if err := os.Symlink(filepath.Join(repository, "not-created"), configLink); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repository)
	testenv.ConfigDir(t, configLink)
	if _, err := NewFileStore(); err == nil {
		t.Fatal("dangling configuration symlink into repository was accepted")
	}
}
