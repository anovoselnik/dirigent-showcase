require "test_helper"

class GithubConnectionConcurrencyTest < ActiveSupport::TestCase
  self.use_transactional_tests = false

  class RotatingGithubClient
    attr_reader :calls, :entered, :release

    def initialize
      @calls = 0
      @mutex = Mutex.new
      @entered = Queue.new
      @release = Queue.new
    end

    def refresh_token(refresh_token:)
      raise "stale refresh token" unless refresh_token == "old-refresh-token"

      call_number = @mutex.synchronize do
        @calls += 1
      end
      if call_number == 1
        @entered << true
        @release.pop
      end
      Github::Token.new(
        access_token: "rotated-access-#{call_number}",
        refresh_token: "rotated-refresh-#{call_number}",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[read:user repo]
      )
    end
  end

  class SlowRevocationGithubClient
    attr_reader :entered, :release

    def initialize
      @entered = Queue.new
      @release = Queue.new
    end

    def revoke_token(access_token:)
      raise "unexpected access token" unless access_token == "old-access-token"

      entered << true
      release.pop
      true
    end
  end

  setup do
    clear_records
    organization, user, = create_foundation_records
    @connection = GithubConnection.connect!(
      organization: organization,
      actor: user,
      account: Github::User.new(id: "4242", login: "octocat"),
      token: Github::Token.new(
        access_token: "old-access-token",
        refresh_token: "old-refresh-token",
        access_token_expires_at: 30.seconds.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[read:user repo]
      )
    )
  end

  teardown do
    clear_records
  end

  test "concurrent access coalesces refresh and cannot overwrite rotated credentials" do
    github = RotatingGithubClient.new
    results = Queue.new
    failures = Queue.new
    threads = 2.times.map do
      Thread.new do
        connection = GithubConnection.find(@connection.id)
        results << Github::ConnectionAccess.call(connection: connection, client: github)
      rescue StandardError => error
        failures << error
      ensure
        ActiveRecord::Base.connection_handler.clear_active_connections!
      end
    end

    github.entered.pop(timeout: 2)
    github.release << true
    threads.each(&:join)

    assert_empty failures
    assert_equal 1, github.calls
    assert_equal [ "rotated-access-1", "rotated-access-1" ], 2.times.map { results.pop }.sort
    assert_equal "rotated-refresh-1", @connection.reload.refresh_token
  end

  test "a stale disconnect cannot clear a newer reconnect" do
    github = SlowRevocationGithubClient.new
    failure = Queue.new
    disconnect = Thread.new do
      Github::Disconnect.call(actor: @connection.connected_by, connection: @connection, client: github)
    rescue StandardError => error
      failure << error
    ensure
      ActiveRecord::Base.connection_handler.clear_active_connections!
    end

    github.entered.pop(timeout: 2)
    GithubConnection.connect!(
      organization: @connection.organization,
      actor: @connection.connected_by,
      account: Github::User.new(id: "4242", login: "octocat-new"),
      token: Github::Token.new(
        access_token: "new-access-token",
        refresh_token: "new-refresh-token",
        access_token_expires_at: 8.hours.from_now,
        refresh_token_expires_at: 6.months.from_now,
        scopes: %w[read:user repo]
      )
    )
    github.release << true
    disconnect.join

    assert_empty failure
    assert_equal "new-access-token", @connection.reload.access_token
    assert_equal "new-refresh-token", @connection.refresh_token
    assert_equal "octocat-new", @connection.account_login
    assert_predicate @connection, :usable?
  end

  private

  def clear_records
    Publication.delete_all
    TaskAttempt.delete_all
    Task.delete_all
    RepositoryBinding.delete_all
    Project.delete_all
    GithubOauthAttempt.delete_all
    GithubConnection.delete_all
    NoopCommand.delete_all
    OrganizationStatus.delete_all
    BrowserSession.delete_all
    Membership.delete_all
    User.delete_all
    Organization.delete_all
  end
end
