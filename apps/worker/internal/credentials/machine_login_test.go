package credentials

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/zalando/go-keyring"
)

type mapKeyring struct {
	values      map[string]string
	unavailable bool
}

func (k *mapKeyring) Set(service, account, secret string) error {
	if k.unavailable {
		return errors.New("keyring unavailable")
	}
	k.values[service+"\n"+account] = secret
	return nil
}

func (k *mapKeyring) Get(service, account string) (string, error) {
	if k.unavailable {
		return "", errors.New("keyring unavailable")
	}
	value, ok := k.values[service+"\n"+account]
	if !ok {
		return "", keyring.ErrNotFound
	}
	return value, nil
}

func (k *mapKeyring) Delete(service, account string) error {
	if k.unavailable {
		return errors.New("keyring unavailable")
	}
	if _, ok := k.values[service+"\n"+account]; !ok {
		return keyring.ErrNotFound
	}
	delete(k.values, service+"\n"+account)
	return nil
}

func machineLoginStore(t *testing.T, keyring *mapKeyring) (*Store, string) {
	t.Helper()
	configRoot := testenv.TempDir(t)
	repository := testenv.TempDir(t)
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repository)
	testenv.ConfigDir(t, configRoot)
	fallback, err := NewFileStore()
	if err != nil {
		t.Fatal(err)
	}
	return newStore(keyring, fallback), filepath.Join(configRoot, "dirigent", "credentials")
}

func TestMachineLoginLivesInTheKeyringPerCoordinatorOrigin(t *testing.T) {
	keyring := &mapKeyring{values: map[string]string{}}
	store, directory := machineLoginStore(t, keyring)
	if _, err := store.LoadMachineLogin("https://dirigent.example"); !errors.Is(err, ErrNoMachineLogin) {
		t.Fatalf("missing login error = %v", err)
	}
	if err := store.SaveMachineLogin("https://dirigent.example/", "dgm_v1_first"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveMachineLogin("https://other.example", "dgm_v1_other"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.LoadMachineLogin("https://dirigent.example"); err != nil || got != "dgm_v1_first" {
		t.Fatalf("login = %q, %v", got, err)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("keyring login also wrote the file fallback: %v", err)
	}
	if err := store.DeleteMachineLogin("https://dirigent.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadMachineLogin("https://dirigent.example"); !errors.Is(err, ErrNoMachineLogin) {
		t.Fatalf("deleted login error = %v", err)
	}
	if got, err := store.LoadMachineLogin("https://other.example"); err != nil || got != "dgm_v1_other" {
		t.Fatalf("other origin login = %q, %v", got, err)
	}
	if err := store.DeleteMachineLogin("https://dirigent.example"); err != nil {
		t.Fatalf("deleting an absent login: %v", err)
	}
}

func TestMachineLoginFallsBackToAPrivateFileOutsideTheRepository(t *testing.T) {
	keyring := &mapKeyring{values: map[string]string{}, unavailable: true}
	store, directory := machineLoginStore(t, keyring)
	if err := store.SaveMachineLogin("https://dirigent.example", "dgm_v1_fallback"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.LoadMachineLogin("https://dirigent.example"); err != nil || got != "dgm_v1_fallback" {
		t.Fatalf("login = %q, %v", got, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 {
		t.Fatalf("fallback files = %v, %v", entries, err)
	}
	info, err := os.Stat(filepath.Join(directory, entries[0].Name()))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("fallback file mode = %v, %v", info, err)
	}
	if err := store.DeleteMachineLogin("https://dirigent.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadMachineLogin("https://dirigent.example"); !errors.Is(err, ErrNoMachineLogin) {
		t.Fatalf("deleted login error = %v", err)
	}

	// A login saved during a keyring outage wins over the older keyring entry
	// once the keyring is back.
	keyring.unavailable = false
	keyring.Set(machineLoginKeyringService, "https://dirigent.example", "dgm_v1_before_outage")
	keyring.unavailable = true
	if err := store.SaveMachineLogin("https://dirigent.example", "dgm_v1_during_outage"); err != nil {
		t.Fatal(err)
	}
	keyring.unavailable = false
	if got, err := store.LoadMachineLogin("https://dirigent.example"); err != nil || got != "dgm_v1_during_outage" {
		t.Fatalf("login after outage = %q, %v", got, err)
	}
	keyring.unavailable = true

	// Once the keyring works again, a new login replaces the stale file.
	store.SaveMachineLogin("https://dirigent.example", "dgm_v1_stale")
	keyring.unavailable = false
	if err := store.SaveMachineLogin("https://dirigent.example", "dgm_v1_keyring"); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(directory); len(entries) != 0 {
		t.Fatalf("stale fallback login kept: %v", entries)
	}
}
