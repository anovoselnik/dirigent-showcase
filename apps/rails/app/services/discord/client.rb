require "net/http"

module Discord
  class Client
    AUTHORIZE_URI = URI("https://discord.com/oauth2/authorize")
    TOKEN_URI = URI("https://discord.com/api/v10/oauth2/token")
    API_URI = URI("https://discord.com/api/v10")
    MAX_RESPONSE_BYTES = 1.megabyte
    BOT_PERMISSION_FLAGS = {
      view_channel: 1 << 10,
      send_messages: 1 << 11,
      embed_links: 1 << 14,
      attach_files: 1 << 15,
      read_message_history: 1 << 16
    }.freeze

    Response = Data.define(:status, :body, :headers)

    def initialize(
      client_id: ENV["DISCORD_CLIENT_ID"],
      client_secret: ENV["DISCORD_CLIENT_SECRET"],
      bot_token: ENV["DISCORD_BOT_TOKEN"],
      bot_client_id: ENV["DISCORD_BOT_CLIENT_ID"],
      transport: Transport.new,
      clock: -> { Time.current }
    )
      @client_id = client_id
      @client_secret = client_secret
      @bot_token = bot_token
      @bot_client_id = bot_client_id.presence || client_id
      @transport = transport
      @clock = clock
    end

    def configured?
      @client_id.present? && @client_secret.present?
    end

    def bot_configured?
      @bot_token.present?
    end

    def bot_invite_url
      return if @bot_client_id.blank?

      uri = AUTHORIZE_URI.dup
      uri.query = URI.encode_www_form(
        client_id: @bot_client_id,
        scope: "bot applications.commands",
        permissions: BOT_PERMISSION_FLAGS.values.sum.to_s
      )
      uri.to_s
    end

    def authorization_url(redirect_uri:, state:, scopes:)
      ensure_configured!
      uri = AUTHORIZE_URI.dup
      uri.query = URI.encode_www_form(
        response_type: "code",
        client_id: @client_id,
        redirect_uri: redirect_uri,
        state: state,
        scope: scopes.join(" "),
        prompt: "consent"
      )
      uri.to_s
    end

    def exchange_code(code:, redirect_uri:)
      ensure_configured!
      token_request(
        client_id: @client_id,
        client_secret: @client_secret,
        grant_type: "authorization_code",
        code: code,
        redirect_uri: redirect_uri
      )
    end

    def refresh_token(refresh_token:)
      ensure_configured!
      token_request(
        client_id: @client_id,
        client_secret: @client_secret,
        grant_type: "refresh_token",
        refresh_token: refresh_token
      )
    end

    def revoke_token(access_token:)
      ensure_configured!
      response = request(
        method: :post,
        uri: api_uri("/oauth2/token/revoke"),
        headers: { "Content-Type" => "application/x-www-form-urlencoded" },
        body: URI.encode_www_form(
          client_id: @client_id,
          client_secret: @client_secret,
          token: access_token,
          token_type_hint: "access_token"
        )
      )
      raise_for_status!(response)
      true
    end

    def user(access_token:)
      json = api_json(path: "/users/@me", authorization: "Bearer #{access_token}")
      raise Unavailable, "discord_invalid_response" if json["id"].blank? || json["username"].blank?

      User.new(id: json.fetch("id").to_s, username: json.fetch("username").to_s)
    end

    def guilds(access_token:, after:, limit:)
      page_size = Integer(limit)
      raise Unavailable, "discord_invalid_request" unless page_size.between?(1, 100)

      query = {}
      query[:after] = after if after.present?
      query[:limit] = page_size
      records = api_array(
        path: "/users/@me/guilds",
        query: query,
        authorization: "Bearer #{access_token}"
      )
      guilds = records.filter_map do |record|
        next unless record.is_a?(Hash) && record["id"].present? && record["name"].present?

        Guild.new(id: record.fetch("id").to_s, name: record.fetch("name").to_s)
      end
      GuildPage.new(
        guilds: guilds,
        next_after: records.length == page_size ? guilds.last&.id : nil
      )
    rescue ArgumentError, TypeError
      raise Unavailable, "discord_invalid_request"
    end

    def channels(guild_id:)
      ensure_bot_configured!
      guild_id = provider_id!(guild_id)
      response = request(
        method: :get,
        uri: api_uri("/guilds/#{guild_id}/channels"),
        headers: { "Authorization" => "Bot #{@bot_token}" }
      )
      raise_for_status!(response, bot_operation: :discovery)
      records = parse_json(response.body)
      raise Unavailable, "discord_invalid_response" unless records.is_a?(Array)

      records.filter_map do |record|
        next unless record.is_a?(Hash) && record["id"].present? && record["name"].present?
        type = Integer(record["type"], exception: false)
        position = Integer(record["position"], exception: false)
        next unless type && position

        Channel.new(
          id: record.fetch("id").to_s,
          name: record.fetch("name").to_s,
          type: type,
          position: position
        )
      end
    end

    def send_message(channel_id:, content:, nonce: nil, enforce_nonce: false, allowed_user_ids: [])
      ensure_bot_configured!
      channel_id = provider_id!(channel_id)
      allowed_user_ids = allowed_user_ids.map { |identifier| provider_id!(identifier) }.uniq
      response = request(
        method: :post,
        uri: api_uri("/channels/#{channel_id}/messages"),
        headers: {
          "Authorization" => "Bot #{@bot_token}",
          "Content-Type" => "application/json"
        },
        body: {
          content: content.to_s,
          allowed_mentions: { parse: [] }.tap { |mentions|
            mentions[:users] = allowed_user_ids if allowed_user_ids.any?
          }
        }.tap { |payload|
          payload[:nonce] = nonce if nonce.present?
          payload[:enforce_nonce] = true if enforce_nonce
        }.to_json
      )
      raise_for_status!(response, bot_operation: :delivery)
      json = parse_json(response.body)
      raise AmbiguousDelivery, "discord_ambiguous_delivery" unless json.is_a?(Hash) && json["id"].present?

      Message.new(id: json.fetch("id").to_s)
    rescue TransportFailure
      raise AmbiguousDelivery, "discord_ambiguous_delivery"
    rescue Unavailable => error
      raise AmbiguousDelivery, "discord_ambiguous_delivery" if error.code == "discord_invalid_response"

      raise
    end

    private

    def ensure_configured!
      raise Unavailable, "discord_not_configured" unless configured?
    end

    def ensure_bot_configured!
      raise BotNotInstalled, "discord_bot_not_configured" unless bot_configured?
    end

    def provider_id!(value)
      identifier = value.to_s
      raise PermissionDenied, "discord_invalid_provider_identifier" unless identifier.match?(/\A[1-9]\d{0,99}\z/)

      identifier
    end

    def token_request(parameters)
      response = request(
        method: :post,
        uri: TOKEN_URI,
        headers: { "Content-Type" => "application/x-www-form-urlencoded" },
        body: URI.encode_www_form(parameters)
      )
      raise_for_status!(response)
      json = parse_json(response.body)
      raise Unavailable, "discord_invalid_response" if json["access_token"].blank?

      Token.new(
        access_token: json.fetch("access_token"),
        refresh_token: json["refresh_token"],
        access_token_expires_at: expiry_from(json["expires_in"]),
        refresh_token_expires_at: nil,
        scopes: json.fetch("scope", "").split
      )
    end

    def api_json(path:, authorization:)
      response = request(
        method: :get,
        uri: api_uri(path),
        headers: { "Authorization" => authorization }
      )
      raise_for_status!(response)
      json = parse_json(response.body)
      raise Unavailable, "discord_invalid_response" unless json.is_a?(Hash)

      json
    end

    def api_array(path:, query: {}, authorization:)
      response = request(
        method: :get,
        uri: api_uri(path, query),
        headers: { "Authorization" => authorization }
      )
      raise_for_status!(response)
      json = parse_json(response.body)
      raise Unavailable, "discord_invalid_response" unless json.is_a?(Array)

      json
    end

    def api_uri(path, query = {})
      uri = API_URI.dup
      uri.path = "#{API_URI.path}#{path}"
      uri.query = URI.encode_www_form(query) if query.any?
      uri
    end

    def request(method:, uri:, headers:, body: nil)
      response = @transport.call(method: method, uri: uri, headers: headers, body: body)
      raise Unavailable, "discord_response_too_large" if response.body.to_s.bytesize > MAX_RESPONSE_BYTES

      response
    rescue Timeout::Error, SocketError, SystemCallError, IOError
      raise TransportFailure, "discord_unavailable"
    end

    def raise_for_status!(response, bot_operation: nil)
      return if response.status.between?(200, 299)
      raise Unavailable, "discord_bot_unavailable" if response.status == 401 && bot_operation
      raise AuthenticationRequired, "discord_reconnect_required" if response.status == 401
      if response.status == 404 && bot_operation == :discovery
        raise BotNotInstalled, "discord_bot_not_installed"
      end
      if response.status == 404 && bot_operation == :delivery
        raise PermissionDenied, "discord_missing_permission"
      end
      raise PermissionDenied, "discord_missing_permission" if response.status == 403
      if response.status == 429
        retry_after = Float(response.headers["retry-after"], exception: false)
        raise RateLimited.new("discord_rate_limited", retry_after: retry_after)
      end

      raise Unavailable, "discord_unavailable"
    end

    def parse_json(body)
      JSON.parse(body)
    rescue JSON::ParserError
      raise Unavailable, "discord_invalid_response"
    end

    def expiry_from(seconds)
      @clock.call + Integer(seconds).seconds
    rescue ArgumentError, TypeError
      raise Unavailable, "discord_invalid_response"
    end

    class Transport
      def call(method:, uri:, headers:, body: nil)
        request = Net::HTTP.const_get(method.to_s.capitalize).new(uri)
        headers.each { |name, value| request[name] = value }
        request.body = body if body
        response = Net::HTTP.start(uri.host, uri.port, use_ssl: uri.scheme == "https",
          open_timeout: 5, read_timeout: 10) { |http| http.request(request) }
        Response.new(
          status: response.code.to_i,
          body: response.body.to_s,
          headers: response.each_header.to_h
        )
      end
    end
  end
end
