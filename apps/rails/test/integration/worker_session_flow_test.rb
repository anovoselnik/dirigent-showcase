require "test_helper"

class WorkerSessionFlowTest < ActionDispatch::IntegrationTest
  setup do
    Rails.cache.clear
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "First")
    RepositoryBinding.create!(
      organization: @organization,
      project: @project,
      provider_repository_id: "101",
      owner: "Acme",
      name: "First",
      full_name: "Acme/First",
      normalized_full_name: "acme/first",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/First"
    )
    issued = issue_machine_login(@user)
    @credential = issued.login
    @plaintext = issued.plaintext
  end

  test "a machine login opens a current-protocol worker session independently of browser identity" do
    post worker_v1_sessions_path,
      params: {
        project_id: @project.id,
        protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
        client_name: "dirigent-go",
        client_version: "0.2.0"
      }.to_json,
      headers: worker_headers(@plaintext, "open-session")

    assert_response :created
    assert_equal WorkerContract::V1::Session::PROTOCOL_VERSION, response.parsed_body.fetch("protocol_version")
    assert_equal @project.id, response.parsed_body.fetch("project_id")
    assert_equal({
      "provider_id" => "101",
      "full_name" => "Acme/First",
      "normalized_full_name" => "acme/first",
      "default_branch" => "main"
    }, response.parsed_body.fetch("repository"))

    session = WorkerSession.find_by!(public_id: response.parsed_body.fetch("session_id"))
    assert_equal @credential, session.machine_login
    assert_equal @project, session.project
    assert_equal "dirigent-go", session.client_name
    assert_equal "0.2.0", session.client_version
    assert_equal "open-session", response.headers["X-Request-Id"]
  end

  test "an incompatible worker protocol fails with an update action before a session exists" do
    [
      { protocol_version: "v1", required_capabilities: %w[health.report project.development], optional_capabilities: [] },
      { protocol_version: "2099-01-01" }
    ].each_with_index do |overrides, index|
      post worker_v1_sessions_path,
        params: session_request(project_id: @project.id).merge(overrides).to_json,
        headers: worker_headers(@plaintext, "old-protocol-#{index}")

      assert_response :bad_request
      assert_equal({
        "error" => {
          "code" => "invalid_request",
          "message" => "Worker protocol #{overrides.fetch(:protocol_version)} is not #{WorkerContract::V1::Session::PROTOCOL_VERSION}; update Dirigent and the Rails coordinator to the same protocol revision",
          "request_id" => "old-protocol-#{index}",
          "retryable" => false
        }
      }, response.parsed_body)
    end
    assert_empty WorkerSession.where(project: @project)
  end

  test "worker startup leaves inventory and scheduling to the execution owner" do
    assert_no_enqueued_jobs do
      2.times do |index|
        post_session(credential: @plaintext, request_id: "startup-session-#{index}")
        assert_response :created
      end
    end
    assert_empty @project.tasks
    assert_empty @project.resource_monitors
  end

  test "unknown projects, non-administrators, revoked logins, and browser identity fail safely" do
    post_session(credential: @plaintext, project_id: 999_999, request_id: "unknown-project")
    assert_worker_error(:not_found, "not_found", "unknown-project")

    other_organization, = create_foundation_records(email: "other@example.com", slug: "other")
    other_project = Project.create!(organization: other_organization, created_by: other_organization.memberships.sole.user, name: "Elsewhere")
    post_session(credential: @plaintext, project_id: other_project.id, request_id: "foreign-project")
    assert_worker_error(:forbidden, "forbidden", "foreign-project")
    assert_match(/does not administer the workspace that owns project #{other_project.id}/, response.parsed_body.dig("error", "message"))
    assert_no_match(/Other/, response.parsed_body.dig("error", "message"))

    Membership.find_by!(user: @user, organization: @organization).update!(role: "member")
    post_session(credential: @plaintext, request_id: "demoted")
    assert_worker_error(:forbidden, "forbidden", "demoted")
    assert_match(/does not administer/, response.parsed_body.dig("error", "message"))
    Membership.find_by!(user: @user, organization: @organization).update!(role: "admin")

    @user.update!(disabled_at: Time.current)
    post_session(credential: @plaintext, request_id: "disabled")
    assert_worker_error(:unauthorized, "unauthenticated", "disabled")
    @user.update!(disabled_at: nil)

    @credential.revoke!
    post_session(credential: @plaintext, request_id: "revoked")
    assert_worker_error(:unauthorized, "unauthenticated", "revoked")
    assert_match(/run `dirigent login`/, response.parsed_body.dig("error", "message"))

    sign_in
    post_session(credential: nil, request_id: "browser-only")
    assert_worker_error(:unauthorized, "unauthenticated", "browser-only")
    post_session(credential: "github-oauth-access-token", request_id: "oauth-token")
    assert_worker_error(:unauthorized, "unauthenticated", "oauth-token")

    headers = worker_headers(nil, "missing-bearer-scheme")
    headers["AUTHORIZATION"] = @plaintext
    post worker_v1_sessions_path,
      params: session_request(project_id: @project.id).to_json,
      headers: headers
    assert_worker_error(:unauthorized, "unauthenticated", "missing-bearer-scheme")

    assert_empty WorkerSession.where(project: @project)
    assert_not_includes response.body, @plaintext
  end


  test "an authenticated heartbeat stores and renders only bounded worker health" do
    post_session(credential: @plaintext, request_id: "open-for-heartbeat")
    session_id = response.parsed_body.fetch("session_id")

    post worker_v1_session_heartbeats_path(session_id),
      params: { health_state: "busy" }.to_json,
      headers: worker_headers(@plaintext, "heartbeat")

    assert_response :ok
    assert_equal session_id, response.parsed_body.fetch("session_id")
    assert_not_nil response.parsed_body.fetch("accepted_at")
    assert_equal({
      "task_records" => [],
      "connectivity" => "connected",
      "webhook_delivery" => "pending",
      "repository_monitoring" => "healthy",
      "detail" => "Worker owns repository observation and retry scheduling",
      "observation" => {
        "last_webhook_at" => nil,
        "tracked_count" => 0, "queued_count" => 0,
        "active_count" => 0, "waiting_count" => 0,
        "failed_count" => 0, "needs_attention_count" => 0, "dependency_blocked_count" => 0,
        "excluded_authors" => [], "excluded_labels" => []
      }
    }, response.parsed_body.fetch("coordinator_status"))

    worker_session = WorkerSession.find_by!(public_id: session_id)
    assert_equal "busy", worker_session.health_state

    sign_in
    get project_worker_path(@project, worker_session)
    assert_response :success
    assert_select "[data-testid='worker-detail']", text: /busy/i
    assert_select "[data-testid='worker-detail']", text: /Client version 0\.2\.0/i
    assert_select "[data-testid='worker-detail']", text: /Protocol #{WorkerContract::V1::Session::PROTOCOL_VERSION}/
  end

  test "heartbeats reject raw activity and removed capacity fields through the safe envelope" do
    post_session(credential: @plaintext, request_id: "open-private-session")
    session_id = response.parsed_body.fetch("session_id")

    post worker_v1_session_heartbeats_path(session_id),
      params: {
        health_state: "busy",
        raw_output: "secret command output and source diff"
      }.to_json,
      headers: worker_headers(@plaintext, "raw-content")

    assert_worker_error(:bad_request, "invalid_request", "raw-content")
    assert_not_includes response.body, "secret command output"
    assert_nil WorkerSession.find_by!(public_id: session_id).health_state

    post worker_v1_session_heartbeats_path(session_id),
      params: {
        health_state: "idle",
        capacity: { maximum_concurrency: 1, available_concurrency: 3 }
      }.to_json,
      headers: worker_headers(@plaintext, "removed-capacity")

    assert_worker_error(:bad_request, "invalid_request", "removed-capacity")
    assert_nil WorkerSession.find_by!(public_id: session_id).health_state
  end

  test "heartbeat authority belongs to the opening user, follows a fresh login and ends on revocation" do
    post_session(credential: @plaintext, request_id: "open-revocable-session")
    session_id = response.parsed_body.fetch("session_id")

    _, other_user, = create_foundation_records(email: "other@example.com", slug: "other")
    Membership.create!(organization: @organization, user: other_user, role: "admin")
    post_heartbeat(session_id, issue_machine_login(other_user).plaintext, "another-user")
    assert_worker_error(:not_found, "not_found", "another-user")

    @credential.revoke!
    post_heartbeat(session_id, @plaintext, "revoked-heartbeat")
    assert_worker_error(:unauthorized, "unauthenticated", "revoked-heartbeat")

    post_heartbeat(session_id, issue_machine_login(@user).plaintext, "fresh-login")
    assert_response :ok
  end

  test "a released run cannot report health" do
    post_session(credential: @plaintext, request_id: "released")
    session_id = response.parsed_body.fetch("session_id")
    post "/worker/v1/sessions/#{session_id}/release", params: { execution_stopped: true }.to_json, headers: worker_headers(@plaintext, "release")

    post_heartbeat(session_id, @plaintext, "after-release")

    assert_worker_error(:forbidden, "forbidden", "after-release")
    assert_nil WorkerSession.find_by!(public_id: session_id).health_state
  end

  test "typed lifecycle health is scoped bounded fresh and actionable" do
    post_session(credential: @plaintext, request_id: "lifecycle")
    worker = WorkerSession.find_by!(public_id: response.parsed_body.fetch("session_id"))
    monitor = @project.resource_monitors.create!(organization: @organization, repository_binding: @project.repository_binding,
      resource_kind: "pull_request", resource_number: 148)
    task = monitor.create_task!(project: @project, repository_binding: @project.repository_binding, public_id: SecureRandom.uuid, status: "running", attempt_count: 1)
    attempt = task.task_attempts.create!(public_id: SecureRandom.uuid, run_id: worker.run_id, number: 1, status: "running", started_at: Time.current)
    payload = { health_state: "busy",
      execution_blocker: "care_skill_missing", lifecycle_tasks: [ { attempt_id: attempt.public_id, stage: "fixing_ci" } ] }
    lifecycle_queries = []
    subscriber = lambda { |*event| lifecycle_queries << event.last[:sql] if event.last[:sql].include?('SELECT "task_attempts"."public_id"') }
    ActiveSupport::Notifications.subscribed(subscriber, "sql.active_record") do
      post worker_v1_session_heartbeats_path(worker.public_id), params: payload.to_json, headers: worker_headers(@plaintext, "stage")
    end
    assert_response :ok
    assert_equal 1, lifecycle_queries.size
    assert_equal 1, worker.reload.lifecycle_tasks.size
    assert_equal "fixing_ci", worker.reload.lifecycle_tasks.first.fetch("stage")
    assert_match(/restore.*skill/, Projects::DevelopmentStatus.execution(worker))
    worker.update!(last_seen_at: 3.minutes.ago)
    assert_match(/stale/, Projects::DevelopmentStatus.execution(worker))
    payload[:execution_blocker] = "none"
    payload[:lifecycle_tasks] = [ { attempt_id: attempt.public_id, stage: "rebasing" } ]
    post worker_v1_session_heartbeats_path(worker.public_id), params: payload.to_json, headers: worker_headers(@plaintext, "recover")
    assert_response :ok
    assert_equal "rebasing", worker.reload.lifecycle_tasks.first.fetch("stage")
    payload[:lifecycle_tasks][0][:stage] = "raw secret output"
    post worker_v1_session_heartbeats_path(worker.public_id), params: payload.to_json, headers: worker_headers(@plaintext, "unsafe-stage")
    assert_response :bad_request
    assert_not_includes response.body, "raw secret output"
    payload[:lifecycle_tasks] = Array.new(2) { { attempt_id: attempt.public_id, stage: "rebasing" } }
    post worker_v1_session_heartbeats_path(worker.public_id), params: payload.to_json, headers: worker_headers(@plaintext, "too-many")
    assert_response :bad_request
    assert_equal "rebasing", worker.reload.lifecycle_tasks.first["stage"]
    { "waiting" => "Waiting", "failed" => "Failed", "verification_failed" => "Verification failed", "completed" => "Completed" }.each do |stage, _label|
      payload[:lifecycle_tasks] = [ { attempt_id: attempt.public_id, stage: stage } ]
      post worker_v1_session_heartbeats_path(worker.public_id), params: payload.to_json, headers: worker_headers(@plaintext, "label-#{stage}")
      assert_response :ok
      assert_equal stage, worker.reload.lifecycle_tasks.first.fetch("stage")
    end
    assert_equal "none", worker.reload.execution_blocker
    @project.update!(development_mode: "observation_only")
    assert_match(/stale/, Projects::DevelopmentStatus.execution(worker.reload))
    assert_match(/publication and maintenance are disabled/, Projects::DevelopmentStatus.call(@project))
  end

  private

  def worker_headers(plaintext, request_id)
    headers = {
      "CONTENT_TYPE" => "application/json",
      "ACCEPT" => "application/json",
      "X-Request-Id" => request_id
    }
    headers["AUTHORIZATION"] = "Bearer #{plaintext}" if plaintext
    headers
  end

  def post_session(credential:, request_id:, project_id: @project.id)
    project_for_release = defined?(project) ? project : @project
    if (previous = project_for_release.reload.execution_session)
      post "/worker/v1/sessions/#{previous.public_id}/release", params: { execution_stopped: true }.to_json,
        headers: { "Authorization" => "Bearer #{defined?(credential) ? credential : @plaintext}", "Content-Type" => "application/json" }
    end
    post worker_v1_sessions_path,
      params: session_request(project_id: project_id).to_json,
      headers: worker_headers(credential, request_id)
  end

  def session_request(project_id:)
    {
      project_id: project_id,
      protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION,
      execution: { engine_id: SecureRandom.uuid, run_id: SecureRandom.uuid, owner: "test worker" },
      client_name: "dirigent-go",
      client_version: "0.2.0"
    }
  end

  def assert_worker_error(status, code, request_id)
    assert_response status
    assert_equal code, response.parsed_body.dig("error", "code")
    assert_equal request_id, response.parsed_body.dig("error", "request_id")
    assert_equal false, response.parsed_body.dig("error", "retryable")
  end

  def post_heartbeat(session_id, credential, request_id)
    post worker_v1_session_heartbeats_path(session_id),
      params: { health_state: "idle" }.to_json,
      headers: worker_headers(credential, request_id)
  end

  def sign_in
    post session_path, params: {
      email_address: @user.email_address,
      password: "correct horse battery staple",
      organization_slug: @organization.slug
    }
    follow_redirect!
  end
end
