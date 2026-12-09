require "test_helper"

class ExecutionHandoffTest < ActionDispatch::IntegrationTest
  class GithubFixture
    attr_accessor :mint_hook, :revoke_failure, :reads, :observations
    attr_reader :revoked

    def initialize
      @revoked, @reads, @observations = [], {}, []
    end

    def installation_token(**args)
      mint_hook&.call if args[:permissions] == Github::ControllerAuthorization::PERMISSIONS
      Github::InstallationToken.new(access_token: "controller-secret", expires_at: 1.hour.from_now,
        permissions: args[:permissions], repository_id: args[:repository_id])
    end

    def revoke_installation_token(access_token:)
      raise Github::Unavailable, "secret-must-not-leak" if revoke_failure
      @revoked << access_token
    end

    def app_bot_login
      "dirigent[bot]"
    end

    def handoff_read(path:, **args)
      @observations << path
      raise Github::Unavailable, "read failed" unless reads.key?(path)
      reads.fetch(path)
    end
  end

  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Transfer", development_mode: "automatic")
    @binding = @project.create_repository_binding!(organization: @organization, provider_repository_id: "193", provider_installation_id: "9001",
      owner: "acme", name: "handoff", full_name: "acme/handoff", default_branch: "main", private: true, html_url: "https://github.com/acme/handoff")
    @issued = issue_machine_login(@user)
    @headers = { "Authorization" => "Bearer #{@issued.plaintext}", "Content-Type" => "application/json" }
    @worker = create_execution_session!(organization: @organization, project: @project, machine_login: @issued.login,
      public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "machine-one", client_version: "test",
      development_mode: "automatic", development_policy_version: @project.development_policy_version, last_seen_at: Time.current)
    @path = "/worker/v1/sessions/#{@worker.public_id}"
    @previous = Github.client
    Github.client = @github = GithubFixture.new
  end

  teardown { Github.client = @previous }

  test "controller authority survives machine login revocation and is revoked before release" do
    mint
    authority = @worker.controller_tokens.sole
    assert_equal "controller-secret", authority.token
    assert_not_includes authority.attributes_before_type_cast.fetch("token"), "controller-secret"
    @issued.login.revoke!
    assert_not authority.reload.ended?
    ExecutionHandoff.release!(session: @worker)
    assert_equal [ "controller-secret" ], @github.revoked
    assert_nil @project.reload.execution_session_id
    assert_nil authority.reload.token
    assert authority.ended?
  end

  test "revocation failure fences refresh reports commands and replacement without clearing ownership" do
    mint
    @github.revoke_failure = true
    release
    assert_response :conflict
    assert_not_includes response.body, "secret-must-not-leak"
    assert_equal @worker.id, @project.reload.execution_session_id
    assert @worker.reload.transfer_error.present?
    mint(expected: :forbidden)
    post "#{@path}/task-requests", params: { resource_kind: "issue", number: 193, request_id: SecureRandom.uuid }.to_json, headers: @headers
    assert_response :forbidden
    post "#{@path}/task-reports", params: report.to_json, headers: @headers
    assert_response :forbidden
    open_replacement
    assert_response :conflict
    @github.revoke_failure = false
    release
    assert_response :no_content
    open_replacement
    assert_response :created
    post "/worker/v1/github/read-authorization", params: { session_id: @worker.public_id }.to_json, headers: @headers
    assert_response :forbidden
    mint(expected: :forbidden)
    release
    assert_response :no_content
    assert_not_equal @worker.id, @project.reload.execution_session_id
  end

  test "controller refresh rejects an unavailable session with a worker error" do
    post "/worker/v1/sessions/#{SecureRandom.uuid}/controller-authorization", params: {}.to_json, headers: @headers
    assert_response :forbidden
    assert_equal "forbidden", response.parsed_body.dig("error", "code")
    assert_empty @worker.controller_tokens
  end

  test "definitively rejected issuance does not strand ownership" do
    [ Github::AuthenticationRequired.new("github_authentication_required"), Github::PermissionDenied.new("github_permission_denied"),
      Github::RepositoryUnavailable.new("github_repository_unavailable"), Github::Unavailable.new("github_app_not_configured"),
      Github::Rejected.new("github_request_rejected", status: 422, reason: "The permissions requested are not granted to this installation.") ].each do |error|
      @github.mint_hook = -> { raise error }
      mint(expected: { Github::Unavailable => :service_unavailable, Github::Rejected => :unprocessable_entity }.fetch(error.class, :forbidden))
      assert_empty @worker.controller_tokens
    end
    assert_equal "GitHub rejected the request (HTTP 422): The permissions requested are not granted to this installation.", response.parsed_body.dig("error", "message")
    assert_not response.parsed_body.dig("error", "retryable")
    @github.mint_hook = nil
    mint
    release
    assert_response :no_content
    assert_equal [ "controller-secret" ], @github.revoked
    open_replacement
    assert_response :created
  end

  test "handoff sees issuance before the token returns and cannot race its authority" do
    @github.mint_hook = -> {
      assert_equal 1, @worker.controller_tokens.count
      assert_raises(ExecutionHandoff::Blocked) { ExecutionHandoff.release!(session: @worker) }
      assert_equal @worker.id, @project.reload.execution_session_id
    }
    mint(expected: :forbidden)
    assert_equal "controller-secret", @worker.controller_tokens.sole.token
    @github.mint_hook = nil
    release
    assert_response :no_content
    assert_equal [ "controller-secret" ], @github.revoked
  end

  test "a lost issuance response leaves no authority and cannot block release or restart" do
    @github.mint_hook = -> { raise Github::Unavailable, "lost issuance response" }
    mint(expected: :service_unavailable)
    assert_empty @worker.controller_tokens
    release
    assert_response :no_content
    assert_nil @project.reload.execution_session_id
    open_replacement
    assert_response :created
  end

  test "an issuance abandoned by a dead process blocks handoff only while it can still be in flight" do
    authority = @worker.controller_tokens.create!
    release
    assert_response :conflict
    assert_match(/issuance is still in progress/, response.parsed_body.dig("error", "message"))
    assert_equal @worker.id, @project.reload.execution_session_id
    authority.update_columns(created_at: (ControllerToken::ISSUANCE_WINDOW + 1.second).ago)
    release
    assert_response :no_content
    open_replacement
    assert_response :created
  end

  test "accepted publication is rediscovered from GitHub after token revocation" do
    publication = pending_publication
    mint
    @github.reads["pulls"] = [ { "number" => 2193, "body" => publication.marker,
      "head" => { "ref" => publication.branch, "repo" => { "full_name" => "acme/handoff" } } } ]
    release
    assert_response :no_content
    open_replacement
    assert_response :created
    replacement = response.parsed_body.fetch("session_id")
    assert_equal 2193, publication.reload.pull_request_number
    assert_equal "published", publication.state
    assert_equal "interrupted", publication.task.reload.status
    assert_equal [ "pulls" ], @github.observations
    get "/worker/v1/sessions/#{replacement}/tasks", headers: @headers
    assert_equal 2193, response.parsed_body.fetch("tasks").sole.dig("publication", "pull_request_number")
    post "#{@path}/task-reports", params: report.merge(sequence: 3, status: "completed").to_json, headers: @headers
    assert_response :forbidden
  end

  test "an earlier closed PR for the branch is history, not the pending publication" do
    publication = pending_publication
    release
    @github.reads["pulls"] = [ { "number" => 176, "state" => "closed", "body" => "Earlier attempt",
      "head" => { "ref" => publication.branch, "repo" => { "full_name" => "acme/handoff" } } } ]
    @github.reads["git/ref/heads/#{publication.branch}"] = nil
    open_replacement
    assert_response :created
    assert_equal "not_published", publication.reload.state
    assert_nil publication.pull_request_number
  end

  test "unavailable publication observation blocks replacement until fresh GitHub resolves it" do
    publication = pending_publication
    release
    assert_response :no_content
    open_replacement
    assert_response :conflict
    assert_equal "pending", publication.reload.state
    assert_nil @project.reload.execution_session_id
    @github.reads["pulls"] = []
    @github.reads["git/ref/heads/#{publication.branch}"] = nil
    open_replacement
    assert_response :created
    replacement = response.parsed_body.fetch("session_id")
    assert_equal "not_published", publication.reload.state
    assert_equal "interrupted", publication.task.reload.status
    run = replacement
    fresh = report.merge(attempt_id: SecureRandom.uuid)
    post "/worker/v1/sessions/#{run}/task-reports", params: fresh.to_json, headers: @headers
    assert_response :ok
    assert_equal %w[interrupted running], publication.task.task_attempts.order(:number).pluck(:status)
  end

  test "ambiguous accepted CI action waits for a fresh incremented workflow attempt" do
    action = { id: SecureRandom.uuid, key: "ci-retry:#{'a' * 40}:900:1", kind: "retry_ci", branch: "feature", expected_head: "a" * 40, head_sha: "a" * 40, state: "pending" }
    post "#{@path}/task-reports", params: report.merge(resource_kind: "pull_request", actions: [ action ]).to_json, headers: @headers
    assert_response :ok
    @github.reads["actions/runs/900"] = { "head_sha" => "a" * 40, "run_attempt" => 1 }
    release
    assert_response :no_content
    open_replacement
    assert_response :conflict
    assert_match(/retry_ci.*PR #193.*ci-retry/, @worker.reload.transfer_error)
    @github.reads["actions/runs/900"]["run_attempt"] = 2
    open_replacement
    assert_response :created
    assert_equal "applied", @project.tasks.sole.actions.sole.fetch("state")
  end

  test "accepted inline feedback is settled through its authenticated bot and action marker" do
    action = { id: SecureRandom.uuid, key: "feedback:193:reply:revision", kind: "reply_feedback", branch: "", expected_head: "a" * 40, head_sha: "a" * 40, state: "pending" }
    post "#{@path}/task-reports", params: report.merge(resource_kind: "pull_request", actions: [ action ]).to_json, headers: @headers
    assert_response :ok
    @github.reads["issues/193/comments"] = []
    @github.reads["pulls/193/comments"] = [ { "body" => "Done <!-- dirigent-effect:#{action[:id]} -->", "user" => { "type" => "Bot", "login" => "dirigent[bot]" } } ]
    ExecutionHandoff.release!(session: @worker)
    assert_equal "applied", @project.tasks.sole.actions.sole.fetch("state")
    assert_nil @project.reload.execution_session_id
  end

  test "an accepted review round is settled through its authenticated bot and action marker" do
    action = { id: SecureRandom.uuid, key: "review:193:1:#{'c' * 64}", kind: "publish_review", branch: "", expected_head: "a" * 40, head_sha: "a" * 40, state: "pending" }
    post "#{@path}/task-reports", params: report.merge(resource_kind: "pull_request", actions: [ action ]).to_json, headers: @headers
    assert_response :ok
    @github.reads["pulls/193/reviews"] = [ { "body" => "Dirigent review <!-- dirigent-effect:#{action[:id]} -->", "user" => { "type" => "Bot", "login" => "dirigent[bot]" } } ]
    ExecutionHandoff.release!(session: @worker)
    assert_equal "applied", @project.tasks.sole.actions.sole.fetch("state")
  end

  test "a changed orphan branch prevents cross-machine registration" do
    publication = pending_publication
    @github.reads["pulls"] = []
    @github.reads["git/ref/heads/#{publication.branch}"] = { "object" => { "sha" => "b" * 40 } }
    release
    assert_response :no_content
    open_replacement
    assert_response :conflict
    assert_match(/Preserve it/, @worker.reload.transfer_error)
    assert_nil @project.reload.execution_session_id
    assert_equal "pending", publication.reload.state
  end

  test "malformed publication reads retain an actionable replacement blocker" do
    publication = pending_publication
    release
    assert_response :no_content
    valid = { "number" => 2193, "body" => publication.marker, "head" => { "ref" => publication.branch, "repo" => { "full_name" => "acme/handoff" } } }
    [ nil, {}, [ nil ], [ valid.merge("head" => []) ], [ valid.deep_merge("head" => { "repo" => [] }) ], [ valid.merge("number" => false) ] ].each do |pulls|
      @github.reads["pulls"] = pulls
      assert_replacement_blocked
      assert_equal "pending", publication.reload.state
    end
    @github.reads["pulls"] = []
    [ [], { "object" => [] } ].each do |ref|
      @github.reads["git/ref/heads/#{publication.branch}"] = ref
      assert_replacement_blocked
    end
    @github.reads["pulls"] = [ valid ]
    open_replacement
    assert_response :created
    assert_equal "published", publication.reload.state
  end

  test "malformed pending action reads cannot let another machine execute" do
    action = { id: SecureRandom.uuid, key: "ci-retry:#{'a' * 40}:900:1", kind: "retry_ci", branch: "feature", expected_head: "a" * 40, head_sha: "a" * 40, state: "pending" }
    post "#{@path}/task-reports", params: report.merge(resource_kind: "pull_request", actions: [ action ]).to_json, headers: @headers
    assert_response :ok
    release
    assert_response :no_content
    [ nil, [], { "head_sha" => "a" * 40, "run_attempt" => {} }, { "head_sha" => "a" * 40, "run_attempt" => "2" } ].each do |run|
      @github.reads["actions/runs/900"] = run
      assert_replacement_blocked
      assert_equal "pending", @project.tasks.sole.actions.sole.fetch("state")
    end
    @github.reads["actions/runs/900"] = { "head_sha" => "a" * 40, "run_attempt" => 2 }
    open_replacement
    assert_response :created
  end

  test "malformed feedback bodies and author metadata do not settle uncertain comments" do
    action = { id: SecureRandom.uuid, key: "feedback:193:reply:revision", kind: "reply_feedback", branch: "", expected_head: "a" * 40, head_sha: "a" * 40, state: "pending" }
    post "#{@path}/task-reports", params: report.merge(resource_kind: "pull_request", actions: [ action ]).to_json, headers: @headers
    assert_response :ok
    release
    assert_response :no_content
    @github.reads["issues/193/comments"] = []
    valid = { "body" => "Done <!-- dirigent-effect:#{action[:id]} -->", "user" => { "type" => "Bot", "login" => "dirigent[bot]" } }
    [ { "body" => [] }, valid.merge("user" => []), valid.merge("performed_via_github_app" => []) ].each do |comment|
      @github.reads["pulls/193/comments"] = [ comment ]
      assert_replacement_blocked
      assert_equal "pending", @project.tasks.sole.actions.sole.fetch("state")
    end
    @github.reads["pulls/193/comments"] = [ valid ]
    open_replacement
    assert_response :created
  end

  test "malformed pull request head does not settle an uncertain push" do
    action = { id: SecureRandom.uuid, key: "repair:193:revision", kind: "repair_pull_request", branch: "feature", expected_head: "a" * 40, head_sha: "b" * 40, state: "pending" }
    post "#{@path}/task-reports", params: report.merge(resource_kind: "pull_request", actions: [ action ]).to_json, headers: @headers
    assert_response :ok
    release
    assert_response :no_content
    @github.reads["pulls/193"] = { "head" => [] }
    assert_replacement_blocked
    @github.reads["pulls/193"] = { "head" => { "sha" => "b" * 40 } }
    open_replacement
    assert_response :created
    assert_equal "applied", @project.tasks.sole.actions.sole.fetch("state")
  end

  test "same-machine restart retains its engine and existing local recovery responsibilities" do
    pending_publication
    release
    assert_response :no_content
    post worker_v1_sessions_path, params: { project_id: @project.id, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "same-machine", client_version: "test",
      execution: { engine_id: @worker.engine_id, run_id: SecureRandom.uuid, owner: @worker.owner } }.to_json, headers: @headers
    assert_response :created
    assert_equal @worker.engine_id, @project.reload.execution_session.engine_id
    assert_empty @github.observations
  end

  test "only organization administrators can request browser handoff" do
    browser, token = BrowserSession.issue!(user: @user, organization: @organization)
    cookies[BrowserSession::COOKIE_NAME] = token
    get project_worker_path(@project, @worker)
    assert_select "button", text: "Revoke tokens and release ownership"
    Membership.find_by!(user: @user, organization: @organization).update!(role: "member")
    post handoff_project_worker_path(@project, @worker)
    assert_response :forbidden
    assert_equal @worker.id, @project.reload.execution_session_id
    Membership.find_by!(user: @user, organization: @organization).update!(role: "admin")
    post handoff_project_worker_path(@project, @worker)
    assert_redirected_to project_worker_path(@project, @worker)
    assert_nil @project.reload.execution_session_id
  end

  private

  def assert_replacement_blocked
    open_replacement
    assert_response :conflict
    assert_equal "ownership_conflict", response.parsed_body.dig("error", "code")
    assert @worker.reload.transfer_error.present?
    assert_nil @project.reload.execution_session_id
  end

  def report
    @report ||= { resource_kind: "issue", attempt_id: SecureRandom.uuid, sequence: 1, number: 193, status: "running", retry_count: 0, retry_limit: 3, summary: "Working" }
  end

  def pending_publication
    identity = { id: SecureRandom.uuid, marker: "<!-- dirigent-publication:193 -->", branch: "dirigent/issue-193", base_ref: "main", head_sha: "a" * 40, expected_head: "", state: "pending", issue_completion_state: "awaiting_merge" }
    post "#{@path}/task-reports", params: report.merge(publication: identity).to_json, headers: @headers
    assert_response :ok
    @project.publications.sole
  end

  def mint(expected: :ok)
    post "#{@path}/controller-authorization", params: {}.to_json, headers: @headers
    assert_response expected
  end

  def release
    post "#{@path}/release", params: { execution_stopped: true }.to_json, headers: @headers
  end

  def open_replacement
    post worker_v1_sessions_path, params: { project_id: @project.id, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "machine-two", client_version: "test",
      execution: { engine_id: SecureRandom.uuid, run_id: SecureRandom.uuid, owner: "machine-two:/fresh-root" } }.to_json, headers: @headers
  end
end
