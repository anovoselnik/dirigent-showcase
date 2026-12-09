require "test_helper"

class DiscordConnectionFlowTest < ActionDispatch::IntegrationTest
  class SuccessfulDiscordClient
    attr_reader :exchanges

    def initialize
      @exchanges = []
    end

    def exchange_code(code:, redirect_uri:)
      @exchanges << { code: code, redirect_uri: redirect_uri }
      Discord::Token.new(
        access_token: "discord-access-secret",
        refresh_token: "discord-refresh-secret",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[identify guilds]
      )
    end

    def user(access_token:)
      raise "unexpected access token" unless access_token == "discord-access-secret"

      Discord::User.new(id: "4242", username: "octocat")
    end
  end

  class DirectoryDiscordClient
    attr_reader :guild_requests, :channel_requests

    def initialize
      @guild_requests = []
      @channel_requests = []
    end

    def guilds(access_token:, after:, limit:)
      raise "unexpected access token" unless access_token == "discord-access-token"

      @guild_requests << { after: after, limit: limit }
      Discord::GuildPage.new(
        guilds: [ Discord::Guild.new(id: "guild-a", name: "Engineering") ],
        next_after: nil
      )
    end

    def channels(guild_id:)
      @channel_requests << guild_id
      [
        Discord::Channel.new(id: "voice", name: "Standup", type: 2, position: 1),
        Discord::Channel.new(id: "channel-a", name: "Deployments", type: 0, position: 2)
      ]
    end
  end

  class DeliveryDiscordClient
    attr_reader :channel_ids

    def initialize
      @channel_ids = []
    end

    def send_message(channel_id:, content:)
      intent = NotificationIntent.order(:created_at).last
      raise "intent was not durable before delivery" unless intent&.pending?
      raise "unexpected test content" unless content == "Dirigent test notification for acme/first."

      @channel_ids << channel_id
      Discord::Message.new(id: "message-4242")
    end
  end

  class FailingRevocationDiscordClient
    attr_reader :revoked_token

    def revoke_token(access_token:)
      @revoked_token = access_token
      raise Discord::Unavailable, "provider-body-with-discord-access-token"
    end
  end

  class RefreshingDirectoryDiscordClient < DirectoryDiscordClient
    attr_reader :refresh_tokens

    def initialize
      super
      @refresh_tokens = []
    end

    def refresh_token(refresh_token:)
      @refresh_tokens << refresh_token
      Discord::Token.new(
        access_token: "discord-access-token-new",
        refresh_token: "discord-refresh-token-new",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[identify guilds]
      )
    end

    def guilds(access_token:, after:, limit:)
      raise "stale access token was used" unless access_token == "discord-access-token-new"

      super(access_token: "discord-access-token", after: after, limit: limit)
    end
  end

  class FailingDeliveryDiscordClient
    def initialize(error)
      @error = error
    end

    def send_message(channel_id:, content:)
      raise @error
    end
  end

  class PaginatedDirectoryDiscordClient
    attr_reader :guild_requests

    def initialize
      @guild_requests = []
    end

    def guilds(access_token:, after:, limit:)
      raise "unexpected access token" unless access_token == "discord-access-token"

      @guild_requests << { after: after, limit: limit }
      if after.nil?
        Discord::GuildPage.new(
          guilds: [ Discord::Guild.new(id: "guild-a", name: "Engineering") ],
          next_after: "guild-a"
        )
      else
        Discord::GuildPage.new(
          guilds: [ Discord::Guild.new(id: "guild-b", name: "Operations") ],
          next_after: nil
        )
      end
    end
  end

  class MissingBotDiscordClient < DirectoryDiscordClient
    def channels(guild_id:)
      raise Discord::BotNotInstalled, "discord_bot_not_installed"
    end

    def bot_invite_url
      "https://discord.com/oauth2/authorize?client_id=bot-client-id&scope=bot"
    end
  end

  setup do
    @organization, @user, = create_foundation_records
    ActionController::Base.allow_forgery_protection = true
    Rails.cache.clear
  end

  teardown do
    ActionController::Base.allow_forgery_protection = false
    Rails.cache.clear
    Discord.reset_client! if defined?(Discord)
  end

  test "an administrator completes Discord OAuth once and credentials are encrypted" do
    sign_in
    Discord.client = Discord::Client.new(client_id: "client-id", client_secret: "client-secret")
    post discord_connection_oauth_start_path, params: {
      authenticity_token: form_token,
      return_to: discord_connection_path
    }
    state = Rack::Utils.parse_query(URI.parse(response.location).query).fetch("state")
    discord = SuccessfulDiscordClient.new

    Discord.client = discord
    get discord_connection_oauth_callback_path, params: { code: "temporary-code", state: state }

    assert_redirected_to discord_connection_path
    connection = DiscordConnection.find_by!(organization: @organization)
    assert_equal "4242", connection.account_id
    assert_equal "octocat", connection.account_username
    assert_equal "discord-access-secret", connection.access_token
    assert_equal "discord-refresh-secret", connection.refresh_token
    assert_equal %w[identify guilds], connection.scopes
    assert_equal @user, connection.connected_by
    assert_nil connection.revoked_at
    assert_equal 1, discord.exchanges.length

    raw_tokens = ActiveRecord::Base.connection.select_one(<<~SQL)
      SELECT access_token, refresh_token FROM discord_connections WHERE id = #{connection.id}
    SQL
    assert_not_includes raw_tokens.fetch("access_token"), "discord-access-secret"
    assert_not_includes raw_tokens.fetch("refresh_token"), "discord-refresh-secret"

    get discord_connection_oauth_callback_path, params: { code: "replayed-code", state: state }

    assert_redirected_to discord_connection_path
    assert_equal 1, discord.exchanges.length
  end

  test "an administrator configures independent project targets from Discord discovery" do
    sign_in
    connect_discord
    first_project = create_project(name: "First", repository_id: "101")
    second_project = create_project(name: "Second", repository_id: "202")
    discord = DirectoryDiscordClient.new
    Discord.client = discord

    get edit_project_discord_notification_target_path(first_project), params: { guild_id: "guild-a" }

    assert_response :success
    assert_select "label[for='discord_notification_target_guild_id']", text: "Discord server"
    assert_select "label[for='discord_notification_target_channel_id']", text: "Channel"
    assert_select "option[value='channel-a']", text: "Deployments"
    assert_select "option[value='voice']", count: 0

    put project_discord_notification_target_path(first_project), params: {
      authenticity_token: form_token,
      discord_notification_target: { guild_id: "guild-a", channel_id: "channel-a" }
    }

    assert_redirected_to project_path(first_project, tab: "notifications")
    target = first_project.reload.discord_notification_target
    assert_equal "Engineering", target.guild_name
    assert_equal "Deployments", target.channel_name
    assert_nil second_project.reload.discord_notification_target
    assert_equal @organization, target.organization
    assert_equal "4242", target.connected_account_id
  end

  test "testing a project target records durable intent before provider delivery" do
    sign_in
    connection = connect_discord
    project = create_project(name: "First", repository_id: "101")
    target = DiscordNotificationTarget.configure!(
      project: project,
      connection: connection,
      guild: Discord::Guild.new(id: "guild-a", name: "Engineering"),
      channel: Discord::Channel.new(id: "channel-a", name: "Deployments", type: 0, position: 1)
    )
    discord = DeliveryDiscordClient.new
    Discord.client = discord

    post test_project_discord_notification_target_path(project), params: {
      authenticity_token: form_token
    }

    assert_redirected_to project_path(project, tab: "notifications")
    intent = NotificationIntent.find_by!(discord_notification_target: target)
    assert_equal "delivered", intent.state
    assert_equal "message-4242", intent.provider_message_id
    assert_not_nil intent.delivery_attempted_at
    assert_not_nil intent.completed_at
    assert_equal [ "channel-a" ], discord.channel_ids
  end

  test "disconnect remains locally effective when Discord revocation fails" do
    sign_in
    connect_discord
    discord = FailingRevocationDiscordClient.new
    Discord.client = discord

    delete discord_connection_path, params: { authenticity_token: form_token }

    assert_redirected_to discord_connection_path
    connection = DiscordConnection.find_by!(organization: @organization)
    assert_not connection.usable?
    assert_not_nil connection.revoked_at
    assert_not_nil connection.revocation_attempted_at
    assert_equal "discord_unavailable", connection.revocation_error_code
    assert_equal "discord-access-token", discord.revoked_token
    assert_nil connection.access_token
    assert_nil connection.refresh_token
    assert_not_includes flash[:alert], "discord-access-token"
  end

  test "directory discovery refreshes an expiring Discord credential under the connection lock" do
    sign_in
    connection = connect_discord
    connection.update!(access_token_expires_at: 30.seconds.from_now)
    project = create_project(name: "First", repository_id: "101")
    discord = RefreshingDirectoryDiscordClient.new
    Discord.client = discord

    get edit_project_discord_notification_target_path(project)

    assert_response :success
    assert_equal [ "discord-refresh-token" ], discord.refresh_tokens
    assert_equal "discord-access-token-new", connection.reload.access_token
    assert_equal "discord-refresh-token-new", connection.refresh_token
    assert connection.usable?
  end

  test "provider delivery failures are classified without retaining provider credentials" do
    sign_in
    csrf_token = form_token
    connection = connect_discord
    project = create_project(name: "First", repository_id: "101")
    DiscordNotificationTarget.configure!(
      project: project,
      connection: connection,
      guild: Discord::Guild.new(id: "guild-a", name: "Engineering"),
      channel: Discord::Channel.new(id: "channel-a", name: "Deployments", type: 0, position: 1)
    )
    failures = [
      [ Discord::AuthenticationRequired, "reconnect_required" ],
      [ Discord::BotNotInstalled, "missing_bot" ],
      [ Discord::PermissionDenied, "missing_permission" ],
      [ Discord::RateLimited, "rate_limited" ],
      [ Discord::Unavailable, "temporary_failure" ]
    ]

    failures.each do |error_class, expected_code|
      Discord.client = FailingDeliveryDiscordClient.new(
        error_class.new("provider-secret discord-access-token")
      )
      post test_project_discord_notification_target_path(project), params: {
        authenticity_token: csrf_token
      }

      assert_redirected_to project_path(project, tab: "notifications")
      intent = NotificationIntent.order(:created_at).last
      assert_equal "failed", intent.state
      assert_equal expected_code, intent.failure_code
      assert_not_includes intent.attributes.to_json, "discord-access-token"
      assert_not_includes flash[:alert], "discord-access-token"
    end
  end

  test "a reconnect-required test still records its failed delivery intent" do
    sign_in
    connection = connect_discord
    project = create_project(name: "First", repository_id: "101")
    target = DiscordNotificationTarget.configure!(
      project: project,
      connection: connection,
      guild: Discord::Guild.new(id: "guild-a", name: "Engineering"),
      channel: Discord::Channel.new(id: "channel-a", name: "Deployments", type: 0, position: 1)
    )
    connection.update!(revoked_at: Time.current, revoked_by: @user)

    post test_project_discord_notification_target_path(project), params: {
      authenticity_token: form_token
    }

    assert_redirected_to project_path(project, tab: "notifications")
    intent = NotificationIntent.find_by!(discord_notification_target: target)
    assert_equal "failed", intent.state
    assert_equal "reconnect_required", intent.failure_code
    assert_not_nil intent.completed_at
  end

  test "the dependent guild and channel form preserves an invalid selection accessibly" do
    sign_in
    connect_discord
    project = create_project(name: "First", repository_id: "101")
    Discord.client = DirectoryDiscordClient.new

    put project_discord_notification_target_path(project), params: {
      authenticity_token: form_token,
      discord_notification_target: { guild_id: "guild-a", channel_id: "missing-channel" }
    }

    assert_response :unprocessable_content
    assert_select "[role='alert']", text: /does not have permission/
    assert_select "select#discord_notification_target_guild_id" do
      assert_select "option[value='guild-a'][selected]", text: "Engineering"
    end
    assert_select "label[for='discord_notification_target_channel_id']", text: "Channel"
    assert_nil project.reload.discord_notification_target
  end

  test "guild selection can load its dependent channels without JavaScript" do
    sign_in
    connect_discord
    project = create_project(name: "First", repository_id: "101")
    Discord.client = DirectoryDiscordClient.new

    get edit_project_discord_notification_target_path(project)

    assert_response :success
    assert_select "form[action='#{edit_project_discord_notification_target_path(project)}'][method='get']" do
      assert_select "select#discord_notification_target_guild_id"
      assert_select "button[type='submit']", text: "Load channels"
    end

    get edit_project_discord_notification_target_path(project), params: { guild_id: "guild-a" }

    assert_response :success
    assert_select "form[action='#{project_discord_notification_target_path(project)}']" do
      assert_select "input[name='_method'][value='put']"
      assert_select "input[name='discord_notification_target[guild_id]'][value='guild-a']"
      assert_select "select#discord_notification_target_channel_id option[value='channel-a']", text: "Deployments"
    end
  end

  test "guild discovery follows bounded pages and reuses the short-lived tenant cache" do
    sign_in
    connect_discord
    project = create_project(name: "First", repository_id: "101")
    discord = PaginatedDirectoryDiscordClient.new
    Discord.client = discord

    2.times do
      get edit_project_discord_notification_target_path(project)
      assert_response :success
      assert_select "option[value='guild-a']", text: "Engineering"
      assert_select "option[value='guild-b']", text: "Operations"
    end

    assert_equal [
      { after: nil, limit: 100 },
      { after: "guild-a", limit: 100 }
    ], discord.guild_requests
  end

  test "missing bot discovery gives an administrator a safe installation action" do
    sign_in
    connect_discord
    project = create_project(name: "First", repository_id: "101")
    Discord.client = MissingBotDiscordClient.new

    get edit_project_discord_notification_target_path(project), params: { guild_id: "guild-a" }

    assert_response :unprocessable_content
    assert_select "[role='alert']", text: /Install the Dirigent bot/
    assert_select "a[href^='https://discord.com/oauth2/authorize?'][rel~='noopener']", text: "Install Dirigent bot"
  end

  test "a member cannot connect disconnect configure or test Discord" do
    sign_in
    connection = connect_discord
    project = create_project(name: "First", repository_id: "101")
    DiscordNotificationTarget.configure!(
      project: project,
      connection: connection,
      guild: Discord::Guild.new(id: "guild-a", name: "Engineering"),
      channel: Discord::Channel.new(id: "channel-a", name: "Deployments", type: 0, position: 1)
    )
    Membership.find_by!(organization: @organization, user: @user).update!(role: "member")
    token = form_token

    post discord_connection_oauth_start_path, params: { authenticity_token: token }
    assert_response :forbidden
    get edit_project_discord_notification_target_path(project)
    assert_response :forbidden
    put project_discord_notification_target_path(project), params: {
      authenticity_token: token,
      discord_notification_target: { guild_id: "guild-a", channel_id: "channel-a" }
    }
    assert_response :forbidden
    post test_project_discord_notification_target_path(project), params: { authenticity_token: token }
    assert_response :forbidden
    delete discord_connection_path, params: { authenticity_token: token }
    assert_response :forbidden

    assert connection.reload.usable?
    assert_empty NotificationIntent.where(project: project)
  end

  test "cross-tenant project identifiers are rejected before Discord discovery or delivery" do
    project = create_project(name: "First", repository_id: "101")
    other_organization = Organization.create!(name: "Elsewhere", slug: "elsewhere")
    other_user = User.create!(email_address: "elsewhere@example.com", password: "correct horse battery staple")
    Membership.create!(organization: other_organization, user: other_user, role: "admin")
    OrganizationStatus.create!(organization: other_organization, state: "idle", detail: "Private")
    sign_in_to(user: other_user, organization: other_organization)
    discord = DirectoryDiscordClient.new
    Discord.client = discord
    token = form_token

    get edit_project_discord_notification_target_path(project), params: { guild_id: "guild-a" }
    assert_response :not_found
    put project_discord_notification_target_path(project), params: {
      authenticity_token: token,
      discord_notification_target: { guild_id: "guild-a", channel_id: "channel-a" }
    }
    assert_response :not_found
    post test_project_discord_notification_target_path(project), params: { authenticity_token: token }
    assert_response :not_found

    assert_empty discord.guild_requests
    assert_empty discord.channel_requests
    assert_empty NotificationIntent.where(project: project)
  end

  test "a project page shows its own Discord target and test action" do
    sign_in
    connection = connect_discord
    project = create_project(name: "First", repository_id: "101")
    DiscordNotificationTarget.configure!(
      project: project,
      connection: connection,
      guild: Discord::Guild.new(id: "guild-a", name: "Engineering"),
      channel: Discord::Channel.new(id: "channel-a", name: "Deployments", type: 0, position: 1)
    )

    get project_path(project, tab: "notifications")

    assert_response :success
    assert_select "[data-testid='discord-notification-target']", text: /Engineering/
    assert_select "[data-testid='discord-notification-target']", text: /Deployments/
    assert_select "a[href='#{edit_project_discord_notification_target_path(project)}']", text: "Change Discord target"
    assert_select "form[action='#{test_project_discord_notification_target_path(project)}'] button", text: "Send test notification"
  end

  private

  def sign_in
    sign_in_to(user: @user, organization: @organization)
  end

  def sign_in_to(user:, organization:)
    get sign_in_path
    post session_path, params: {
      authenticity_token: form_token,
      email_address: user.email_address,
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


  def connect_discord
    DiscordConnection.connect!(
      organization: @organization,
      actor: @user,
      account: Discord::User.new(id: "4242", username: "octocat"),
      token: Discord::Token.new(
        access_token: "discord-access-token",
        refresh_token: "discord-refresh-token",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[identify guilds]
      )
    )
  end

  def create_project(name:, repository_id:)
    project = Project.create!(organization: @organization, created_by: @user, name: name)
    RepositoryBinding.create!(
      organization: @organization,
      project: project,
      provider_repository_id: repository_id,
      owner: "acme",
      name: name.downcase,
      full_name: "acme/#{name.downcase}",
      default_branch: "main",
      private: true,
      archived: false,
      disabled: false,
      html_url: "https://github.com/acme/#{name.downcase}"
    )
    project
  end
end
