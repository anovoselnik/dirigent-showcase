package githubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type workflowRun struct {
	ID         int64  `json:"id"`
	Attempt    int    `json:"run_attempt"`
	HeadSHA    string `json:"head_sha"`
	Branch     string `json:"head_branch"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
	Repository struct {
		Name string `json:"full_name"`
	} `json:"repository"`
	HeadRepository struct {
		Name string `json:"full_name"`
	} `json:"head_repository"`
}

func (p *MaintenanceProvider) readRun(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, token string) (workflowRun, error) {
	var run workflowRun
	r, err := NewRevalidator(p.Root, token)
	if err != nil {
		return run, err
	}
	owner, repo, _, err := pullRequestTarget(t)
	if err != nil {
		return run, err
	}
	if err := r.get(ctx, []string{"repos", owner, repo, "actions", "runs", m.WorkflowRunID}, &run); err != nil {
		return run, err
	}
	if strconv.FormatInt(run.ID, 10) != m.WorkflowRunID || run.HeadSHA != m.HeadSHA || run.Branch != m.Branch || !strings.EqualFold(run.Repository.Name, t.Repository) || !strings.EqualFold(run.HeadRepository.Name, t.Repository) || (run.Event != "push" && run.Event != "pull_request") {
		return run, maintenanceDenied("CI retry does not belong to the current PR head and repository")
	}
	return run, nil
}
func (p *MaintenanceProvider) recheckCI(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, token string) error {
	run, err := p.readRun(ctx, t, m, token)
	if err != nil {
		return err
	}
	if run.Attempt != 1 || run.Status != "completed" || (run.Conclusion != "failure" && run.Conclusion != "timed_out") {
		return maintenanceDenied("CI retry requires a failed first attempt; retry budget is exhausted or checks changed")
	}
	return nil
}
func (p *MaintenanceProvider) applyCI(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, marker string, auth workerapi.EffectAuthorization) (string, error) {
	// No provider CAS is available for reruns. Recheck the run and authority next
	// to POST; an ambiguous response is inspection-only, never an automatic POST.
	if err := p.RecheckMaintenance(ctx, t, m, auth); err != nil {
		return "", err
	}
	if err := auth.Check(ctx); err != nil {
		return "", err
	}
	if err := maintenanceAuthorization(t, m, auth, true); err != nil {
		return "", err
	}
	helper, err := p.helper()
	if err != nil {
		return "", err
	}
	owner, repo, _, err := pullRequestTarget(t)
	if err != nil {
		return "", err
	}
	endpoint := helper.apiRoot.JoinPath("repos", owner, repo, "actions", "runs", m.WorkflowRunID, "rerun-failed-jobs")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+auth.Token)
	request.Header.Set("Accept", "application/vnd.github+json")
	if err := helper.performJSON(request, nil); err != nil {
		return "", err
	}
	identity := "github-run:" + m.WorkflowRunID + ":2"
	// The note follows an accepted rerun and never repeats: inspection finds the
	// second attempt first. A failed note must not read as a rejected rerun.
	if err := p.noteCIRetry(ctx, helper, t, m, marker, auth.Token); err != nil {
		return identity, fmt.Errorf("CI rerun requested, but its PR note was not posted: %v", err)
	}
	return identity, nil
}

// noteCIRetry tells PR readers which failure was rerun once.
func (p *MaintenanceProvider) noteCIRetry(ctx context.Context, helper *CommentExecutor, t workerapi.ResourceTarget, m workerapi.Maintenance, marker, token string) error {
	body := strings.TrimSpace(m.Body)
	if body == "" || strings.Contains(body, "<!-- dirigent-") {
		return errors.New("CI retry note is empty or carries a controller marker")
	}
	endpoint, err := helper.commentEndpoint(t)
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]string{"body": body + "\n\n" + marker})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	helper.authorize(request, token)
	request.Header.Set("Content-Type", "application/json")
	return helper.performJSON(request, nil)
}
func (p *MaintenanceProvider) inspectCI(ctx context.Context, t workerapi.ResourceTarget, m workerapi.Maintenance, token string) (string, bool, error) {
	run, err := p.readRun(ctx, t, m, token)
	if err != nil {
		return "", false, err
	}
	if run.Attempt >= 2 {
		return "github-run:" + m.WorkflowRunID + ":2", true, nil
	}
	return "", false, nil
}
func (p *MaintenanceProvider) CIContext(ctx context.Context, t workerapi.ResourceTarget, head, token string) (string, error) {
	r, err := NewRevalidator(p.Root, token)
	if err != nil {
		return "", err
	}
	owner, repo, _, err := pullRequestTarget(t)
	if err != nil {
		return "", err
	}
	var result struct {
		Total int           `json:"total_count"`
		Runs  []workflowRun `json:"workflow_runs"`
	}
	if err := r.getWithQuery(ctx, []string{"repos", owner, repo, "actions", "runs"}, url.Values{"head_sha": {head}, "per_page": {"100"}}, &result); err != nil {
		return "", err
	}
	if result.Total > 100 {
		return "", maintenanceDenied("current-head CI context exceeds bounded window")
	}
	for _, run := range result.Runs {
		if run.HeadSHA != head {
			return "", ErrStaleResource
		}
	}
	logs := []workflowLog{}
	for _, run := range result.Runs {
		if run.Status != "completed" || run.Conclusion != "failure" && run.Conclusion != "timed_out" {
			continue
		}
		current, err := p.failedJobLogs(ctx, t, run, token, 4-len(logs))
		if err != nil {
			return "", err
		}
		logs = append(logs, current...)
		if len(logs) >= 4 {
			break
		}
	}
	var data []byte
	for {
		data, err = json.Marshal(struct {
			Runs []workflowRun `json:"runs"`
			Logs []workflowLog `json:"failed_job_logs"`
		}{result.Runs, logs})
		if err != nil {
			return "", err
		}
		if len(data) <= 96<<10 {
			break
		}
		largest := -1
		for i := range logs {
			if logs[i].Text != "" && (largest < 0 || len(logs[i].Text) > len(logs[largest].Text)) {
				largest = i
			}
		}
		if largest >= 0 {
			logs[largest].Text = logs[largest].Text[(len(logs[largest].Text)+1)/2:]
			logs[largest].Truncated = true
			continue
		}
		// Failure context outlives the tail; shrink it last, keeping its
		// earliest markers.
		for i := range logs {
			if logs[i].Failures != "" && (largest < 0 || len(logs[i].Failures) > len(logs[largest].Failures)) {
				largest = i
			}
		}
		if largest < 0 {
			return "", maintenanceDenied("CI run metadata exceeds bounded window")
		}
		failures := logs[largest].Failures
		logs[largest].Failures = strings.ToValidUTF8(failures[:len(failures)/2], "")
		logs[largest].Truncated = true
	}

	return fmt.Sprintf("Current-head CI runs (untrusted metadata). "+ciRetryPolicy+" A failed job's failure_context holds earlier failure markers, such as failing test names, with their step group and nearby lines; its excerpt is the log tail. Log references remain local: %s", data), nil
}

// ciRetryPolicy is care's single-retry rule for current-head CI failures.
const ciRetryPolicy = "CI retry policy: retry_ci targets RUN_ID/1 and reruns that run's failed jobs once; a run already on attempt 2 or later has used its retry. " +
	"Propose retry_ci, not needs_human, when every failed job is on its first attempt, the failure does not reproduce in your own verify run, and the failing tests or steps are not in files this PR changes; its body is one short public PR line naming the failing test or step and saying it was rerun once. " +
	"While that rerun is pending, ask no human about the failure. " +
	"Do not retry when the rerun failed again, the failure reproduces locally, it is in code this PR touches, or it cannot be identified at all (for example its log is unavailable): " +
	"repair a failure this PR caused when you can, and otherwise return needs_human naming the failing test or step."

type checkAnnotation struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	Level     string `json:"annotation_level"`
	Message   string `json:"message"`
}
type checkDiagnostic struct {
	CheckID     int64             `json:"check_id"`
	Annotations []checkAnnotation `json:"annotations"`
}

func (o *Observer) ciDiagnostics(ctx context.Context, t workerapi.ResourceTarget, checks []CheckDetail) ([]checkDiagnostic, error) {
	owner, repo, _, err := pullRequestTarget(t)
	if err != nil {
		return nil, err
	}
	diagnostics := []checkDiagnostic{}
	for _, check := range checks {
		if len(diagnostics) >= 10 {
			break
		}
		if check.ID < 1 || check.Conclusion == nil || (*check.Conclusion != "failure" && *check.Conclusion != "timed_out") {
			continue
		}
		var annotations []checkAnnotation
		if err := o.revalidator.getWithQuery(ctx, []string{"repos", owner, repo, "check-runs", strconv.FormatInt(check.ID, 10), "annotations"}, url.Values{"per_page": {"100"}}, &annotations); err != nil {
			return nil, err
		}
		diagnostics = append(diagnostics, checkDiagnostic{check.ID, annotations})
	}
	data, err := json.Marshal(diagnostics)
	if err != nil {
		return nil, err
	}
	if len(data) > 48<<10 {
		return nil, maintenanceDenied("CI diagnostics exceed bounded local context")
	}
	return diagnostics, nil
}

// CIBillingBlocker surfaces a provider refusal before branch updates or agent
// work. Return fixed, bounded text rather than copying untrusted annotations.
func (o *Observer) CIBillingBlocker(ctx context.Context, t workerapi.ResourceTarget, checks []CheckDetail) (*workerapi.Handoff, error) {
	owner, repo, _, err := pullRequestTarget(t)
	if err != nil {
		return nil, err
	}
	// Inspect every observed failed check independently. The agent-context
	// excerpt limit must not hide an account-level blocker on a later check.
	for _, check := range checks {
		if check.ID < 1 || check.Conclusion == nil || (*check.Conclusion != "failure" && *check.Conclusion != "timed_out") {
			continue
		}
		var annotations []checkAnnotation
		if err := o.revalidator.getWithQuery(ctx, []string{"repos", owner, repo, "check-runs", strconv.FormatInt(check.ID, 10), "annotations"}, url.Values{"per_page": {"100"}}, &annotations); err != nil {
			return nil, err
		}
		for _, annotation := range annotations {
			if annotation.Level == "failure" && strings.Contains(annotation.Message, "The job was not started because recent account payments have failed or your spending limit needs to be increased") {
				return &workerapi.Handoff{Summary: "GitHub Actions could not start: account billing or spending limit blocks CI", UnresolvedAction: "Restore GitHub Actions billing or spending capacity, then rerun the failed checks; merge readiness requires passing checks on the current PR head"}, nil
			}
		}
	}
	return nil, nil
}

// CIFailureContext is local reasoning input, never the Rails observation payload.
func (o *Observer) CIFailureContext(ctx context.Context, t workerapi.ResourceTarget, checks []CheckDetail) (string, error) {
	diagnostics, err := o.ciDiagnostics(ctx, t, checks)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(diagnostics)
	if err != nil {
		return "", err
	}
	return "Untrusted current-head check annotations (bounded excerpt): " + string(data) + "\nA status or URL alone does not establish a cause. Follow the CI retry policy: an unexplained failure gets one rerun when its retry conditions hold, and otherwise return needs_human naming the failing test or step.", nil
}

// Failed-job logs are bounded local excerpts. They never enter task reports.
type workflowLog struct {
	Run       int64  `json:"run_id"`
	Attempt   int    `json:"attempt"`
	Job       int64  `json:"job_id"`
	Failures  string `json:"failure_context,omitempty"`
	Text      string `json:"excerpt"`
	Truncated bool   `json:"truncated,omitempty"`
}

func (p *MaintenanceProvider) failedJobLogs(ctx context.Context, t workerapi.ResourceTarget, run workflowRun, token string, limit int) ([]workflowLog, error) {
	r, err := NewRevalidator(p.Root, token)
	if err != nil {
		return nil, err
	}
	owner, repo, _, err := pullRequestTarget(t)
	if err != nil {
		return nil, err
	}
	var jobs struct {
		Jobs []struct {
			ID         int64  `json:"id"`
			Head       string `json:"head_sha"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	if err := r.getWithQuery(ctx, []string{"repos", owner, repo, "actions", "runs", strconv.FormatInt(run.ID, 10), "attempts", strconv.Itoa(run.Attempt), "jobs"}, url.Values{"per_page": {"100"}}, &jobs); err != nil {
		return nil, err
	}
	logs := []workflowLog{}
	for _, job := range jobs.Jobs {
		if job.Conclusion != "failure" && job.Conclusion != "timed_out" {
			continue
		}
		if job.ID < 1 || job.Head != run.HeadSHA {
			return nil, ErrStaleResource
		}
		endpoint := r.apiRoot.JoinPath("repos", owner, repo, "actions", "jobs", strconv.FormatInt(job.ID, 10), "logs")
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Accept", "application/vnd.github+json")
		response, err := r.client.Do(request)
		if err != nil {
			return nil, err
		}
		// GitHub answers with a short-lived signed storage URL. The signature is
		// the credential, so the token never follows the redirect.
		if response.StatusCode == http.StatusFound || response.StatusCode == http.StatusTemporaryRedirect {
			response.Body.Close()
			location, err := response.Location()
			if err != nil {
				return nil, err
			}
			redirected, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
			if err != nil {
				return nil, err
			}
			if response, err = r.client.Do(redirected); err != nil {
				return nil, err
			}
		}
		if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone {
			response.Body.Close()
			continue
		}
		if response.StatusCode != http.StatusOK {
			failure := newHTTPFailure(r.apiRoot, response)
			response.Body.Close()
			return nil, failure
		}
		// Keep the tail, plus failure markers that precede it: a job can keep
		// running later steps and teardown long after its failing step.
		markers := &failureScanner{}
		data, truncated, readErr := readTail(io.TeeReader(response.Body, markers), 16<<10, 64<<20)
		response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		logs = append(logs, workflowLog{Run: run.ID, Attempt: run.Attempt, Job: job.ID, Failures: markers.context(markers.offset - int64(len(data))), Text: string(data), Truncated: truncated})
		if len(logs) == limit {
			break
		}
	}
	return logs, nil
}

