package scheduler_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/scheduler"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type coordinatorConnection struct{}

// liveness wraps the task coordinator, counting heartbeats and optionally
// hanging every request on one keep-alive connection that has silently died.
type liveness struct {
	remote     *taskCoordinator
	mu         sync.Mutex
	dead       net.Conn
	killNext   bool
	heartbeats []string
	hung       int
}

func (l *liveness) serve(w http.ResponseWriter, r *http.Request) {
	conn := r.Context().Value(coordinatorConnection{}).(net.Conn)
	// The server notices a client closing the connection only after the
	// request body is consumed, so drain it before a hung handler waits.
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	heartbeat := strings.HasSuffix(r.URL.Path, "/heartbeats")
	l.mu.Lock()
	if l.killNext && heartbeat {
		l.dead, l.killNext = conn, false
	}
	dead := conn == l.dead
	if dead {
		l.hung++
	} else if heartbeat {
		l.heartbeats = append(l.heartbeats, string(body))
	}
	l.mu.Unlock()
	if dead {
		<-r.Context().Done()
		return
	}
	l.remote.serve(w, r)
}

func (l *liveness) heartbeatCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.heartbeats)
}

func startLiveness(t *testing.T, options scheduler.Options) (*liveness, *localengine.Engine, string) {
	t.Helper()
	l := &liveness{remote: &taskCoordinator{policy: taskPolicy()}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(l.serve))
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, coordinatorConnection{}, conn)
	}
	server.Start()
	t.Cleanup(server.Close)
	root := testenv.TempDir(t)
	engine, err := localengine.Open(localengine.Options{Root: root, Repository: "acme/widget"})
	if err != nil {
		t.Fatal(err)
	}
	client, _ := workerapi.NewClient(server.URL, "project-secret")
	options.Engine, options.Client, options.Repository, options.Publication, options.DevelopmentMode = engine, client, "acme/widget", reviewReady, "automatic"
	options.Session = workerapi.SessionOptions{ProjectID: 40, ClientName: "test", ClientVersion: "development"}
	options.Execute = func(context.Context, *workerapi.TaskAttempt) (scheduler.Result, error) {
		return scheduler.Result{}, nil
	}
	worker, err := scheduler.New(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			engine.Close()
		}
	})
	return l, engine, root
}

func journal(t *testing.T, root string) []localengine.Event {
	t.Helper()
	var events []localengine.Event
	cursor := uint64(0)
	for {
		response, err := localengine.Call(context.Background(), root, localengine.Request{Version: 1, Method: "replay", Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, response.Events...)
		if !response.More || len(response.Events) == 0 {
			return events
		}
		cursor = response.Events[len(response.Events)-1].Cursor
	}
}

func TestHungCoordinatorConnectionRecoversWithoutDegrading(t *testing.T) {
	l, engine, root := startLiveness(t, scheduler.Options{PollInterval: 50 * time.Millisecond, RequestBudget: 400 * time.Millisecond})
	eventually(t, func() bool { return l.heartbeatCount() >= 1 })
	l.mu.Lock()
	l.killNext = true
	before := len(l.heartbeats)
	l.mu.Unlock()
	eventually(t, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.hung >= 1 && len(l.heartbeats) >= before+2
	})
	for _, event := range journal(t, root) {
		if event.Kind == localengine.Worker && event.State == "degraded" {
			t.Fatalf("hung connection reported degraded: %s", event.Message)
		}
	}
	if state := engine.Snapshot().State; state != "idle" {
		t.Fatalf("worker state after recovery: %s", state)
	}
}

func TestIdleHeartbeatsKeepDesignedCadenceAndWakeOnLocalChange(t *testing.T) {
	if scheduler.HeartbeatInterval < 5*time.Second || scheduler.HeartbeatInterval > time.Minute {
		t.Fatalf("heartbeat cadence %s is outside the documented seconds-scale interval", scheduler.HeartbeatInterval)
	}
	var blocker atomic.Value
	blocker.Store("none")
	l, engine, root := startLiveness(t, scheduler.Options{ExecutionBlocker: func() string { return blocker.Load().(string) }})
	eventually(t, func() bool { return l.heartbeatCount() == 1 })
	time.Sleep(2500 * time.Millisecond)
	if count := l.heartbeatCount(); count != 1 {
		t.Fatalf("idle worker sent %d heartbeats inside one interval", count)
	}

	// A local state change the coordinator has not seen wakes one heartbeat
	// without waiting for the interval.
	blocker.Store("care_skill_missing")
	eventually(t, func() bool { return l.heartbeatCount() == 2 })
	l.mu.Lock()
	changed := l.heartbeats[1]
	l.mu.Unlock()
	if !strings.Contains(changed, "care_skill_missing") {
		t.Fatalf("early heartbeat did not report the local change: %s", changed)
	}
	if err := engine.Control(context.Background(), localengine.Request{Method: "pause"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return l.heartbeatCount() == 3 })
	time.Sleep(1500 * time.Millisecond)
	if count := l.heartbeatCount(); count != 3 {
		t.Fatalf("unchanged paused worker sent %d heartbeats", count)
	}
	for _, event := range journal(t, root) {
		if event.Kind == localengine.Worker && event.State == "degraded" {
			t.Fatalf("idle cadence reported degraded: %s", event.Message)
		}
	}
}
