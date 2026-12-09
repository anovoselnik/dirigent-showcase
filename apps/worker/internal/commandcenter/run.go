package commandcenter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
)

type Size struct{ Width, Height int }
type Options struct {
	Keys          <-chan byte
	Sizes         <-chan Size
	Width, Height int
	Cursor        uint64
	Terminal      bool
}

type update struct {
	event    *localengine.Event
	snapshot *localengine.Snapshot
	err      error
}

// Run owns the view and subscription. Only explicit control keys mutate engine
// state; cancellation, renderer errors and input exit close client resources.
func Run(ctx context.Context, root string, output io.Writer, options Options) (runErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	response, err := localengine.Call(ctx, root, localengine.Request{Version: localengine.ProtocolVersion, Method: "health"})
	if err != nil {
		return err
	}
	m := New(*response.Snapshot)
	width, height := options.Width, options.Height
	if width <= 0 {
		width = 100
	}
	if height <= 0 {
		height = 30
	}
	if options.Terminal {
		// Register cleanup before entering: even a partial failed write must restore.
		defer func() {
			_, cleanupErr := io.WriteString(output, "\x1b[0m\x1b[?2004l\x1b[?25h\x1b[?1049l")
			if runErr == nil {
				runErr = cleanupErr
			}
		}()
		if _, err := io.WriteString(output, "\x1b[?1049h\x1b[?25l\x1b[?2004h"); err != nil {
			return err
		}
	}
	paint := func() error {
		frame := m.TerminalView(width, height, time.Now(), options.Terminal && os.Getenv("NO_COLOR") == "")
		if options.Terminal {
			frame = "\x1b[H" + strings.ReplaceAll(frame, "\n", "\x1b[K\r\n") + "\x1b[K\x1b[J"
		}
		_, err := io.WriteString(output, frame)
		return err
	}
	if err := paint(); err != nil {
		return err
	}
	cursor := options.Cursor
	if cursor == 0 && m.Snapshot.Cursor > 256 {
		cursor = m.Snapshot.Cursor - 256
	}
	updates := make(chan update, 256)
	done := make(chan struct{})
	go func() { defer close(done); watch(ctx, root, cursor, updates) }()
	defer func() { cancel(); <-done }()
	frames := time.NewTimer(16 * time.Millisecond)
	frames.Stop()
	defer frames.Stop()
	var frameReady <-chan time.Time
	clock := time.NewTicker(time.Second)
	defer clock.Stop()
	controls := make(chan error, 1)
	dirty := false
	var keyboard keyDecoder
	escapeTimer := time.NewTimer(time.Hour)
	escapeTimer.Stop()
	defer escapeTimer.Stop()
	var escapeReady <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case key, ok := <-options.Keys:
			if !ok {
				return nil
			}
			escapeTimer.Stop()
			escapeReady = nil
			if key == 27 && !keyboard.paste {
				escapeTimer.Reset(50 * time.Millisecond)
				escapeReady = escapeTimer.C
			}
			key, ok = keyboard.read(key)
			if !ok {
				continue
			}
			// Never submit a control whose target or confirmation cannot be shown.
			if (width < 40 || height < 12) && strings.ContainsRune("prcxXy", rune(key)) {
				continue
			}
			// A confirmation owns input until answered; navigation cannot obscure it.
			if m.pendingControl != nil && key != 'q' && key != 3 && key != 4 {
				if key != 'y' && key != 'n' && key != 27 {
					continue
				}
			}
			if !m.controlBusy && m.pendingControl == nil && strings.ContainsRune("jkfasudgh?\r\n", rune(key)) {
				m.ControlStatus = ""
			}
			switch key {
			case 'q', 3, 4:
				return nil
			case 'j':
				m.Move(1)
			case 'k':
				m.Move(-1)
			case 'f':
				m.EnableFollow()
			case 's':
				m.CycleSource()
			case 'a':
				m.ToggleAllTasks()
			case 'u':
				m.Scroll(max(1, m.outputPageSize))
			case 'd':
				m.Scroll(-max(1, m.outputPageSize))
			case 'g':
				m.LiveOutput()
				m.panelOffset = 0
			case 'h':
				m.TogglePanel("health")
			case '?':
				m.TogglePanel("help")
			case '\r', '\n':
				m.TogglePanel("detail")
			case 27:
				m.panel = ""
			}
			if request := m.ControlKey(key); request != nil {
				go func() {
					requestCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
					defer cancel()
					_, err := localengine.Call(requestCtx, root, *request)
					select {
					case controls <- err:
					case <-ctx.Done():
					}
				}()
			}
			dirty = true
		case <-escapeReady:
			escapeReady = nil
			keyboard.escape = false
			m.ControlKey(27)
			m.panel = ""
			dirty = true
		case err := <-controls:
			m.ControlResult(err)
			dirty = true
		case size, ok := <-options.Sizes:
			if !ok {
				options.Sizes = nil
				continue
			}
			width, height = max(1, size.Width), max(1, size.Height)
			dirty = true
		case next := <-updates:
			switch {
			case next.err != nil:
				m.Connection(false, fmt.Sprintf("Local connection: %v", next.err))
			case next.snapshot != nil:
				m.Replace(*next.snapshot)
				m.Connection(true, "")
			case next.event != nil:
				m.Apply(*next.event)
			}
			dirty = true
		case <-clock.C:
			dirty = true
		case <-frameReady:
			frameReady = nil
			if dirty {
				if err := paint(); err != nil {
					return err
				}
				dirty = false
			}
		}
		if dirty && frameReady == nil {
			frames.Reset(16 * time.Millisecond)
			frameReady = frames.C
		}
	}
}

func watch(ctx context.Context, root string, cursor uint64, updates chan<- update) {
	send := func(next update) bool {
		select {
		case updates <- next:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for ctx.Err() == nil {
		stream, err := localengine.Subscribe(ctx, root, cursor)
		if err == nil {
			for {
				event, nextErr := stream.Next()
				if nextErr != nil {
					var reset *localengine.CursorResetError
					if errors.As(nextErr, &reset) {
						cursor = reset.Snapshot.Cursor
						if !send(update{snapshot: &reset.Snapshot}) {
							stream.Close()
							return
						}
						continue
					}
					err = nextErr
					break
				}
				cursor = event.Cursor
				if !send(update{event: &event}) {
					stream.Close()
					return
				}
			}
			stream.Close()
		}
		if !send(update{err: err}) {
			return
		}
		// Retry only read-only local attachment; never start or stop an engine here.
		for {
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			response, probeErr := localengine.Call(ctx, root, localengine.Request{Version: localengine.ProtocolVersion, Method: "health"})
			if probeErr != nil {
				if !send(update{err: probeErr}) {
					return
				}
				continue
			}
			if cursor > response.Snapshot.Cursor {
				cursor = 0
			}
			if !send(update{snapshot: response.Snapshot}) {
				return
			}
			break
		}
	}
}
