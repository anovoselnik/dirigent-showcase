package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/anovoselnik/dirigent/apps/worker/internal/controlroot"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCIRetryIsCurrentHeadBoundedAndAmbiguousAcceptanceNeverReposts(t *testing.T) {
	for _, mode := range []string{"retry", "note-failed", "rate-429", "rate-403", "secondary-rate", "lost-ack", "not-visible", "stale-head", "stale-run", "exhausted", "success", "revoked", "foreign-repo", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			target := workerapi.ResourceTarget{Repository: "acme/repo", DefaultBranch: "main", Kind: "pull_request", Number: pointer(int64(61)), ObservedBaseline: "pull_request:61:" + head}
			attempt, writes, notes := 1, 0, []string{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/61/comments") {
					var note struct{ Body string }
					json.NewDecoder(r.Body).Decode(&note)
					notes = append(notes, note.Body)
					if mode == "note-failed" {
						w.WriteHeader(403)
						return
					}
					w.WriteHeader(201)
					w.Write([]byte("{}"))
					return
				}
				if strings.HasSuffix(r.URL.Path, "/pulls/61") {
					current := head
					if mode == "stale-head" {
						current = strings.Repeat("c", 40)
					}
					json.NewEncoder(w).Encode(map[string]any{"number": 61, "state": "open", "updated_at": "2026-09-04T09:00:00Z", "head": map[string]any{"sha": current, "ref": "dirigent/issue-61", "repo": map[string]string{"full_name": "acme/repo"}}, "base": map[string]any{"sha": base, "repo": map[string]string{"full_name": "acme/repo"}}})
					return
				}
				if r.Method == http.MethodPost {
					if strings.HasPrefix(mode, "rate-") || mode == "secondary-rate" {
						if mode == "rate-429" {
							w.WriteHeader(429)
						} else {
							if mode == "rate-403" {
								w.Header().Set("X-RateLimit-Remaining", "0")
							} else {
								w.Header().Set("Retry-After", "60")
							}
							w.WriteHeader(403)
						}
						return
					}
					if !strings.HasSuffix(r.URL.Path, "/runs/123/rerun-failed-jobs") {
						t.Error("unexpected mutation", r.URL.Path)
					}
					writes++
					if mode != "not-visible" {
						attempt = 2
					}
					if mode == "lost-ack" || mode == "not-visible" {
						w.WriteHeader(502)
					} else {
						w.WriteHeader(201)
					}
					return
				}
				runHead, repo, conclusion := head, "acme/repo", "failure"
				if mode == "stale-run" {
					runHead = strings.Repeat("d", 40)
				}
				if mode == "foreign-repo" {
					repo = "fork/repo"
				}
				if mode == "success" {
					conclusion = "success"
				}
				if mode == "exhausted" {
					attempt = 2
				}
				json.NewEncoder(w).Encode(map[string]any{"id": 123, "run_attempt": attempt, "head_sha": runHead, "head_branch": "dirigent/issue-61", "event": "pull_request", "status": "completed", "conclusion": conclusion, "repository": map[string]string{"full_name": "acme/repo"}, "head_repository": map[string]string{"full_name": repo}})
			}))
			defer server.Close()
			policy := controlroot.MaintenancePolicy{ShadowEvidenceSHA: strings.Repeat("d", 64)}
			p := &MaintenanceProvider{Root: server.URL, Policy: policy, AllowedPullRequests: []int64{61}}
			m := workerapi.Maintenance{HeadSHA: head, ExpectedHead: head, BaseSHA: base, Branch: "dirigent/issue-61", Body: "Retry a transient runner outage", ShadowEvidenceSHA: policy.ShadowEvidenceSHA, WorkflowRunID: "123", RunAttempt: "1"}
			auth := workerapi.EffectAuthorization{Repository: target.Repository, Permission: "ci:write", Token: "controller-only", ExpiresAt: time.Now().Add(time.Minute), Check: func(context.Context) error {
				if mode == "revoked" {
					return errors.New("revoked")
				}
				return nil
			}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			_, err := p.ApplyMaintenance(ctx, target, m, "intent", auth)
			if strings.HasPrefix(mode, "rate-") || mode == "secondary-rate" {
				var rejected *workerapi.RetryableProviderError
				if !errors.As(err, &rejected) || writes != 0 {
					t.Fatal("rate limit lost retryable rejection", err, writes)
				}
				return
			}
			if mode == "note-failed" {
				var rejected *workerapi.DefiniteProviderError
				if err == nil || errors.As(err, &rejected) || writes != 1 || len(notes) != 1 {
					t.Fatalf("failed note must leave the accepted rerun ambiguous, not rejected: %v writes=%d", err, writes)
				}
				return
			}
			allowed := mode == "retry" || mode == "lost-ack" || mode == "not-visible"
			if !allowed {
				if err == nil || writes != 0 {
					t.Fatalf("unsafe retry: %v writes=%d", err, writes)
				}
				return
			}
			if writes != 1 {
				t.Fatal(writes, err)
			}
			if mode == "retry" && (err != nil || len(notes) != 1 || notes[0] != m.Body+"\n\nintent") {
				t.Fatal(err, notes)
			}
			if mode != "retry" && len(notes) != 0 {
				t.Fatal("unaccepted rerun posted a PR note", notes)
			}
			auth.Permission = "ci:read"
			id, found, err := p.InspectMaintenance(ctx, target, m, "intent", auth)
			if mode == "not-visible" {
				if err != nil || found {
					t.Fatal("workflow first attempt observation is incorrect")
				}
			} else if err != nil || !found || id != "github-run:123:2" {
				t.Fatal(id, found, err)
			}
			if writes != 1 {
				t.Fatal("inspection repeated a mutation")
			}
		})
	}
}

