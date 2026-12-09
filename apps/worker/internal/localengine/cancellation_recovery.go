package localengine

import (
	"io"
	"os"
	"path/filepath"
)

// CancellationRecovery contains narrowly fenced proofs for unfinished operator
// cancellation. It is separate from the redacted journal and display projection.
func (e *Engine) CancellationRecovery() ([]byte, error) {
	path := filepath.Join(e.root, "state/cancellations.json")
	if err := safeFile(path); err != nil {
		return nil, err
	}
	f, err := privateFile(path, os.O_RDONLY)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}
func (e *Engine) SaveCancellationRecovery(data []byte) error {
	dir := filepath.Join(e.root, "state")
	f, err := os.CreateTemp(dir, ".cancellations-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, "cancellations.json")); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
