package taskprocess

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func processIdentity(pid int) (string, error) {
	out, err := exec.Command("ps", "-p", fmt.Sprint(pid), "-o", "lstart=").Output()
	if err != nil {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return "", os.ErrNotExist
		}
		return "", err
	}
	identity := strings.TrimSpace(string(out))
	if identity == "" {
		return "", os.ErrNotExist
	}
	return identity, nil
}

func ownedGroup(pgid int, token string) (bool, error) {
	// On macOS -E includes the launch environment; -e only selects all processes.
	out, err := exec.Command("ps", "-a", "-x", "-E", "-o", "pgid=,stat=,command=").Output()
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		var group int
		var state string
		if _, err := fmt.Sscan(line, &group, &state); err != nil || group != pgid || strings.HasPrefix(state, "Z") {
			continue
		}
		found := false
		for _, value := range strings.Fields(line) {
			if value == ownershipEnvironment+"="+token {
				found = true
			}
		}
		if !found {
			return false, nil
		}
	}
	return true, nil
}

func ownedGroups(token, _ string) ([]int, error) {
	out, err := exec.Command("ps", "-a", "-x", "-E", "-o", "pgid=,stat=,command=").Output()
	if err != nil {
		return nil, err
	}
	groups := []int{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[1], "Z") {
			continue
		}
		for _, value := range fields {
			if value == ownershipEnvironment+"="+token {
				var group int
				if _, err := fmt.Sscan(line, &group); err != nil {
					return nil, err
				}
				if group > 1 {
					groups = append(groups, group)
				}
			}
		}
	}
	return groups, nil
}