func TestCIDiagnosticsSupplyBoundedLocalFailureEvidence(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		message := "Runner failed to download the dependency: temporary unavailable"
		if oversized {
			message = strings.Repeat("x", 49<<10)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/check-runs/123/annotations") {
				t.Error(r.Method, r.URL.Path)
			}
			json.NewEncoder(w).Encode([]map[string]any{{"path": "ci.yml", "start_line": 7, "annotation_level": "failure", "message": message}})
		}))
		observer, _ := NewObserver(server.URL, "read-only")
		conclusion := "failure"
		result, err := observer.CIFailureContext(context.Background(), workerapi.ResourceTarget{Repository: "acme/repo", Kind: "pull_request", Number: pointer(int64(61))}, []CheckDetail{{ID: 123, Conclusion: &conclusion}})
		if oversized {
			if err == nil {
				t.Fatal("unbounded diagnostics accepted")
			}
		} else if err != nil || !strings.Contains(result, message) || !strings.Contains(result, "one rerun") || !strings.Contains(result, "return needs_human") {
			t.Fatal(result, err)
		}
		server.Close()
	}
}

func TestBillingBlockerInspectsChecksBeyondAgentExcerpt(t *testing.T) {
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		message := "Ordinary test failure"
		if strings.HasSuffix(r.URL.Path, "/check-runs/11/annotations") {
			message = "The job was not started because recent account payments have failed or your spending limit needs to be increased"
		}
		json.NewEncoder(w).Encode([]map[string]string{{"annotation_level": "failure", "message": message}})
	}))
	defer server.Close()
	observer, _ := NewObserver(server.URL, "read-only")
	target := workerapi.ResourceTarget{Repository: "acme/repo", Kind: "pull_request", Number: pointer(int64(61))}
	conclusion := "failure"
	var checks []CheckDetail
	for id := int64(1); id <= 11; id++ {
		checks = append(checks, CheckDetail{ID: id, Conclusion: &conclusion})
	}
	blocker, err := observer.CIBillingBlocker(context.Background(), target, checks)
	if err != nil || blocker == nil || reads != 11 {
		t.Fatalf("missed billing blocker after ten checks: blocker=%+v reads=%d err=%v", blocker, reads, err)
	}
	reads = 0
	_, err = observer.CIFailureContext(context.Background(), target, checks)
	if err != nil || reads != 10 {
		t.Fatalf("agent excerpt lost its bound: reads=%d err=%v", reads, err)
	}
}

