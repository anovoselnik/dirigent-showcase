require "test_helper"

class WorkerTaskFlowTest < ActionDispatch::IntegrationTest
  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Issue worker", development_mode: "automatic")
    @binding = @project.create_repository_binding!(organization: @organization, provider_repository_id: "187", provider_installation_id: "9001",
      owner: "Acme", name: "issues", full_name: "Acme/issues", normalized_full_name: "acme/issues", default_branch: "main", private: true, html_url: "https://github.com/Acme/issues")
    issued = issue_machine_login(@user)
    @headers = { "Authorization" => "Bearer #{issued.plaintext}", "Content-Type" => "application/json" }
    @worker = create_execution_session!(organization: @organization, project: @project, machine_login: issued.login,
      public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "test", client_version: "test",
      development_mode: "automatic", development_policy_version: @project.development_policy_version, last_seen_at: Time.current)
    @path = "/worker/v1/sessions/#{@worker.public_id}"
    @report = { resource_kind: "issue", attempt_id: SecureRandom.uuid, sequence: 1, number: 187, status: "running", retry_count: 0, retry_limit: 3, summary: "Implementing current issue" }
  end

  test "finishing an attempt consumes only its captured hint and replay cannot consume later events" do
    hint = -> {
      RepositoryEvents::Record.call(repository_binding: @binding, source: "manual", event_type: "issues", action: "edited", resource_kind: "issue", resource_number: 187, head_sha: nil, metadata: {}).repository_event.id
    }
    first = hint.call
    get "#{@path}/tasks", headers: @headers
    assert_equal [ { "resource_kind" => "issue", "number" => 187, "cursor" => first } ], response.parsed_body.fetch("events")
    initial = @report.merge(event_cursor: first)
    report(initial)
    assert_response :ok
    newer = hint.call
    final = initial.merge(sequence: 2, status: "completed")
    2.times { report(final); assert_response :ok }
    get "#{@path}/tasks", headers: @headers
    assert_equal newer, response.parsed_body.fetch("events").sole.fetch("cursor")
    assert_equal first, @project.resource_monitors.sole.consumed_event_cursor
    post "#{@path}/events", params: { events: [ { resource_kind: "issue", number: 187, cursor: newer + 1 } ] }.to_json, headers: @headers
    assert_response :conflict
    post "#{@path}/events", params: { events: [ { resource_kind: "issue", number: 187, cursor: newer } ] }.to_json, headers: @headers
    assert_response :no_content
    get "#{@path}/tasks", headers: @headers
    assert_empty response.parsed_body.fetch("events")
    assert_equal 1, @project.tasks.sole.attempt_count
  end

  test "worker chooses an issue and reports idempotent attempts without a claim or effect" do
    2.times { report(@report); assert_response :ok }
    assert_equal 1, @project.tasks.count
    assert_equal 1, @project.tasks.first.task_attempts.count
    publication = { id: SecureRandom.uuid, marker: "<!-- dirigent-publication:fixture -->", branch: "dirigent/issue-187", base_ref: "main", head_sha: "a" * 40,
      expected_head: "", state: "pending", issue_completion_state: "awaiting_merge" }
    report(@report.merge(sequence: 2, publication: publication))
    assert_response :ok
    final = @report.merge(sequence: 3, status: "completed", publication: publication.merge(state: "published", pull_request_number: 200))
    2.times { report(final); assert_response :ok }
    assert_equal 200, @project.publications.sole.pull_request_number
    assert_equal "completed", @project.tasks.sole.status
    get "#{@path}/tasks", headers: @headers
    assert_response :ok
    assert_equal "automatic", response.parsed_body.fetch("development_mode")
    assert_equal 200, response.parsed_body.fetch("tasks").sole.dig("publication", "pull_request_number")
    report(final.merge(summary: "Changed duplicate"))
    assert_response :conflict
  end

  test "retry budgets and pending publication survive stopped runs and reject stale reports" do
    report(@report)
    assert_response :ok
    report(@report.merge(sequence: 2, status: "deferred", retry_count: 1, next_check_at: 1.minute.from_now.iso8601, summary: "Execution failed; retry scheduled"))
    assert_response :ok
    @worker.update!(released_at: Time.current)
    report(@report.merge(sequence: 3, status: "completed"))
    assert_response :forbidden
    assert_equal 1, @project.tasks.sole.retry_count
  end

  test "issue history is paginated without dropping older or interrupted tasks" do
    ids = ResourceMonitor.insert_all!((1..1001).map { |number| { organization_id: @organization.id, project_id: @project.id,
      repository_binding_id: @binding.id, resource_kind: "issue", resource_number: number } }, returning: %w[id]).rows.flatten
    Task.insert_all!(ids.map { |id| { project_id: @project.id, repository_binding_id: @binding.id,
      resource_monitor_id: id, public_id: SecureRandom.uuid, status: "completed" } })
    tail = @project.tasks.order(:id).last
    tail.update!(status: "interrupted", request_id: SecureRandom.uuid)
    get "#{@path}/tasks", headers: @headers
    assert_response :ok
    page = response.parsed_body
    assert_equal 1000, page.fetch("tasks").length
    assert_equal 1, page.fetch("tasks").first.fetch("number")
    get "#{@path}/tasks", params: { after: page.fetch("next_after") }, headers: @headers
    assert_response :ok
    assert_equal 1001, response.parsed_body.fetch("tasks").sole.fetch("number")
    assert_equal "interrupted", response.parsed_body.fetch("tasks").sole.fetch("status")
    assert response.parsed_body.fetch("tasks").sole.fetch("manual")
    assert_nil response.parsed_body["next_after"]
  end

  test "a manual request authorises only the attempt that consumes it" do
    manual = -> {
      get "#{@path}/tasks", headers: @headers
      response.parsed_body.fetch("tasks").sole.fetch("manual")
    }
    request_id = SecureRandom.uuid
    post "#{@path}/task-requests", params: { resource_kind: "issue", number: 187, request_id: request_id }.to_json, headers: @headers
    assert_response :ok
    assert manual.call
    requested = @report.merge(request_id: request_id)
    report(requested)
    assert_response :ok
    assert response.parsed_body.fetch("manual")
    assert_nil @project.tasks.sole.request_id
    assert manual.call
    report(requested.merge(sequence: 2, status: "completed"))
    assert_response :ok
    assert_not response.parsed_body.fetch("manual")
    assert_not manual.call
    report(@report.merge(attempt_id: SecureRandom.uuid))
    assert_response :ok
    assert_not response.parsed_body.fetch("manual")
    assert_not manual.call
  end

  test "issue request contract requires the original attempt for abandonment" do
    post "#{@path}/task-requests", params: { resource_kind: "issue", number: 187, request_id: SecureRandom.uuid }.to_json, headers: @headers
    assert_response :ok
    post "#{@path}/task-requests", params: { resource_kind: "issue", number: 187, request_id: SecureRandom.uuid, action: "abandon" }.to_json, headers: @headers
    assert_response :bad_request
    assert_equal "invalid_request", response.parsed_body.dig("error", "code")
    assert_equal "deferred", @project.tasks.sole.status
  end

  test "another same-run attempt cannot interrupt the active issue" do
    report(@report)
    assert_response :ok
    executing(@report)
    report(@report.merge(attempt_id: SecureRandom.uuid))
    assert_response :conflict
    assert_equal "Another task is executing", response.parsed_body.dig("error", "message")
    report(@report.merge(number: 188, attempt_id: SecureRandom.uuid))
    assert_response :conflict
    assert_equal 1, @project.tasks.sole.task_attempts.count
    assert_equal "running", @project.tasks.sole.status
  end

  test "a running attempt its run no longer executes is interrupted instead of blocking the project" do
    stuck = @report.merge(number: 400, summary: "Observing current task and prerequisites")
    report(stuck)
    assert_response :ok
    executing
    # The run lost this attempt before any final report: it lists nothing as
    # executing, yet the task still occupies the project's only slot.
    report(@report.merge(resource_kind: "pull_request", number: 428, observed_head: "a" * 40, attempt_id: SecureRandom.uuid))
    assert_response :ok
    assert_equal %w[interrupted running], @project.tasks.order(:id).pluck(:status)
    abandoned = @project.tasks.order(:id).first
    assert_equal [ "interrupted" ], abandoned.task_attempts.pluck(:status)
    assert_equal Tasks::ABANDONED_SUMMARY, abandoned.summary
    assert_not_nil abandoned.task_attempts.sole.finished_at
    assert_equal 1, @project.tasks.where(status: "running").count
    report(stuck.merge(sequence: 2, status: "deferred", next_check_at: 1.minute.from_now.iso8601))
    assert_response :conflict
    assert_equal "Attempt already finished", response.parsed_body.dig("error", "message")
  end

  test "an attempt left running by an earlier run does not block the current owner or its own retry" do
    report(@report)
    assert_response :ok
    @project.tasks.sole.task_attempts.sole.update_columns(run_id: SecureRandom.uuid)
    report(@report.merge(attempt_id: SecureRandom.uuid))
    assert_response :ok
    task = @project.tasks.sole
    assert_equal "running", task.status
    assert_equal %w[interrupted running], task.task_attempts.order(:number).pluck(:status)
    assert_equal 2, task.attempt_count
  end

  test "publication reports require stable issue identity and a published PR number" do
    report(@report)
    identity = { id: SecureRandom.uuid, marker: "fixture", branch: "dirigent/issue-187", base_ref: "main", head_sha: "a" * 40, expected_head: "", state: "published", issue_completion_state: "awaiting_merge" }
    report(@report.merge(sequence: 2, publication: identity))
    assert_response :conflict
    assert_empty @project.publications
    report(@report.merge(sequence: 2, publication: identity.merge(pull_request_number: 201)))
    assert_response :ok
    report(@report.merge(sequence: 3, publication: identity.merge(pull_request_number: 202)))
    assert_response :conflict
    report(@report.merge(sequence: 3, publication: identity.merge(state: "pending", pull_request_number: 201)))
    assert_response :conflict
    assert_equal 201, @project.publications.sole.pull_request_number
  end

  test "a published identity is retired before a requested attempt publishes again" do
    report(@report)
    identity = { id: SecureRandom.uuid, marker: "fixture", branch: "dirigent/issue-187", base_ref: "main", head_sha: "a" * 40, expected_head: "", state: "published", pull_request_number: 201, issue_completion_state: "closed_unmerged" }
    report(@report.merge(sequence: 2, status: "completed", publication: identity))
    assert_response :ok
    again = @report.merge(attempt_id: SecureRandom.uuid)
    report(again.merge(publication: identity))
    assert_response :ok
    report(again.merge(sequence: 2, publication: identity.merge(state: "pending", pull_request_number: nil).compact))
    assert_response :conflict
    report(again.merge(sequence: 2, publication: identity.merge(state: "not_published", head_sha: "b" * 40).except(:pull_request_number)))
    assert_response :conflict
    report(again.merge(sequence: 2, publication: identity.merge(state: "not_published").except(:pull_request_number)))
    assert_response :ok
    assert_equal "not_published", @project.publications.sole.state
    assert_nil @project.publications.sole.pull_request_number
    fresh = { id: SecureRandom.uuid, marker: "fresh", branch: "dirigent/issue-187", base_ref: "main", head_sha: "b" * 40, expected_head: "", state: "pending", issue_completion_state: "awaiting_merge" }
    report(again.merge(sequence: 3, publication: fresh))
    assert_response :ok
    report(again.merge(sequence: 4, status: "completed", publication: fresh.merge(state: "published", pull_request_number: 202)))
    assert_response :ok
    assert_equal [ 202, "fresh" ], @project.publications.sole.slice(:pull_request_number, :marker).values
  end

  test "late reports preserve a newer explicit target request" do
    report(@report)
    request_id = SecureRandom.uuid
    WorkerTasks.request(session: @worker, number: 187, request_id: request_id)
    report(@report.merge(sequence: 2, summary: "Progress"))
    assert_response :ok
    assert_equal request_id, @project.tasks.sole.request_id
    report(@report.merge(sequence: 3, status: "completed"))
    assert_response :ok
    assert_equal "deferred", @project.tasks.sole.status
    assert_equal "completed", @project.tasks.sole.task_attempts.sole.status
  end

  test "manual requests are consumed once without losing a later request" do
    request_id = SecureRandom.uuid
    WorkerTasks.request(session: @worker, number: 187, request_id: request_id)
    report(@report.merge(request_id: request_id))
    assert_response :ok
    assert_nil @project.tasks.sole.request_id
    assert WorkerTasks.serialize(@project.tasks.sole).fetch(:manual)
    report(@report.merge(sequence: 2, status: "completed", request_id: request_id))
    assert_response :ok
    WorkerTasks.request(session: @worker, number: 187, request_id: request_id)
    assert_nil @project.tasks.sole.request_id
    assert_equal "completed", @project.tasks.sole.status
  end

  test "automatic attempts stop at the bound until an explicit request" do
    report(@report)
    report(@report.merge(sequence: 2, status: "deferred", retry_count: 1, next_check_at: 1.minute.from_now.iso8601, summary: "Retry scheduled"))
    task = @project.tasks.sole
    record_finished_attempts(task, WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT - 1)

    report(@report.merge(attempt_id: SecureRandom.uuid, retry_count: 1))
    assert_response :conflict
    assert_equal WorkerTasks::ATTEMPT_LIMIT_SUMMARY, response.parsed_body.dig("error", "message")
    task.reload
    assert_equal [ "blocked", "attempt_limit", WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT, WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT ], [ task.status, task.failure_code, task.attempt_count, task.task_attempts.count ]
    assert_includes WorkerTasks.serialize(task).fetch(:summary), "after #{WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT} attempts"
    get "#{@path}/tasks", headers: @headers
    assert_equal "attempt_limit", response.parsed_body.fetch("tasks").sole.fetch("failure_code")

    request_id = SecureRandom.uuid
    WorkerTasks.request(session: @worker, number: 187, request_id: request_id)
    requested = @report.merge(attempt_id: SecureRandom.uuid, request_id: request_id, retry_count: 0)
    report(requested)
    assert_response :ok
    report(requested.merge(sequence: 2, status: "deferred", retry_count: 1, next_check_at: 1.minute.from_now.iso8601, summary: "Retry scheduled"))
    assert_response :ok
    report(@report.merge(attempt_id: SecureRandom.uuid, retry_count: 1))
    assert_response :ok
    assert_equal WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT + 2, task.reload.attempt_count
  end

  test "rechecking an issue whose PR waits for a human merge does not spend the attempt bound" do
    identity = { id: SecureRandom.uuid, marker: "m", branch: "dirigent/issue-187", base_ref: "main", head_sha: "a" * 40, expected_head: "", state: "pending", issue_completion_state: "awaiting_merge" }
    report(@report.merge(publication: identity))
    published = identity.merge(state: "published", pull_request_number: 201)
    report(@report.merge(sequence: 2, status: "completed", publication: published))
    assert_response :ok
    task = @project.tasks.sole
    record_finished_attempts(task, WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT - 1, recheck_wait: "issue:#{identity[:id]}:201")

    3.times do
      recheck = @report.merge(attempt_id: SecureRandom.uuid, summary: "Observing current task and prerequisites", publication: published)
      report(recheck)
      assert_response :ok
      report(recheck.merge(sequence: 2, status: "completed", next_check_at: 1.hour.from_now.iso8601, summary: "Waiting for human merge",
        publication: published.merge(issue_completion_reason: "Waiting for human merge")))
      assert_response :ok
    end
    task.reload
    assert_equal [ "completed", nil ], [ task.status, task.failure_code ]
    assert_equal [ "issue:#{identity[:id]}:201" ] * 3, task.task_attempts.order(:number).last(3).map(&:recheck_wait)
    assert_equal 1, task.task_attempts.where(recheck_wait: nil).count
  end

  # On 2026-11-25 issues waiting for an open prerequisite issue were rechecked
  # every minute until each reached the automatic attempt bound, so closing the
  # prerequisite the next morning started nothing until an explicit request.
  test "rechecking an issue that still waits for a prerequisite issue does not spend the attempt bound" do
    waiting = "Waiting for GitHub prerequisite issues #186"
    report(@report)
    report(@report.merge(sequence: 2, status: "deferred", next_check_at: 1.minute.from_now.iso8601, summary: waiting))
    assert_response :ok
    task = @project.tasks.sole
    wait = "prerequisite:#{Digest::SHA256.hexdigest(waiting)}"
    record_finished_attempts(task, WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT, recheck_wait: wait)

    3.times do
      recheck = @report.merge(attempt_id: SecureRandom.uuid)
      report(recheck)
      assert_response :ok
      report(recheck.merge(sequence: 2, status: "deferred", next_check_at: 1.minute.from_now.iso8601, summary: waiting))
      assert_response :ok
    end
    assert_equal [ wait ] * 3, task.task_attempts.order(:number).last(3).map(&:recheck_wait)

    # The prerequisite closed: the attempt that starts the implementation is
    # accepted and, having done work, counts.
    implementation = @report.merge(attempt_id: SecureRandom.uuid)
    report(implementation)
    assert_response :ok
    report(implementation.merge(sequence: 2, status: "completed", summary: "Published"))
    assert_response :ok
    task.reload
    assert_equal [ "completed", nil ], [ task.status, task.failure_code ]
    assert_nil task.task_attempts.order(:number).last.recheck_wait
    assert_equal 2, task.task_attempts.where(recheck_wait: nil).count
  end

  test "a prerequisite recheck counts when it ends on a different wait" do
    report(@report)
    report(@report.merge(sequence: 2, status: "deferred", next_check_at: 1.minute.from_now.iso8601, summary: "Waiting for GitHub prerequisite issues #186"))
    recheck = @report.merge(attempt_id: SecureRandom.uuid)
    report(recheck)
    report(recheck.merge(sequence: 2, status: "deferred", next_check_at: 1.minute.from_now.iso8601, summary: "Waiting for GitHub prerequisite issues #185"))
    assert_response :ok
    assert_nil TaskAttempt.find_by!(public_id: recheck.fetch(:attempt_id)).recheck_wait
  end

  test "a PR recheck counts unless it ends merge-ready at the head it started from" do
    head = "a" * 40
    readiness = { decision: "ready", head_sha: head, workflow_fingerprint: "workflow-v1", evidence_version: "evidence-v1",
      pull_request: { number: 67, title: "Ready", url: "https://github.com/acme/issues/pull/67" }, checks_summary: "Current-head checks: 1 successful",
      review_evidence: "Review pass cleared this head.", resolved_spec_evidence: [ "Acceptance verified" ] }
    ready = { schema_version: "v1", status: "succeeded", summary: "Merge-ready", evidence: [], merge_readiness: readiness }
    pass = ->(outcome) {
      body = @report.merge(resource_kind: "pull_request", number: 67, attempt_id: SecureRandom.uuid)
      report(body)
      assert_response :ok
      report(body.merge(sequence: 2, status: "deferred", next_check_at: 15.minutes.from_now.iso8601, summary: "Waiting", observed_head: outcome.dig(:merge_readiness, :head_sha) || head, outcome: outcome))
      assert_response :ok
      TaskAttempt.find_by!(public_id: body.fetch(:attempt_id))
    }
    assert_nil pass.call(ready).recheck_wait
    assert_equal "pull_request:#{head}", pass.call(ready).recheck_wait
    assert_nil pass.call(ready.merge(merge_readiness: readiness.merge(head_sha: "b" * 40))).recheck_wait
    assert_nil pass.call(ready.except(:merge_readiness)).recheck_wait
  end

  test "a merge-ready report carries its risk tier into the task history" do
    head = "c" * 40
    map_commit = "d" * 40
    readiness = { decision: "ready", head_sha: head, workflow_fingerprint: "workflow-v1", evidence_version: "evidence-v1",
      checks_summary: "Current-head checks: 1 successful", review_evidence: "Review pass cleared this head.", resolved_spec_evidence: [ "Acceptance verified" ] }
    ready = ->(number, risk_tier) {
      body = @report.merge(resource_kind: "pull_request", number: number, attempt_id: SecureRandom.uuid, observed_head: head)
      report(body)
      assert_response :ok
      outcome = { schema_version: "v1", status: "succeeded", summary: "Merge-ready", evidence: [],
        merge_readiness: readiness.merge(pull_request: { number: number, title: "Docs", url: "https://github.com/acme/issues/pull/#{number}" }, risk_tier: risk_tier) }
      report(body.merge(sequence: 2, status: "deferred", next_check_at: 15.minutes.from_now.iso8601, summary: "Waiting", outcome: outcome))
      response
    }

    ready.call(71, { tier: "tier-2", changed_lines: 412, max_changed_lines: 400, over_limit: true, changes_policy: false, map_commit: map_commit })
    assert_response :ok
    ready.call(72, { reason: "duplicate_tier_name", detail: "tier name \"docs\" appears more than once", changed_lines: 3, changes_policy: true, map_commit: map_commit })
    assert_response :ok
    # The reasons are a fixed list in the worker contract.
    ready.call(73, { reason: "granted", changed_lines: 3, changes_policy: false, map_commit: map_commit })
    assert_response :bad_request
    assert_equal({ "tier" => "tier-2", "changed_lines" => 412, "max_changed_lines" => 400, "over_limit" => true, "changes_policy" => false, "map_commit" => map_commit },
      @project.tasks.joins(:resource_monitor).find_by!(resource_monitors: { resource_number: 71 }).outcome.dig("merge_readiness", "risk_tier"))

    post session_path, params: { email_address: @user.email_address, password: "correct horse battery staple", organization_slug: @organization.slug }
    get project_path(@project)
    assert_response :success
    assert_select "[data-testid='risk-tier']", text: "Risk tier tier-2 · 412 changed lines (over the tier's limit of 400) · map at #{map_commit.first(12)}"
    assert_select "[data-testid='risk-tier']",
      text: "No risk tier: the risk tier map names a tier more than once: tier name \"docs\" appears more than once · 3 changed lines · changes Dirigent policy under .dirigent/ · map at #{map_commit.first(12)}"
  end

  # On 2026-12-04 a PR whose failing check waited on an unanswered guidance
  # request was rechecked every two minutes until the attempt bound blocked it.
  test "a PR recheck parked on the same care-wait facts does not spend the attempt bound" do
    head = "a" * 40
    parked = ->(facts) {
      { schema_version: "v1", status: "succeeded", summary: "PR care needs human attention",
        evidence: [ { kind: "observation", result: "informational", summary: "Care pass ended without a repair", reference: "care-wait-facts:#{facts}" } ],
        handoff: { summary: "Waiting for a human answer", unresolved_action: "Waiting for a human answer to https://github.com/acme/issues/pull/67#issuecomment-1" } }
    }
    pass = ->(outcome, status: "blocked") {
      body = @report.merge(resource_kind: "pull_request", number: 67, attempt_id: SecureRandom.uuid)
      report(body)
      assert_response :ok
      report(body.merge(sequence: 2, status: status, next_check_at: 6.hours.from_now.iso8601, summary: "PR care needs human attention", observed_head: head, outcome: outcome))
      assert_response :ok
      TaskAttempt.find_by!(public_id: body.fetch(:attempt_id))
    }
    assert_nil pass.call(parked.call("first")).recheck_wait
    task = @project.tasks.sole
    wait = "pull_request_wait:#{Digest::SHA256.hexdigest("care-wait-facts:first")}"
    # Rechecks of the same parked facts are accepted well past the bound.
    record_finished_attempts(task, WorkerTasks::AUTOMATIC_ATTEMPT_LIMIT, recheck_wait: wait)
    3.times { assert_equal wait, pass.call(parked.call("first")).recheck_wait }
    task.reload
    assert_equal [ "blocked", nil ], [ task.status, task.failure_code ]
    assert_equal 1, task.task_attempts.where(recheck_wait: nil).count

    # A human answer changes the facts: the care turn it starts counts.
    assert_nil pass.call(parked.call("answered")).recheck_wait
    assert_nil pass.call(parked.call("answered"), status: "deferred").recheck_wait
  end

  test "manual supervised targets are policy inputs and observation only cannot request publication" do
    @project.update!(development_mode: "supervised")
    WorkerTasks.request(session: @worker, number: 190, request_id: SecureRandom.uuid)
    get "#{@path}/tasks", headers: @headers
    assert_response :ok
    assert_equal 190, response.parsed_body.fetch("tasks").sole.fetch("number")
    @project.update!(development_mode: "observation_only")
    post "#{@path}/controller-authorization", params: {}.to_json, headers: @headers
    assert_response :forbidden
  end

  test "durable abandonment fences late reports and does not cancel a newer attempt" do
    report(@report)
    assert_response :ok
    command = { resource_kind: "issue", number: 187, request_id: SecureRandom.uuid, action: "abandon", attempt_id: @report.fetch(:attempt_id) }
    2.times do
      post "#{@path}/task-requests", params: command.to_json, headers: @headers
      assert_response :ok
    end
    assert_equal "blocked", @project.tasks.sole.status
    assert_equal "operator_cancelled", @project.tasks.sole.failure_code
    report(@report.merge(sequence: 2, status: "completed"))
    assert_response :conflict
    WorkerTasks.request(session: @worker, number: 187, request_id: SecureRandom.uuid)
    next_report = @report.merge(attempt_id: SecureRandom.uuid)
    report(next_report)
    assert_response :ok
    post "#{@path}/task-requests", params: command.to_json, headers: @headers
    assert_response :ok
    assert_equal "running", @project.tasks.sole.status
  end

  test "configured dependencies project the worker's reported prerequisite waits" do
    report(@report)
    issue = @project.tasks.sole.resource_monitor
    care = @project.resource_monitors.create!(organization: @organization, repository_binding: @binding, resource_kind: "pull_request", resource_number: 210)
    @project.resource_dependencies.create!(prerequisite: issue, dependent: care, policy: "succeeded")
    graph = Dependencies::Graph.new(@project)
    assert_equal [ { "kind" => "issue", "number" => 187, "policy" => "succeeded" } ], graph.context(care)["prerequisites"]
    assert_equal 2, graph.position(care.id)
    assert_empty Dependencies::Graph.status(@project)
    report(@report.merge(sequence: 2, status: "completed"))
    waiting = @report.merge(attempt_id: SecureRandom.uuid, resource_kind: "pull_request", number: 210, observed_head: "b" * 40, summary: "Checking prerequisites")
    report(waiting)
    report(waiting.merge(sequence: 2, status: "deferred", summary: "Waiting for prerequisite issue:187 succeeded", next_check_at: 1.minute.from_now.iso8601))
    assert_response :ok
    assert_equal "pull_request:210 (position 2): Waiting for prerequisite issue:187 succeeded", Dependencies::Graph.status(@project)
    assert_equal 1, RepositoryMonitoring::CurrentWork.new(@binding).counts.fetch(:dependency_blocked_count)
    Tasks.request_fresh!(project: @project, actor: @user)
    assert_empty Dependencies::Graph.status(@project), "an operator request is not a prerequisite wait"
  end

  test "repository revocation fences existing controller credentials through current control" do
    get "#{@path}/tasks", headers: @headers
    assert_response :ok
    @binding.update!(archived: true)
    get "#{@path}/tasks", headers: @headers
    assert_response :forbidden
    post "#{@path}/controller-authorization", params: {}.to_json, headers: @headers
    assert_response :forbidden
  end

  test "PR care uses the same serial slot and a wait lets the next issue advance" do
    care = @report.merge(resource_kind: "pull_request", observed_head: "a" * 40, summary: "Repairing watched PR")
    report(care)
    assert_response :ok
    executing(care)
    report(@report.merge(number: 188, attempt_id: SecureRandom.uuid))
    assert_response :conflict
    action = { id: SecureRandom.uuid, key: "repair-current-head", kind: "repair_pull_request", branch: "feature",
      expected_head: "a" * 40, head_sha: "b" * 40, state: "applied" }
    waiting = care.merge(sequence: 2, status: "deferred", observed_head: "b" * 40, actions: [ action ],
      next_check_at: 1.minute.from_now.iso8601, summary: "Waiting for current-head CI")
    2.times { report(waiting); assert_response :ok }
    report(@report.merge(number: 188, attempt_id: SecureRandom.uuid))
    assert_response :ok
    assert_equal %w[deferred running], @project.tasks.order(:id).pluck(:status)
    assert_equal 0, @project.tasks.first.retry_count
    assert_equal "b" * 40, @project.tasks.first.actions.sole.fetch("head_sha")
  end

  test "every proposed care effect carries an explicit disposition" do
    effect = { kind: "guidance", target: "pr", body: "Which retry limit is intended?" }
    care = { schema_version: 1, head_sha: "a" * 40, base_sha: "b" * 40, outcome: "needs_human", findings: [ "Requirement needs clarification" ],
      evidence: [], proposed_effects: [ effect ], verification: [], next_wake_seconds: 60, handoff: "Answer the guidance request" }
    outcome = { schema_version: "v1", status: "succeeded", summary: "PR care needs human attention", evidence: [], care: care }
    running = @report.merge(resource_kind: "pull_request", observed_head: "a" * 40, summary: "Caring for watched PR")
    report(running)
    assert_response :ok
    waiting = running.merge(sequence: 2, status: "deferred", next_check_at: 1.minute.from_now.iso8601, summary: "Waiting for guidance")
    report(waiting.merge(outcome: outcome))
    assert_response :bad_request, "a provider schema with an optional property is rejected by strict structured output"
    report(waiting.merge(outcome: outcome.deep_merge(care: { proposed_effects: [ effect.merge(disposition: "none") ] })))
    assert_response :ok
    get "#{@path}/tasks", headers: @headers
    assert_response :ok
    assert_equal "none", response.parsed_body.fetch("tasks").sole.dig("outcome", "care", "proposed_effects", 0, "disposition")
  end

  test "stored care effects without a disposition are backfilled for the current contract" do
    require Rails.root.join("db/migrate/20261112090000_require_care_effect_dispositions")
    running = @report.merge(resource_kind: "pull_request", observed_head: "a" * 40, summary: "Caring for watched PR")
    report(running)
    report(running.merge(sequence: 2, status: "deferred", next_check_at: 1.minute.from_now.iso8601, summary: "Waiting for guidance"))
    assert_response :ok
    effects = [ { "kind" => "repair", "target" => "210", "body" => "Repair the failing check" },
      { "kind" => "reply_feedback", "disposition" => "declined", "target" => "c" * 64, "body" => "Out of scope" } ]
    care = { "schema_version" => 1, "head_sha" => "a" * 40, "base_sha" => "b" * 40, "outcome" => "observed", "findings" => [], "evidence" => [],
      "proposed_effects" => effects, "verification" => [], "next_wake_seconds" => 60, "handoff" => "Repair proposed" }
    task = @project.tasks.sole
    task.update_columns(outcome: { "schema_version" => "v1", "status" => "succeeded", "summary" => "PR care observed", "evidence" => [], "care" => care })
    untouched = Task.create!(project: @project, repository_binding: @binding, public_id: SecureRandom.uuid, status: "deferred",
      resource_monitor: @project.resource_monitors.create!(organization: @organization, repository_binding: @binding, resource_kind: "issue", resource_number: 190))
    get "#{@path}/tasks", headers: @headers
    assert_response :internal_server_error, "the stored outcome no longer matches the contract"
    ActiveRecord::Migration.suppress_messages { RequireCareEffectDispositions.new.up }
    assert_equal %w[none declined], task.reload.outcome.dig("care", "proposed_effects").pluck("disposition")
    assert_equal %w[repair reply_feedback], task.outcome.dig("care", "proposed_effects").pluck("kind")
    assert_equal({}, untouched.reload.outcome)
    get "#{@path}/tasks", headers: @headers
    assert_response :ok
  end

  test "an attempt cannot change its resource kind while reporting" do
    report(@report.merge(resource_kind: "pull_request"))
    assert_response :ok
    report(@report.merge(sequence: 2, status: "completed"))
    assert_response :conflict
    assert_equal "running", @project.tasks.sole.status
  end

  test "destroying a project removes task-owned readiness notifications" do
    monitor = @project.resource_monitors.create!(organization: @organization, repository_binding: @binding, resource_kind: "pull_request", resource_number: 201)
    task = monitor.create_task!(project: @project, repository_binding: @binding, public_id: SecureRandom.uuid, status: "completed")
    notification = task.notification_intents.create!(organization: @organization, project: @project,
      kind: "merge_ready", state: "failed", failure_code: "missing_target", completed_at: Time.current,
      resource_kind: "pull_request", resource_number: 201, head_sha: "a" * 40, workflow_fingerprint: "current",
      evidence_version: "v1", provider_nonce: "fixture", content_digest: "b" * 64, message_payload: {})
    @project.destroy!
    assert_not Task.exists?(task.id)
    assert_not NotificationIntent.exists?(notification.id)
    assert_not Project.exists?(@project.id)
  end

  private

  # Stands in for attempts that already finished, so the bound is reachable
  # without reporting each one.
  def record_finished_attempts(task, count, recheck_wait: nil)
    now = Time.current
    first = task.attempt_count + 1
    TaskAttempt.insert_all!((first...first + count).map { |number|
      { task_id: task.id, public_id: SecureRandom.uuid, run_id: @worker.run_id, number: number, status: "deferred", recheck_wait: recheck_wait,
        started_at: now, finished_at: now, created_at: now, updated_at: now }
    })
    task.update_columns(attempt_count: first + count - 1)
  end

  def report(body)
    post "#{@path}/task-reports", params: body.to_json, headers: @headers
  end

  # The run's heartbeat names the attempts it is executing.
  def executing(*reports)
    tasks = reports.map { |body| { attempt_id: body.fetch(:attempt_id), stage: "implementing" } }
    post "#{@path}/heartbeats", params: { health_state: tasks.any? ? "busy" : "idle", lifecycle_tasks: tasks }.to_json, headers: @headers
    assert_response :ok
  end
end
