package taskprocess

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func processIdentity(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if processVanished(err) {
		return "", os.ErrNotExist
	}
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data)[strings.LastIndex(string(data), ")")+1:])
	if len(fields) < 20 {
		return "", fmt.Errorf("invalid process identity")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(boot)) + ":" + fields[19], nil
}

// procfsRetryWindow bounds how long ownership checks keep retrying ambiguous
// procfs reads. A process that re-execs in a tight loop on a loaded host can
// stay unreadable for well over 100ms, which made discovery report a live
// descendant as uninspectable; a permanently unreadable process is settled by
// ancestry in the caller, so a generous window costs only time.
const procfsRetryWindow = 2 * time.Second

func ownedGroup(pgid int, token string) (bool, error) {
	// During exec, procfs environ can be temporarily unreadable or refer to
	// an old address space. Exit can empty it before zombie state. Retry the
	// complete scan briefly; persistent missing ownership still blocks it.
	deadline := time.Now().Add(procfsRetryWindow)
	for {
		owned, err := inspectOwnedGroup(pgid, token)
		if owned || err != nil && !errors.Is(err, os.ErrPermission) || time.Now().After(deadline) {
			return owned, err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func inspectOwnedGroup(pgid int, token string) (bool, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		// Filter unrelated groups before opening stat for every process. A full
		// procfs scan can otherwise spend the bounded retry window on other PIDs.
		group, err := syscall.Getpgid(pid)
		if err == syscall.ESRCH {
			continue
		}
		if err != nil {
			return false, err
		}
		if group != pgid {
			continue
		}
		group, state, err := processGroupState(pid)
		if processVanished(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		if group != pgid || state == "Z" || state == "X" {
			continue
		}
		environment, err := processEnvironment(pid)
		if processVanished(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		found := false
		for _, value := range strings.Split(string(environment), "\x00") {
			if value == ownershipEnvironment+"="+token {
				found = true
			}
		}
		if !found {
			// An already-open environ descriptor reads empty when its process
			// exits. Recheck liveness before treating that as an unowned member.
			group, state, err := processGroupState(pid)
			if processVanished(err) {
				continue
			}
			if err != nil {
				return false, err
			}
			if group != pgid || state == "Z" || state == "X" {
				continue
			}
			return false, nil
		}
	}
	return true, nil
}

func processGroupState(pid int) (int, string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, "", err
	}
	fields := strings.Fields(string(data)[strings.LastIndex(string(data), ")")+1:])
	if len(fields) < 3 {
		return 0, "", fmt.Errorf("invalid process state")
	}
	group, err := strconv.Atoi(fields[2])
	return group, fields[0], err
}

func ownedGroups(token, startedAfter string) ([]int, error) {
	boot, lower, err := identityStart(startedAfter)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	groups := []int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
			continue
		}
		identity, err := processIdentity(pid)
		if processVanished(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		candidateBoot, start, err := identityStart(identity)
		if err != nil {
			return nil, err
		}
		if candidateBoot != boot || start < lower {
			continue
		}
		environment, err := discoveryEnvironment(pid, identity)
		if processVanished(err) {
			continue
		}
		if err != nil && errors.Is(err, os.ErrPermission) {
			// A same-user process whose environment stays unreadable is usually
			// non-dumpable (a capability-bearing binary such as a system monitor).
			// It can only be owned work if it descends from this engine or from
			// an ancestor that still carries the token.
			descends, ancestryErr := descendsFromToken(pid, token)
			if ancestryErr != nil {
				return nil, ancestryErr
			}
			if !descends {
				continue
			}
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		owned := false
		for _, value := range strings.Split(string(environment), "\x00") {
			if value == ownershipEnvironment+"="+token {
				owned = true
			}
		}
		if !owned {
			continue
		}
		group, err := syscall.Getpgid(pid)
		if err == syscall.ESRCH {
			continue
		}
		if err != nil {
			return nil, err
		}
		if group > 1 {
			groups = append(groups, group)
		}
	}
	return groups, nil
}

func identityStart(identity string) (string, uint64, error) {
	boot, value, found := strings.Cut(identity, ":")
	start, err := strconv.ParseUint(value, 10, 64)
	if !found || boot == "" || err != nil {
		return "", 0, errors.New("invalid process launch identity")
	}
	return boot, start, nil
}

// procfs can report ESRCH when a process exits after its file was opened but
// before it was read. That is disappearance, not uncertain process ownership.
func processVanished(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// descendsFromToken reports whether pid descends from this process or from an
// ancestor that carries the ownership token in its environment. Ancestors whose
// environment cannot be read are skipped; a vanished ancestor ends the walk.
func descendsFromToken(pid int, token string) (bool, error) {
	self := os.Getpid()
	for depth := 0; depth < 64 && pid > 1; depth++ {
		parent, err := parentPID(pid)
		if processVanished(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if parent <= 1 {
			return false, nil
		}
		if parent == self {
			return true, nil
		}
		environment, err := processEnvironment(parent)
		if err == nil {
			for _, value := range strings.Split(string(environment), "\x00") {
				if value == ownershipEnvironment+"="+token {
					return true, nil
				}
			}
		} else if !processVanished(err) && !errors.Is(err, os.ErrPermission) {
			return false, err
		}
		pid = parent
	}
	return false, nil
}

func parentPID(pid int) (int, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(data)[strings.LastIndex(string(data), ")")+1:])
	if len(fields) < 2 {
		return 0, fmt.Errorf("invalid process state")
	}
	return strconv.Atoi(fields[1])
}

// Discovery has no known group to check yet. Retry ambiguous procfs reads so
// an exec/exit window cannot hide a token-bearing detached descendant. The
// sample floor keeps a loaded host from shrinking the retries to a few reads.
//
// A fresh fork shows its parent's complete environment until its own exec
// takes effect, which can be after Start returns. Accepting that as final is
// safe: a task's descendants fork from token-bearing images, so both sides of
// their exec carry the token. The only tokenless parent is the worker, whose
// launch is the gated wrapper. Run's own stop begins after the leader was
// reaped, and Recover runs only after a scope's tasks have drained or the
// worker died, which closes the gate so the wrapper exits without task code.
func discoveryEnvironment(pid int, identity string) ([]byte, error) {
	deadline := time.Now().Add(procfsRetryWindow)
	for attempt := 1; ; attempt++ {
		environment, err := processEnvironment(pid)
		current, identityErr := processIdentity(pid)
		if identityErr != nil {
			return nil, identityErr
		}
		if current != identity {
			return nil, fmt.Errorf("process %d changed identity during ownership discovery", pid)
		}
		// Shell startup can temporarily split NAME=VALUE in place at the equals
		// sign. A bare ownership key is ambiguous, not evidence of absence.
		splitOwnership := strings.Contains("\x00"+string(environment), "\x00"+ownershipEnvironment+"\x00")
		if len(environment) > 0 && !splitOwnership || processVanished(err) || err != nil && !errors.Is(err, os.ErrPermission) {
			return environment, err
		}
		_, state, stateErr := processGroupState(pid)
		if processVanished(stateErr) || state == "Z" || state == "X" {
			return nil, os.ErrNotExist
		}
		if stateErr != nil {
			return nil, stateErr
		}
		if attempt >= 20 && time.Now().After(deadline) {
			if errors.Is(err, os.ErrPermission) {
				return nil, fmt.Errorf("cannot inspect possible owned process %d after launch; preserve scratch until its ownership is clear: %w", pid, err)
			}
			return nil, fmt.Errorf("cannot inspect possible owned process %d after launch; preserve scratch until its ownership is clear", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// environ_read pins one address space only for the duration of each read syscall.
// ReadFile can silently truncate between reads when exec releases that space.
// Reopen and use one larger read when the buffer fills; never accept a prefix.
func processEnvironment(pid int) ([]byte, error) {
	for size := 64 << 10; size <= 8<<20; size *= 2 {
		file, err := os.Open(fmt.Sprintf("/proc/%d/environ", pid))
		if err != nil {
			return nil, err
		}
		buffer := make([]byte, size)
		count, err := file.Read(buffer)
		closeErr := file.Close()
		if errors.Is(err, io.EOF) {
			err = nil
		}
		if err = errors.Join(err, closeErr); err != nil {
			return nil, err
		}
		if count < len(buffer) {
			return buffer[:count], nil
		}
	}
	return nil, fmt.Errorf("process %d environment exceeds ownership inspection limit", pid)
}
