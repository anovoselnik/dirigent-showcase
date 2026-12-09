require "test_helper"

class DiscordDirectoryTest < ActiveSupport::TestCase
  class Connection
    attr_reader :id, :lock_version, :access_token

    def initialize
      @id = 1
      @lock_version = 0
      @access_token = "access-secret"
    end

    def with_lock
      yield
    end

    def reload
      self
    end

    def usable?
      true
    end

    def access_token_expires_at
      nil
    end
  end

  class SlowClient
    attr_reader :requests

    def initialize
      @requests = 0
      @mutex = Mutex.new
    end

    def guilds(access_token:, after:, limit:)
      @mutex.synchronize { @requests += 1 }
      sleep 0.05
      Discord::GuildPage.new(
        guilds: [ Discord::Guild.new(id: "1", name: "Engineering") ],
        next_after: nil
      )
    end
  end

  test "concurrent directory callers share one provider request" do
    client = SlowClient.new
    directory = Discord::Directory.new(client: -> { client })
    connection = Connection.new

    results = 2.times.map do
      Thread.new { directory.guilds(connection: connection) }
    end.map(&:value)

    assert_equal 1, client.requests
    assert_equal [ %w[Engineering], %w[Engineering] ], results.map { |guilds| guilds.map(&:name) }
  end
end
