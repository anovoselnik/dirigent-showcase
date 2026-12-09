package commandcenter_test

import (
	"context"
	"errors"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/commandcenter"
	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

type display struct {
	mu     sync.Mutex
	frames chan string
	fail   bool
}

func (d *display) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		return 0, io.ErrClosedPipe
	}
	select {
	case d.frames <- string(p):
	default:
	}
	return len(p), nil
}
func awaitFrame(t *testing.T, d *display, want string) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-d.frames:
			if strings.Contains(frame, want) {
				return
			}
		case <-timer.C:
			t.Fatalf("no frame containing %q", want)
		}
	}
}
func TestCommandCenterDetachResizeAndRenderFailurePreserveEngine(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: "pr-39", State: "running"}); err != nil {
		t.Fatal(err)
	}
	before := engine.Snapshot()
	for _, failure := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		keys := make(chan byte, 1)
		sizes := make(chan commandcenter.Size, 1)
		d := &display{frames: make(chan string, 32)}
		done := make(chan error, 1)
		go func() {
			done <- commandcenter.Run(ctx, root, d, commandcenter.Options{Keys: keys, Sizes: sizes, Width: 120, Height: 35})
		}()
		awaitFrame(t, d, "pr-39")
		sizes <- commandcenter.Size{Width: 30, Height: 5}
		awaitFrame(t, d, "Terminal too small")
		if failure {
			d.mu.Lock()
			d.fail = true
			d.mu.Unlock()
			sizes <- commandcenter.Size{Width: 120, Height: 35}
		} else {
			keys <- 'q'
		}
		select {
		case err := <-done:
			if failure && !errors.Is(err, io.ErrClosedPipe) || !failure && err != nil {
				t.Fatalf("exit: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("client did not exit")
		}
		cancel()
		response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "health"})
		if err != nil || response.Snapshot.PID != before.PID || response.Snapshot.Tasks["pr-39"].State != "running" || response.Snapshot.Paused {
			t.Fatalf("client changed engine: %+v %v", response, err)
		}
		if other, err := localengine.Open(localengine.Options{Root: root}); err == nil {
			other.Close()
			t.Fatal("client released engine lock")
		}
	}
}

func TestCommandCenterReconnectsAfterEngineRestart(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { engine.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &display{frames: make(chan string, 64)}
	keys := make(chan byte, 1)
	done := make(chan error, 1)
	go func() {
		done <- commandcenter.Run(ctx, root, d, commandcenter.Options{Keys: keys, Width: 120, Height: 35})
	}()
	awaitFrame(t, d, "acme/widget")
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	awaitFrame(t, d, "reconnecting")
	engine, err = localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Emit(localengine.Event{Kind: localengine.Task, TaskID: "after-reconnect", State: "running"}); err != nil {
		t.Fatal(err)
	}
	awaitFrame(t, d, "after-reconnect")
	keys <- 'q'
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestWarmFirstPaintAndOutputRenderUnder100Milliseconds(t *testing.T) {
	testenv.TimingBudget(t)
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/performance"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	for _, e := range recording(t)[:5] {
		e.Cursor = 0
		if err := engine.Emit(e); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &display{frames: make(chan string, 64)}
	keys := make(chan byte, 1)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- commandcenter.Run(ctx, root, d, commandcenter.Options{Keys: keys, Width: 120, Height: 35})
	}()
	awaitFrame(t, d, "acme/performance")
	firstPaint := time.Since(start)
	if firstPaint >= 100*time.Millisecond {
		t.Errorf("warm first paint: %s", firstPaint)
	}
	start = time.Now()
	if err := engine.Emit(localengine.Event{Kind: localengine.Agent, TaskID: "pr-40", State: "running", Source: localengine.AgentStdout, Message: "latency marker"}); err != nil {
		t.Fatal(err)
	}
	awaitFrame(t, d, "latency marker")
	latency := time.Since(start)
	if latency >= 100*time.Millisecond {
		t.Errorf("output-to-render: %s", latency)
	}
	t.Logf("warm first paint %s; persisted output-to-render %s", firstPaint, latency)
	keys <- 'q'
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Confirmations remain captured across resize, but cannot execute while hidden.
func TestSmallTerminalCannotSubmitControlsAndNavigationRestoresHints(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/controls"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &display{frames: make(chan string, 64)}
	keys := make(chan byte, 32)
	sizes := make(chan commandcenter.Size, 1)
	done := make(chan error, 1)
	go func() {
		done <- commandcenter.Run(ctx, root, d, commandcenter.Options{Keys: keys, Sizes: sizes, Width: 80, Height: 24})
	}()
	awaitFrame(t, d, "acme/controls")
	keys <- 'x'
	awaitFrame(t, d, "y confirm")
	sizes <- commandcenter.Size{Width: 30, Height: 5}
	awaitFrame(t, d, "Terminal too small")
	keys <- 'y'
	keys <- 'p'
	keys <- 'n'
	awaitFrame(t, d, "Terminal too small")
	// A following navigation key is processed after the blocked confirmation.
	keys <- 'h'
	sizes <- commandcenter.Size{Width: 80, Height: 24}
	awaitFrame(t, d, "WORKER HEALTH")
	if engine.Snapshot().Paused || engine.Snapshot().State == "stopped" {
		t.Fatal("small terminal submitted a control")
	}
	if _, err := localengine.Call(ctx, root, localengine.Request{Version: 1, Method: "health"}); err != nil {
		t.Fatalf("hidden confirmation stopped engine: %v", err)
	}
	keys <- 'x'
	awaitFrame(t, d, "y confirm")
	keys <- 'n'
	awaitFrame(t, d, "Control dismissed")
	keys <- 'h'
	awaitFrame(t, d, "p pause/resume")
	keys <- 'q'
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTerminalSequencesPreserveOpenPanelAndIgnorePastedControls(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/keys"})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &display{frames: make(chan string, 64)}
	keys := make(chan byte, 64)
	done := make(chan error, 1)
	t.Setenv("NO_COLOR", "1")
	go func() {
		done <- commandcenter.Run(ctx, root, d, commandcenter.Options{Keys: keys, Width: 80, Height: 24, Terminal: true})
	}()
	awaitFrame(t, d, "acme/keys")
	keys <- '?'
	awaitFrame(t, d, "KEYBOARD")
	for _, key := range []byte("\x1b[6~") {
		keys <- key
	}
	awaitFrame(t, d, "Stop active execution")
	for _, key := range []byte("\x1b[200~pxyq\x1b[201~") {
		keys <- key
	}
	keys <- 27
	awaitFrame(t, d, "LIVE OUTPUT")
	keys <- 'q'
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if engine.Snapshot().Paused {
		t.Fatal("pasted shortcut paused worker")
	}
}

type cleanupFailureWriter struct {
	frameErr   error
	cleanupErr error
}

func (w cleanupFailureWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "\x1b[?1049l") {
		return 0, w.cleanupErr
	}
	if strings.Contains(string(p), "DIRIGENT") && w.frameErr != nil {
		return 0, w.frameErr
	}
	return len(p), nil
}
func TestTerminalCleanupFailureIsReturnedWithoutHidingRenderFailure(t *testing.T) {
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	cleanupErr := errors.New("cleanup write failed")
	for _, frameErr := range []error{nil, io.ErrClosedPipe} {
		keys := make(chan byte, 1)
		keys <- 'q'
		err := commandcenter.Run(context.Background(), root, cleanupFailureWriter{frameErr, cleanupErr}, commandcenter.Options{Keys: keys, Terminal: true})
		want := cleanupErr
		if frameErr != nil {
			want = frameErr
		}
		if !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
}
