package localengine

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Kind string

const (
	Control      Kind = "control"
	Worker       Kind = "worker"
	Queue        Kind = "queue"
	Task         Kind = "task"
	Workspace    Kind = "workspace"
	Command      Kind = "command"
	Agent        Kind = "agent"
	Effect       Kind = "effect"
	Retry        Kind = "retry"
	Cancellation Kind = "cancellation"
	Shutdown     Kind = "shutdown"
)

type Event struct {
	Cursor     uint64       `json:"cursor"`
	Time       time.Time    `json:"time"`
	Kind       Kind         `json:"kind"`
	TaskID     string       `json:"task_id,omitempty"`
	State      string       `json:"state"`
	Message    string       `json:"message,omitempty"` // Redacted local output; never a Rails payload.
	Workspace  string       `json:"workspace,omitempty"`
	Queued     int          `json:"queued,omitempty"`
	Details    *TaskDetails `json:"details,omitempty"`
	Health     *Health      `json:"health,omitempty"`
	Source     Source       `json:"source,omitempty"`
	Stage      string       `json:"stage,omitempty"`
	Checkpoint *Snapshot    `json:"checkpoint,omitempty"` // Rotation/restart recovery only.
}

type TaskState struct {
	TaskDetails
	State      string    `json:"state"`
	Workspace  string    `json:"workspace,omitempty"`
	Stage      Kind      `json:"stage"`
	UpdatedAt  time.Time `json:"updated_at"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
	StageName  string    `json:"stage_name,omitempty"`
}

// TaskDetails contains structured display data, never inferred from raw output.
type TaskDetails struct {
	DurableTaskID   string `json:"durable_task_id,omitempty"`
	AttemptID       string `json:"attempt_id,omitempty"`
	AttemptOutcome  string `json:"attempt_outcome,omitempty"`
	PullRequestURL  string `json:"pull_request_url,omitempty"`
	NextCheck       string `json:"next_check,omitempty"`
	RetryBudget     string `json:"retry_budget,omitempty"`
	Dependencies    string `json:"dependencies,omitempty"`
	ResourceKind    string `json:"resource_kind,omitempty"`
	ResourceNumber  int64  `json:"resource_number,omitempty"`
	Resource        string `json:"resource,omitempty"`
	Trigger         string `json:"trigger,omitempty"`
	Head            string `json:"head,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Skill           string `json:"skill,omitempty"`
	Outcome         string `json:"outcome,omitempty"`
	Handoff         string `json:"handoff,omitempty"`
	CareEligibility string `json:"care_eligibility,omitempty"`
	FailureCode     string `json:"failure_code,omitempty"`
	FailureStage    string `json:"failure_stage,omitempty"`
	FailureCause    string `json:"failure_cause,omitempty"` // Local-only redacted diagnostic.
}

type ObservationHealth struct {
	Reported          bool   `json:"reported"`
	Dependencies      string `json:"dependencies,omitempty"`
	LastWebhook       string `json:"last_webhook,omitempty"`
	Tracked           int    `json:"tracked"`
	Queued            int    `json:"queued"`
	Active            int    `json:"active"`
	Waiting           int    `json:"waiting"`
	Failed            int    `json:"failed"`
	NeedsAttention    int    `json:"needs_attention"`
	DependencyBlocked int    `json:"dependency_blocked"`
	Exclusions        string `json:"exclusions,omitempty"`
	Monitoring        string `json:"monitoring,omitempty"`
}

type Health struct {
	DevelopmentMode  string            `json:"development_mode,omitempty"`
	ExecutionBlocker string            `json:"execution_blocker,omitempty"`
	Observation      ObservationHealth `json:"observation"`
	Coordinator      string            `json:"coordinator,omitempty"`
	Webhook          string            `json:"webhook,omitempty"`
	Version          string            `json:"version,omitempty"`
	Update           string            `json:"update,omitempty"`
	Protocol         string            `json:"protocol,omitempty"`
	// Providers lists each provider CLI as its latest turn or startup check
	// resolved it, with path and version.
	Providers string `json:"providers,omitempty"`
}

type Source string

const (
	WorkerOutput  Source = "worker"
	CommandOutput Source = "command"
	AgentStdout   Source = "agent_stdout"
	AgentStderr   Source = "agent_stderr"
)

const segmentBytes = 8 << 20
const retentionBytes = 250 << 20
const retentionAge = 7 * 24 * time.Hour
const replayLimit = 256

// Reserve space for the response envelope, array separators, and trailing newline.
const replayPageBytes = localResponseBytes - 1024

var secretPattern = regexp.MustCompile(`(?i)(?:bearer\s+\S+|(?:dgm_v1_|gh[pousr]_|github_pat_)[a-z0-9_\-]+|(?:token|password|secret|api_key)\s*[=:]\s*[^\s,;]+)`)

