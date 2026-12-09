package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/credentials"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/loginservice"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func serviceCommand(ctx context.Context, args []string, output io.Writer) error {
	if len(args) != 1 || (args[0] != "install" && args[0] != "status" && args[0] != "remove" && args[0] != "run") {
		return errors.New("usage: dirigent service <install|status|remove>")
	}
	root, err := controlroot.Discover(".")
	if err != nil {
		if args[0] == "run" {
			fmt.Fprintf(output, "Login engine stopped: %v\nRepair the control root, then run dirigent start.\n", err)
			return nil
		}
		return err
	}
	if args[0] == "run" {
		// Expected policy/prerequisite failures must not trigger a manager restart loop.
		if err := runLoginEngine(ctx, root, output); err != nil {
			fmt.Fprintf(output, "Login engine stopped: %v\nRepair the prerequisite, then run dirigent start.\n", err)
		}
		return nil
	}
	manager, err := repositoryLoginManager(root)
	if err != nil {
		return err
	}
	switch args[0] {
	case "install":
		policy, err := controlroot.Load(root)
		if err != nil {
			return err
		}
		if err := policy.CheckDependencies(root); err != nil {
			return err
		}
		store, err := newMachineLoginStore()
		if err != nil {
			return err
		}
		if _, err := store.LoadMachineLogin(policy.APIOrigin); errors.Is(err, credentials.ErrNoMachineLogin) {
			return fmt.Errorf("login services need this machine signed in: %w", signedOutError{policy.APIOrigin})
		} else if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(root, ".dirigent/logs"), 0700); err != nil {
			return err
		}
		return manager.Install(ctx, output)
	case "status":
		return manager.Status(ctx, output)
	case "remove":
		path, err := manager.File()
		if err != nil {
			return err
		}
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return manager.Remove(ctx, output)
		} else if err != nil {
			return err
		}
		if _, err := localengine.Call(ctx, filepath.Join(root, ".dirigent"), localengine.Request{Version: localengine.ProtocolVersion, Method: "health"}); err == nil {
			if err := engineCommand(ctx, "stop", nil, nil, output); err != nil {
				return fmt.Errorf("service retained until engine stops: %w", err)
			}
		} else if !engineAbsent(err) {
			return err
		}
		return manager.Remove(ctx, output)
	}
	return nil
}

func runLoginEngine(ctx context.Context, root string, output io.Writer) error {
	control := filepath.Join(root, ".dirigent")
	for {
		_, err := localengine.Call(ctx, control, localengine.Request{Version: localengine.ProtocolVersion, Method: "health"})
		if engineAbsent(err) {
			err = runEngineMode(ctx, root, output, true)
			if errors.Is(err, localengine.ErrStopped) {
				fmt.Fprintln(output, "Engine intentionally stopped; run dirigent start to restart.")
				return nil
			}
			if !errors.Is(err, localengine.ErrAlreadyRunning) {
				return err
			}
		} else if err != nil {
			return err
		}
		// A detached start may already own the engine. Observe it without replacing it;
		// after a crash the same kernel lock and durable recovery protect takeover.
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func repositoryLoginManager(root string) (loginservice.Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return loginservice.Manager{}, err
	}
	binary, err := os.Executable()
	if err != nil {
		return loginservice.Manager{}, err
	}
	return loginservice.Manager{Platform: runtime.GOOS, Home: home, ConfigDir: os.Getenv("XDG_CONFIG_HOME"), Root: root, Executable: binary, Path: os.Getenv("PATH"), UID: os.Getuid()}, nil
}

// The login manager may start before networking is ready. Retry only transport
// failures with a bounded request and quiet cadence; policy/auth failures stop.
func openStartupSession(ctx context.Context, client *workerapi.Client, options workerapi.SessionOptions, service bool, output io.Writer, retryDelay time.Duration) (*workerapi.Session, error) {
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		session, err := client.OpenSession(requestCtx, options)
		cancel()
		if err == nil || !service || !retryableStartup(err) || ctx.Err() != nil {
			return session, err
		}
		fmt.Fprintf(output, "Coordinator unavailable; login engine will retry in %s.\n", retryDelay)
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
func retryableStartup(err error) bool {
	if errors.Is(err, workerapi.ErrContractIncompatible) {
		return false
	}
	var api *workerapi.APIError
	if errors.As(err, &api) {
		return api.Retryable
	}
	var status *workerapi.HTTPStatusError
	if errors.As(err, &status) {
		return status.Status == 429 || status.Status >= 500
	}
	var network net.Error
	return errors.As(err, &network)
}
