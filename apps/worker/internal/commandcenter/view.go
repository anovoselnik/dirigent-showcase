package commandcenter

// THESIS: Make execution legible: worker health, concurrent work, then output.
// OWN-WORLD: Native terminal colors, ruled sections, stable columns, explicit states.
// STORY: Scan capacity and blockers, select work, read its output, inspect or act.
// FIRST VIEWPORT: Compact health header; work beside detail; output fills the rest.
// FORM: A responsive terminal console with a master/detail region and live tail.

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/anovoselnik/dirigent/apps/worker/internal/localengine"
	"github.com/rivo/uniseg"
)

type tone string

const (
	normal   tone = ""
	heading  tone = "1;36"
	strong   tone = "1"
	selected tone = "7"
	warning  tone = "33"
	danger   tone = "31"
)

type span struct {
	text string
	tone tone
}
type row []span

func textRow(text string, style tone) row { return row{{text, style}} }

// View is plain text; only TerminalView adds trusted presentation escapes.
func (m *Model) View(width, height int, now time.Time) string {
	return m.render(width, height, now, false)
}
func (m *Model) TerminalView(width, height int, now time.Time, color bool) string {
	return m.render(width, height, now, color)
}
func (m *Model) render(width, height int, now time.Time, color bool) string {
	width, height = max(1, width), max(1, height)
	rows := m.header(width, now)
	if height < 12 || width < 40 {
		return renderRows([]row{rows[0], textRow("Terminal too small; resize to see activity.", warning), textRow("q detach  ·  worker keeps running", normal)}, width, height, color)
	}
	footer := m.footer(width)
	bodyHeight := max(1, height-len(rows)-len(footer))
	if m.panel != "" {
		rows = append(rows, m.panelRows(width, bodyHeight, now)...)
	} else {
		// Budget output first; the detail/list region must never consume the tail.
		overviewHeight := max(0, min(bodyHeight-2, 13, max(4, bodyHeight/2)))
		if width >= 100 {
			// Return unused list/detail space to output on quiet repositories.
			needed := 7
			if task, ok := m.Snapshot.Tasks[m.Selected]; ok {
				for _, field := range []string{task.Outcome, task.Handoff, task.Dependencies} {
					if field != "" {
						needed++
					}
				}
			}
			overviewHeight = min(overviewHeight, max(needed, len(m.Work())+1))
		}
		rows = append(rows, m.overview(width, overviewHeight, now)...)
		rows = append(rows, m.outputRows(width, bodyHeight-overviewHeight)...)
	}
	rows = append(rows, footer...)
	return renderRows(rows, width, height, color)
}
func (m *Model) header(width int, now time.Time) []row {
	s := m.Snapshot
	connection := "local connected"
	if !m.Connected {
		connection = "reconnecting · state may be stale"
		if width < 70 {
			connection = "reconnecting"
		}
	}
	uptime := "uptime unknown"
	if !s.StartedAt.IsZero() {
		uptime = "up " + elapsed(s.StartedAt, now)
	}
	identity := "DIRIGENT  " + value(s.Repository)
	rows := []row{pair(identity, connection+" · "+uptime, width, strong)}
	counts := map[string]int{}
	used := 0
	for _, item := range m.Work() {
		counts[item.Group]++
		if item.Active() {
			used++
		}
	}
	slot := "task slot free"
	if used > 0 {
		slot = "task slot busy"
	} else if s.Paused || s.State == "degraded" || s.State == "update_required" || s.State == "draining" || !m.Connected || s.Health.Coordinator != "connected" {
		slot = "task slot unavailable"
	}
	state := value(s.State)
	if s.Paused {
		state += " · PAUSED"
	}
	summary := fmt.Sprintf("%s  ·  %s  ·  %d queued  %d waiting  %d blocked  %d failed", state, slot, s.Queued, counts["waiting"], counts["blocked"], counts["failed"])
	rows = append(rows, textRow(summary, stateTone(s.State)))
	rows = append(rows, textRow("Rails: "+value(s.Health.Coordinator)+"  ·  Webhooks: "+value(s.Health.Webhook)+"  ·  ? help  h health", normal))
	rows = append(rows, textRow(workOutcomeSummary(s.Health.Observation, workOutcomesStale(m.Connected, s.Health.Coordinator)), outcomeTone(s.Health.Observation)))
	notice, style := m.workerNotice(used)
	rows = append(rows, textRow(notice, style))
	return rows
}
func (m *Model) workerNotice(used int) (string, tone) {
	s := m.Snapshot
	switch {
	case !m.Connected:
		return "! Reconnecting; displayed state may be stale. " + m.ConnectionDetail, warning
	case s.State == "update_required":
		return "! Update required; new work is blocked. " + s.Detail, danger
	case s.State == "draining":
		return "! Stopping; waiting for owned processes to exit and reporting to finish. " + s.Detail, warning
	case s.Paused:
		return "! Paused; active work can finish. Press p to resume new claims. " + s.Detail, warning
	case s.State == "degraded":
		return "! Worker degraded. " + value(s.Detail) + " · h health", warning
	case s.Health.Observation.Failed > 0:
		return "! Current work has failed or blocked outcomes. Press h for counts and review affected resources in Rails.", danger
	case s.Health.Observation.NeedsAttention > 0 || s.Health.Observation.DependencyBlocked > 0:
		return "! Current work needs attention. Press h for counts and review affected resources in Rails.", warning
	case s.Detail != "":
		return s.Detail, normal
	case s.Health.Coordinator != "connected":
		return "Waiting for coordinator connection; no new work can be claimed.", warning
	case used > 0:
		return "Working · select a task to inspect its stage, workspace and output.", normal
	case s.Queued > 0:
		return "Work is queued · waiting for the next eligible task.", normal
	default:
		return "Watching for repository activity · no active task.", normal
	}
}
func (m *Model) overview(width, height int, now time.Time) []row {
	if height <= 0 {
		return nil
	}
	if width >= 100 {
		leftWidth := min(58, width*42/100)
		left := m.workRows(leftWidth, height, now)
		right := m.detailRows(width-leftWidth-3, height, now)
		var rows []row
		for i := 0; i < height; i++ {
			rows = append(rows, row{{pad(left[i][0].text, leftWidth), left[i][0].tone}, {" │ ", normal}, right[i][0]})
		}
		return rows
	}
	workHeight := min(height, 4, max(2, height/3))
	rows := m.workRows(width, workHeight, now)
	return append(rows, m.detailRows(width, height-workHeight, now)...)
}
func (m *Model) workRows(width, height int, now time.Time) []row {
	items := m.Work()
	budget := max(0, height-1)
	start := 0
	index := 0
	for i, item := range items {
		if item.ID == m.Selected {
			index = i
			break
		}
	}
	if index >= budget {
		start = max(0, index-budget+1)
	}
	end := min(len(items), start+budget)
	mode := "following activity"
	if !m.Follow {
		mode = "manual selection"
	}
	title := "WORK · " + mode
	if len(items) > budget {
		selection := "manual"
		if m.Follow {
			selection = "follow"
		}
		title = fmt.Sprintf("WORK · %d–%d/%d · %s · j/k", start+1, end, len(items), selection)
	}
	rows := []row{section(title, width)}
	for _, item := range items[start:end] {
		label := taskLabel(item.ID, item.TaskState)
		if item.Active() && width >= 48 {
			label += " · " + taskStage(item.TaskState)
		}
		marker, style := " ", stateTone(item.State)
		if item.ID == m.Selected {
			marker, style = ">", selected
		}
		age := taskDuration(item.TaskState, now)
		labelWidth := max(5, width-22)
		line := fmt.Sprintf("%s %-7s %s %8s", marker, item.Group, pad(label, labelWidth), age)
		rows = append(rows, textRow(line, style))
	}
	if len(items) == 0 && height > 1 {
		rows = append(rows, textRow("No tasks yet.", normal))
	}
	return fillRows(rows, height)
}
func (m *Model) detailRows(width, height int, now time.Time) []row {
	task, ok := m.Snapshot.Tasks[m.Selected]
	title := "DETAIL · no selection"
	if ok {
		title = "DETAIL · " + taskLabel(m.Selected, task) + " · enter expand"
	}
	rows := []row{section(title, width)}
	if !ok {
		message := "Select work with j/k. Worker activity appears below."
		if m.Selected != "" {
			message = "Task details expired from retained history. Select another task with j/k."
		}
		rows = append(rows, textRow(message, normal))
		return fillRows(rows, height)
	}
	rows = append(rows, textRow(value(task.State)+" · "+taskStage(task)+" · "+taskDuration(task, now), stateTone(task.State)))
	// Outcomes and handoffs precede incidental metadata, especially at 80×24.
	for _, field := range []struct{ label, value string }{{"Outcome", task.Outcome}, {"Handoff", task.Handoff}, {"Failure", task.FailureCause}, {"Dependencies", task.Dependencies}} {
		if field.value != "" {
			rows = append(rows, textRow(field.label+": "+field.value, normal))
		}
	}
	rows = append(rows, textRow("Provider: "+value(task.Provider)+" · Skill: "+value(task.Skill), normal))
	rows = append(rows, textRow("Trigger: "+value(task.Trigger)+" · Head: "+value(task.Head), normal), textRow("Workspace: "+value(task.Workspace), normal), textRow("Last activity: "+ago(task.UpdatedAt, now), normal))
	return fillRows(rows, height)
}
func (m *Model) panelRows(width, height int, now time.Time) []row {
	title := "WORKER HEALTH · h back"
	var fields []string
	switch m.panel {
	case "help":
		title = "KEYBOARD · ? back"
		fields = []string{"Navigation", "  j / k or ↑ / ↓    Select work; hold selection", "  f                 Follow the latest task activity", "  Enter             Full task details / back", "  h                 Worker health / back", "  ?                 This help / back", "", "Output", "  a                 All tasks / selected task + worker events", "  s                 Cycle worker, command, agent stdout/stderr", "  u / d or PgUp/Dn  Scroll output or the open detail view", "  g                 Return to live output / top of detail view", "  Scrollback freezes output; health and work keep updating.", "", "Worker controls", "  p                 Pause / resume new claims", "  r                 Reconcile selected resource (confirm)", "  c                 Abandon selected active task (confirm)", "  x                 Stop active execution (confirm)", "  y / n or Escape   Accept / dismiss confirmation", "", "  q / Ctrl-C/D      Detach; the worker keeps running", "", "Output is local and redacted. Up to 512 output events are", "retained in this view; reconnect with --cursor for older history."}
	case "detail":
		title = "TASK DETAILS · enter back"
		if task, ok := m.Snapshot.Tasks[m.Selected]; ok {
			fields = []string{"Resource: " + taskLabel(m.Selected, task), "State: " + value(task.State), "Stage: " + taskStage(task), "Elapsed: " + taskDuration(task, now), "Last activity: " + ago(task.UpdatedAt, now), "Outcome: " + value(task.Outcome), "Handoff: " + value(task.Handoff), "Failure code: " + value(task.FailureCode), "Failure stage: " + value(task.FailureStage), "Local cause: " + value(task.FailureCause), "Care eligibility: " + value(task.CareEligibility), "Dependencies: " + value(task.Dependencies), "Provider: " + value(task.Provider), "Skill: " + value(task.Skill), "Trigger: " + value(task.Trigger), "Head: " + value(task.Head), "Workspace: " + value(task.Workspace), "Task ID: " + value(task.DurableTaskID), "Attempt ID: " + value(task.AttemptID), "Attempt outcome: " + value(task.AttemptOutcome), "Pull request: " + value(task.PullRequestURL), "Next check: " + value(task.NextCheck), "Retry budget: " + value(task.RetryBudget)}
		} else {
			fields = []string{"No retained task details. Select a task with j/k."}
		}
	default:
		s, h := m.Snapshot, m.Snapshot.Health
		o := h.Observation
		local := value(m.ConnectionDetail)
		if m.Connected {
			local = "connected"
		}
		fields = []string{"Worker", "State: " + value(s.State), "Owner: " + value(s.Owner), "Run: " + value(s.RunID), fmt.Sprintf("Paused: %t · PID: %d", s.Paused, s.PID), "Detail: " + value(s.Detail), "Version: " + value(h.Version) + " · Update: " + value(h.Update), "Protocol: " + value(h.Protocol), "Providers: " + value(h.Providers), "", "Connectivity", "Local: " + local, "Rails: " + value(h.Coordinator) + " · Webhooks: " + value(h.Webhook), "", "Repository monitor", "Monitoring: " + value(o.Monitoring), fmt.Sprintf("%d tracked · %d queued · %d active · %d waiting", o.Tracked, o.Queued, o.Active, o.Waiting), "", "Current work", workOutcomeSummary(o, workOutcomesStale(m.Connected, h.Coordinator)), "Review affected tasks in the Rails project overview.", "", "Last webhook: " + value(o.LastWebhook), "Exclusions: " + value(o.Exclusions), "Dependencies: " + value(o.Dependencies)}
		fields = append(fields, "", "Ability to act", localengine.DevelopmentLabel(h.DevelopmentMode), "Execution: "+localengine.ExecutionBlockerLabel(h.ExecutionBlocker), "Final PR merge requires a human.")
	}
	var lines []string
	for _, field := range fields {
		lines = append(lines, wrap(field, width)...)
	}
	budget := max(0, height-1)
	m.panelOffset = min(m.panelOffset, max(0, len(lines)-budget))
	if len(lines) > budget {
		title += fmt.Sprintf(" · %d–%d/%d · u/d scroll", m.panelOffset+1, min(len(lines), m.panelOffset+budget), len(lines))
	}
	rows := []row{section(title, width)}
	for _, line := range lines[m.panelOffset:min(len(lines), m.panelOffset+budget)] {
		rows = append(rows, textRow(line, normal))
	}
	return fillRows(rows, height)
}

