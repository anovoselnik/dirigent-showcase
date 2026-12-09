package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/releases"
	"github.com/anovoselnik/dirigent/apps/worker/internal/taskprocess"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func releaseManager() (releases.Manager, error) {
	der, err := base64.StdEncoding.DecodeString(buildinfo.PublicKey)
	if err != nil {
		return releases.Manager{}, errors.New("invalid pinned release key")
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	key, ok := parsed.(*ecdsa.PublicKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return releases.Manager{}, errors.New("this build has no trusted release key; install a signed release build")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return releases.Manager{}, err
	}
	root := filepath.Join(home, ".local/share/dirigent")
	// Installation is always per-user and outside a Git work tree.
	existing := root
	for {
		if _, err := os.Stat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return releases.Manager{}, errors.New("cannot resolve installation parent")
		}
		existing = parent
	}
	if exec.Command("git", "-C", existing, "rev-parse", "--show-toplevel").Run() == nil {
		return releases.Manager{}, errors.New("user installation directory is inside a repository")
	}
	return releases.Manager{Root: root, PublicKey: key, Platform: runtime.GOOS + "-" + runtime.GOARCH}, nil
}

func releaseCommand(ctx context.Context, command string, args []string, output io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	channel := flags.String("channel", releaseChannel(), "preview or stable")
	version := flags.String("version", "", "explicit release version")
	options := addConnectionFlags(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected release arguments")
	}
	if *channel != "preview" && *channel != "stable" {
		return errors.New("channel must be preview or stable")
	}
	if command == "compatibility" {
		return compatibility(ctx, options, output)
	}
	manager, err := releaseManager()
	if err != nil {
		return err
	}
	source := releases.GitHub()
	if command == "update-check" {
		d, err := manager.Discover(ctx, source, *channel)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, d.Status(buildinfo.Version))
		return err
	}
	// An explicit binding works outside a checkout for the first install. Updates
	// inside a checkout reuse its configured production Rails binding.
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, rootErr := controlroot.Discover(cwd)
	if *options.apiOrigin == "" && *options.projectID == 0 && rootErr == nil {
		p, err := controlroot.Load(root)
		if err != nil {
			return err
		}
		*options.apiOrigin = p.APIOrigin
		*options.projectID = p.ProjectID
	}
	bound := *options.apiOrigin != "" || *options.projectID != 0
	if bound {
		if err := options.validate(); err != nil {
			return err
		}
	}
	manager.Smoke = func(ctx context.Context, binary string, m releases.Manifest) error {
		smokeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if !bound {
			// A first install happens before the machine signs in or any
			// repository is connected, so there is no Rails project to ask.
			// The staged binary must still run and report its version; login
			// and setup then check the protocol revision against Rails.
			version, err := exec.CommandContext(smokeCtx, binary, "version").Output()
			if err != nil || strings.TrimSpace(string(version)) != m.Version {
				return errors.New("staged binary does not run or report its release version; activation unchanged")
			}
			return nil
		}
		cmd := exec.Command(binary, "compatibility", "--api-origin", *options.apiOrigin, "--project-id", fmt.Sprint(*options.projectID))
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if err := taskprocess.Run(smokeCtx, cmd); err != nil {
			return errors.New("staged binary does not share the Rails worker protocol revision; activation unchanged")
		}
		return nil
	}
	if command == "rollback" {
		if *version != "" {
			return errors.New("rollback selects the retained prior version")
		}
		err = manager.Rollback(ctx)
	} else {
		selected := *version
		if selected == "" {
			discovery, discoverErr := manager.Discover(ctx, source, *channel)
			if discoverErr != nil {
				return discoverErr
			}
			if discovery.Available == "" {
				return errors.New("no verified release discovered; select an explicit --version or retry after the daily interval")
			}
			selected = discovery.Available
		}
		data, sig, err := source.Manifest(ctx, selected)
		if err != nil {
			return err
		}
		manifest, _, err := releases.Verify(data, sig, manager.PublicKey, manager.Platform)
		if err != nil {
			return err
		}
		if manifest.Version != selected || manifest.Channel != *channel {
			return errors.New("signed release does not match selected version/channel")
		}
		err = manager.Install(ctx, data, sig, source.Fetch(selected))
		if err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if err := installCommandLink(manager.Root); err != nil {
		return err
	}
	active, err := manager.Current()
	if err != nil {
		return err
	}
	fmt.Fprintf(output, "Activated %s for future starts. Command: ~/.local/bin/dirigent\n", active.Version)
	if rootErr == nil {
		response, err := localengine.Call(ctx, filepath.Join(root, ".dirigent"), localengine.Request{Version: localengine.ProtocolVersion, Method: "health"})
		if err == nil && response.Snapshot != nil {
			fmt.Fprintf(output, "This repository's engine still runs %s (PID %d). For a safe restart, run `dirigent stop` to stop active execution, then `dirigent start`.\n", response.Snapshot.Health.Version, response.Snapshot.PID)
		} else if !engineAbsent(err) {
			return fmt.Errorf("release activated; could not inspect repository engine: %w", err)
		}
	}
	fmt.Fprintln(output, "Other repository engines keep their running version. Rollback retains workspaces and rebuilds incompatible disposable projections on next start.")
	return nil
}
func installCommandLink(root string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	bin := filepath.Join(home, ".local/bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		return err
	}
	path := filepath.Join(bin, "dirigent")
	target := filepath.Join(root, "current/dirigent")
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return errors.New("~/.local/bin/dirigent exists and is not the managed symlink")
		}
		old, err := os.Readlink(path)
		if err != nil || old != target {
			return errors.New("~/.local/bin/dirigent points to another installation")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(target, path)
}
func compatibility(ctx context.Context, options connectionFlags, output io.Writer) error {
	if err := options.validate(); err != nil {
		return err
	}
	client, _, err := signedInClient(*options.apiOrigin)
	if err != nil {
		return err
	}
	_, err = client.OpenSession(ctx, workerapi.SessionOptions{ProjectID: *options.projectID, ClientName: "dirigent-release-smoke", ClientVersion: buildinfo.Version})
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(map[string]any{"version": buildinfo.Version, "revision": buildinfo.Revision, "projection": buildinfo.Projection, "protocol": workerv1.CurrentProtocolVersion})
}

// Discovery is asynchronous: slow release hosting cannot stall a lease heartbeat.
func releaseStatus(ctx context.Context) func() string {
	var status atomic.Value
	status.Store("unknown")
	manager, err := releaseManager()
	if err != nil {
		return func() string { return "unavailable (unsigned build)" }
	}
	channel := releaseChannel()
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			d, err := manager.Discover(requestCtx, releases.GitHub(), channel)
			cancel()
			if err == nil {
				status.Store(d.Status(buildinfo.Version))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() string { return status.Load().(string) }
}

// Preview installations stay on preview; stable and source builds select stable.
func releaseChannel() string {
	if strings.Contains(buildinfo.Version, "-preview.") {
		return "preview"
	}
	return "stable"
}
