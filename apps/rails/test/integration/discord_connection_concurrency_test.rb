require "test_helper"

class DiscordConnectionConcurrencyTest < ActiveSupport::TestCase
  self.use_transactional_tests = false

  class SlowRefreshingDiscordClient
    attr_reader :calls, :entered, :release

    def initialize
      @calls = 0
      @mutex = Mutex.new
      @entered = Queue.new
      @release = Queue.new
    end

    def refresh_token(refresh_token:)
      raise "unexpected refresh token" unless refresh_token == "old-discord-refresh"

      call_number = @mutex.synchronize { @calls += 1 }
      if call_number == 1
        entered << true
        release.pop
      end
      Discord::Token.new(
        access_token: "new-discord-access-#{call_number}",
        refresh_token: "new-discord-refresh-#{call_number}",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[identify guilds]
      )
    end
  end

  class SlowRevocationDiscordClient
    attr_reader :entered, :release

    def initialize
      @entered = Queue.new
      @release = Queue.new
    end

    def revoke_token(access_token:)
      raise "unexpected access token" unless access_token == "old-discord-access"

      entered << true
      release.pop
      true
    end
  end

  setup do
    clear_records
    organization, user, = create_foundation_records(email: "discord-race@example.com", slug: "discord-race")
    @connection = DiscordConnection.connect!(
      organization: organization,
      actor: user,
      account: Discord::User.new(id: "4343", username: "octodiscord"),
      token: Discord::Token.new(
        access_token: "old-discord-access",
        refresh_token: "old-discord-refresh",
        access_token_expires_at: 30.seconds.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[identify guilds]
      )
    )
  end

  teardown { clear_records }

  test "concurrent access coalesces Discord refresh" do
    discord = SlowRefreshingDiscordClient.new
    results = Queue.new
    failures = Queue.new
    threads = 2.times.map do
      Thread.new do
        connection = DiscordConnection.find(@connection.id)
        results << Discord::ConnectionAccess.call(connection: connection, client: discord)
      rescue StandardError => error
        failures << error
      ensure
        ActiveRecord::Base.connection_handler.clear_active_connections!
      end
    end

    discord.entered.pop(timeout: 2)
    discord.release << true
    threads.each(&:join)

    assert_empty failures
    assert_equal 1, discord.calls
    assert_equal [ "new-discord-access-1", "new-discord-access-1" ], 2.times.map { results.pop }.sort
    assert_equal "new-discord-refresh-1", @connection.reload.refresh_token
  end

  test "a stale Discord disconnect cannot clear a newer reconnect" do
    discord = SlowRevocationDiscordClient.new
    failure = Queue.new
    disconnect = Thread.new do
      Discord::Disconnect.call(actor: @connection.connected_by, connection: @connection, client: discord)
    rescue StandardError => error
      failure << error
    ensure
      ActiveRecord::Base.connection_handler.clear_active_connections!
    end

    discord.entered.pop(timeout: 2)
    DiscordConnection.connect!(
      organization: @connection.organization,
      actor: @connection.connected_by,
      account: Discord::User.new(id: "4343", username: "octodiscord-new"),
      token: Discord::Token.new(
        access_token: "new-discord-access",
        refresh_token: "new-discord-refresh",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[identify guilds]
      )
    )
    discord.release << true
    disconnect.join

    assert_empty failure
    assert_equal "new-discord-access", @connection.reload.access_token
    assert_equal "new-discord-refresh", @connection.refresh_token
    assert_equal "octodiscord-new", @connection.account_username
    assert_predicate @connection, :usable?
  end

  private

  def clear_records
    Publication.delete_all
    TaskAttempt.delete_all
    Task.delete_all
    DiscordOauthAttempt.delete_all
    DiscordConnection.delete_all
    NoopCommand.delete_all
    OrganizationStatus.delete_all
    BrowserSession.delete_all
    Membership.delete_all
    User.delete_all
    Organization.delete_all
  end
end