// Redact removes configured credentials and recognizable secret values from bounded summaries.
func (e *Engine) Redact(value string) string {
	if secrets := e.secrets.Load(); secrets != nil {
		for _, secret := range *secrets {
			if secret != "" {
				value = strings.ReplaceAll(value, secret, "[REDACTED]")
			}
		}
	}
	value = secretPattern.ReplaceAllString(value, "[REDACTED]")
	if len(value) > 8192 {
		value = value[:8192] + "…"
	}
	return strings.ToValidUTF8(value, "�")
}

// AddSecrets redacts more credentials from activity recorded from now on,
// such as those found once the engine has read the developer's environment.
func (e *Engine) AddSecrets(values ...string) {
	for {
		current := e.secrets.Load()
		var next []string
		if current != nil {
			next = append(next, *current...)
		}
		next = append(next, values...)
		if e.secrets.CompareAndSwap(current, &next) {
			return
		}
	}
}
func validKind(kind Kind) bool {
	switch kind {
	case Control, Worker, Queue, Task, Workspace, Command, Agent, Effect, Retry, Cancellation, Shutdown:
		return true
	}
	return false
}

// Emit records redacted, ordered activity before updating the public projection.
// It never publishes arbitrary event data to the coordinator.
func (e *Engine) Emit(event Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	select {
	case <-e.done:
		return errors.New("engine is stopped")
	default:
	}
	if !validKind(event.Kind) || event.State == "" || event.Checkpoint != nil || event.Queued < 0 {
		return errors.New("invalid typed activity event")
	}
	event.TaskID = e.Redact(event.TaskID)
	event.State = e.Redact(event.State)
	event.Message = e.Redact(event.Message)
	event.Workspace = e.Redact(event.Workspace)
	event.Stage = e.Redact(event.Stage)
	if event.Source != "" && event.Source != WorkerOutput && event.Source != CommandOutput && event.Source != AgentStdout && event.Source != AgentStderr {
		return errors.New("invalid activity source")
	}
	if event.Details != nil {
		details := *event.Details
		for _, field := range []*string{&details.DurableTaskID, &details.AttemptID, &details.AttemptOutcome, &details.PullRequestURL, &details.NextCheck, &details.RetryBudget, &details.CareEligibility, &details.Dependencies, &details.ResourceKind, &details.Resource, &details.Trigger, &details.Head, &details.Provider, &details.Skill, &details.Outcome, &details.Handoff, &details.FailureCode, &details.FailureStage, &details.FailureCause} {
			*field = e.Redact(*field)
		}
		event.Details = &details
	}
	if event.Health != nil {
		health := *event.Health
		for _, field := range []*string{&health.Coordinator, &health.Webhook, &health.Version, &health.Update, &health.Protocol, &health.Providers, &health.Observation.Dependencies, &health.Observation.Exclusions, &health.Observation.Monitoring, &health.Observation.LastWebhook} {
			*field = e.Redact(*field)
		}
		event.Health = &health
	}
	return e.append(event)
}

func (e *Engine) append(event Event) error {
	event.Cursor = e.snapshot.Cursor + 1
	event.Time = time.Now().UTC()
	if e.journal == nil || e.journalSize >= segmentBytes {
		if e.journal != nil {
			if err := e.journal.Close(); err != nil {
				return err
			}
		}
		f, err := newSegment(filepath.Join(e.root, "logs", fmt.Sprintf("activity-%020d.jsonl", event.Cursor)))
		if err != nil {
			return err
		}
		e.journal = f
		e.journalSize = 0
		checkpoint := cloneSnapshot(e.snapshot)
		event.Checkpoint = &checkpoint
	}
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	n, err := e.journal.Write(data)
	e.journalSize += int64(n)
	if err != nil {
		return err
	}
	if err := e.journal.Sync(); err != nil {
		return err
	}
	reduce(&e.snapshot, event)
	e.recent = append(e.recent, event)
	if len(e.recent) > replayLimit {
		e.recent = e.recent[1:]
	}
	// JSONL is the recovery source if projection persistence is interrupted.
	if err := e.projection.save(e.snapshot); err != nil {
		return err
	}
	close(e.changed)
	e.changed = make(chan struct{})
	return e.prune()
}

