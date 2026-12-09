package controlroot

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

func PrepareLocalIgnore(root string) error {
	if err := safePath(root, ".gitignore"); err != nil {
		return err
	}
	path := filepath.Join(root, ".dirigent/.gitignore")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	updated := appendIgnoreRules(data)
	if bytes.Equal(data, updated) {
		return nil
	}
	return os.WriteFile(path, updated, 0644)
}

// appendIgnoreRules adds only rules that are not already active, so other
// writers appending their own blocks cannot make setup re-append its block.
func appendIgnoreRules(data []byte) []byte {
	if len(bytes.TrimSpace(data)) == 0 {
		return []byte(ignoreRules)
	}
	active := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if negation, negated := strings.CutPrefix(line, "!"); negated {
			// A later negation re-exposes a rule however its slashes are written.
			for rule := range active {
				if strings.Trim(rule, "/") == strings.Trim(negation, "/") {
					active[rule] = false
				}
			}
		} else if line != "" && !strings.HasPrefix(line, "#") {
			active[line] = true
		}
	}
	var missing []string
	for _, rule := range strings.Split(strings.TrimSpace(ignoreRules), "\n") {
		if !strings.HasPrefix(rule, "#") && !active[rule] {
			missing = append(missing, rule)
		}
	}
	if len(missing) == 0 {
		return data
	}
	if data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	return append(data, []byte("\n# Dirigent local data.\n"+strings.Join(missing, "\n")+"\n")...)
}
