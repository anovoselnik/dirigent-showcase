require "test_helper"

class WorkerReadAuthorizationTest < ActionDispatch::IntegrationTest
  class FakeGithub
    attr_reader :requests
    attr_accessor :failure

    def initialize
      @requests = []
    end

    def app_installation_url
      "https://github.com/apps/dirigent/installations/new"
    end

    def installation_token(**arguments)
      @requests << arguments
      raise failure if failure
      Github::InstallationToken.new(access_token: "ghs_read_only_secret", expires_at: 1.hour.from_now,
        permissions: arguments.fetch(:permissions), repository_id: arguments.fetch(:repository_id))
    end
  end

  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Read access")
    @binding = @project.create_repository_binding!(organization: @organization,
      provider_repository_id: "650", provider_installation_id: "9001", owner: "acme", name: "widget",
      full_name: "acme/widget", default_branch: "main", private: true, html_url: "https://github.com/acme/widget")
    @issued = issue_machine_login(@user)
    @session = create_execution_session!(organization: @organization, project: @project, machine_login: @issued.login, public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "read test", client_version: "test", last_seen_at: Time.current)
    @previous_client = Github.client
    Github.client = @github = FakeGithub.new
  end

  teardown { Github.client = @previous_client }

  test "minting is bound to the session project with fixed read-only permissions" do
    request_authorization
    assert_response :ok
    assert_equal "no-store", response.headers["Cache-Control"]
    assert_equal @project.id, response.parsed_body.fetch("project_id")
    assert_equal "acme/widget", response.parsed_body.fetch("repository")
    assert_equal "650", response.parsed_body.fetch("repository_id")
    assert_equal({ installation_id: "9001", repository_id: "650", permissions: Github::ReadAuthorization::PERMISSIONS }, @github.requests.sole)
    assert_equal Github::ReadAuthorization::PERMISSIONS.stringify_keys, response.parsed_body.fetch("permissions")
    assert_equal "read", @github.requests.sole.fetch(:permissions).fetch(:administration), "review readiness must be able to inspect branch protection"
    request_authorization
    assert_equal 2, @github.requests.length
  end

  test "caller cannot supply another project repository installation or permission" do
    %w[project_id repository repository_id installation_id permissions].each do |field|
      request_authorization(body: { field => "other" })
      assert_response :bad_request
    end
    assert_empty @github.requests
  end

  test "invalid revoked disabled foreign and non-administrator logins do not mint" do
    request_authorization(token: "invalid")
    assert_response :unauthorized
    _, other_user, = create_foundation_records(email: "other@example.com", slug: "other")
    Membership.create!(organization: @organization, user: other_user, role: "admin")
    request_authorization(token: issue_machine_login(other_user).plaintext)
    assert_response :forbidden
    Membership.find_by!(organization: @organization, user: @user).update!(role: "member")
    request_authorization
    assert_response :forbidden
    assert_match(/does not administer the workspace that owns project #{@project.id}/, response.parsed_body.dig("error", "message"))
    Membership.find_by!(organization: @organization, user: @user).update!(role: "admin")
    @user.update!(disabled_at: Time.current)
    request_authorization
    assert_response :unauthorized
    @user.update!(disabled_at: nil)
    @issued.login.revoke!
    request_authorization
    assert_response :unauthorized
    assert_match(/run `dirigent login`/, response.parsed_body.dig("error", "message"))
    assert_empty @github.requests
  end

  test "inactive binding and provider denial fail closed without disclosing tokens" do
    @binding.update!(disabled: true)
    request_authorization
    assert_response :forbidden
    assert_empty @github.requests
    @binding.update!(disabled: false)
    @github.failure = Github::PermissionDenied.new("ghs_do_not_disclose")
    request_authorization
    assert_response :forbidden
    assert_equal "github_app_required", response.parsed_body.dig("error", "code")
    assert_equal "https://github.com/apps/dirigent/installations/new", response.parsed_body.dig("error", "action_url")
    assert_not_includes response.body, "ghs_do_not_disclose"
    @github.failure = Github::Unavailable.new("ghs_do_not_disclose")
    request_authorization
    assert_response :service_unavailable
    assert response.parsed_body.dig("error", "retryable")
    assert_not_includes response.body, "ghs_do_not_disclose"
  end

  test "a GitHub rejection reaches the worker as a permanent failure with its status and reason" do
    @github.failure = Github::Rejected.new("github_request_rejected", status: 422, reason: "The permissions requested are not granted to this installation.")
    request_authorization
    assert_response :unprocessable_entity
    error = response.parsed_body.fetch("error")
    assert_equal "github_rejected", error.fetch("code")
    assert_not error.fetch("retryable")
    assert_equal "GitHub rejected the request (HTTP 422): The permissions requested are not granted to this installation.", error.fetch("message")
  end

  private

  def request_authorization(body: {}, token: @issued.plaintext)
    post "/worker/v1/github/read-authorization", params: { session_id: @session.public_id }.merge(body).to_json,
      headers: { "Authorization" => "Bearer #{token}", "Content-Type" => "application/json" }
  end
end