func workOutcomeSummary(o localengine.ObservationHealth, stale bool) string {
	label := "Work outcomes"
	if stale {
		label += " (stale)"
	}
	if !o.Reported {
		return label + ": not yet reported"
	}
	return fmt.Sprintf("%s: %d failed · %d need attention · %d dependency blocked", label, o.Failed, o.NeedsAttention, o.DependencyBlocked)
}

func workOutcomesStale(localConnected bool, coordinator string) bool {
	return !localConnected || coordinator != "connected"
}

func outcomeTone(o localengine.ObservationHealth) tone {
	if o.Failed > 0 {
		return danger
	}
	if o.NeedsAttention > 0 || o.DependencyBlocked > 0 {
		return warning
	}
	return normal
}
func (m *Model) outputRows(width, height int) []row {
	if height <= 0 {
		return nil
	}
	budget := max(0, height-1)
	m.outputPageSize = max(1, budget-1)
	logs := m.Logs()
	mode := "LIVE"
	if !m.Connected {
		mode = "STALE"
	}
	if m.outputHeld {
		newEvents := 0
		for _, event := range logs {
			if event.Cursor > m.heldCursor {
				newEvents++
			}
		}
		logs = m.frozenLogs
		mode = "HELD · g live"
		if newEvents > 0 {
			mode = fmt.Sprintf("HELD · %d new · g live", newEvents)
		}
	}
	scope := "selected + worker"
	if m.AllTasks {
		scope = "all tasks"
	}
	source := string(m.Source)
	if source == "" {
		source = "all sources"
	}
	title := "LIVE OUTPUT · " + mode + " · " + scope + " · " + source
	// Collect only the visible wrapped tail and requested scrollback.
	var reversed []row
	needed := budget + m.logOffset
	for i := len(logs) - 1; i >= 0 && len(reversed) < needed; i-- {
		event := logs[i]
		label := "worker"
		if event.TaskID != "" {
			label = taskLabel(event.TaskID, m.Snapshot.Tasks[event.TaskID])
		}
		prefix := event.Time.Format("15:04:05") + " " + sourceLabel(outputSource(event))
		if event.TaskID != "" {
			prefix += " "
			prefix += label + " · "
		}
		// Leave useful message space even for long resource names.
		prefix = clip(prefix, min(width/2, 48)) + " "
		messageWidth := max(1, width-uniseg.StringWidth(prefix))
		var eventRows []row
		for _, message := range strings.Split(event.Message, "\n") {
			for _, part := range wrap(message, messageWidth) {
				style := normal
				if outputSource(event) == localengine.AgentStderr {
					style = warning
				}
				eventRows = append(eventRows, row{{prefix, normal}, {part, style}})
				prefix = strings.Repeat(" ", uniseg.StringWidth(prefix))
			}
		}
		for j := len(eventRows) - 1; j >= 0 && len(reversed) < needed; j-- {
			reversed = append(reversed, eventRows[j])
		}
	}
	m.logOffset = min(m.logOffset, max(0, len(reversed)-budget))
	end := min(len(reversed), m.logOffset+budget)
	visible := reversed[m.logOffset:end]
	slices.Reverse(visible)
	rows := []row{section(title, width)}
	if len(visible) == 0 && budget > 0 {
		message := "Waiting for output · s changes source, a shows all tasks."
		if !m.Connected {
			message = "Connection lost · retrying attachment; retained output is preserved."
		}
		rows = append(rows, textRow(message, normal))
	}
	rows = append(rows, visible...)
	return fillRows(rows, height)
}
func (m *Model) footer(width int) []row {
	hints := "j/k select  f follow  u/d scroll  g live  a scope  s source  q detach"
	if width < 72 {
		hints = "j/k select  u/d scroll  g live  ? help  q detach"
	}
	if width < 60 {
		hints = "j/k select  ? help  q detach"
	}
	controls := "p pause/resume  r reconcile  c abandon  x stop"
	if m.ControlStatus != "" {
		// Wrap the target and confirmation, reserving their full height before panes.
		var rows []row
		rows = append(rows, textRow(hints, strong))
		for _, line := range wrap(clip(m.ControlStatus, width*2), width) {
			rows = append(rows, textRow(line, warning))
		}
		if m.pendingControl != nil {
			rows = append(rows, textRow("y confirm  ·  n / Escape dismiss", warning))
		}
		return rows
	}
	return []row{textRow(hints, strong), textRow(controls, normal)}
}
func taskLabel(id string, task localengine.TaskState) string {
	if task.Resource != "" {
		return task.Resource
	}
	return value(id)
}
func sourceLabel(source localengine.Source) string {
	switch source {
	case localengine.AgentStdout:
		return "agent"
	case localengine.AgentStderr:
		return "stderr"
	default:
		return string(source)
	}
}
func taskStage(task localengine.TaskState) string {
	return task.LifecycleLabel()
}
func taskDuration(task localengine.TaskState, now time.Time) string {
	if task.StartedAt.IsZero() {
		return "—"
	}
	if !task.FinishedAt.IsZero() {
		now = task.FinishedAt
	}
	return elapsed(task.StartedAt, now)
}
func ago(at, now time.Time) string {
	if at.IsZero() {
		return "unknown"
	}
	return elapsed(at, now) + " ago"
}
func stateTone(state string) tone {
	switch state {
	case "failed", "update_required":
		return danger
	case "blocked", "suspended", "cancellation_pending", "degraded", "draining", "waiting":
		return warning
	default:
		return normal
	}
}
func section(title string, width int) row {
	text := clip("─ "+title+" ", width)
	return textRow(text+strings.Repeat("─", max(0, width-uniseg.StringWidth(text))), heading)
}
func pair(left, right string, width int, style tone) row {
	left, right = clean(left), clean(right)
	gap := width - uniseg.StringWidth(left) - uniseg.StringWidth(right)
	if gap < 2 && width >= 40 {
		left = clip(left, max(0, width-uniseg.StringWidth(right)-2))
		return row{{left, style}, {"  " + right, normal}}
	}
	if gap < 2 {
		return textRow(left+" · "+right, style)
	}
	return row{{left, style}, {strings.Repeat(" ", gap) + right, normal}}
}
func fillRows(rows []row, height int) []row {
	for len(rows) < height {
		rows = append(rows, textRow("", normal))
	}
	return rows[:min(len(rows), max(0, height))]
}
func renderRows(rows []row, width, height int, color bool) string {
	var lines []string
	for _, row := range rows[:min(height, len(rows))] {
		var line strings.Builder
		remaining := width
		for _, part := range row {
			text := clip(part.text, remaining)
			if color && part.tone != normal && text != "" {
				line.WriteString("\x1b[" + string(part.tone) + "m")
			}
			line.WriteString(text)
			if color && part.tone != normal && text != "" {
				line.WriteString("\x1b[0m")
			}
			remaining -= uniseg.StringWidth(text)
			if remaining <= 0 {
				break
			}
		}
		lines = append(lines, line.String())
	}
	return strings.Join(lines, "\n")
}
func clean(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (unicode.Is(unicode.Cf, r) && r != '\u200d' && r != '\u200c') {
			return '�'
		}
		return r
	}, text)
}
func clip(text string, width int) string {
	if width <= 0 {
		return ""
	}
	text = clean(text)
	if uniseg.StringWidth(text) <= width {
		return text
	}
	var clipped strings.Builder
	graphemes, cells := uniseg.NewGraphemes(text), 0
	for graphemes.Next() {
		if cells+graphemes.Width() > width-1 {
			break
		}
		cells += graphemes.Width()
		clipped.WriteString(graphemes.Str())
	}
	return clipped.String() + "…"
}
func pad(text string, width int) string {
	text = clip(text, width)
	return text + strings.Repeat(" ", max(0, width-uniseg.StringWidth(text)))
}
func wrap(text string, width int) []string {
	width = max(1, width)
	text = clean(text)
	var lines []string
	var line strings.Builder
	cells := 0
	lastSpace := -1
	graphemes := uniseg.NewGraphemes(text)
	for graphemes.Next() {
		if cells+graphemes.Width() > width && line.Len() > 0 {
			buffered, carry := line.String(), ""
			if lastSpace > 0 {
				carry = buffered[lastSpace+1:]
				buffered = buffered[:lastSpace]
			}
			lines = append(lines, buffered)
			line.Reset()
			line.WriteString(carry)
			cells = uniseg.StringWidth(carry)
			lastSpace = -1
		}
		if graphemes.Str() == " " {
			lastSpace = line.Len()
		}
		if graphemes.Width() > width {
			line.WriteString("�")
			cells++
		} else {
			line.WriteString(graphemes.Str())
			cells += graphemes.Width()
		}
	}
	return append(lines, line.String())
}
func value(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
func elapsed(start, end time.Time) string {
	return max(time.Duration(0), end.Sub(start)).Truncate(time.Second).String()
}
