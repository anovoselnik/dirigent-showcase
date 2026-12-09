package workspace

import (
	"errors"
	"path/filepath"
)

// Validate checks activity received from another local process before journaling.
func (activity Activity) Validate(root string) error {
	key, err := activity.Resource.key()
	if err != nil {
		return err
	}
	if activity.Path != filepath.Join(root, "workspaces", "trees", key) {
		return errors.New("workspace is outside this control root")
	}
	switch activity.State {
	case "prepared":
		return nil
	default:
		return errors.New("invalid workspace activity state")
	}
}
