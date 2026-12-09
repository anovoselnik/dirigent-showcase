package scheduler

import (
	"context"
	"errors"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func (s *Scheduler) Control(_ context.Context, request localengine.Request) (err error) {
	defer func() {
		state, message := "accepted", request.Method+" accepted"
		if err != nil {
			state = "rejected"
			message = request.Method + " rejected: " + err.Error()
		}
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Control, State: state, Message: message})
	}()
	switch request.Method {
	case "pause", "resume":
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.draining {
			return errors.New("engine is stopping; restart after it stops")
		}
		state := "paused"
		if request.Method == "resume" {
			state = "resumed"
		}
		err = s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: state})
		s.notify()
		return err
	case "cancel":
		s.mu.Lock()
		active := s.tasks[request.TaskID]
		s.mu.Unlock()
		if active == nil {
			return errors.New("selected task is no longer active")
		}
		if err = s.cancelTask(active); err != nil {
			return err
		}
		select {
		case <-active.done:
			return nil
		case <-time.After(1500 * time.Millisecond):
			return errors.New("cancellation recorded; task is still terminating")
		}
	case "reconcile":
		s.mu.Lock()
		session := s.session
		s.mu.Unlock()
		if session == nil {
			return errors.New("Rails coordinator is unavailable")
		}
		target := workerapi.ResourceTarget{Kind: request.ResourceKind}
		if request.ResourceNumber > 0 {
			target.Number = &request.ResourceNumber
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if target.Kind == "issue" || target.Kind == "pull_request" {
			if target.Number == nil {
				return errors.New("invalid resource number")
			}
			if err := session.RequestTask(ctx, target.Kind, *target.Number, request.RequestID); err != nil {
				return err
			}
			if target.Kind == "issue" && s.options.WakeIssues != nil {
				s.options.WakeIssues()
			}
			if target.Kind == "pull_request" && s.options.WakeCare != nil {
				s.options.WakeCare()
			}
			s.notify()
			return nil
		}
		if s.options.WakeIssues != nil {
			s.options.WakeIssues()
		}
		if s.options.WakeCare != nil {
			s.options.WakeCare()
		}
		s.notify()
		return nil
	case "stop":
		s.mu.Lock()
		if err := s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: "operator_stopped"}); err != nil {
			s.mu.Unlock()
			return err
		}
		s.draining = true
		for _, active := range s.tasks {
			active.cancel()
		}
		s.mu.Unlock()
		_ = s.options.Engine.Emit(localengine.Event{Kind: localengine.Worker, State: "draining", Message: "Stopping execution; interrupted issues retry fresh on explicit start"})
		s.notify()
		return nil
	default:
		return errors.New("unknown scheduler control")
	}
}
