package testenv

import (
	"os"
	"strings"
)

// GitEnv is the environment for fixture Git commands. Inherited GIT_*
// variables are dropped, so a GIT_DIR or GIT_INDEX_FILE from the process
// running the tests cannot redirect a fixture into another repository, and
// the developer's global and system configuration is ignored.
func GitEnv(extra ...string) []string {
	var env []string
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			env = append(env, value)
		}
	}
	return append(append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"), extra...)
}