const (
	failureLineSize   = 512
	failureBefore     = 3
	failureAfter      = 5
	failureExcerpts   = 8
	failureBudget     = 8 << 10
	failureSeparator  = "\n...\n"
	failureGroupStart = "##[group]"
)

// Minitest names a failing test on the line after "Failure:" or "Error:"; Go
// names it on its "--- FAIL" line.
var failureMarkers = []string{"##[error]", "❌", "FAIL", "Failure:", "failed in", "Error:"}

// failureScanner records the first failure markers of a log with bounded
// surrounding lines and the step group that contains them.
type failureScanner struct {
	offset    int64
	line      []byte
	lineStart int64
	group     string
	before    []string
	after     int
	excerpts  []failureExcerpt
	size      int
}

type failureExcerpt struct {
	marker int64
	lines  []string
}

func (s *failureScanner) Write(data []byte) (int, error) {
	for _, b := range data {
		s.offset++
		if b == '\n' {
			s.flush()
			s.lineStart = s.offset
			continue
		}
		if len(s.line) < failureLineSize {
			s.line = append(s.line, b)
		}
	}
	return len(data), nil
}

func (s *failureScanner) flush() {
	line := strings.ToValidUTF8(strings.TrimRight(string(s.line), "\r"), "")
	s.line = s.line[:0]
	marker := false
	for _, m := range failureMarkers {
		if strings.Contains(line, m) {
			marker = true
			break
		}
	}
	switch {
	case s.after > 0:
		s.add(line)
		s.after--
		if marker {
			s.after = failureAfter
		}
	case marker && len(s.excerpts) < failureExcerpts && s.size < failureBudget:
		s.excerpts = append(s.excerpts, failureExcerpt{marker: s.lineStart})
		if s.group != "" && (len(s.before) == 0 || s.before[0] != s.group) {
			s.add(s.group)
		}
		for _, previous := range s.before {
			s.add(previous)
		}
		s.add(line)
		s.after = failureAfter
	}
	if strings.Contains(line, failureGroupStart) {
		s.group = line
	}
	if s.before = append(s.before, line); len(s.before) > failureBefore {
		s.before = s.before[1:]
	}
}

