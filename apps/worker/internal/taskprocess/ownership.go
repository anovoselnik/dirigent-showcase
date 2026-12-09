package taskprocess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type registryKey struct{}
type processRecord struct {
	PID          int
	Identity     string
	Token        string
	StartedAfter string
}

func WithRegistry(ctx context.Context, directory string) context.Context {
	return context.WithValue(ctx, registryKey{}, directory)
}

// TaskContext scopes cleanup to one active task. Engine recovery still walks all
// scopes only after it holds exclusive ownership of the stopped run.
func TaskContext(ctx context.Context) context.Context {
	directory, _ := ctx.Value(registryKey{}).(string)
	if directory == "" {
		return ctx
	}
	return WithRegistry(ctx, filepath.Join(directory, "task-"+uuid.NewString()))
}

func ConfirmStopped(ctx context.Context) error {
	directory, _ := ctx.Value(registryKey{}).(string)
	if directory == "" {
		return nil
	}
	return Recover(directory)
}

func prepareRecord(ctx context.Context, token string) (string, error) {
	directory, _ := ctx.Value(registryKey{}).(string)
	if directory == "" {
		return "", nil
	}
	startedAfter, err := processIdentity(os.Getpid())
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(filepath.Join(directory, "process-"+token), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	// The filename carries launch identity even if the initial write is interrupted.
	data, _ := json.Marshal(processRecord{Token: token, StartedAfter: startedAfter})
	_, err = f.Write(data)
	err = errors.Join(err, f.Sync())
	name := f.Name()
	return name, errors.Join(err, f.Close(), syncDirectory(directory))
}

func recordStarted(path string, pid int, token string) (string, error) {
	if path == "" {
		return "", nil
	}
	identity, err := processIdentity(pid)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(processRecord{PID: pid, Identity: identity, Token: token})
	if err != nil {
		return identity, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".process-write-")
	if err != nil {
		return identity, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return identity, err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return identity, err
	}
	return identity, syncDirectory(filepath.Dir(path))
}

// Recover stops only groups whose launch identity was recorded by this engine.
// An interrupted gated launch is settled automatically; reused leaders remain blocked.
func Recover(directory string) error {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".process-write-") {
			if err := os.Remove(filepath.Join(directory, entry.Name())); err != nil {
				return err
			}
			continue
		}
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "task-") {
			if _, err := uuid.Parse(strings.TrimPrefix(entry.Name(), "task-")); err != nil {
				return errors.New("unsafe process task scope")
			}
			path := filepath.Join(directory, entry.Name())
			if err := Recover(path); err != nil {
				return err
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "process-") {
			return errors.New("unexpected owned process record; inspect before releasing ownership")
		}
		path := filepath.Join(directory, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("unsafe owned process record")
		}
		data, err := os.ReadFile(path)
		var record processRecord
		decodeErr := json.Unmarshal(data, &record)
		if err != nil {
			return err
		}
		if record.PID < 2 || record.Identity == "" || decodeErr != nil {
			token := strings.TrimPrefix(entry.Name(), "process-")
			if _, err := uuid.Parse(token); err != nil {
				return errors.New("unsafe process launch identity")
			}
			// No task can pass its pipe gate until the complete PID record was
			// renamed. Any remaining token-bearing wrapper is safe to terminate.
			// A child can only launch after this initial record is durable.
			// A missing lower bound means the write itself never completed.
			if decodeErr == nil && record.StartedAfter != "" {
				if err := stopOwnedGroups(0, token, record.StartedAfter); err != nil {
					return err
				}
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		if record.Token == "" {
			return errors.New("unsafe process ownership token")
		}
		// Verify both the leader start identity and every surviving member.
		// A vanished leader alone cannot establish continuity across downtime.
		current, err := processIdentity(record.PID)
		if err == nil && current != record.Identity {
			return fmt.Errorf("process %d was reused; inspect the ownership record before restarting", record.PID)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := stopOwnedGroups(record.PID, record.Token, record.Identity); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

// A child may start its own session. Discover every inherited ownership token,
// verify the complete group before signaling, and repeat until none can execute.
func stopOwnedGroups(leader int, token, startedAfter string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		groups, err := ownedGroups(token, startedAfter)
		if err != nil {
			return err
		}
		if leader > 1 {
			groups = append(groups, leader)
			leader = 0
		}
		if len(groups) == 0 {
			return nil
		}
		seen := map[int]bool{}
		for _, group := range groups {
			if seen[group] {
				continue
			}
			seen[group] = true
			owned, err := ownedGroup(group, token)
			if err != nil {
				return err
			}
			if !owned {
				return fmt.Errorf("cannot prove ownership of process group %d; inspect it before releasing the run", group)
			}
			if err := syscall.Kill(-group, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
				return err
			}
			if err := waitStopped(group); err != nil {
				return err
			}
		}
		if time.Now().After(deadline) {
			return errors.New("owned task descendants have not stopped")
		}
	}
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func waitStopped(pgid int) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		alive, err := groupExecuting(pgid)
		if err != nil {
			return err
		}
		if !alive {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("owned process group %d has not stopped", pgid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Zombies cannot execute or mutate a workspace and may await their OS reaper.
func groupExecuting(pgid int) (bool, error) {
	out, err := exec.Command("ps", "-axo", "pgid=,stat=").Output()
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		var group int
		var state string
		if _, err := fmt.Sscan(line, &group, &state); err == nil && group == pgid && !strings.HasPrefix(state, "Z") {
			return true, nil
		}
	}
	return false, nil
}

func processToken() string { return uuid.NewString() }

const ownershipEnvironment = "DIRIGENT_OWNED_PROCESS"
