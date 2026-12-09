package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
)

// TreeScript is a POSIX shell compound command that prints the identity of
// the source tree in the current directory: the Git tree a commit of the
// workspace would record, without ignored files. It stages into a temporary
// copy of the index, so the workspace's own index is untouched, and ignores
// the caller's Git routing and the developer's global and system
// configuration. The controller and the verify wrapper an agent runs share
// it, so both name the same tree.
const TreeScript = `(
unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE
GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GIT_CONFIG_NOSYSTEM GIT_CONFIG_GLOBAL GIT_TERMINAL_PROMPT
directory=$(mktemp -d) || exit 1
trap 'rm -rf "$directory"' EXIT
index=$(git rev-parse --path-format=absolute --git-path index) || exit 1
GIT_INDEX_FILE=$directory/index
export GIT_INDEX_FILE
if [ -f "$index" ]; then cp "$index" "$GIT_INDEX_FILE" || exit 1; else git read-tree HEAD || exit 1; fi
git add --all >/dev/null && git write-tree
)`

var treeID = regexp.MustCompile(`\A[0-9a-f]{40,64}\z`)

// Tree returns the identity of the workspace's current source tree, as
// TreeScript prints it.
func (lease *Lease) Tree(ctx context.Context) (string, error) {
	cmd := exec.Command("sh", "-c", TreeScript)
	cmd.Dir = lease.Path()
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := taskprocess.Run(ctx, cmd); err != nil {
		return "", err
	}
	tree := strings.TrimSpace(out.String())
	if !treeID.MatchString(tree) {
		return "", errors.New("workspace tree identity is unavailable")
	}
	return tree, nil
}
