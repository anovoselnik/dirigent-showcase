// Package httpclient builds the worker's long-lived coordinator and GitHub
// HTTP clients. Pooled keep-alive connections can die silently (NAT or load
// balancer state expires without a reset); these transports detect and retire
// such connections, and retry one timed-out idempotent request on a fresh
// connection instead of letting it hang until the caller's deadline.
package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DialTimeout bounds TCP connection establishment.
	DialTimeout = 10 * time.Second
	// DialKeepAlive is the TCP keep-alive probe interval for every connection.
	DialKeepAlive = 15 * time.Second
	// IdleConnTimeout retires pooled connections before middleboxes forget them.
	IdleConnTimeout = 30 * time.Second
	// TLSHandshakeTimeout bounds the TLS handshake on a new connection.
	TLSHandshakeTimeout = 10 * time.Second
	// ResponseHeaderTimeout bounds the wait for response headers after a
	// request is written, independent of caller deadlines.
	ResponseHeaderTimeout = 20 * time.Second
	// HTTP2ReadIdleTimeout sends an HTTP/2 PING health check when a connection
	// has received no frame for this long (x/net's ReadIdleTimeout; the
	// standard library names it HTTP2Config.SendPingTimeout).
	HTTP2ReadIdleTimeout = 15 * time.Second
	// HTTP2PingTimeout closes an HTTP/2 connection whose PING goes unanswered.
	HTTP2PingTimeout = 5 * time.Second
	// AttemptTimeout bounds the first attempt of a retryable request when the
	// caller supplies no deadline; with a deadline the first attempt receives
	// half of the remaining budget so one retry always has time to run. It is
	// shorter than ResponseHeaderTimeout so the retry path observes the stall.
	AttemptTimeout = 15 * time.Second
)

// NewTransport returns a hardened transport for one long-lived client.
func NewTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: DialTimeout, KeepAlive: DialKeepAlive}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       IdleConnTimeout,
		TLSHandshakeTimeout:   TLSHandshakeTimeout,
		ResponseHeaderTimeout: ResponseHeaderTimeout,
		ExpectContinueTimeout: time.Second,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: HTTP2ReadIdleTimeout,
			PingTimeout:     HTTP2PingTimeout,
		},
	}
}

// New returns a client that never follows redirects and retries timed-out
// idempotent requests once on a fresh connection. A zero timeout leaves the
// overall request bounded only by the caller's context.
func New(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     NewRetryTransport(NewTransport()),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type idempotentKey struct{}

// WithIdempotentRetry marks requests made with ctx as safe to resend, such as a
// heartbeat whose payload is identical on both attempts. GET and HEAD requests
// are always retryable.
func WithIdempotentRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, idempotentKey{}, true)
}

// RetryTransport resends one timed-out idempotent request on a connection that
// was never pooled, and purges the pool that held the stalled connection.
type RetryTransport struct {
	base      *http.Transport
	freshOnce sync.Once
	fresh     *http.Transport
}

func NewRetryTransport(base *http.Transport) *RetryTransport {
	return &RetryTransport{base: base}
}

// Base exposes the pooled transport for configuration and tests.
func (t *RetryTransport) Base() *http.Transport { return t.base }

func (t *RetryTransport) CloseIdleConnections() {
	t.base.CloseIdleConnections()
	t.freshTransport().CloseIdleConnections()
}

func (t *RetryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	pooled, fresh := t.transports()
	if !retryable(request) {
		return pooled.RoundTrip(request)
	}
	parent := request.Context()
	budget := AttemptTimeout
	if deadline, ok := parent.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2)
	}
	attemptCtx, cancel := context.WithCancel(parent)
	var stalled atomic.Bool
	timer := time.AfterFunc(budget, func() { stalled.Store(true); cancel() })
	response, err := pooled.RoundTrip(request.WithContext(attemptCtx))
	if timer.Stop() && err == nil {
		// The attempt deadline guards only the wait for headers; the body
		// remains bound to the caller's context until it is closed.
		response.Body = &cancelOnClose{ReadCloser: response.Body, cancel: cancel}
		return response, nil
	}
	cancel()
	if err == nil {
		// Headers raced the attempt deadline, which already cancelled the body.
		response.Body.Close()
	}
	if parent.Err() != nil || !stalled.Load() && !timeout(err) {
		return nil, err
	}
	retry, rewindErr := rewind(request)
	if rewindErr != nil {
		if err == nil {
			err = context.DeadlineExceeded
		}
		return nil, err
	}
	// The stalled connection was closed by cancellation; drop its idle peers,
	// which may have died with it, and resend on a connection never pooled.
	t.base.CloseIdleConnections()
	return fresh().RoundTrip(retry)
}

// transports honors a process-wide replacement of http.DefaultTransport, which
// fixtures and debugging proxies use to route every worker request.
func (t *RetryTransport) transports() (http.RoundTripper, func() http.RoundTripper) {
	if replaced := http.DefaultTransport; !isTransport(replaced) {
		return replaced, func() http.RoundTripper { return replaced }
	}
	return t.base, func() http.RoundTripper { return t.freshTransport() }
}

func isTransport(roundTripper http.RoundTripper) bool {
	_, ok := roundTripper.(*http.Transport)
	return ok
}

func (t *RetryTransport) freshTransport() *http.Transport {
	t.freshOnce.Do(func() {
		t.fresh = t.base.Clone()
		t.fresh.DisableKeepAlives = true
	})
	return t.fresh
}

func retryable(request *http.Request) bool {
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		return true
	}
	marked, _ := request.Context().Value(idempotentKey{}).(bool)
	return marked && (request.Body == nil || request.Body == http.NoBody || request.GetBody != nil)
}

func rewind(request *http.Request) (*http.Request, error) {
	retry := request.Clone(request.Context())
	if request.Body == nil || request.Body == http.NoBody {
		return retry, nil
	}
	if request.GetBody == nil {
		return nil, errors.New("request body cannot be replayed")
	}
	body, err := request.GetBody()
	if err != nil {
		return nil, err
	}
	retry.Body = body
	return retry, nil
}

func timeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var network net.Error
	return errors.As(err, &network) && network.Timeout()
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body *cancelOnClose) Close() error {
	err := body.ReadCloser.Close()
	body.cancel()
	return err
}
