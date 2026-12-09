require "test_helper"

class ProjectExecutionOwnershipTest < ActionDispatch::IntegrationTest
  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Owned project", development_mode: "supervised")
    bind(@project)
    @project.reload
    @credential = issue_machine_login(@user)
    @identity = { engine_id: SecureRandom.uuid, run_id: SecureRandom.uuid, owner: "workstation:/projects/widget" }
  end

  test "policy reads do not own execution and heartbeat loss never permits takeover" do
    open_session
    assert_response :created
    policy_session = response.parsed_body.fetch("session_id")
    assert_nil @project.reload.execution_session_id
    post "/worker/v1/sessions/#{policy_session}/heartbeats", params: health.to_json, headers: headers
    assert_response :forbidden
    open_session(@identity)
    assert_response :created
    owned = @project.reload.execution_session
    owned.update!(last_seen_at: 1.year.ago)
    Operations::Retention.sweep
    assert WorkerSession.exists?(owned.id)
    open_session(@identity.merge(engine_id: SecureRandom.uuid, run_id: SecureRandom.uuid, owner: "other machine"))
    assert_response :conflict
    assert_includes response.parsed_body.dig("error", "message"), @identity[:owner]
    assert_equal owned.id, @project.reload.execution_session_id
    assert_no_difference "WorkerSession.count" do
      open_session(@identity)
      assert_response :created
      assert_equal @identity[:run_id], response.parsed_body.fetch("session_id")
    end
    open_session
    assert_response :created
    assert_equal owned.id, @project.reload.execution_session_id
  end

  test "release requires stopped execution and fences old reports and credentials" do
    open_session(@identity)
    run = response.parsed_body.fetch("session_id")
    post "/worker/v1/sessions/#{run}/release", params: { execution_stopped: false }.to_json, headers: headers
    assert_response :bad_request
    assert_equal run, @project.reload.execution_session.public_id
    post "/worker/v1/sessions/#{run}/release", params: { execution_stopped: true }.to_json, headers: headers
    assert_response :no_content
    open_session(@identity)
    assert_response :conflict
    replacement = @identity.merge(run_id: SecureRandom.uuid)
    open_session(replacement)
    assert_response :created
    post "/worker/v1/sessions/#{run}/heartbeats", params: health.to_json, headers: headers
    assert_response :forbidden
    get "/worker/v1/sessions/#{run}/tasks", headers: headers
    assert_response :forbidden
    post "/worker/v1/github/read-authorization", params: { session_id: run }.to_json, headers: headers
    assert_response :forbidden
    post "/worker/v1/sessions/#{run}/release", params: { execution_stopped: true }.to_json, headers: headers
    assert_response :no_content
    assert_equal replacement[:run_id], @project.reload.execution_session.public_id
  end

  test "supervised repository writers are exclusive while observations and safe rebinding remain available" do
    observation = Project.create!(organization: @organization, created_by: @user, name: "Observer", development_mode: "observation_only")
    bind(observation)
    assert_nil observation.reload.writable_repository_id
    assert_raises(ActiveRecord::RecordInvalid) { observation.update!(development_mode: "supervised") }
    assert_nil observation.reload.writable_repository_id
    stale = Project.find(observation.id)
    stale_binding = RepositoryBinding.find(observation.repository_binding.id)
    stale_binding.project
    @project.update!(development_mode: "observation_only")
    observation.update!(development_mode: "supervised")
    assert_raises(ActiveRecord::StaleObjectError) { stale.update!(name: "Stale observer") }
    assert_equal "github:ownership-184", observation.reload.writable_repository_id
    stale_binding.update!(default_branch: "develop")
    assert_equal "github:ownership-184", observation.reload.writable_repository_id
    observation.repository_binding.destroy!
    assert_nil observation.reload.writable_repository_id
    @project.update!(development_mode: "automatic")
    assert_equal "github:ownership-184", @project.reload.writable_repository_id
  end

  private

  def claim_task(run)
    post "/worker/v1/sessions/#{run}/claims", params: { resource: { kind: "issue", number: 185 } }.to_json, headers: headers
    assert_response :created
    response.parsed_body
  end

  def bind(project)
    project.create_repository_binding!(organization: @organization, provider_repository_id: "ownership-184", owner: "Acme", name: "Widget", full_name: "acme/widget", default_branch: "main", private: true, html_url: "https://github.com/acme/widget")
  end

  def open_session(execution = nil)
    payload = { project_id: @project.id, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "ownership-test", client_version: "test" }
    payload[:execution] = execution if execution
    post worker_v1_sessions_path, params: payload.to_json, headers: headers
  end

  def headers
    { "Authorization" => "Bearer #{@credential.plaintext}", "Content-Type" => "application/json" }
  end

  def health
    { health_state: "idle" }
  end
end
