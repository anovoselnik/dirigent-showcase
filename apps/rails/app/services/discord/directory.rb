module Discord
  class Directory
    MAX_ENTRIES = 100
    MAX_GUILD_PAGES = 10
    PAGE_SIZE = 100
    CACHE_TTL = 15.seconds
    TEXT_CHANNEL_TYPES = [ 0, 5 ].freeze

    CacheEntry = Data.define(:value, :expires_at, :used_at)

    def initialize(client: -> { Discord.client }, clock: -> { Time.current })
      @client = client
      @clock = clock
      @entries = {}
      @in_flight = {}
      @mutex = Mutex.new
    end

    def guilds(connection:)
      access_token = ConnectionAccess.call(connection: connection)
      connection.reload
      fetch([ :guilds, connection.id, connection.lock_version ]) do
        after = nil
        pages = []
        MAX_GUILD_PAGES.times do
          page = @client.call.guilds(access_token: access_token, after: after, limit: PAGE_SIZE)
          pages.concat(page.guilds)
          after = page.next_after
          break if after.blank?
        end
        pages.sort_by { |guild| guild.name.downcase }
      end
    end

    def channels(connection:, guild_id:)
      available_guilds = guilds(connection: connection)
      raise PermissionDenied, "discord_guild_forbidden" unless available_guilds.any? { |guild| guild.id == guild_id }

      fetch([ :channels, connection.id, connection.lock_version, guild_id ]) do
        @client.call.channels(guild_id: guild_id)
          .first(1_000)
          .select { |channel| TEXT_CHANNEL_TYPES.include?(channel.type) }
          .sort_by { |channel| [ channel.position, channel.name.downcase ] }
      end
    end

    def clear!
      @mutex.synchronize do
        @entries.clear
      end
    end

    private

    def fetch(key)
      loop do
        waiter = nil
        owner = false
        cached = @mutex.synchronize do
          now = @clock.call
          if (entry = @entries[key]) && entry.expires_at > now
            @entries[key] = CacheEntry.new(value: entry.value, expires_at: entry.expires_at, used_at: now)
            entry.value
          elsif @in_flight.key?(key)
            waiter = @in_flight.fetch(key)
            nil
          else
            @entries.delete(key)
            @in_flight[key] = ConditionVariable.new
            owner = true
            nil
          end
        end
        return cached if cached

        unless owner
          @mutex.synchronize { waiter.wait(@mutex) while @in_flight.key?(key) }
          next
        end

        begin
          value = yield
          @mutex.synchronize do
            now = @clock.call
            @entries[key] = CacheEntry.new(value: value, expires_at: now + CACHE_TTL, used_at: now)
            trim_cache!
          end
          return value
        ensure
          @mutex.synchronize do
            @in_flight.delete(key)&.broadcast
          end
        end
      end
    end

    def trim_cache!
      excess = @entries.length - MAX_ENTRIES
      return unless excess.positive?

      @entries.sort_by { |_key, entry| entry.used_at }.first(excess).each do |key, _entry|
        @entries.delete(key)
      end
    end
  end
end
