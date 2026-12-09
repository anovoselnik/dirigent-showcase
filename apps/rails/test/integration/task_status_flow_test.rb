require "test_helper"

# The browser projects durable task reports with the same stage vocabulary as
# the command center; it never exposes generations or effect intents.
class TaskStatusFlowTest < ActionDispatch::IntegrationTest
  setup do
    Rails.cache.clear
    @organization, @admin, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @admin, name: "Status", development_mode: "automatic")
    @binding = @project.create_repository_binding!(organization: @organization, provider_repository_id: "6262", owner: "Acme", name: "Status",
      full_name: "Acme/Status", normalized_full_name: "acme/status", default_branch: "main", private: true, html_url: "https://github.com/Acme/Status")
    credential = issue_machine_login(@admin).login
    @worker = create_execution_session!(organization: @organization, project: @project, machine_login: credential, public_id: SecureRandom.uuid,
      protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "status-engine", client_version: "test",
      development_mode: "automatic", development_policy_version: @project.development_policy_version, last_seen_at: Time.current)
    post session_path, params: { email_address: @admin.email_address, password: "correct horse battery staple", organization_slug: @organization.slug }
  end

  teardown { Rails.cache.clear }

  test "overview shows stage readiness waiting reason last error and next retry" do
    retry_at = Time.utc(2026, 9, 23, 12)
    waiting = task(61, status: "deferred", summary: "Waiting for current-head CI checks", next_check_at: retry_at,
      outcome: { "pull_request_observation" => { "checks" => { "pending" => 2 } } })
    retrying = task(62, kind: "issue", status: "deferred", summary: "GitHub rate limit", failure_code: "rate_limited", retry_count: 1, next_check_at: retry_at)
    blocked = task(63, status: "blocked", summary: "PR care needs human attention", outcome: { "handoff" => { "summary" => "Decide", "unresolved_action" => "Choose the intended API" } })
    failed = task(64, kind: "issue", status: "blocked", summary: "Configured verification failed", failure_code: "verification_failed", retry_count: 3)
    ready = task(65, status: "deferred", summary: "Merge-ready for a human decision", observed_head: "a" * 40, outcome: { "merge_readiness" => { "decision" => "ready", "head_sha" => "a" * 40 } })
    stale = task(66, status: "deferred", summary: "Merge-ready for a human decision", observed_head: "b" * 40, outcome: { "merge_readiness" => { "decision" => "ready", "head_sha" => "b" * 40 } })
    stale.resource_monitor.update!(event_cursor: 9, consumed_event_cursor: 8)
    running = task(67, status: "running", summary: "pull_request #67: reviewing")
    attempt = running.task_attempts.create!(public_id: SecureRandom.uuid, run_id: @worker.run_id, number: 1, status: "running", started_at: Time.current)
    @worker.update!(lifecycle_tasks: [ { "attempt_id" => attempt.public_id, "stage" => "fixing_ci" } ])

    get project_path(@project)

    assert_response :success
    assert_select "[data-testid='task-count-active'] strong", text: "1"
    assert_select "[data-testid='task-count-waiting'] strong", text: "3"
    assert_select "[data-testid='task-count-attention'] strong", text: "2"
    assert_select "[data-testid='task-count-ready'] strong", text: "1"
    assert_task waiting, stage: "waiting_for_ci", readiness: "waiting", text: /Waiting for CI.*Waiting: Waiting for current-head CI checks.*Next check/m
    assert_select "#task-#{waiting.public_id} time[datetime='2026-09-23T12:00:00Z']"
    assert_task retrying, stage: "waiting", text: /Last error: Rate limited: GitHub rate limit.*Next retry/m
    assert_task blocked, stage: "needs_input", readiness: "blocked", text: /Needs your input.*Needs input: Choose the intended API/m
    assert_task failed, stage: "verification_failed", text: /Verification failed.*Last error: Verification failed: Configured verification failed/m
    assert_task ready, stage: "ready_for_merge", readiness: "ready", text: /Ready for human merge.*final merge remains yours/m
    assert_task stale, stage: "waiting", readiness: "waiting", text: /New activity arrived after readiness/
    assert_task running, stage: "fixing_ci", text: /Fixing CI/
    assert_no_match(/Generation|Effect intent/i, response.body)

    get dashboard_path
    assert_select "#needs-attention [data-testid='attention-#{blocked.public_id}']", text: /Needs your input.*Choose the intended API/m
    assert_select "#needs-attention [data-testid='attention-#{failed.public_id}']", text: /Verification failed/
    assert_select "[data-testid='ready-for-merge'] strong", text: "1"
    get activity_path(state: "attention")
    assert_select "tbody tr", count: 2
    get project_worker_path(@project, @worker)
    assert_select "section", text: /PR #67 — Fixing CI · attempt 1/
  end

  test "a review pass and a repair pass show distinct stages" do
    reviewing = task(68, status: "running", summary: "pull_request #68: reviewing")
    review_attempt = reviewing.task_attempts.create!(public_id: SecureRandom.uuid, run_id: @worker.run_id, number: 1, status: "running", started_at: Time.current)
    @worker.update!(lifecycle_tasks: [ { "attempt_id" => review_attempt.public_id, "stage" => "reviewing" } ])
    get project_path(@project)
    assert_task reviewing, stage: "reviewing", text: /Reviewing/

    repairing = task(69, status: "running", summary: "pull_request #69: repairing")
    repair_attempt = repairing.task_attempts.create!(public_id: SecureRandom.uuid, run_id: @worker.run_id, number: 1, status: "running", started_at: Time.current)
    @worker.update!(lifecycle_tasks: [ { "attempt_id" => repair_attempt.public_id, "stage" => "repairing" } ])
    get project_path(@project)
    assert_task repairing, stage: "repairing", text: /Repairing/
  end

  test "a disconnected owner makes running work visibly unconfirmed" do
    running = task(70, status: "running", summary: "pull_request #70: reviewing")
    @worker.update!(last_seen_at: 10.minutes.ago)
    get project_path(@project)
    assert_task running, stage: "recovering", text: /Recovering; status unconfirmed/
  end

  private

  def task(number, kind: "pull_request", **attributes)
    monitor = @project.resource_monitors.create!(organization: @organization, repository_binding: @binding, resource_kind: kind, resource_number: number)
    monitor.create_task!(project: @project, repository_binding: @binding, public_id: SecureRandom.uuid, **attributes)
  end

  def assert_task(task, stage:, text:, readiness: nil)
    selector = "article[data-task-id='#{task.public_id}'][data-stage='#{stage}']"
    selector += "[data-readiness='#{readiness}']" if readiness
    assert_select selector, text: text
  end
end