func TestCIContextReadsFailedJobLogsForObservedRunAttempt(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprint(stale), func(t *testing.T) {
			head := strings.Repeat("a", 40)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/repo/actions/runs":
					if r.URL.Query().Get("head_sha") != head {
						t.Error("logs not scoped to current head")
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{"id": 123, "run_attempt": 2, "head_sha": head, "status": "completed", "conclusion": "failure"}}})
				case "/repos/acme/repo/actions/runs/123/attempts/2/jobs":
					jobHead := head
					if stale {
						jobHead = strings.Repeat("b", 40)
					}
					json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{"id": 456, "head_sha": jobHead, "conclusion": "failure"}}})
				case "/repos/acme/repo/actions/jobs/456/logs":
					// GitHub redirects to signed storage for every job log.
					http.Redirect(w, r, "/signed-storage/456?sig=fixture", http.StatusFound)
				case "/signed-storage/456":
					if r.Header.Get("Authorization") != "" {
						t.Error("token followed the log redirect")
					}
					// Long logs report the failure after the first 256 KiB.
					fmt.Fprint(w, strings.Repeat("setup output\n", 40000)+"FAIL: expected accepted feedback to be reported once")
				default:
					t.Errorf("unexpected CI request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			provider := &MaintenanceProvider{Root: server.URL}
			result, err := provider.CIContext(context.Background(), workerapi.ResourceTarget{Repository: "acme/repo", Kind: "pull_request", Number: pointer(int64(61))}, head, "read-only")
			if stale {
				if !errors.Is(err, ErrStaleResource) {
					t.Fatal("accepted logs for another head", err)
				}
				return
			}
			if err != nil || !strings.Contains(result, "FAIL: expected accepted feedback") || !strings.Contains(result, `"attempt":2`) || len(result) > 20<<10 {
				t.Fatalf("missing bounded current-attempt diagnostics: %v", err)
			}
		})
	}
}

func TestCIContextKeepsAvailableDiagnosticsWithinSerializedLimit(t *testing.T) {
	for _, unavailable := range []int{0, http.StatusNotFound, http.StatusGone} {
		t.Run(fmt.Sprint(unavailable), func(t *testing.T) {
			head := strings.Repeat("a", 40)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/repo/actions/runs":
					json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{"id": 123, "run_attempt": 2, "head_sha": head, "status": "completed", "conclusion": "failure"}}})
				case "/repos/acme/repo/actions/runs/123/attempts/2/jobs":
					jobs := []map[string]any{}
					for id := 1; id <= 4; id++ {
						jobs = append(jobs, map[string]any{"id": id, "head_sha": head, "conclusion": "failure"})
					}
					json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
				default:
					if !strings.HasPrefix(r.URL.Path, "/repos/acme/repo/actions/jobs/") {
						t.Errorf("unexpected request %s", r.URL.Path)
						w.WriteHeader(500)
						return
					}
					if unavailable != 0 && r.URL.Path == "/repos/acme/repo/actions/jobs/1/logs" {
						w.WriteHeader(unavailable)
						return
					}
					fmt.Fprint(w, strings.Repeat("\x1b", 20<<10)+"FAIL: database unavailable")
				}
			}))
			defer server.Close()
			provider := &MaintenanceProvider{Root: server.URL}
			result, err := provider.CIContext(context.Background(), workerapi.ResourceTarget{Repository: "acme/repo", Kind: "pull_request", Number: pointer(int64(61))}, head, "read-only")
			if err != nil {
				t.Fatal(err)
			}
			_, serialized, found := strings.Cut(result, "Log references remain local: ")
			if !found || len(serialized) > 96<<10 {
				t.Fatalf("context exceeds serialized limit: %d", len(serialized))
			}
			var context struct {
				Runs []workflowRun `json:"runs"`
				Logs []struct {
					Job       int64  `json:"job_id"`
					Text      string `json:"excerpt"`
					Truncated bool   `json:"truncated"`
				} `json:"failed_job_logs"`
			}
			if err := json.Unmarshal([]byte(serialized), &context); err != nil {
				t.Fatal(err)
			}
			wantLogs := 4
			if unavailable != 0 {
				wantLogs = 3
			}
			if len(context.Runs) != 1 || context.Runs[0].ID != 123 || context.Runs[0].Attempt != 2 || len(context.Logs) != wantLogs {
				t.Fatalf("lost current-run metadata or available logs: %+v", context)
			}
			for _, log := range context.Logs {
				if !log.Truncated || !strings.HasSuffix(log.Text, "FAIL: database unavailable") || (unavailable != 0 && log.Job == 1) {
					t.Fatalf("missing diagnostic tail or retained unavailable log: job=%d truncated=%v", log.Job, log.Truncated)
				}
			}
		})
	}
}

