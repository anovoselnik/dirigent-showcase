require "digest"

# Rails retains policy and worker reports. Eligibility, retry decisions and
# publication inspection belong to the single registered execution owner.
module WorkerTasks
  class Conflict < StandardError; end
  class AttemptLimitReached < Conflict; end
  class ObservationOnly < StandardError; end

  # Automatic attempts a task may accumulate since its last explicit request.
  # Beyond it the task is blocked until an operator requests it again.
  AUTOMATIC_ATTEMPT_LIMIT = 100
  ATTEMPT_LIMIT_SUMMARY = "Automatic attempts stopped after #{AUTOMATIC_ATTEMPT_LIMIT} attempts; request the task explicitly to continue".freeze

  def self.request(session:, number:, request_id:, resource_kind: "issue")
    project = session.project
    project.with_lock do
      session.require_current_execution!
      raise ObservationOnly if project.development_mode == "observation_only"
      raise WorkerContract::InvalidRequest, "Explicit #{resource_kind} number is required" unless number.to_i.positive?
      monitor = project.resource_monitors.find_or_create_by!(resource_kind: resource_kind, resource_number: number) do |row|
        row.organization = project.organization
        row.repository_binding = project.repository_binding
      end
      task = monitor.task || monitor.create_task!(project: project, repository_binding: project.repository_binding, public_id: SecureRandom.uuid, status: "deferred")
      return task if task.request_id == request_id || task.task_attempts.exists?(request_id: request_id)
      task.update!(request_id: request_id, status: task.status == "running" ? "running" : "deferred", next_check_at: nil,
        summary: "Explicit task execution requested", retry_count: task.status == "running" ? task.retry_count : 0)
      task
    end
  end

  # Operator intent survives a stopped execution run. A current owner may settle
  # that intent only against its original attempt, never a newer implementation.
  def self.abandon(session:, number:, attempt_id:, resource_kind: "issue")
    session.project.with_lock do
      session.require_current_execution!
      task = session.project.tasks.joins(:resource_monitor).find_by!(resource_monitors: { resource_kind: resource_kind, resource_number: number })
      attempt = task.task_attempts.order(:number).last
      return task unless attempt&.public_id == attempt_id
      attempt.update!(status: "blocked", failure_code: "operator_cancelled", summary: "Task explicitly abandoned; request it again to resume", finished_at: Time.current)
      task.update!(status: task.request_id ? "deferred" : "blocked", failure_code: attempt.failure_code, summary: attempt.summary, next_check_at: nil)
      task
    end
  end

  def self.control(project, after: 0)
    raise Github::RepositoryUnavailable, "repository_unavailable" unless project.repository_binding&.active?
    tasks = project.tasks.joins(:resource_monitor).where(resource_monitors: { resource_kind: %w[issue pull_request] })
      .where("tasks.id > ?", after).includes(:resource_monitor, :publication).order(:id).limit(1001).to_a
    more = tasks.length > 1000
    tasks = tasks.first(1000)
    attempt_times = TaskAttempt.where(task: tasks).group(:task_id).maximum(:started_at)
    manual_ids = manual_attempts(TaskAttempt.where(task: tasks)).distinct.pluck(:task_id).to_set
    { development_mode: project.development_mode, publication: Effects::PublicationPolicy.effective(project),
      repository: project.repository_binding.normalized_full_name, default_branch: project.repository_binding.default_branch,
      events: project.resource_monitors.where("event_cursor > consumed_event_cursor").order(:event_cursor).limit(1000).map { |row| { resource_kind: row.resource_kind, number: row.resource_number, cursor: row.event_cursor }.compact },
      dependencies: project.dependency_links, care_policy: care_policy(project), tasks: tasks.map { |task| serialize(task, manual: task.request_id.present? || manual_ids.include?(task.id), last_attempt_at: attempt_times[task.id]) },
      next_after: more ? tasks.last.id : nil }.compact
  end

  def self.consume_events(session:, events:)
    session.project.with_lock do
      session.require_current_execution!
      events.each do |hint|
        row = session.project.resource_monitors.find_by!(resource_kind: hint.fetch("resource_kind"), resource_number: hint["number"])
        cursor = hint.fetch("cursor")
        raise Conflict, "Event cursor is newer than recorded delivery" if cursor > row.event_cursor
        row.update!(consumed_event_cursor: [ row.consumed_event_cursor, cursor ].max)
      end
    end
  end

  def self.care_policy(project)
    policy = project.effect_policy
    project.selection_policy.merge(
      allowed_kinds: Project::ALLOWED_EFFECT_KINDS.select { |kind| project.effect_allowed?(kind) },
      pull_requests: policy.fetch("pull_requests", []), authors: policy.fetch("maintenance_authors", []),
      labels: policy.fetch("maintenance_labels", []), branches: policy.fetch("maintenance_branches", []),
      bot_logins: policy.fetch("bot_logins", []), shadow_evidence_sha256: policy.fetch("shadow_evidence_sha256", ""),
      branch_update: Effects::BranchUpdatePolicy.effective(project))
  end

  # A request authorises only the attempt that consumes it; once that attempt
  # reports a terminal status, later attempts are selected by labels again.
  def self.manual_attempts(scope)
    scope.where(status: "running").where.not(request_id: nil)
  end

  def self.serialize(task, manual: nil, last_attempt_at: task.task_attempts.maximum(:started_at))
    publication = task.publication
    { selected: task.resource_monitor.selected?, last_attempt_at: last_attempt_at&.iso8601(6), resource_kind: task.resource_monitor.resource_kind, observed_head: task.observed_head, actions: task.actions, care_budgets: task.care_budgets, outcome: task.outcome.presence, task_id: task.public_id, manual: manual.nil? ? task.request_id.present? || manual_attempts(task.task_attempts).exists? : manual, number: task.resource_monitor.resource_number, status: task.status,
      retry_count: task.retry_count, retry_limit: task.retry_limit, next_check_at: task.next_check_at&.iso8601(6),
      summary: task.summary, failure_code: task.failure_code, request_id: task.request_id,
      publication: publication && { id: publication.public_id, marker: publication.marker,
        branch: publication.branch, base_ref: publication.base_ref, head_sha: publication.head_sha,
        expected_head: publication.expected_head, state: publication.state, pull_request_number: publication.pull_request_number,
        issue_completion_state: publication.issue_completion_state, issue_completion_reason: publication.issue_completion_reason }.compact }.compact
  end

  def self.report(session:, report:)
    WorkerContract::StructuredContent.validate!(report)
    project = session.project
    limited = false
    accepted = project.with_lock do
      session.require_current_execution!
      digest = Digest::SHA256.hexdigest(report.to_json)
      attempt = TaskAttempt.find_by(public_id: report.fetch("attempt_id"))
      if attempt
        raise Conflict, "Attempt belongs to another run or issue" unless attempt.run_id == session.run_id && attempt.task.project_id == project.id && attempt.task.repository_binding_id == project.repository_binding.id && attempt.task.resource_monitor.resource_kind == report.fetch("resource_kind") && attempt.task.resource_monitor.resource_number == report.fetch("number")
        if attempt.report_sequence >= report.fetch("sequence")
          raise Conflict, "Report sequence conflicts with stored report" unless attempt.report_sequence == report.fetch("sequence") && attempt.report_digest == digest
          return attempt.report_result
        end
        raise Conflict, "Attempt already finished" unless attempt.status == "running"
        raise Conflict, "Report sequence must advance once" unless report.fetch("sequence") == attempt.report_sequence + 1
        task = attempt.task
      else
        raise Conflict, "Attempt must begin with its first running report" unless report.fetch("sequence") == 1 && report.fetch("status") == "running"
        settle_running!(session)
        binding = project.repository_binding
        monitor = project.resource_monitors.find_or_create_by!(resource_kind: report.fetch("resource_kind"), resource_number: report.fetch("number")) do |row|
          row.organization = project.organization
          row.repository_binding = binding
          row.selected = true
        end
        raise Conflict, "Event cursor is newer than recorded delivery" if report.fetch("event_cursor", 0) > monitor.event_cursor
        task = monitor.task || project.tasks.create!(repository_binding: binding, resource_monitor: monitor, public_id: SecureRandom.uuid)
        if attempt_limit_reached?(task, report["request_id"])
          # Keep the visible bound; the refusal is raised after this lock so callers
          # that rescue it inside their own transaction do not roll it back.
          task.update!(status: "blocked", failure_code: "attempt_limit", summary: ATTEMPT_LIMIT_SUMMARY, next_check_at: nil)
          limited = true
          next
        end
        wait = recheck_wait(task) unless report["request_id"].present?
        task.update!(attempt_count: task.attempt_count + 1, request_id: task.request_id == report["request_id"] ? nil : task.request_id)
        attempt = task.task_attempts.create!(public_id: report.fetch("attempt_id"), run_id: session.run_id, recheck_wait: wait,
          number: task.attempt_count, event_cursor: report.fetch("event_cursor", 0), request_id: report["request_id"], started_at: Time.current)
      end
      raise Conflict, "Attempt event cursor cannot change" unless attempt.event_cursor == report.fetch("event_cursor", 0)
      if report.fetch("status").in?(%w[completed deferred blocked]) && attempt.event_cursor.positive?
        consume_events(session: session, events: [ { "resource_kind" => report.fetch("resource_kind"), "number" => report.fetch("number"), "cursor" => attempt.event_cursor } ])
      end
      raise Conflict, "Retry budget cannot decrease" if report.fetch("retry_count") < task.retry_count
      raise Conflict, "Retry limit cannot change" unless report.fetch("retry_limit") == task.retry_limit
      task.update!(status: report.fetch("status"), retry_count: report.fetch("retry_count"), retry_limit: report.fetch("retry_limit"),
        next_check_at: report["next_check_at"], summary: report["summary"], failure_code: report["failure_code"])
      task.resource_monitor.update!(selected: report.fetch("selected", true))
      task.update!(observed_head: report["observed_head"], actions: report.fetch("actions", []), care_budgets: report.fetch("care_budgets", []), outcome: report.fetch("outcome", {}))
      if (identity = report["publication"])
        raise Conflict, "Only issue tasks publish an issue PR" unless report.fetch("resource_kind") == "issue"
        publication = task.publication
        if publication && publication.state != "not_published" && publication.public_id != identity.fetch("id")
          raise Conflict, "Publication identity cannot be replaced before observing absence"
        end
        # The worker retires a published identity after observing its PR closed
        # and its branch gone, so a requested attempt can publish again.
        retired = publication&.state == "published" && identity.fetch("state") == "not_published"
        if publication && publication.state != "not_published" && (publication.marker != identity.fetch("marker") || publication.branch != identity.fetch("branch") || publication.head_sha != identity.fetch("head_sha") || publication.base_ref != identity.fetch("base_ref") || publication.expected_head != identity.fetch("expected_head") || publication.pull_request_number && publication.pull_request_number != identity["pull_request_number"] && !retired)
          raise Conflict, "Recorded publication identity cannot change"
        end
        raise Conflict, "Published output requires its PR identity" if identity.fetch("state") == "published" && identity["pull_request_number"].nil?
        raise Conflict, "Unpublished output cannot have a PR identity" if identity.fetch("state") != "published" && identity["pull_request_number"].present?
        raise Conflict, "Publication must use the issue managed branch" unless identity.fetch("branch") == "dirigent/issue-#{report.fetch('number')}"
        publication ||= task.build_publication(project: project, repository_binding: task.repository_binding,
          resource_monitor: task.resource_monitor, issue_number: report.fetch("number"))
        publication.assign_attributes(identity.slice("marker", "branch", "base_ref", "head_sha", "expected_head", "state", "issue_completion_state", "issue_completion_reason"))
        publication.pull_request_number = identity["pull_request_number"]
        publication.assign_attributes(public_id: identity.fetch("id"), attempt_id: attempt.public_id)
        publication.save!
      end
      Notifications::RecordTaskOutcome.call(task: task)
      attempt_status = task.status
      # A re-observation counts as work unless it ends on the wait it started from.
      attempt.recheck_wait = nil if attempt_status != "running" && attempt.recheck_wait != recheck_wait(task)
      if attempt_status != "running" && task.request_id.present?
        task.update!(status: "deferred", retry_count: 0, next_check_at: nil, summary: "Explicit task execution requested")
      end
      result = serialize(task, manual: task.request_id.present? || attempt.request_id.present? && attempt_status == "running")
      attempt.update!(status: attempt_status, summary: report["summary"], failure_code: report["failure_code"],
        report_sequence: report.fetch("sequence"), report_digest: digest, report_result: result,
        finished_at: attempt_status == "running" ? nil : Time.current)
      result
    end
    raise AttemptLimitReached, ATTEMPT_LIMIT_SUMMARY if limited
    accepted
  end

  # One project has at most one active task. A new attempt is refused while the
  # run's latest heartbeat reports another attempt executing. Any other running
  # task has nothing behind it: its run ended, or this run lost track of it
  # before a final report. The worker selects only while it executes nothing,
  # so those attempts are interrupted instead of blocking the project forever.
  def self.settle_running!(session)
    project = session.project
    running = project.tasks.where(status: "running")
    return unless running.exists?
    executing = session.lifecycle_tasks.map { |task| task["attempt_id"] }
    if TaskAttempt.where(task: running, run_id: session.run_id, status: "running", public_id: executing).exists?
      raise Conflict, "Another task is executing"
    end
    Tasks.interrupt_abandoned!(project: project)
  end
  private_class_method :settle_running!

  # Explicit requests reset the bound; only attempts since the latest one count.
  # Attempts that only re-observed a wait the worker cannot end itself did no
  # work and are free, so a PR left unmerged overnight or an issue whose
  # prerequisite takes hours is not blocked while real failures still are.
  def self.attempt_limit_reached?(task, request_id)
    return false if request_id.present? && request_id == task.request_id
    requested = task.task_attempts.where.not(request_id: nil).maximum(:number) || 0
    task.task_attempts.where("number > ?", requested).where(recheck_wait: nil).count >= AUTOMATIC_ATTEMPT_LIMIT
  end
  private_class_method :attempt_limit_reached?

  # The worker's report for an issue held back by an open prerequisite issue.
  PREREQUISITE_WAIT_PREFIX = "Waiting for GitHub prerequisite issues ".freeze

  # Identifies the wait a task is parked on, or nil when it is not parked: an
  # issue whose published PR awaits its merge, an issue waiting for the same
  # prerequisite issues, a PR task merge-ready at an observed head, or a PR task
  # parked on a human after a care pass ended without a repair on the same head,
  # checks, feedback and guidance requests. An attempt that ends on the same
  # wait it started from only re-observed it.
  def self.recheck_wait(task)
    if task.resource_monitor.resource_kind == "issue"
      if task.status == "deferred" && task.summary.to_s.start_with?(PREREQUISITE_WAIT_PREFIX)
        return "prerequisite:#{Digest::SHA256.hexdigest(task.summary)}"
      end
      publication = task.publication
      return unless task.status == "completed" && publication&.state == "published"
      "issue:#{publication.public_id}:#{publication.pull_request_number}"
    else
      if task.status == "blocked" && task.failure_code.nil? && (facts = care_wait_facts(task))
        return "pull_request_wait:#{Digest::SHA256.hexdigest(facts)}"
      end
      readiness = task.outcome.is_a?(Hash) ? task.outcome["merge_readiness"] : nil
      return unless task.status.in?(%w[completed deferred]) && readiness.is_a?(Hash) && readiness["decision"] == "ready"
      "pull_request:#{readiness["head_sha"]}"
    end
  end
  private_class_method :recheck_wait

  # The worker's outcome evidence naming the facts a parked care pass ended on.
  CARE_WAIT_FACTS_PREFIX = "care-wait-facts:".freeze

  def self.care_wait_facts(task)
    evidence = task.outcome.is_a?(Hash) ? task.outcome["evidence"] : nil
    return unless evidence.is_a?(Array)
    evidence.filter_map { |item| item["reference"] if item.is_a?(Hash) && item["reference"].to_s.start_with?(CARE_WAIT_FACTS_PREFIX) }.first
  end
  private_class_method :care_wait_facts
end
