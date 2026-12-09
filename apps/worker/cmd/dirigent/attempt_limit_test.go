package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

func TestAttemptLimitRefusedRecognizesOnlyTheCapConflict(t *testing.T) {
	cap := &workerapi.APIError{Code: "task_report_conflict", Message: "Automatic attempts stopped after 100 attempts; request the task explicitly to continue", RequestID: "r1"}
	if !attemptLimitRefused(cap) {
		t.Fatal("the attempt cap conflict must be recognized")
	}
	if !attemptLimitRefused(fmt.Errorf("start task: %w", cap)) {
		t.Fatal("a wrapped cap conflict must be recognized")
	}
	other := &workerapi.APIError{Code: "task_report_conflict", Message: "Another task is executing", RequestID: "r2"}
	if attemptLimitRefused(other) {
		t.Fatal("other report conflicts must still surface as errors")
	}
	if attemptLimitRefused(errors.New("Automatic attempts stopped after 100 attempts")) {
		t.Fatal("only coordinator API errors qualify")
	}
}
