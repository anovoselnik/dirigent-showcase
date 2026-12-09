package diagnostics_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/diagnostics"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

func TestBundleExcludesPrivateStateAndWorksWithBrokenConfiguration(t *testing.T) {
	root, err := os.MkdirTemp("", "dg-diag-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	engine, err := localengine.Open(localengine.Options{Root: filepath.Join(root, ".dirigent"), Repository: "private-org/private-source"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := os.WriteFile(filepath.Join(root, ".dirigent", "config.toml"), []byte("BROKEN secret-credential raw-agent-output diff-source"), 0600); err != nil {
		t.Fatal(err)
	}
	bundle := diagnostics.Collect(context.Background(), root)
	if bundle.ConfigurationValid || bundle.AnalyticsEnabled || !bundle.EngineReachable {
		t.Fatalf("unexpected diagnostics: %+v", bundle)
	}
	path := filepath.Join(t.TempDir(), "bundle.json")
	if err := diagnostics.Write(path, bundle); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{root, "private-org", "private-source", "secret-credential", "raw-agent-output", "diff-source", "BROKEN"} {
		if strings.Contains(string(data), private) {
			t.Fatalf("bundle disclosed %q", private)
		}
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 13 {
		t.Fatalf("unexpected diagnostic fields: %v", fields)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal("bundle not private")
	}
	if err := diagnostics.Write(path, bundle); err == nil {
		t.Fatal("overwrote existing bundle")
	}
	link := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := diagnostics.Write(link, bundle); err == nil {
		t.Fatal("followed symlink")
	}
}
