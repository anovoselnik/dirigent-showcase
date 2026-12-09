package localengine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

func TestLocalControlOwnsRootAndRejectsIncompatibleClients(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if other, err := localengine.Open(localengine.Options{Root: root}); err == nil {
		other.Close()
		t.Fatal("second engine acquired control root")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	response, err := localengine.Call(ctx, root, localengine.Request{Version: 1, Method: "health"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Snapshot.Repository != "acme/widget" || response.Snapshot.PID != os.Getpid() {
		t.Fatalf("snapshot: %+v", response)
	}
	for path, mode := range map[string]os.FileMode{"runtime": 0700, "runtime/control.sock": 0600, "runtime/engine.pid": 0600} {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("permissions %s: %v %v", path, info, err)
		}
	}
	_, err = localengine.Call(ctx, root, localengine.Request{Version: 99, Method: "health"})
	if err == nil || !strings.Contains(err.Error(), "update") {
		t.Fatalf("protocol mismatch: %v", err)
	}
}

func TestReconnectReplaysOrderedEventsAndRestoresPausedState(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget", Secrets: []string{"private-value"}})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	before := engine.Snapshot().Cursor
	if err := engine.Emit(localengine.Event{Kind: localengine.Command, TaskID: "pr-38", State: "running", Message: "output private-value"}); err != nil {
		t.Fatal(err)
	}
	response, err := localengine.Call(ctx, root, localengine.Request{Version: 1, Method: "replay", Cursor: before})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Events) != 1 || response.Events[0].Message != "output [REDACTED]" {
		t.Fatalf("replay: %+v", response)
	}
	cursor := response.Events[0].Cursor
	stream, err := localengine.Subscribe(ctx, root, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: "pr-38", State: "running"}); err != nil {
		t.Fatal(err)
	}
	event, err := stream.Next()
	if err != nil || event.Cursor <= cursor || event.Kind != localengine.Task {
		t.Fatalf("live event: %+v %v", event, err)
	}
	stream.Close() // Client failure does not change ownership.
	if _, err := localengine.Call(ctx, root, localengine.Request{Version: 1, Method: "pause"}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	engine, err = localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	state := engine.Snapshot()
	if !state.Paused || state.Tasks["pr-38"].State != "interrupted" || state.Cursor <= cursor {
		t.Fatalf("recovered state: %+v", state)
	}
	response, err = localengine.Call(ctx, root, localengine.Request{Version: 1, Method: "replay", Cursor: cursor})
	if err != nil || len(response.Events) < 3 {
		t.Fatalf("reconnect: %+v %v", response, err)
	}
}

func TestCrashRecoveryRebuildsCorruptProjectionWithoutDeletingEvidence(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Worker, State: "paused"}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Workspace, TaskID: "pr-38", State: "retained", Workspace: "workspaces/pr-38"}); err != nil {
		t.Fatal(err)
	}
	cursor := engine.Snapshot().Cursor
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	evidence := filepath.Join(root, "workspaces/pr-38/pending-effect.txt")
	if err := os.MkdirAll(filepath.Dir(evidence), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidence, []byte("pending external effect"), 0600); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(root, "state/worker.db")
	if err := os.WriteFile(database, []byte("partial SQLite projection"), 0600); err != nil {
		t.Fatal(err)
	}
	logs, err := filepath.Glob(filepath.Join(root, "logs/activity-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(logs[len(logs)-1], os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	log.WriteString(`{"cursor":`)
	log.Close()
	if err := os.WriteFile(filepath.Join(root, "runtime/engine.pid"), []byte("invalid partial pid"), 0600); err != nil {
		t.Fatal(err)
	}
	engine, err = localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	snapshot := engine.Snapshot()
	if !snapshot.Paused || snapshot.Cursor <= cursor || snapshot.Tasks["pr-38"].Workspace != "workspaces/pr-38" {
		t.Fatalf("rebuilt projection: %+v", snapshot)
	}
	backups, err := filepath.Glob(database + ".backup-*")
	if err != nil || len(backups) == 0 {
		t.Fatalf("no database backup: %v", err)
	}
	if data, err := os.ReadFile(evidence); err != nil || string(data) != "pending external effect" {
		t.Fatalf("evidence changed: %v", err)
	}
	if data, err := os.ReadFile(logs[len(logs)-1]); err != nil || !strings.HasSuffix(string(data), `{"cursor":`) {
		t.Fatalf("crash-torn journal was changed: %v", err)
	}
}

func TestActivityFamiliesReduceToPublicStateAndStayRedacted(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget", Secrets: []string{"top-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	for _, kind := range []localengine.Kind{localengine.Worker, localengine.Queue, localengine.Task, localengine.Workspace, localengine.Command, localengine.Agent, localengine.Effect, localengine.Retry, localengine.Cancellation} {
		if err := engine.Emit(localengine.Event{Kind: kind, State: "running", TaskID: "pr-38", Queued: 3, Message: "top-secret Authorization: Bearer hidden-token", Workspace: "workspaces/pr-38"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Cancellation, TaskID: "pr-38", State: "operator_cancelled"}); err != nil {
		t.Fatal(err)
	}
	snapshot := engine.Snapshot()
	if snapshot.Queued != 3 || snapshot.Tasks["pr-38"].State != "operator_cancelled" {
		t.Fatalf("reduction: %+v", snapshot)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	logs, _ := filepath.Glob(filepath.Join(root, "logs/activity-*.jsonl"))
	for _, path := range logs {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "top-secret") || strings.Contains(string(data), "hidden-token") {
			t.Fatal("credentials reached local persistence")
		}
	}
}

func TestRuntimeSymlinksAreRejectedAndReusedPIDDoesNotOwnTheLock(t *testing.T) {
	root := testenv.TempDir(t)
	outside := testenv.TempDir(t)
	if err := os.Symlink(outside, filepath.Join(root, "runtime")); err != nil {
		t.Fatal(err)
	}
	if e, err := localengine.Open(localengine.Options{Root: root}); err == nil {
		e.Close()
		t.Fatal("followed runtime symlink")
	}
	os.Remove(filepath.Join(root, "runtime"))
	os.Mkdir(filepath.Join(root, "runtime"), 0700)
	pidPath := filepath.Join(root, "runtime/engine.pid")
	pid := fmt.Sprint(os.Getpid())
	os.WriteFile(pidPath, []byte(pid), 0600)
	engine, err := localengine.Open(localengine.Options{Root: root})
	if err != nil {
		t.Fatal("numeric PID must not override exclusive kernel lock", err)
	}
	engine.Close()

}

func TestIncompatibleAndPartialSQLiteSchemasAreBackedUpAndRebuilt(t *testing.T) {
	for _, damage := range []string{"PRAGMA user_version=999", "DROP TABLE projection; CREATE TABLE projection(wrong TEXT)", `UPDATE projection SET snapshot='{"cursor":999999999,"paused":"broken"}'`} {
		t.Run(damage[:6], func(t *testing.T) {
			root := testenv.TempDir(t)
			engine, err := localengine.Open(localengine.Options{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Emit(localengine.Event{Kind: localengine.Worker, State: "paused"}); err != nil {
				t.Fatal(err)
			}
			engine.Close()
			path := filepath.Join(root, "state/worker.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(damage); err != nil {
				t.Fatal(err)
			}
			db.Close()
			before, _ := filepath.Glob(path + ".backup-*")
			engine, err = localengine.Open(localengine.Options{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			if !engine.Snapshot().Paused {
				t.Fatal("rebuild lost pause state")
			}
			after, _ := filepath.Glob(path + ".backup-*")
			if len(after) <= len(before) {
				t.Fatal("migration did not preserve the original database")
			}
		})
	}
}

func TestJournalRotationPagesReplayAndResetsExpiredCursors(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	cursor := engine.Snapshot().Cursor
	for i := 0; i < 1050; i++ {
		if err := engine.Emit(localengine.Event{Kind: localengine.Command, State: "stdout", Message: strings.Repeat("x", 8192)}); err != nil {
			t.Fatal(err)
		}
	}
	response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "replay", Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Events) != 256 || !response.More {
		t.Fatalf("bounded replay: %d events, more=%v", len(response.Events), response.More)
	}
	last := cursor
	seen := 0
	for {
		for _, event := range response.Events {
			if event.Cursor != last+1 {
				t.Fatal("replay skipped or repeated an event")
			}
			last = event.Cursor
			seen++
		}
		if !response.More {
			break
		}
		response, err = localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "replay", Cursor: last})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen != 1050 {
		t.Fatalf("replayed %d events", seen)
	}
	logs, _ := filepath.Glob(filepath.Join(root, "logs/activity-*.jsonl"))
	if len(logs) < 2 {
		t.Fatal("log sink did not rotate")
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(logs[0], old, old); err != nil {
		t.Fatal(err)
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Worker, State: "paused"}); err != nil {
		t.Fatal(err)
	}
	response, err = localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "replay", Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	if !response.Reset || response.Snapshot == nil || !response.Snapshot.Paused {
		t.Fatalf("expired cursor not reset: %+v", response)
	}
	engine.Close()
	if err := os.WriteFile(filepath.Join(root, "state/worker.db"), []byte("corrupt after retention"), 0600); err != nil {
		t.Fatal(err)
	}
	engine, err = localengine.Open(localengine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if !engine.Snapshot().Paused {
		t.Fatal("retained checkpoint could not rebuild projection")
	}
}

func TestCrashBeforeFirstSegmentRecordPreservesEvidenceAndRestarts(t *testing.T) {
	for _, partial := range []string{"", `{"cursor":`} {
		t.Run(fmt.Sprint(len(partial)), func(t *testing.T) {
			root := testenv.TempDir(t)
			if err := os.Mkdir(filepath.Join(root, "logs"), 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "logs/activity-00000000000000000001.jsonl")
			if err := os.WriteFile(path, []byte(partial), 0600); err != nil {
				t.Fatal(err)
			}
			engine, err := localengine.Open(localengine.Options{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			preserved, _ := filepath.Glob(path + ".incomplete-*")
			if len(preserved) != 1 {
				t.Fatal("incomplete segment evidence was not retained")
			}
			if data, err := os.ReadFile(preserved[0]); err != nil || string(data) != partial {
				t.Fatalf("incomplete evidence changed: %v", err)
			}
		})
	}
}

func TestLargeReplayPagesAdvanceAcrossCacheDiskAndSubscription(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { engine.Close() }()
	cursor := engine.Snapshot().Cursor
	// JSON escapes each '<' to six bytes. The wire budget must include all
	// fields and rotation checkpoints, not just raw message length.
	payload := strings.Repeat("<", 8192)
	for i := 0; i < 64; i++ {
		if err := engine.Emit(localengine.Event{Kind: localengine.Command, TaskID: payload, State: payload, Message: payload, Workspace: payload}); err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []string{"cache", "disk"} {
		t.Run(source, func(t *testing.T) {
			if source == "disk" {
				if err := engine.Close(); err != nil {
					t.Fatal(err)
				}
				engine, err = localengine.Open(localengine.Options{Root: root})
				if err != nil {
					t.Fatal(err)
				}
			}
			last := cursor
			count := 0
			pages := 0
			for {
				response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "replay", Cursor: last})
				if err != nil {
					t.Fatal(err)
				}
				pages++
				for _, event := range response.Events {
					if event.Cursor != last+1 {
						t.Fatal("replay skipped or repeated a cursor")
					}
					last = event.Cursor
					if event.Kind == localengine.Command {
						count++
						if event.Message != payload {
							t.Fatal("replay truncated event data")
						}
					}
				}
				if !response.More {
					break
				}
				if len(response.Events) == 0 {
					t.Fatal("replay cannot advance")
				}
			}
			if count != 64 || pages < 2 {
				t.Fatalf("replayed %d commands in %d pages", count, pages)
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := localengine.Subscribe(ctx, root, cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for i := 0; i < 64; i++ {
		event, err := stream.Next()
		if err != nil {
			t.Fatal(err)
		}
		if event.Cursor != cursor+uint64(i)+1 || event.Message != payload {
			t.Fatal("subscription skipped or changed replayed data")
		}
	}
}

func TestCommandCenterDetailsSurviveReplayAndStayRedacted(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget", Secrets: []string{"private-value"}})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	initial := engine.Snapshot()
	for _, event := range []localengine.Event{
		{Kind: localengine.Task, TaskID: "pr-39", State: "running", Stage: "review", Details: &localengine.TaskDetails{Dependencies: "Position 2; prerequisite private-value", Resource: "PR #39", Trigger: "webhook", Head: "abc123", Provider: "codex", Skill: "repo:review", Handoff: "private-value"}},
		{Kind: localengine.Agent, TaskID: "pr-39", State: "running", Source: localengine.AgentStderr, Message: "private-value"},
		{Kind: localengine.Worker, State: "idle", Health: &localengine.Health{Coordinator: "connected", Webhook: "unknown", Version: "development", Update: "unknown"}},
	} {
		if err := engine.Emit(event); err != nil {
			t.Fatal(err)
		}
	}
	response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "replay", Cursor: initial.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range response.Events {
		initial.Apply(event)
	}
	task := initial.Tasks["pr-39"]
	if task.Dependencies != "Position 2; prerequisite [REDACTED]" {
		t.Fatal("dependency context was lost or exposed", task.Dependencies)
	}
	if task.Resource != "PR #39" || task.Handoff != "[REDACTED]" || task.StageName != "review" {
		t.Fatalf("replayed details: %+v", initial)
	}
	response, err = localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
	if err != nil || response.Snapshot.Tasks["pr-39"] != task {
		t.Fatalf("projection and replay disagree: %+v %v", response, err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	engine, err = localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if restored := engine.Snapshot().Tasks["pr-39"]; restored.Head != "abc123" || restored.State != "interrupted" || restored.Handoff != "[REDACTED]" {
		t.Fatalf("restored details: %+v", restored)
	}
}

func TestStopAcknowledgesBeforeClosingControlSocket(t *testing.T) {
	for range 20 {
		root := testenv.TempDir(t)
		engine, err := localengine.Open(localengine.Options{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err = localengine.Call(ctx, root, localengine.Request{Version: 1, Method: "stop"})
		cancel()
		if err != nil {
			t.Fatalf("stop response lost: %v", err)
		}
		if err := engine.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoginRecoveryRespectsStopAndExplicitStartPreservesPause(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprint(corrupt), func(t *testing.T) {
			root := testenv.TempDir(t)
			engine, err := localengine.Open(localengine.Options{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			for _, state := range []string{"paused", "operator_stopped"} {
				if err := engine.Emit(localengine.Event{Kind: localengine.Worker, State: state}); err != nil {
					t.Fatal(err)
				}
			}
			if err := engine.Close(); err != nil {
				t.Fatal(err)
			}
			if corrupt {
				if err := os.WriteFile(filepath.Join(root, "state/worker.db"), []byte("broken projection"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				if restored, err := localengine.Open(localengine.Options{Root: root, RespectStop: true}); !errors.Is(err, localengine.ErrStopped) {
					if restored != nil {
						restored.Close()
					}
					t.Fatalf("login resumed stopped engine: %v", err)
				}
			}
			engine, err = localengine.Open(localengine.Options{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			if !engine.Snapshot().Paused || engine.Snapshot().Stopped {
				t.Fatal("explicit start must clear stop, preserve pause")
			}
			engine.Close()
			engine, err = localengine.Open(localengine.Options{Root: root, RespectStop: true})
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			if !engine.Snapshot().Paused {
				t.Fatal("login forgot pause")
			}
		})
	}
}

func TestStopDuringStartupOrOneShotRetainsOwnershipUntilExecutionReturns(t *testing.T) {
	root := filepath.Join(testenv.Checkout(t), ".dirigent")
	other := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, ProjectKey: root})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	abandoned := filepath.Join(root, "workspaces/trees/issue-41")
	if err := os.MkdirAll(abandoned, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(abandoned, "abandoned-edit"), []byte("old turn"), 0600); err != nil {
		t.Fatal(err)
	}
	execution := engine.ExecutionContext(context.Background())
	if _, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "stop"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-execution.Done():
	case <-time.After(time.Second):
		t.Fatal("stop did not reach owned execution")
	}
	if duplicate, err := localengine.Open(localengine.Options{Root: other, ProjectKey: root}); err == nil {
		duplicate.Close()
		t.Fatal("ownership was released before execution returned")
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	successor, err := localengine.Open(localengine.Options{Root: other, ProjectKey: root})
	if err != nil {
		t.Fatal(err)
	}
	successor.Close()
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatal("new control root stranded old issue edits", err)
	}
}
