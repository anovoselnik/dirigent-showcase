package releases_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/releases"
)

func TestActivationLeavesLiveEngineAndRollbackRebuildPreservesWorkspace(t *testing.T) {
	shortRoot := testenv.TempDir(t)
	var err error
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(shortRoot)
	control := filepath.Join(shortRoot, ".dirigent")
	engine, err := localengine.Open(localengine.Options{Root: control, Repository: "acme/repo"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := engine.Emit(localengine.Event{Kind: localengine.Worker, State: "busy", Health: &localengine.Health{Version: "v0.1.0-preview.1"}}); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(control, "workspaces/trees/issue-1")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(workspace, "uncommitted.txt")
	os.WriteFile(file, []byte("preserve me"), 0600)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub := &key.PublicKey
	manager := releases.Manager{Root: testenv.TempDir(t), PublicKey: pub, Platform: "linux-amd64", Smoke: func(context.Context, string, releases.Manifest) error { return nil }}
	for _, version := range []string{"v0.1.0-preview.1", "v0.1.0-preview.2"} {
		if err := installFixture(t, manager, key, version); err != nil {
			t.Fatal(err)
		}
	}
	response, err := localengine.Call(context.Background(), control, localengine.Request{Version: 1, Method: "health"})
	if err != nil || response.Snapshot.Health.Version != "v0.1.0-preview.1" {
		t.Fatalf("engine swapped: %+v %v", response, err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	// A newer disposable projection must not make the retained version unusable.
	db, err := sql.Open("sqlite", filepath.Join(control, "state/worker.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version=999"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := manager.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered, err := localengine.Open(localengine.Options{Root: control, Repository: "acme/repo"})
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "preserve me" {
		t.Fatalf("workspace lost: %s %v", data, err)
	}
	backups, _ := filepath.Glob(filepath.Join(control, "state/worker.db.backup-*"))
	if len(backups) == 0 {
		t.Fatal("projection was not preserved before rebuilding")
	}
}