func TestCIContextKeepsFailingStepBeforeLogTail(t *testing.T) {
	head := strings.Repeat("a", 40)
	stamp := "2026-10-23T09:00:00.0000000Z "
	var log strings.Builder
	log.WriteString(stamp + "##[group]Run actions/checkout@v4\n" + stamp + "##[endgroup]\n")
	log.WriteString(stamp + "##[group]Run bin/ci\n" + stamp + "bin/ci\n" + stamp + "##[endgroup]\n")
	log.WriteString(stamp + "Name: crass\n" + stamp + "Advisory: GHSA-pq4g-8rxf-4g29\n")
	log.WriteString(stamp + "❌ Security: Gem audit failed\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&log, "%s✅ later passing check %d\n", stamp, i)
	}
	log.WriteString(stamp + "##[error]Process completed with exit code 1.\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&log, "%sStopping Postgres service container %d\n", stamp, i)
	}
	log.WriteString(stamp + "Cleaning up orphan processes\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/repo/actions/runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{"id": 123, "run_attempt": 1, "head_sha": head, "status": "completed", "conclusion": "failure"}}})
		case "/repos/acme/repo/actions/runs/123/attempts/1/jobs":
			json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{"id": 456, "head_sha": head, "conclusion": "failure"}}})
		case "/repos/acme/repo/actions/jobs/456/logs":
			fmt.Fprint(w, log.String())
		default:
			t.Errorf("unexpected CI request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	result, err := (&MaintenanceProvider{Root: server.URL}).CIContext(context.Background(), workerapi.ResourceTarget{Repository: "acme/repo", Kind: "pull_request", Number: pointer(int64(61))}, head, "read-only")
	if err != nil {
		t.Fatal(err)
	}
	_, serialized, _ := strings.Cut(result, "Log references remain local: ")
	var ci struct {
		Logs []workflowLog `json:"failed_job_logs"`
	}
	if err := json.Unmarshal([]byte(serialized), &ci); err != nil || len(ci.Logs) != 1 {
		t.Fatalf("unreadable CI context: %v", err)
	}
	failure := strings.Index(log.String(), "❌")
	if len(log.String())-failure < 32<<10 || strings.Contains(ci.Logs[0].Text, "❌") {
		t.Fatal("fixture failure marker must precede the tail by more than 16 KiB")
	}
	failures := ci.Logs[0].Failures
	if !strings.Contains(failures, "❌ Security: Gem audit failed") || !strings.Contains(failures, "##[group]Run bin/ci") || !strings.Contains(failures, "Advisory: GHSA-pq4g-8rxf-4g29") {
		t.Fatalf("failing step missing from CI context: %q", failures)
	}
	if !strings.Contains(failures, "##[error]Process completed with exit code 1.") || strings.Contains(failures, "Cleaning up orphan processes") {
		t.Fatalf("failure context lost a marker or copied the tail: %q", failures)
	}
	if len(failures) > failureBudget || !strings.Contains(ci.Logs[0].Text, "Cleaning up orphan processes") || len(result) > 40<<10 {
		t.Fatalf("failure context or tail lost its bound: failures=%d result=%d", len(failures), len(result))
	}
}

