// Package diagnostics exports an allowlist of operational facts, never local activity.
package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/buildinfo"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

type Bundle struct {
	WorkerVersion      string `json:"worker_version"`
	BuildRevision      string `json:"build_revision"`
	SchemaVersion      int    `json:"schema_version"`
	OS                 string `json:"os"`
	Architecture       string `json:"architecture"`
	GoVersion          string `json:"go_version"`
	ConfigurationValid bool   `json:"configuration_valid"`
	EngineReachable    bool   `json:"engine_reachable"`
	EngineState        string `json:"engine_state"`
	Paused             bool   `json:"paused"`
	TaskCount          int    `json:"task_count"`
	Queued             int    `json:"queued"`
	AnalyticsEnabled   bool   `json:"analytics_enabled"`
}

func Collect(ctx context.Context, root string) Bundle {
	_, err := controlroot.Load(root)
	result := Bundle{SchemaVersion: 1, OS: runtime.GOOS, Architecture: runtime.GOARCH, GoVersion: runtime.Version(), ConfigurationValid: err == nil, EngineState: "unavailable"}
	result.WorkerVersion, result.BuildRevision = "development", "unknown"
	if len(buildinfo.Version) <= 64 && regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?$`).MatchString(buildinfo.Version) {
		result.WorkerVersion = buildinfo.Version
	}
	if regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(buildinfo.Revision) {
		result.BuildRevision = buildinfo.Revision
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	response, err := localengine.Call(ctx, filepath.Join(root, ".dirigent"), localengine.Request{Version: localengine.ProtocolVersion, Method: "health"})
	if err != nil || response.Snapshot == nil {
		return result
	}
	snapshot := response.Snapshot
	result.EngineReachable = true
	// Do not serialize Snapshot: details, resource names, handoffs and events are private.
	switch snapshot.State {
	case "running", "stopped", "degraded", "disconnected", "idle", "paused":
		result.EngineState = snapshot.State
	default:
		result.EngineState = "unknown"
	}
	result.Paused, result.TaskCount, result.Queued = snapshot.Paused, len(snapshot.Tasks), snapshot.Queued
	return result
}

func Write(path string, bundle Bundle) error {
	data, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return errors.New("cannot encode diagnostic bundle")
	}
	// Exclusive creation also refuses a pre-existing symlink. No paths from the
	// repository, credentials, database or journal are traversed for this export.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create diagnostic bundle; choose a new file in an existing writable directory")
	}
	written := false
	defer func() {
		file.Close()
		if !written {
			os.Remove(path)
		}
	}()
	if _, err = file.Write(append(data, '\n')); err != nil {
		return errors.New("cannot write diagnostic bundle")
	}
	if err = file.Sync(); err != nil {
		return errors.New("cannot sync diagnostic bundle")
	}
	if err = file.Close(); err != nil {
		return errors.New("cannot close diagnostic bundle")
	}
	written = true
	return nil
}