func reduce(snapshot *Snapshot, event Event) {
	if event.Checkpoint != nil {
		*snapshot = cloneSnapshot(*event.Checkpoint)
	}
	snapshot.Cursor = event.Cursor
	if snapshot.Tasks == nil {
		snapshot.Tasks = map[string]TaskState{}
	}
	if event.Health != nil {
		snapshot.Health = *event.Health
	}
	switch event.Kind {
	case Worker:
		snapshot.Detail = event.Message
		switch event.State {
		case "operator_stopped":
			snapshot.Stopped = true
		case "operator_started":
			snapshot.Stopped = false
		case "paused":
			snapshot.Paused = true
		case "resumed":
			snapshot.Paused = false
		case "started":
			for id, task := range snapshot.Tasks {
				if task.Active() || task.State == "queued" {
					task.State = "interrupted"
					task.FinishedAt = event.Time
					snapshot.Tasks[id] = task
				}
			}
			snapshot.State = "idle"
		default:
			snapshot.State = event.State
		}
	case Queue:
		snapshot.Queued = event.Queued
	case Shutdown:
		snapshot.State = event.State
	}
	if event.TaskID != "" {
		task := snapshot.Tasks[event.TaskID]
		if event.Source == "" {
			task.Stage = event.Kind
			if event.Stage != "" {
				task.StageName = event.Stage
			}
		}
		task.UpdatedAt = event.Time
		if event.Kind == Task || event.Kind == Cancellation || event.Kind == Queue || event.Kind == Retry {
			task.State = event.State
			if task.Active() && task.StartedAt.IsZero() {
				task.StartedAt = event.Time
			}
			if task.Active() {
				task.FailureCode, task.FailureStage, task.FailureCause, task.Outcome, task.Handoff = "", "", "", "", ""
				task.FinishedAt = time.Time{}
			} else if !task.StartedAt.IsZero() {
				task.FinishedAt = event.Time
			}
		}
		if event.Details != nil {
			if event.Details.AttemptOutcome != "" {
				task.NextCheck = event.Details.NextCheck
				task.Outcome = event.Details.Outcome
				if event.Details.AttemptOutcome == "completed" && task.FailureCode != "" {
					task.FailureStage, task.FailureCause, task.Handoff = "", "", ""
				}
				task.FailureCode = event.Details.FailureCode
			}
			if event.Details.ResourceKind != "" {
				task.ResourceKind = event.Details.ResourceKind
				task.ResourceNumber = event.Details.ResourceNumber
			}
			for dest, value := range map[*string]string{&task.DurableTaskID: event.Details.DurableTaskID, &task.AttemptID: event.Details.AttemptID, &task.AttemptOutcome: event.Details.AttemptOutcome, &task.PullRequestURL: event.Details.PullRequestURL, &task.NextCheck: event.Details.NextCheck, &task.RetryBudget: event.Details.RetryBudget, &task.CareEligibility: event.Details.CareEligibility, &task.Dependencies: event.Details.Dependencies, &task.Resource: event.Details.Resource, &task.Trigger: event.Details.Trigger, &task.Head: event.Details.Head, &task.Provider: event.Details.Provider, &task.Skill: event.Details.Skill, &task.Outcome: event.Details.Outcome, &task.Handoff: event.Details.Handoff, &task.FailureCode: event.Details.FailureCode, &task.FailureStage: event.Details.FailureStage, &task.FailureCause: event.Details.FailureCause} {
				if value != "" {
					*dest = value
				}
			}
		}
		if event.Workspace != "" {
			task.Workspace = event.Workspace
		}
		snapshot.Tasks[event.TaskID] = task
	}
	trimTasks(snapshot)
}

const taskRetentionLimit = 256

// StaleTaskAge is how long a blocked or waiting entry keeps precedence over
// terminal work without a newer update. Older entries rank with terminal work
// by recency, so weeks-old blocked attempts cannot displace today's results.
const StaleTaskAge = 7 * 24 * time.Hour