func TestFailureScannerStaysBounded(t *testing.T) {
	s := &failureScanner{}
	fmt.Fprint(s, strings.Repeat("##[group]Run step\n"+"Error: boom "+strings.Repeat("x", 4<<10)+"\nmore\n", 200))
	if got := s.context(s.offset); len(got) > failureBudget+failureExcerpts*len(failureSeparator) || len(s.excerpts) > failureExcerpts || !strings.Contains(got, "##[group]Run step") {
		t.Fatalf("unbounded failure context: %d bytes, %d excerpts", len(got), len(s.excerpts))
	}
}

// Shaped like foundation run 43465913150: system tests fail early and the job
// keeps logging long enough that the tail starts after the failing test.
func TestCIContextNamesFailingTestsBeforeLongTail(t *testing.T) {
	head := strings.Repeat("a", 40)
	stamp := "2026-11-16T09:00:00.0000000Z "
	var log strings.Builder
	log.WriteString(stamp + "##[group]Run bin/ci\n" + stamp + "##[endgroup]\n")
	log.WriteString(stamp + "Tests: System\n" + stamp + "Running 42 tests in a single process\n" + stamp + "....F.E\n" + stamp + "\n")
	log.WriteString(stamp + "Failure:\n" + stamp + "ProjectOperationsTest#test_operator_sees_paused_workers [test/system/project_operations_test.rb:41]:\n" + stamp + "Expected false to be truthy.\n" + stamp + "\n")
	log.WriteString(stamp + "bin/rails test test/system/project_operations_test.rb:35\n" + stamp + "\n")
	log.WriteString(stamp + "Error:\n" + stamp + "ProjectOperationsTest#test_operator_resumes_worker:\n" + stamp + "Capybara::ElementNotFound: Unable to find button \"Resume\"\n")
	log.WriteString(stamp + "--- FAIL: TestWorkerPairing (0.02s)\n")
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&log, "%s    test/system/project_operations_test.rb:%d:in 'block'\n", stamp, i)
	}
	log.WriteString(stamp + "❌ Tests: System failed in 84.2s\n")
	for i := 0; i < 900; i++ {
		fmt.Fprintf(&log, "%sLaunch smoke step %d\n", stamp, i)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/repo/actions/runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{"id": 43465913150, "run_attempt": 1, "head_sha": head, "status": "completed", "conclusion": "failure"}}})
		case "/repos/acme/repo/actions/runs/43465913150/attempts/1/jobs":
			json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{"id": 456, "head_sha": head, "conclusion": "failure"}}})
		case "/repos/acme/repo/actions/jobs/456/logs":
			fmt.Fprint(w, log.String())
		default:
			t.Errorf("unexpected CI request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	result, err := (&MaintenanceProvider{Root: server.URL}).CIContext(context.Background(), workerapi.ResourceTarget{Repository: "acme/repo", Kind: "pull_request", Number: pointer(int64(61))}, head, "read-only")
	if err != nil {
		t.Fatal(err)
	}
	_, serialized, _ := strings.Cut(result, "Log references remain local: ")
	var ci struct {
		Logs []workflowLog `json:"failed_job_logs"`
	}
	if err := json.Unmarshal([]byte(serialized), &ci); err != nil || len(ci.Logs) != 1 {
		t.Fatalf("unreadable CI context: %v", err)
	}
	if strings.Contains(ci.Logs[0].Text, "ProjectOperationsTest#") {
		t.Fatal("fixture failing tests must precede the log tail")
	}
	failures := ci.Logs[0].Failures
	for _, name := range []string{"ProjectOperationsTest#test_operator_sees_paused_workers", "ProjectOperationsTest#test_operator_resumes_worker", "--- FAIL: TestWorkerPairing", "❌ Tests: System failed in"} {
		if !strings.Contains(failures, name) {
			t.Fatalf("failure context omits %q: %q", name, failures)
		}
	}
}
