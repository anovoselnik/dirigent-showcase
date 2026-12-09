package httpclient

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type connectionKey struct{}

// staleServer answers normally until a pooled connection is declared dead;
// afterwards requests on that connection hang, as they do when a middlebox
// silently drops keep-alive state, while new connections still succeed.
type staleServer struct {
	*httptest.Server
	mu       sync.Mutex
	stale    net.Conn
	stallAll bool
	last     net.Conn
	conns    map[net.Conn]bool
	hung     int
	bodies   []string
	requests int
}

func newStaleServer(t *testing.T) *staleServer {
	t.Helper()
	return startStaleServer(t, false)
}

func startStaleServer(t *testing.T, http2 bool) *staleServer {
	t.Helper()
	server := &staleServer{conns: map[net.Conn]bool{}}
	server.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(connectionKey{}).(net.Conn)
		body, _ := io.ReadAll(r.Body)
		server.mu.Lock()
		server.conns[conn] = true
		server.last = conn
		server.requests++
		server.bodies = append(server.bodies, string(body))
		dead := conn == server.stale || server.stallAll
		server.stallAll = false
		if dead {
			server.hung++
		}
		server.mu.Unlock()
		if dead {
			<-r.Context().Done()
			return
		}
		w.Write([]byte("ok"))
	}))
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, connectionKey{}, conn)
	}
	if http2 {
		server.EnableHTTP2 = true
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server
}

func (server *staleServer) killPooledConnection() {
	server.mu.Lock()
	defer server.mu.Unlock()
	server.stale = server.last
}

// stallNextRequest hangs the next request on whichever connection carries it.
// Tests of the retry decision use it because the client may legitimately skip
// pooling a connection under load and dial a fresh one for the stalled request.
func (server *staleServer) stallNextRequest() {
	server.mu.Lock()
	defer server.mu.Unlock()
	server.stallAll = true
}

func (server *staleServer) counts() (connections, hung, requests int) {
	server.mu.Lock()
	defer server.mu.Unlock()
	return len(server.conns), server.hung, server.requests
}

func send(t *testing.T, client *http.Client, ctx context.Context, method, target string, body []byte) (*http.Response, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return client.Do(request)
}

func TestTransportsDetectDeadConnections(t *testing.T) {
	transport := NewTransport()
	if transport.IdleConnTimeout != IdleConnTimeout || transport.ResponseHeaderTimeout != ResponseHeaderTimeout || transport.TLSHandshakeTimeout == 0 || transport.DialContext == nil {
		t.Fatalf("transport timeouts unset: %+v", transport)
	}
	if transport.HTTP2 == nil || transport.HTTP2.SendPingTimeout != HTTP2ReadIdleTimeout || transport.HTTP2.PingTimeout != HTTP2PingTimeout || !transport.ForceAttemptHTTP2 {
		t.Fatalf("HTTP/2 health checks unset: %+v", transport.HTTP2)
	}
	if DialKeepAlive <= 0 || AttemptTimeout >= ResponseHeaderTimeout {
		t.Fatal("dial keep-alive or attempt bound invalid")
	}
	client := New(0)
	if _, ok := client.Transport.(*RetryTransport); !ok || client.CheckRedirect == nil {
		t.Fatal("client lacks retry transport or redirect policy")
	}
}

func TestStalledGetRecoversOnFreshConnection(t *testing.T) {
	server := newStaleServer(t)
	client := New(0)
	response, err := send(t, client, context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	server.killPooledConnection()

	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	started := time.Now()
	response, err = send(t, client, ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatalf("stalled GET was not recovered: %v", err)
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || string(data) != "ok" {
		t.Fatalf("recovered body: %q %v", data, err)
	}
	if elapsed := time.Since(started); elapsed >= 400*time.Millisecond {
		t.Fatalf("recovery used the whole deadline: %s", elapsed)
	}
	connections, hung, requests := server.counts()
	if hung != 1 || requests != 3 || connections != 2 {
		t.Fatalf("expected one hung attempt and one retry on a new connection; connections=%d hung=%d requests=%d", connections, hung, requests)
	}

	// The pool no longer holds the dead connection.
	response, err = send(t, client, context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if _, hung, _ := server.counts(); hung != 1 {
		t.Fatal("dead connection stayed pooled")
	}
}

func TestMarkedPostResendsSamePayloadOnce(t *testing.T) {
	server := newStaleServer(t)
	client := New(0)
	payload := []byte(`{"health_state":"idle"}`)
	response, err := send(t, client, context.Background(), http.MethodPost, server.URL, payload)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	server.stallNextRequest()
	ctx, cancel := context.WithTimeout(WithIdempotentRetry(context.Background()), 400*time.Millisecond)
	defer cancel()
	response, err = send(t, client, ctx, http.MethodPost, server.URL, payload)
	if err != nil {
		t.Fatalf("marked POST was not retried: %v", err)
	}
	response.Body.Close()
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.hung != 1 || len(server.bodies) != 3 {
		t.Fatalf("unexpected attempts: %d hung, %d total", server.hung, len(server.bodies))
	}
	for _, body := range server.bodies {
		if body != string(payload) {
			t.Fatalf("retried payload changed: %q", body)
		}
	}
}

func TestUnmarkedPostIsNeverResent(t *testing.T) {
	server := newStaleServer(t)
	client := New(0)
	response, err := send(t, client, context.Background(), http.MethodPost, server.URL, []byte("effect"))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	server.stallNextRequest()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := send(t, client, ctx, http.MethodPost, server.URL, []byte("effect")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("non-idempotent request result: %v", err)
	}
	if _, hung, requests := server.counts(); hung != 1 || requests != 2 {
		t.Fatalf("non-idempotent request was resent: hung=%d requests=%d", hung, requests)
	}
}

func TestCallerCancellationIsNotRetried(t *testing.T) {
	server := newStaleServer(t)
	client := New(0)
	response, err := send(t, client, context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	server.stallNextRequest()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := send(t, client, ctx, http.MethodGet, server.URL, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request result: %v", err)
	}
	if _, _, requests := server.counts(); requests != 2 {
		t.Fatalf("cancelled request was resent: %d requests", requests)
	}
}

func TestStalledHTTP2StreamRecoversOnFreshConnection(t *testing.T) {
	server := startStaleServer(t, true)
	base := NewTransport()
	base.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	client := &http.Client{Transport: NewRetryTransport(base)}
	response, err := send(t, client, context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.ProtoMajor != 2 {
		t.Fatalf("fixture negotiated %s", response.Proto)
	}
	server.killPooledConnection()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	response, err = send(t, client, ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatalf("stalled HTTP/2 stream was not recovered: %v", err)
	}
	response.Body.Close()
	if connections, hung, _ := server.counts(); hung != 1 || connections != 2 {
		t.Fatalf("expected one hung stream and a new connection; connections=%d hung=%d", connections, hung)
	}
}
