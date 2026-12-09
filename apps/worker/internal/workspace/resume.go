package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// MaximumResumePatch bounds the partial progress carried between attempts.
const MaximumResumePatch = 8 << 20

// Changes stages every non-ignored change and returns its binary patch against
// the prepared head with the changed paths. Ignored build output is excluded.
func (lease *Lease) Changes(ctx context.Context) ([]byte, []string, error) {
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.lock == nil {
		return nil, nil, ErrPreserved
	}
	return lease.changes(ctx)
}

func (lease *Lease) changes(ctx context.Context) ([]byte, []string, error) {
	if _, err := git(ctx, lease.state.Path, "add", "--all"); err != nil {
		return nil, nil, err
	}
	names, err := git(ctx, lease.state.Path, "-c", "core.quotePath=false", "diff", "--cached", "--name-only", lease.state.Head)
	if err != nil {
		return nil, nil, err
	}
	if names == "" {
		return nil, nil, nil
	}
	var patch bytes.Buffer
	if err := gitOutput(ctx, lease.state.Path, &patch, "diff", "--cached", "--binary", "--full-index", "--no-color", "--no-ext-diff", lease.state.Head); err != nil {
		return nil, nil, err
	}
	return patch.Bytes(), strings.Split(names, "\n"), nil
}

// Resume applies partial progress from a timed-out attempt to the freshly
// prepared workspace. Provider fallback then treats that progress as the
// baseline instead of the clean head.
func (lease *Lease) Resume(ctx context.Context, patch []byte) error {
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.lock == nil {
		return ErrPreserved
	}
	if len(patch) == 0 || len(patch) > MaximumResumePatch {
		return errors.New("resume patch must be bounded and nonempty")
	}
	status, err := git(ctx, lease.state.Path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("resume requires a clean prepared workspace")
	}
	file, err := os.CreateTemp(filepath.Join(lease.manager.base, "records"), ".resume-*.patch")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(patch)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if _, err := git(ctx, lease.state.Path, "apply", "--binary", "--whitespace=nowarn", file.Name()); err != nil {
		return err
	}
	lease.resumed = append([]byte{}, patch...)
	return nil
}
