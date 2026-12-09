require "test_helper"

class GithubConnectionFlowTest < ActionDispatch::IntegrationTest
  class SuccessfulGithubClient
    attr_reader :exchanges

    def initialize
      @exchanges = []
    end

    def exchange_code(code:, code_verifier:, redirect_uri:)
      @exchanges << { code: code, code_verifier: code_verifier, redirect_uri: redirect_uri }
      Github::Token.new(
        access_token: "github-access-secret",
        refresh_token: "github-refresh-secret",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[read:user repo]
      )
    end

    def user(access_token:)
      raise "unexpected access token" unless access_token == "github-access-secret"

      Github::User.new(id: "4242", login: "octocat")
    end
  end

  class RepositoryGithubClient
    attr_reader :repository_requests

    def initialize
      @repository_requests = []
    end

    def repositories(access_token:, page:, per_page:)
      raise "unexpected access token" unless access_token == "current-access-token"
      raise "unexpected page size" unless per_page == 100

      repository = Github::Repository.new(
        id: page == 1 ? "101" : "202",
        node_id: page == 1 ? "R_101" : "R_202",
        owner: "Acme",
        name: page == 1 ? "First" : "Second",
        full_name: page == 1 ? "Acme/First" : "Acme/Second",
        default_branch: "main",
        private: true,
        archived: false,
        disabled: false,
        html_url: page == 1 ? "https://github.com/Acme/First" : "https://github.com/Acme/Second"
      )
      Github::RepositoryPage.new(
        repositories: [ repository ],
        page: page,
        next_page: page == 1 ? 2 : nil,
        previous_page: page == 2 ? 1 : nil
      )
    end

    def repository(access_token:, id:)
      raise "unexpected access token" unless access_token == "current-access-token"

      @repository_requests << id
      Github::Repository.new(
        id: "202",
        node_id: "R_202",
        owner: "Acme",
        name: "Second",
        full_name: "Acme/Second",
        default_branch: "main",
        private: true,
        archived: true,
        disabled: false,
        html_url: "https://github.com/Acme/Second"
      )
    end
  end

  class FailingRevocationGithubClient
    attr_reader :revoked_token

    def revoke_token(access_token:)
      @revoked_token = access_token
      raise Github::Unavailable, "github_unavailable"
    end
  end

  class InaccessibleRepositoryGithubClient
    def repository(access_token:, id:)
      raise "unexpected access token" unless access_token == "current-access-token"
      raise "unexpected repository" unless id == "202"

      raise Github::RepositoryUnavailable, "provider-body-with-current-access-token"
    end
  end

  setup do
    @organization, @user, = create_foundation_records
    ActionController::Base.allow_forgery_protection = true
    Rails.cache.clear
  end

  teardown do
    ActionController::Base.allow_forgery_protection = false
  end

  test "an administrator starts a GitHub connection with one-time state and PKCE" do
    sign_in
    github = Github::Client.new(client_id: "client-id", client_secret: "client-secret")

    with_github_client(github) do
      post github_connection_oauth_start_path, params: {
        authenticity_token: form_token,
        return_to: projects_path
      }
    end

    assert_response :redirect
    authorization_uri = URI.parse(response.location)
    authorization_query = Rack::Utils.parse_query(authorization_uri.query)
    assert_equal "github.com", authorization_uri.host
    assert_equal "S256", authorization_query.fetch("code_challenge_method")
    assert_match(/\A[A-Za-z0-9_-]{43}\z/, authorization_query.fetch("code_challenge"))
    assert_match(/\A[0-9a-f]{64}\z/, GithubOauthAttempt.last.state_digest)
    assert_equal projects_path, GithubOauthAttempt.last.return_to
    raw_verifier = ActiveRecord::Base.connection.select_value(<<~SQL)
      SELECT code_verifier FROM github_oauth_attempts WHERE id = #{GithubOauthAttempt.last.id}
    SQL
    assert_not_includes raw_verifier, GithubOauthAttempt.last.code_verifier
  end

  test "GitHub connection does not start when OAuth credentials are not configured" do
    sign_in
    github = Github::Client.new(client_id: nil, client_secret: nil)

    with_github_client(github) do
      post github_connection_oauth_start_path, params: {
        authenticity_token: form_token,
        return_to: projects_path
      }
    end

    assert_redirected_to github_connection_path
    assert_equal "GitHub OAuth is not configured.", flash[:alert]
    assert_empty GithubOauthAttempt.where(organization: @organization)
  end

  test "an unsafe OAuth return target is replaced with a local allowlisted path" do
    sign_in
    github = Github::Client.new(client_id: "client-id", client_secret: "client-secret")

    with_github_client(github) do
      post github_connection_oauth_start_path, params: {
        authenticity_token: form_token,
        return_to: "https://attacker.example/steal"
      }
    end

    assert_response :redirect
    assert_equal "github.com", URI.parse(response.location).host
    assert_equal projects_path, GithubOauthAttempt.last.return_to
  end

  test "an administrator completes OAuth once and credentials are encrypted" do
    sign_in
    with_github_client(Github::Client.new(client_id: "client-id", client_secret: "client-secret")) do
      post github_connection_oauth_start_path, params: {
        authenticity_token: form_token,
        return_to: projects_path
      }
    end
    state = Rack::Utils.parse_query(URI.parse(response.location).query).fetch("state")
    github = SuccessfulGithubClient.new

    with_github_client(github) do
      get github_connection_oauth_callback_path, params: { code: "temporary-code", state: state }
    end

    assert_redirected_to projects_path
    connection = GithubConnection.find_by!(organization: @organization)
    assert_equal "4242", connection.account_id
    assert_equal "octocat", connection.account_login
    assert_equal "github-access-secret", connection.access_token
    assert_equal "github-refresh-secret", connection.refresh_token
    assert_equal %w[read:user repo], connection.scopes
    assert_equal 1, github.exchanges.length
    assert_equal "temporary-code", github.exchanges.first.fetch(:code)
    assert_match(/\A[A-Za-z0-9_-]{64}\z/, github.exchanges.first.fetch(:code_verifier))

    raw_tokens = ActiveRecord::Base.connection.select_one(<<~SQL)
      SELECT access_token, refresh_token FROM github_connections WHERE id = #{connection.id}
    SQL
    assert_not_includes raw_tokens.fetch("access_token"), "github-access-secret"
    assert_not_includes raw_tokens.fetch("refresh_token"), "github-refresh-secret"

    with_github_client(github) do
      get github_connection_oauth_callback_path, params: { code: "replayed-code", state: state }
    end

    assert_redirected_to github_connection_path
    assert_equal 1, github.exchanges.length
  end

  test "a callback cannot cross organizations or browser sessions" do
    sign_in
    csrf_token = form_token
    with_github_client(Github::Client.new(client_id: "client-id", client_secret: "client-secret")) do
      post github_connection_oauth_start_path, params: {
        authenticity_token: csrf_token,
        return_to: projects_path
      }
    end
    state = Rack::Utils.parse_query(URI.parse(response.location).query).fetch("state")

    delete session_path, params: { authenticity_token: csrf_token }
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    Membership.create!(organization: other_organization, user: @user, role: "admin")
    OrganizationStatus.create!(organization: other_organization, state: "idle", detail: "Private")
    sign_in_to(organization: other_organization)
    github = SuccessfulGithubClient.new

    with_github_client(github) do
      get github_connection_oauth_callback_path, params: { code: "temporary-code", state: state }
    end

    assert_redirected_to github_connection_path
    assert_empty GithubConnection.where(organization: [ @organization, other_organization ])
    assert_empty github.exchanges
  end

  test "losing administrator membership prevents completing OAuth" do
    sign_in
    with_github_client(Github::Client.new(client_id: "client-id", client_secret: "client-secret")) do
      post github_connection_oauth_start_path, params: {
        authenticity_token: form_token,
        return_to: projects_path
      }
    end
    state = Rack::Utils.parse_query(URI.parse(response.location).query).fetch("state")
    Membership.find_by!(organization: @organization, user: @user).update!(role: "member")
    github = SuccessfulGithubClient.new

    with_github_client(github) do
      get github_connection_oauth_callback_path, params: { code: "temporary-code", state: state }
    end

    assert_response :forbidden
    assert_empty GithubConnection.where(organization: @organization)
    assert_empty github.exchanges
  end

  test "an administrator browses every repository page and creates a revalidated project" do
    sign_in
    connect_github
    github = RepositoryGithubClient.new

    with_github_client(github) do
      get github_repositories_path, params: { page: 1 }
      assert_response :success
      assert_select "[data-testid='repository']", text: /Acme\/First/
      assert_select "a[href='#{github_repositories_path(page: 2)}']", text: "Next"

      get github_repositories_path, params: { page: 2 }
      assert_response :success
      assert_select "[data-testid='repository']", text: /Acme\/Second/
      assert_select "a[href='#{github_repositories_path(page: 1)}']", text: "Previous"

      post projects_path, params: {
        authenticity_token: form_token,
        project: { repository_id: "202" }
      }
    end

    project = Project.find_by!(organization: @organization)
    assert_redirected_to project_path(project)
    follow_redirect!
    assert_select "h1", text: "Second"
    assert_select "[data-testid='repository-binding']", text: /Acme\/Second/
    assert_equal [ "202" ], github.repository_requests
    assert_equal "acme/second", project.repository_binding.normalized_full_name
    assert_equal "202", project.repository_binding.provider_repository_id
    assert project.repository_binding.archived
  end

  test "disconnect remains locally effective when GitHub revocation fails" do
    sign_in
    connect_github
    github = FailingRevocationGithubClient.new

    with_github_client(github) do
      delete github_connection_path, params: { authenticity_token: form_token }
    end

    assert_redirected_to github_connection_path
    connection = GithubConnection.find_by!(organization: @organization)
    assert_not connection.usable?
    assert_not_nil connection.revoked_at
    assert_not_nil connection.revocation_attempted_at
    assert_equal "github_unavailable", connection.revocation_error_code
    assert_equal "current-access-token", github.revoked_token
    assert_nil connection.access_token
    assert_nil connection.refresh_token
  end

  test "a member cannot administer the connection, repositories, or projects" do
    sign_in
    connect_github
    Membership.find_by!(organization: @organization, user: @user).update!(role: "member")
    token = form_token

    post github_connection_oauth_start_path, params: { authenticity_token: token }
    assert_response :forbidden
    get github_repositories_path
    assert_response :forbidden
    post projects_path, params: {
      authenticity_token: token,
      project: { repository_id: "202" }
    }
    assert_response :forbidden
    delete github_connection_path, params: { authenticity_token: token }
    assert_response :forbidden

    assert_empty Project.where(organization: @organization)
    assert GithubConnection.find_by!(organization: @organization).usable?
  end

  test "the same repository cannot create two projects in an organization" do
    sign_in
    connect_github
    github = RepositoryGithubClient.new
    token = form_token

    with_github_client(github) do
      2.times do
        post projects_path, params: {
          authenticity_token: token,
          project: { repository_id: "202" }
        }
      end
    end

    assert_equal 1, Project.where(organization: @organization).count
    assert_redirected_to github_repositories_path
    assert_equal "That repository already has a write-enabled project. Choose observation only to create another project.", flash[:alert]
  end

  test "observation projects may share a repository with an existing writer" do
    sign_in
    connect_github
    token = form_token
    with_github_client(RepositoryGithubClient.new) do
      %w[supervised observation_only observation_only].each do |mode|
        post projects_path, params: { authenticity_token: token, project: { repository_id: "202", development_mode: mode } }
        assert_response :redirect
      end
    end
    assert_equal 3, Project.where(organization: @organization).count
    assert_equal 1, Project.where(organization: @organization).where.not(writable_repository_id: nil).count
  end

  test "project creation fails safely when current repository access cannot be confirmed" do
    sign_in
    connect_github
    token = form_token

    with_github_client(InaccessibleRepositoryGithubClient.new) do
      post projects_path, params: {
        authenticity_token: token,
        project: { repository_id: "202" }
      }
    end

    assert_redirected_to github_repositories_path
    assert_empty Project.where(organization: @organization)
    assert_equal "Dirigent could not confirm current access to that repository. Reconnect GitHub or choose another repository.",
      flash[:alert]
    assert_not_includes flash[:alert], "current-access-token"
  end

  test "an expired connection without a refresh credential becomes unusable" do
    sign_in
    connect_github
    connection = GithubConnection.find_by!(organization: @organization)
    connection.update!(refresh_token: nil, access_token_expires_at: 30.seconds.from_now)

    with_github_client(RepositoryGithubClient.new) { get github_repositories_path }

    assert_redirected_to github_connection_path
    assert_not connection.reload.usable?
    assert_equal "github_refresh_unavailable", connection.last_error_code
  end

  test "project identifiers and repository browsing stay in the current organization" do
    sign_in
    csrf_token = form_token
    connect_github
    github = RepositoryGithubClient.new
    project = Projects::Create.call(
      actor: @user,
      organization: @organization,
      provider_repository_id: "202",
      client: github
    )
    assert_equal "automatic", project.development_mode

    delete session_path, params: { authenticity_token: csrf_token }
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    Membership.create!(organization: other_organization, user: @user, role: "admin")
    OrganizationStatus.create!(organization: other_organization, state: "idle", detail: "Private")
    sign_in_to(organization: other_organization)

    get project_path(project)
    assert_response :not_found
    with_github_client(github) { get github_repositories_path }
    assert_redirected_to github_connection_path
    assert_equal [ "202" ], github.repository_requests
  end

  private

  def sign_in
    sign_in_to(organization: @organization)
  end

  def sign_in_to(organization:)
    get sign_in_path
    post session_path, params: {
      authenticity_token: form_token,
      email_address: @user.email_address,
      password: "correct horse battery staple",
      organization_slug: organization.slug
    }
    follow_redirect!
  end

  def form_token
    document = Nokogiri::HTML(response.body)
    document.at_css("meta[name='csrf-token']")&.[]("content") ||
      document.at_css("input[name='authenticity_token']")["value"]
  end

  def with_github_client(client)
    Github.client = client
    yield
  ensure
    Github.reset_client!
  end


  def connect_github
    GithubConnection.connect!(
      organization: @organization,
      actor: @user,
      account: Github::User.new(id: "4242", login: "octocat"),
      token: Github::Token.new(
        access_token: "current-access-token",
        refresh_token: "current-refresh-token",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[read:user repo]
      )
    )
  end
end
