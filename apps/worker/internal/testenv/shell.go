package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// startupFreeShell accepts the developer-shell arguments Dirigent passes
// (-l -i -c script) and runs script with bash, else sh, reading no startup
// files.
const startupFreeShell = `#!/bin/sh
unset BASH_ENV ENV
while [ "$#" -gt 0 ]; do
  if [ "$1" = -c ]; then
    shift
    if command -v bash >/dev/null 2>&1; then
      exec bash --noprofile --norc -c "$1"
    fi
    exec /bin/sh -c "$1"
  fi
  shift
done
echo "startup-free test shell: no -c script" >&2
exit 2
`

// RunWithStartupFreeShell runs a package's tests with $SHELL set to a shell
// that reads no startup files. Every task command and agent turn first probes
// the developer's login shell; with the machine's own shell, tests that are not
// about that probe would depend on the machine's /etc/profile and ~/.bashrc.
// With mise activated there, every probe runs `mise hook-env`, which takes
// mise's lock and writes its state under the home directory; parallel test
// packages contend for both, and on a loaded machine probes passed their
// minute. Tests about the login shell set SHELL and HOME themselves.
func RunWithStartupFreeShell(m *testing.M) int {
	directory, err := os.MkdirTemp("", "dg-shell-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(directory)
	shell := filepath.Join(directory, "sh")
	if err := os.WriteFile(shell, []byte(startupFreeShell), 0700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.Setenv("SHELL", shell); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}