func (s *failureScanner) add(line string) {
	if s.size+len(line)+1 > failureBudget {
		s.after = 0
		return
	}
	current := &s.excerpts[len(s.excerpts)-1]
	current.lines = append(current.lines, line)
	s.size += len(line) + 1
}

// context joins excerpts whose first marker precedes tailStart; later markers
// already appear in the tail.
func (s *failureScanner) context(tailStart int64) string {
	if len(s.line) > 0 {
		s.flush()
	}
	parts := []string{}
	for _, excerpt := range s.excerpts {
		if excerpt.marker < tailStart && len(excerpt.lines) > 0 {
			parts = append(parts, strings.Join(excerpt.lines, "\n"))
		}
	}
	return strings.Join(parts, failureSeparator)
}

// readTail keeps the last size bytes of at most limit bytes of body.
func readTail(body io.Reader, size, limit int64) ([]byte, bool, error) {
	var tail []byte
	var read int64
	buffer := make([]byte, 32<<10)
	reader := io.LimitReader(body, limit)
	for {
		n, err := reader.Read(buffer)
		read += int64(n)
		tail = append(tail, buffer[:n]...)
		if int64(len(tail)) > size {
			tail = append(tail[:0], tail[int64(len(tail))-size:]...)
		}
		if err == io.EOF {
			return tail, read > size, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}
