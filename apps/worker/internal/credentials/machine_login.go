package credentials

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zalando/go-keyring"
)

// A machine login signs this machine in to one Rails coordinator as a user. It
// is stored per coordinator origin, never per repository, in the OS keyring or
// the protected file fallback outside any repository.
const machineLoginKeyringService = "dev.dirigent.machine-login"

// ErrNoMachineLogin means this machine has not signed in to the coordinator.
var ErrNoMachineLogin = errors.New("this machine is not signed in; run dirigent login")

func (store *Store) SaveMachineLogin(apiOrigin, login string) error {
	if login == "" {
		return errors.New("machine login must not be empty")
	}
	origin, err := normalizedOrigin(apiOrigin)
	if err != nil {
		return err
	}
	if err := store.keyring.Set(machineLoginKeyringService, origin, login); err == nil {
		// A file left by an earlier login without a keyring must not outlive
		// this one.
		return store.fallback.removeMachineLogin(origin)
	}
	return store.fallback.write(store.fallback.machineLoginPath(origin), login)
}

// LoadMachineLogin returns ErrNoMachineLogin when neither the keyring nor the
// file fallback holds a login for the coordinator. A fallback file is always
// the newest login: saving to the keyring removes it, so one exists only if
// the last save found the keyring unavailable. It wins over a keyring entry
// left from before that outage.
func (store *Store) LoadMachineLogin(apiOrigin string) (string, error) {
	origin, err := normalizedOrigin(apiOrigin)
	if err != nil {
		return "", err
	}
	login, err := read(store.fallback.machineLoginPath(origin))
	if err == nil {
		return login, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("load machine login from protected fallback: %w", err)
	}
	if login, err := store.keyring.Get(machineLoginKeyringService, origin); err == nil && login != "" {
		return login, nil
	}
	return "", ErrNoMachineLogin
}

// DeleteMachineLogin removes the login from the keyring and the file fallback.
// Removing a login that is not stored succeeds.
func (store *Store) DeleteMachineLogin(apiOrigin string) error {
	origin, err := normalizedOrigin(apiOrigin)
	if err != nil {
		return err
	}
	keyringErr := store.keyring.Delete(machineLoginKeyringService, origin)
	if keyringErr != nil && !errors.Is(keyringErr, keyring.ErrNotFound) {
		// Without a usable keyring the login can only be in the file.
		if _, getErr := store.keyring.Get(machineLoginKeyringService, origin); getErr == nil {
			return fmt.Errorf("remove machine login from OS keychain: %w", keyringErr)
		}
	}
	return store.fallback.removeMachineLogin(origin)
}

func (store *FileStore) machineLoginPath(origin string) string {
	return filepath.Join(store.directory, fmt.Sprintf("machine-login-%x", sha256.Sum256([]byte(origin))))
}

func (store *FileStore) removeMachineLogin(origin string) error {
	if err := os.Remove(store.machineLoginPath(origin)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove machine login file: %w", err)
	}
	return nil
}
