require "test_helper"

# Every project request is authenticated by a machine login and acts only while
# its user is enabled and administers the project's organization.
class WorkerMachineLoginAuthorizationTest < ActionDispatch::IntegrationTest
  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Guarded", development_mode: "automatic")
    @project.create_repository_binding!(organization: @organization, provider_repository_id: "312", provider_installation_id: "9001",
      owner: "Acme", name: "guarded", full_name: "Acme/guarded", default_branch: "main", private: true, html_url: "https://github.com/Acme/guarded")
    @issued = issue_machine_login(@user)
    @session = create_execution_session!(organization: @organization, project: @project, machine_login: @issued.login,
      public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "test", client_version: "test",
      development_mode: "automatic", development_policy_version: @project.development_policy_version, last_seen_at: Time.current)
  end

  test "a non-administrator is refused on every project endpoint with a message that says so" do
    Membership.find_by!(user: @user, organization: @organization).update!(role: "member")
    each_endpoint do |name|
      assert_response :forbidden, name
      assert_equal "forbidden", response.parsed_body.dig("error", "code"), name
      assert_match(/does not administer the workspace that owns project #{@project.id}/, response.parsed_body.dig("error", "message"), name)
    end
    assert_nil @project.reload.execution_session.released_at
  end

  test "a revoked login or a disabled user is signed out on every endpoint" do
    @issued.login.revoke!
    each_endpoint do |name|
      assert_response :unauthorized, name
      assert_match(/run `dirigent login`/, response.parsed_body.dig("error", "message"), name)
    end
    @issued.login.update!(revoked_at: nil)
    @user.update!(disabled_at: Time.current)
    each_endpoint { |name| assert_response :unauthorized, name }
  end

  test "another administrator's login cannot use this user's session" do
    other = User.create!(email_address: "other@example.com", password: "correct horse battery staple")
    Membership.create!(organization: @organization, user: other, role: "admin")
    @issued = issue_machine_login(other)
    each_endpoint(except: :session) do |name|
      assert_includes [ 403, 404 ], response.status, name
    end
    assert_equal @session, @project.reload.execution_session
  end

  test "a fresh login of the same user keeps the session and its run" do
    fresh = issue_machine_login(@user)
    @issued.login.revoke!
    @issued = fresh
    get "/worker/v1/sessions/#{@session.public_id}/tasks", headers: headers
    assert_response :ok
    post worker_v1_sessions_path, params: session_body(execution: @session.slice(:engine_id, :run_id, :owner)).to_json, headers: headers
    assert_response :created
    assert_equal @session.public_id, response.parsed_body.fetch("session_id")
  end

  private

  def each_endpoint(except: nil)
    path = "/worker/v1/sessions/#{@session.public_id}"
    requests = {
      session: -> { post worker_v1_sessions_path, params: session_body.to_json, headers: headers },
      heartbeat: -> { post "#{path}/heartbeats", params: { health_state: "idle" }.to_json, headers: headers },
      tasks: -> { get "#{path}/tasks", headers: headers },
      task_request: -> { post "#{path}/task-requests", params: { resource_kind: "issue", number: 7, request_id: SecureRandom.uuid }.to_json, headers: headers },
      events: -> { post "#{path}/events", params: { events: [] }.to_json, headers: headers },
      report: -> { post "#{path}/task-reports", params: { resource_kind: "issue", attempt_id: SecureRandom.uuid, sequence: 1, number: 7, status: "running", retry_count: 0, retry_limit: 3, summary: "Working" }.to_json, headers: headers },
      read_authorization: -> { post "/worker/v1/github/read-authorization", params: { session_id: @session.public_id }.to_json, headers: headers },
      controller_authorization: -> { post "#{path}/controller-authorization", headers: headers },
      release: -> { post "#{path}/release", params: { execution_stopped: true }.to_json, headers: headers }
    }
    requests.except(except).each do |name, request|
      request.call
      yield name
    end
  end

  def session_body(execution: nil)
    { project_id: @project.id, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "test", client_version: "test",
      execution: execution }.compact
  end

  def headers
    { "Authorization" => "Bearer #{@issued.plaintext}", "Content-Type" => "application/json" }
  end
end
