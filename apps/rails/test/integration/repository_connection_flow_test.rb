require "test_helper"

# `dirigent setup` connects a checkout to its project with the machine login,
# without a browser.
class RepositoryConnectionFlowTest < ActionDispatch::IntegrationTest
  INSTALL_URL = "https://github.com/apps/dirigent-test/installations/new".freeze

  class FakeGithub
    attr_accessor :installed, :permission_accepted, :write_accepted, :on_lookup
    attr_reader :visible, :minted, :revoked, :lookups

    def initialize
      @visible = Hash.new { |hash, key| hash[key] = [] }
      @installed = true
      @permission_accepted = true
      @write_accepted = true
      @minted = []
      @revoked = []
      @lookups = 0
    end

    def repository_by_name(access_token:, full_name:)
      @lookups += 1
      raise Github::RepositoryUnavailable, "github_repository_unavailable" unless visible[access_token].include?(full_name)
      remote = Github::Repository.new(id: "4#{full_name.length}", node_id: "R_1", owner: full_name.split("/").first.capitalize,
        name: full_name.split("/").last, full_name: full_name.split("/").map(&:capitalize).join("/"), default_branch: "main",
        private: true, archived: false, disabled: false, html_url: "https://github.com/#{full_name}")
      on_lookup&.call(remote)
      remote
    end

    def repository_installation_id(repository:)
      raise Github::PermissionDenied, "github_app_not_installed" unless installed
      "9001"
    end

    def installation_token(installation_id:, repository_id:, permissions:)
      raise Github::Rejected.new("github_request_rejected", status: 422, reason: "permissions not granted") unless permission_accepted
      writes = permissions == Github::ControllerAuthorization::PERMISSIONS
      raise Github::Rejected.new("github_request_rejected", status: 422, reason: "permissions not granted") if writes && !write_accepted
      @minted << [ installation_id, repository_id, permissions ]
      Github::InstallationToken.new(access_token: writes ? "ghs_write_probe" : "ghs_probe", expires_at: 1.hour.from_now, permissions: permissions, repository_id: repository_id)
    end

    def revoke_installation_token(access_token:)
      @revoked << access_token
    end

    def app_installation_url
      INSTALL_URL
    end
  end

  setup do
    @organization, @user, = create_foundation_records
    @issued = issue_machine_login(@user)
    @previous_client = Github.client
    Github.client = @github = FakeGithub.new
  end

  teardown { Github.client = @previous_client }

  test "a repository bound to one project connects to it and checks the GitHub App" do
    project = bound_project(@organization, "acme/widget")
    assert_no_difference "Project.count" do
      connect("acme/widget")
    end
    assert_response :ok
    assert_equal "connected", response.parsed_body.fetch("status")
    assert_equal({ "id" => project.id, "name" => project.name, "created" => false,
      "organization" => { "id" => @organization.id, "name" => @organization.name, "slug" => @organization.slug },
      "repository" => "acme/widget", "development_mode" => "supervised" }, response.parsed_body.fetch("project"))
    repository_id = project.repository_binding.provider_repository_id
    assert_equal [ [ "9001", repository_id, Github::ReadAuthorization::PERMISSIONS ],
      [ "9001", repository_id, Github::ControllerAuthorization::PERMISSIONS ] ], @github.minted
    assert_equal [ "ghs_probe", "ghs_write_probe" ], @github.revoked
    assert_equal 0, @github.lookups
    assert_not_includes response.body, "ghs_probe"
    assert_not_includes response.body, "ghs_write_probe"
  end

  test "a new project is checked for write access and every probe token is revoked" do
    connect_github(@organization, "acme-token")
    @github.visible["acme-token"] << "acme/fresh"
    connect("acme/fresh")
    assert_response :ok
    assert_equal [ Github::ReadAuthorization::PERMISSIONS, Github::ControllerAuthorization::PERMISSIONS ], @github.minted.map(&:last)
    assert_equal [ "ghs_probe", "ghs_write_probe" ], @github.revoked
  end

  test "a repository whose GitHub App grants reading but not writing is refused unless its project only observes" do
    connect_github(@organization, "acme-token")
    @github.visible["acme-token"] << "acme/fresh"
    @github.write_accepted = false
    assert_no_difference [ "Project.count", "RepositoryBinding.count" ] do
      connect("acme/fresh")
    end
    assert_write_access_required("Acme", "acme/fresh")
    assert_equal [ "ghs_probe" ], @github.revoked

    bound_project(@organization, "acme/bound", mode: "automatic")
    connect("acme/bound")
    assert_write_access_required("Acme", "acme/bound")

    observed = bound_project(@organization, "acme/observed", mode: "observation_only")
    @github.minted.clear
    @github.revoked.clear
    connect("acme/observed")
    assert_response :ok
    assert_equal observed.id, response.parsed_body.dig("project", "id")
    assert_equal [ [ "9001", observed.repository_binding.provider_repository_id, Github::ReadAuthorization::PERMISSIONS ] ], @github.minted
    assert_equal [ "ghs_probe" ], @github.revoked
  end

  test "a repository without a project gets one in the organization whose GitHub connection sees it" do
    connect_github(@organization, "acme-token")
    @github.visible["acme-token"] << "acme/fresh"
    transactions = ActiveRecord::Base.connection.open_transactions
    @github.on_lookup = ->(_) { assert_equal transactions, ActiveRecord::Base.connection.open_transactions }
    assert_difference [ "Project.count", "RepositoryBinding.count" ], 1 do
      connect("acme/fresh")
    end
    assert_response :ok
    created = response.parsed_body.fetch("project")
    assert created.fetch("created")
    assert_equal "acme/fresh", created.fetch("repository")
    assert_equal "automatic", created.fetch("development_mode")
    project = Project.find(created.fetch("id"))
    assert_equal @user, project.created_by
    assert_equal @organization, project.organization

    assert_no_difference "Project.count" do
      connect("acme/fresh")
    end
    assert_equal({ "created" => false, "id" => project.id }, response.parsed_body.fetch("project").slice("created", "id"))
  end

  test "a project created while GitHub answered is reused instead of duplicated" do
    connect_github(@organization, "acme-token")
    @github.visible["acme-token"] << "acme/racing"
    winner = nil
    @github.on_lookup = lambda do |remote|
      winner ||= Projects::Create.call(actor: @user, organization: @organization, provider_repository_id: remote.id, repository: remote)
    end
    assert_difference "Project.count", 1 do
      connect("acme/racing")
    end
    assert_equal winner.id, response.parsed_body.dig("project", "id")
  end

  test "several bound projects or several seeing organizations are listed as choices and chosen explicitly" do
    other, = create_foundation_records(email: "second@example.com", slug: "beta")
    Membership.create!(organization: other, user: @user, role: "admin")
    first = bound_project(@organization, "acme/shared")
    second = bound_project(other, "acme/shared", mode: "observation_only")
    connect("acme/shared")
    assert_response :ok
    assert_equal "choice_required", response.parsed_body.fetch("status")
    assert_equal [ [ @organization.slug, first.id ], [ "beta", second.id ] ],
      response.parsed_body.fetch("choices").map { |choice| [ choice.dig("organization", "slug"), choice.fetch("project_id") ] }
    assert_empty @github.minted

    connect("acme/shared", project_id: second.id)
    assert_equal second.id, response.parsed_body.dig("project", "id")
    connect("acme/shared", organization: "beta")
    assert_equal second.id, response.parsed_body.dig("project", "id")

    connect_github(@organization, "acme-token")
    connect_github(other, "beta-token")
    @github.visible["acme-token"] << "acme/new"
    @github.visible["beta-token"] << "acme/new"
    assert_no_difference "Project.count" do
      connect("acme/new")
    end
    assert_equal "choice_required", response.parsed_body.fetch("status")
    assert_equal [ [ @organization.slug, nil ], [ "beta", nil ] ],
      response.parsed_body.fetch("choices").map { |choice| [ choice.dig("organization", "slug"), choice["project_id"] ] }
    assert_difference "other.projects.count", 1 do
      connect("acme/new", organization: "beta")
    end
    assert response.parsed_body.dig("project", "created")
  end

  test "a chosen project must be administered and bound to the repository" do
    stranger_organization, stranger, = create_foundation_records(email: "stranger@example.com", slug: "stranger")
    foreign = bound_project(stranger_organization, "acme/widget", actor: stranger)
    connect("acme/widget", project_id: foreign.id)
    assert_response :forbidden
    assert_match(/does not administer the workspace that owns project #{foreign.id}/, response.parsed_body.dig("error", "message"))
    assert_no_match(/Stranger/, response.parsed_body.dig("error", "message"))

    unrelated = bound_project(@organization, "acme/other")
    connect("acme/widget", project_id: unrelated.id)
    assert_response :conflict
    assert_match(/not bound to acme\/widget/, response.parsed_body.dig("error", "message"))

    connect("acme/widget", project_id: 999_999)
    assert_response :not_found
    connect("acme/widget", organization: "stranger")
    assert_response :not_found
  end

  test "an organization without a GitHub connection is named with the link to connect it" do
    connect("acme/widget")
    assert_response :unprocessable_content
    error = response.parsed_body.fetch("error")
    assert_equal "github_connection_required", error.fetch("code")
    assert_includes error.fetch("message"), @organization.name
    assert_equal "http://www.example.com/integrations/github", error.fetch("action_url")
    assert_equal false, error.fetch("retryable")
  end

  test "a repository the GitHub App cannot reach names the account and gives the installation link" do
    connect_github(@organization, "acme-token")
    connect("acme/hidden")
    assert_app_required("acme")

    @github.visible["acme-token"] << "acme/fresh"
    @github.installed = false
    assert_no_difference "Project.count" do
      connect("acme/fresh")
    end
    assert_app_required("Acme")

    @github.installed = true
    @github.permission_accepted = false
    assert_no_difference "Project.count" do
      connect("acme/fresh")
    end
    assert_app_required("Acme")

    bound_project(@organization, "acme/bound")
    connect("acme/bound")
    assert_app_required("Acme")
  end

  test "an account without administered workspaces, a signed out login and another protocol are refused" do
    Membership.find_by!(user: @user, organization: @organization).update!(role: "member")
    connect("acme/widget")
    assert_response :forbidden
    assert_match(/administers no workspace/, response.parsed_body.dig("error", "message"))

    @issued.login.revoke!
    connect("acme/widget")
    assert_response :unauthorized
    assert_match(/run `dirigent login`/, response.parsed_body.dig("error", "message"))

    @issued = issue_machine_login(@user)
    connect("acme/widget", protocol_version: "2026-11-12")
    assert_response :bad_request
    connect("Acme/Widget")
    assert_response :bad_request
  end

  private

  def assert_app_required(account)
    assert_response :unprocessable_content
    error = response.parsed_body.fetch("error")
    assert_equal "github_app_required", error.fetch("code")
    assert_includes error.fetch("message"), "installed for #{account}"
    assert_equal INSTALL_URL, error.fetch("action_url")
  end

  def assert_write_access_required(account, repository)
    assert_response :unprocessable_content
    error = response.parsed_body.fetch("error")
    assert_equal "github_app_required", error.fetch("code")
    assert_includes error.fetch("message"), "installed for #{account} lacks write access to #{repository}"
    assert_equal INSTALL_URL, error.fetch("action_url")
    assert_equal false, error.fetch("retryable")
  end

  def connect(repository, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, **choice)
    post "/worker/v1/repository-connections", params: { protocol_version: protocol_version, repository: repository, **choice }.to_json,
      headers: { "Authorization" => "Bearer #{@issued.plaintext}", "Content-Type" => "application/json" }
  end

  def connect_github(organization, token)
    GithubConnection.connect!(organization: organization, actor: @user, account: Github::User.new(id: token, login: token),
      token: Github::Token.new(access_token: token, refresh_token: nil, access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: nil, scopes: %w[repo]))
  end

  def bound_project(organization, repository, mode: "supervised", actor: @user)
    owner, name = repository.split("/")
    project = Project.create!(organization: organization, created_by: actor, name: name.capitalize, development_mode: mode)
    project.create_repository_binding!(organization: organization, provider_repository_id: (1000 + Project.count).to_s, owner: owner.capitalize,
      name: name, full_name: "#{owner.capitalize}/#{name}", default_branch: "main", private: true, html_url: "https://github.com/#{repository}")
    project
  end
end
