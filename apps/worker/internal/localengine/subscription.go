package localengine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
)

func (e *Engine) stream(conn net.Conn, cursor uint64) {
	// Observe peer disconnects even while there are no new events.
	disconnected := make(chan struct{})
	go func() { io.Copy(io.Discard, conn); close(disconnected) }()
	conn.SetReadDeadline(time.Time{})
	for {
		e.mu.Lock()
		response, err := e.replay(cursor)
		changed := e.changed
		e.mu.Unlock()
		if err != nil {
			return
		}
		if len(response.Events) > 0 || response.Reset {
			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if json.NewEncoder(conn).Encode(response) != nil {
				return
			}
			if response.Reset {
				cursor = response.Snapshot.Cursor
			} else {
				cursor = response.Events[len(response.Events)-1].Cursor
			}
			if response.More {
				continue
			}
		}
		select {
		case <-e.done:
			return
		case <-disconnected:
			return
		case <-changed:
		}
	}
}

type Stream struct {
	conn    net.Conn
	decoder *json.Decoder
	pending []Event
	stop    func() bool
}

// CursorResetError requires consumers to replace their state with the supplied
// snapshot when retention has removed their cursor. Subsequent Next calls resume live.
type CursorResetError struct{ Snapshot Snapshot }

func (e *CursorResetError) Error() string {
	return "activity cursor expired; replace local view with the supplied snapshot"
}
func Subscribe(ctx context.Context, root string, cursor uint64) (*Stream, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", SocketPath(root))
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(Request{Version: ProtocolVersion, Method: "subscribe", Cursor: cursor}); err != nil {
		stop()
		conn.Close()
		return nil, err
	}
	return &Stream{conn: conn, decoder: json.NewDecoder(conn), stop: stop}, nil
}
func (s *Stream) Next() (Event, error) {
	for len(s.pending) == 0 {
		var response Response
		if err := s.decoder.Decode(&response); err != nil {
			return Event{}, err
		}
		if response.Version != ProtocolVersion {
			return Event{}, errors.New("local protocol mismatch: update client and restart engine")
		}
		if response.Error != "" {
			return Event{}, errors.New(response.Error)
		}
		if response.Reset && response.Snapshot != nil {
			return Event{}, &CursorResetError{*response.Snapshot}
		}
		s.pending = response.Events
	}
	event := s.pending[0]
	s.pending = s.pending[1:]
	return event, nil
}
func (s *Stream) Close() error { s.stop(); return s.conn.Close() }
