package localengine

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"context"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workspace"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type projectOwner struct {
	RunID        uuid.UUID   `json:"run_id"`
	PreviousRuns []uuid.UUID `json:"previous_runs,omitempty"`
	Root         string      `json:"root"`
	EngineID     uuid.UUID   `json:"engine_id"`
	Owner        string      `json:"owner"`
}

func projectPath(key string) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "dirigent")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "engines")
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("%x.lock", sha256.Sum256([]byte(key)))), nil
}

// ProjectRoot locates an engine across checkouts, only while its kernel lock is held.
func ProjectRoot(key, fallback string) (string, error) {
	path, err := projectPath(key)
	if err != nil {
		return "", err
	}
	f, err := privateFile(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err == nil {
		return fallback, nil
	}
	var owner projectOwner
	data, err := os.ReadFile(path + ".owner")
	if os.IsNotExist(err) {
		return fallback, nil
	}
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(data, &owner); err != nil {
		return "", fmt.Errorf("project engine is starting; retry shortly: %w", err)
	}
	return owner.Root, nil
}

func acquireProject(key, root string) (*os.File, *workerv1.ExecutionIdentity, []uuid.UUID, error) {
	if key == "" {
		key = root
	}
	path, err := projectPath(key)
	if err != nil {
		return nil, nil, nil, err
	}
	f, err := privateFile(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, nil, nil, err
	}
	lockErr := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	var prior projectOwner
	if err := safeFile(path + ".owner"); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	if data, err := os.ReadFile(path + ".owner"); err == nil {
		if err := json.Unmarshal(data, &prior); err != nil {
			f.Close()
			return nil, nil, nil, fmt.Errorf("invalid project ownership receipt: %w", err)
		}
	} else if !os.IsNotExist(err) {
		f.Close()
		return nil, nil, nil, err
	}
	if lockErr != nil {
		f.Close()
		return nil, nil, nil, fmt.Errorf("%w: %s; use dirigent status or stop in %s", ErrAlreadyRunning, prior.Owner, prior.Root)
	}
	if prior.EngineID == uuid.Nil {
		prior.EngineID = uuid.New()
	}
	host, _ := os.Hostname()
	if err := privateDirectory(path + ".processes"); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	if err := taskprocess.Recover(path + ".processes"); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	// Keep the prior root recorded until its scratch is gone, so a crash during
	// a same-machine move between control roots cannot strand abandoned edits.
	if prior.Root != "" && prior.Root != root {
		if _, err := os.Stat(prior.Root); err == nil {
			manager, err := workspace.New(workspace.Options{Root: prior.Root})
			if err != nil {
				f.Close()
				return nil, nil, nil, err
			}
			cleanup, cancel := context.WithTimeout(taskprocess.WithRegistry(context.Background(), path+".processes"), 10*time.Second)
			err = manager.DiscardAttempts(cleanup)
			cancel()
			if err != nil {
				f.Close()
				return nil, nil, nil, err
			}
		} else if !os.IsNotExist(err) {
			f.Close()
			return nil, nil, nil, err
		}
	}
	runs := prior.PreviousRuns
	if prior.RunID != uuid.Nil {
		runs = append([]uuid.UUID{prior.RunID}, runs...)
	}
	owner := projectOwner{Root: root, EngineID: prior.EngineID, RunID: uuid.New(), PreviousRuns: runs, Owner: host + ":" + root}
	if len(owner.Owner) > 200 {
		owner.Owner = owner.Owner[:200]
	}
	if err := writeOwner(path, owner); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	return f, &workerv1.ExecutionIdentity{EngineId: owner.EngineID, RunId: owner.RunID, Owner: owner.Owner}, runs, nil
}

// OpenOneShot gives execution probes the same persistent ownership and crash recovery
// as repository workers, without requiring a checkout merely to report health.
func OpenOneShot(key string) (*Engine, error) {
	path, err := projectPath(key)
	if err != nil {
		return nil, err
	}
	return Open(Options{ProjectKey: key, Root: filepath.Join(filepath.Dir(path), "probe-"+filepath.Base(path)[:16])})
}

// Register releases stopped predecessor runs before acquiring this local owner's run.
func (e *Engine) Register(ctx context.Context, client *workerapi.Client, options workerapi.SessionOptions) (*workerapi.Session, error) {
	for _, previous := range e.PreviousRuns() {
		if err := client.ReleaseRun(ctx, previous); err != nil {
			return nil, err
		}
		if err := e.ReleasedPrevious(previous); err != nil {
			return nil, err
		}
	}
	options.Execution = e.ExecutionIdentity()
	return client.OpenSession(ctx, options)
}

func (e *Engine) ExecutionIdentity() *workerv1.ExecutionIdentity { return e.identity }

func (e *Engine) ExecutionContext(ctx context.Context) context.Context {
	execution, cancel := context.WithCancel(ctx)
	unlink := context.AfterFunc(e.stopContext, cancel)
	context.AfterFunc(execution, func() { unlink() })
	return taskprocess.WithRegistry(execution, e.projectLock.Name()+".processes")
}

// ExecutionStopped confirms all registered execution is gone before Rails release.
// Call only after task goroutines and their reports have drained.
func (e *Engine) ExecutionStopped() error {
	if _, err := e.projectLock.Stat(); err != nil {
		return err
	}
	return taskprocess.Recover(e.projectLock.Name() + ".processes")
}

func (e *Engine) PreviousRuns() []uuid.UUID { return append([]uuid.UUID{}, e.previousRuns...) }

func writeOwner(path string, owner projectOwner) error {
	data, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	if err := safeFile(path + ".owner"); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "owner-")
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
	return os.Rename(f.Name(), path+".owner")
}
func (e *Engine) ReleasedPrevious(run uuid.UUID) error {
	runs := []uuid.UUID{}
	for _, id := range e.previousRuns {
		if id != run {
			runs = append(runs, id)
		}
	}
	if err := writeOwner(e.projectLock.Name(), projectOwner{Root: e.root, EngineID: e.identity.EngineId, RunID: e.identity.RunId, Owner: e.identity.Owner, PreviousRuns: runs}); err != nil {
		return err
	}
	e.previousRuns = runs
	return nil
}
