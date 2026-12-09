package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
)

func TestLoginStartupFailureDoesNotRequestRestart(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing root", true: "missing prerequisites"}[configured], func(t *testing.T) {
			root := t.TempDir()
			if configured {
				for _, args := range [][]string{{"init", root}, {"-C", root, "remote", "add", "origin", "git@github.com:acme/widget.git"}} {
					if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
						t.Fatalf("git: %s %v", out, err)
					}
				}
				if _, err := controlroot.Write(root, controlroot.Default("http://127.0.0.1:1", 38, "acme/widget")); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(root)
			t.Setenv("PATH", filepath.Join(root, "missing-tools"))
			var output bytes.Buffer
			if err := serviceCommand(context.Background(), []string{"run"}, &output); err != nil {
				t.Fatalf("expected failure would loop in service manager: %v", err)
			}
			if !strings.Contains(output.String(), "Login engine stopped:") {
				t.Fatalf("missing actionable diagnostics: %s", output.String())
			}
			if _, err := os.Stat(filepath.Join(root, ".dirigent/runtime/engine.pid")); !os.IsNotExist(err) {
				t.Fatal("failed prerequisite left engine running")
			}
		})
	}
}

func TestLoginSessionRecoversTransientFailuresButStopsOnIncompatibility(t *testing.T) {
	for _, status := range []int{503, 429, 400, 401} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.WriteHeader(status)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(201)
				io.WriteString(w, `{"session_id":"11111111-1111-4111-8111-111111111111","project_id":38,"protocol_version":"2026-12-04.1","development_mode":"observation_only","branch_update":{"strategy":"manual","conflicts":"manual","max_attempts":0,"timeout_seconds":0,"owned_pull_requests":[]},"publication":{"readiness":"ready"},"repository":{"provider_id":"123","full_name":"acme/widget","normalized_full_name":"acme/widget","default_branch":"main"}}`)
			}))
			defer server.Close()
			client, err := workerapi.NewClient(server.URL, "secret")
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			session, err := openStartupSession(context.Background(), client, workerapi.SessionOptions{Execution: workerapi.NewExecution("test worker"), ProjectID: 38, ClientName: "test", ClientVersion: "1"}, true, &output, time.Millisecond)
			if status == 503 || status == 429 {
				if err != nil || session == nil || calls != 2 || !strings.Contains(output.String(), "retry") {
					t.Fatalf("transient recovery: session=%v calls=%d err=%v output=%s", session, calls, err, output.String())
				}
			} else {
				if err == nil || calls != 1 {
					t.Fatalf("permanent failure retried: calls=%d err=%v", calls, err)
				}
			}
		})
	}
}

func TestLoginSessionRetryHonorsCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer server.Close()
	client, err := workerapi.NewClient(server.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = openStartupSession(ctx, client, workerapi.SessionOptions{Execution: workerapi.NewExecution("test worker"), ProjectID: 38, ClientName: "test", ClientVersion: "1"}, true, io.Discard, time.Hour)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("retry ignored cancellation: %v", err)
	}
}
