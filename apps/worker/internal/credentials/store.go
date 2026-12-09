package credentials

import (
	"github.com/zalando/go-keyring"
)

type Store struct {
	keyring  keyringClient
	fallback *FileStore
}

type keyringClient interface {
	Set(service, account, credential string) error
	Get(service, account string) (string, error)
	Delete(service, account string) error
}

type systemKeyring struct{}

func (systemKeyring) Set(service, account, credential string) error {
	return keyring.Set(service, account, credential)
}

func (systemKeyring) Get(service, account string) (string, error) {
	return keyring.Get(service, account)
}

func (systemKeyring) Delete(service, account string) error {
	return keyring.Delete(service, account)
}

func NewStore() (*Store, error) {
	fallback, err := NewFileStore()
	if err != nil {
		return nil, err
	}
	return newStore(systemKeyring{}, fallback), nil
}

func newStore(keyring keyringClient, fallback *FileStore) *Store {
	return &Store{keyring: keyring, fallback: fallback}
}
