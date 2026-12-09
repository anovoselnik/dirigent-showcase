package main

import (
	"testing"

	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/google/uuid"
)

func TestAttemptLimitedTasksWaitForAnExplicitRequest(t *testing.T) {
	code := "attempt_limit"
	task := &workerv1.WorkerTaskState{Status: workerv1.WorkerTaskStateStatusBlocked, RetryLimit: 3, FailureCode: &code}
	if taskDue(task, &workerv1.RepositoryEventHint{}, true) || !attemptLimited(task) {
		t.Fatal("a task at its attempt bound must not start another automatic attempt")
	}
	request := uuid.New()
	task.RequestId = &request
	if !taskDue(task, nil, false) || attemptLimited(task) {
		t.Fatal("an explicit request must lift the attempt bound")
	}
}