// Retain active work first, then current pending work, then recent terminal
// details and stale pending entries by recency. Age is measured against the
// newest retained update so replaying the journal trims identically.
// Execution evidence remains in logs/workspaces; this is only display retention.
func trimTasks(snapshot *Snapshot) {
	if len(snapshot.Tasks) <= taskRetentionLimit {
		return
	}
	ids := make([]string, 0, len(snapshot.Tasks))
	var newest time.Time
	for id, task := range snapshot.Tasks {
		ids = append(ids, id)
		if task.UpdatedAt.After(newest) {
			newest = task.UpdatedAt
		}
	}
	staleBefore := newest.Add(-StaleTaskAge)
	sort.Slice(ids, func(i, j int) bool {
		a, b := snapshot.Tasks[ids[i]], snapshot.Tasks[ids[j]]
		if pa, pb := retentionPriority(a, staleBefore), retentionPriority(b, staleBefore); pa != pb {
			return pa < pb
		}
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.Before(b.UpdatedAt)
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids[:len(ids)-taskRetentionLimit] {
		delete(snapshot.Tasks, id)
	}
}

func retentionPriority(task TaskState, staleBefore time.Time) int {
	if task.Active() {
		return 2
	}
	switch task.State {
	case "blocked", "waiting":
		if task.UpdatedAt.Before(staleBefore) {
			return 0
		}
		return 1
	case "queued", "cancellation_pending":
		return 1
	default:
		return 0
	}
}

func (t TaskState) Active() bool { return t.State == "running" || t.State == "active" }

// Apply advances the public projection using the same reducer as persistence.
// Replayed duplicates cannot roll a current snapshot backwards.
func (s *Snapshot) Apply(event Event) {
	if event.Cursor > s.Cursor {
		reduce(s, event)
	}
}
func (s Snapshot) Clone() Snapshot { return cloneSnapshot(s) }
func cloneSnapshot(s Snapshot) Snapshot {
	copy := s
	copy.Tasks = make(map[string]TaskState, len(s.Tasks))
	for id, t := range s.Tasks {
		copy.Tasks[id] = t
	}
	return copy
}
func (e *Engine) journalPaths() ([]string, error) {
	return filepath.Glob(filepath.Join(e.root, "logs/activity-*.jsonl"))
}
func readEvents(path string, visit func(Event) error) error {
	if err := safeFile(path); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			return nil
		} // A crash-torn final line stays preserved, never interpreted.
		if err != nil {
			return err
		}
		var event Event
		if json.Unmarshal(line, &event) != nil || !validKind(event.Kind) {
			return errors.New("invalid activity history; preserve logs and repair the damaged complete record")
		}
		if err := visit(event); err != nil {
			return err
		}
	}
}
func (e *Engine) restore() error {
	paths, err := e.journalPaths()
	if err != nil {
		return err
	}
	for _, path := range paths {
		if err := readEvents(path, func(event Event) error {
			if event.Cursor > e.snapshot.Cursor {
				reduce(&e.snapshot, event)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) prune() error {
	paths, err := e.journalPaths()
	if err != nil {
		return err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(paths)))
	var total int64
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		total += info.Size()
		if path != e.journal.Name() && (total > retentionBytes || time.Since(info.ModTime()) > retentionAge) {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}
func (e *Engine) replay(cursor uint64) (Response, error) {
	response := Response{Version: ProtocolVersion}
	pageBytes := 0
	if len(e.recent) > 0 && cursor >= e.recent[0].Cursor-1 && cursor <= e.snapshot.Cursor {
		for _, event := range e.recent {
			if event.Cursor > cursor {
				if err := appendReplayEvent(&response, event, &pageBytes); err != nil {
					if errors.Is(err, errPageFull) {
						break
					}
					return response, err
				}
			}
		}
		return response, nil
	}
	paths, err := e.journalPaths()
	if err != nil {
		return response, err
	}
	first := true
	for i, path := range paths {
		// Segment filenames index cursor ranges. Skip history wholly before the cursor.
		if i+1 < len(paths) {
			name := filepath.Base(paths[i+1])
			next, parseErr := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(name, "activity-"), ".jsonl"), 10, 64)
			if parseErr == nil && next <= cursor+1 {
				continue
			}
		}
		err := readEvents(path, func(event Event) error {
			if first {
				first = false
				if cursor != 0 && cursor < event.Cursor-1 {
					response.Reset = true
				}
			}
			if event.Cursor > cursor {
				return appendReplayEvent(&response, event, &pageBytes)
			}
			return nil
		})
		if errors.Is(err, errPageFull) {
			break
		}
		if err != nil {
			return response, err
		}
	}
	if cursor > e.snapshot.Cursor {
		response.Reset = true
	}
	if response.Reset {
		snapshot := cloneSnapshot(e.snapshot)
		response.Snapshot = &snapshot
		response.Events = nil
		response.More = false
	}
	return response, nil
}

var errPageFull = errors.New("replay page full")

// Use encoded bytes: escaping and recovery checkpoints can dwarf raw field lengths.
func appendReplayEvent(response *Response, event Event, pageBytes *int) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	size := len(data) + 1
	if size > replayPageBytes {
		return errors.New("activity record exceeds local response limit; inspect retained journal")
	}
	if len(response.Events) == replayLimit || *pageBytes+size > replayPageBytes {
		response.More = true
		return errPageFull
	}
	response.Events = append(response.Events, event)
	*pageBytes += size
	return nil
}

// Preserve a segment torn before its first record. Its logical cursor remains
// available, while the incomplete physical evidence gets a distinct filename.
func newSegment(path string) (*os.File, error) {
	f, err := privateFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if !os.IsExist(err) {
		return f, err
	}
	complete := false
	if err := readEvents(path, func(Event) error { complete = true; return nil }); err != nil {
		return nil, err
	}
	if complete {
		return nil, errors.New("activity cursor conflicts with complete history; preserve logs and repair local projection")
	}
	if err := os.Rename(path, fmt.Sprintf("%s.incomplete-%d", path, time.Now().UnixNano())); err != nil {
		return nil, err
	}
	return privateFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
}
