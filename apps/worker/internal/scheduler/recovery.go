package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// confirmationPending keeps its operator message fixed while letting callers
// recognize the cause, such as a refused machine login.
type confirmationPending struct{ cause error }

func (confirmationPending) Error() string {
	return "local task cancelled; Rails confirmation pending (will retry from private recovery state)"
}

func (err confirmationPending) Unwrap() error { return err.cause }

func (s *Scheduler) persistCancellations() error {
	data, err := json.Marshal(s.pending)
	if err != nil {
		return err
	}
	return s.options.Engine.SaveCancellationRecovery(data)
}
func (s *Scheduler) retryCancellation(intent workerapi.CancellationIntent) error {
	lock, _ := s.recoveryLocks.LoadOrStore(intent.RequestID.String(), &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()
	s.mu.Lock()
	_, pending := s.pending[intent.RequestID.String()]
	s.mu.Unlock()
	if !pending {
		s.recoveryLocks.CompareAndDelete(intent.RequestID.String(), lock)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	s.mu.Lock()
	session := s.session
	s.mu.Unlock()
	var err error
	if session == nil {
		session, err = s.options.Client.OpenSession(ctx, s.options.Session)
	}
	if err == nil {
		err = s.options.Client.CancelPending(ctx, intent, session)
	}
	cancel()
	state := "operator_cancelled"
	if err != nil {
		return confirmationPending{cause: err}
	}
	s.mu.Lock()
	delete(s.pending, intent.RequestID.String())
	if err := s.persistCancellations(); err != nil {
		s.pending[intent.RequestID.String()] = intent
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	s.recoveryLocks.CompareAndDelete(intent.RequestID.String(), lock)
	_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Cancellation, TaskID: intent.RequestID.String(), State: state, Message: "Cancellation settled with Rails; unpublished scratch discarded"})
	s.notify()
	return nil
}

// retryPending retries every pending cancellation. It reports whether any was
// pending, and a refused machine login among their failures.
func (s *Scheduler) retryPending() (bool, error) {
	s.mu.Lock()
	pending := make([]workerapi.CancellationIntent, 0, len(s.pending))
	for _, intent := range s.pending {
		pending = append(pending, intent)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	var signedOut atomic.Pointer[error]
	for _, intent := range pending {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.retryCancellation(intent); errors.Is(err, workerapi.ErrSignedOut) {
				signedOut.Store(&err)
			}
		}()
	}
	wg.Wait()
	if err := signedOut.Load(); err != nil {
		return len(pending) > 0, *err
	}
	return len(pending) > 0, nil
}
