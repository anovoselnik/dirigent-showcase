package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/credentials"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
)

// storeChildMachineLogin signs a dirigent child process in to origin. The
// login is written to the protected file fallback in a temporary
// configuration directory, and the OS keyring is made unreachable, so neither
// this process nor the child touches the developer's own login or keyring.
func storeChildMachineLogin(t *testing.T, origin, login string) {
	t.Helper()
	config := testenv.TempDir(t)
	testenv.ConfigDir(t, config)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(config, "no-keyring"))
	store, err := credentials.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveMachineLogin(origin, login); err != nil {
		t.Fatal(err)
	}
}

// Run by scripts/test-worker-rails-seam.sh to sign the seam's configuration
// directory in, as dirigent login would after the browser confirmation.
func TestStoreSeamMachineLogin(t *testing.T) {
	origin, login := os.Getenv("WORKER_SEAM_ORIGIN"), os.Getenv("WORKER_SEAM_MACHINE_LOGIN")
	if origin == "" || login == "" {
		t.Skip("Rails seam only")
	}
	store, err := credentials.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveMachineLogin(origin, login); err != nil {
		t.Fatal(err)
	}
}
