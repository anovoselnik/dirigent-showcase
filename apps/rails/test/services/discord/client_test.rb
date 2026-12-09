require "test_helper"

class DiscordClientTest < ActiveSupport::TestCase
  Response = Data.define(:status, :body, :headers)

  class FakeTransport
    attr_reader :requests

    def initialize(*responses)
      @responses = responses
      @requests = []
    end

    def call(**request)
      @requests << request
      @responses.shift || raise("unexpected Discord request")
    end
  end

  class FailingTransport
    def call(**)
      raise IOError, "response lost after write"
    end
  end

  test "returns one bounded guild page with a safe continuation cursor" do
    records = 100.times.map { |index| { id: (index + 1).to_s, name: "Guild #{index + 1}" } }
    transport = FakeTransport.new(Response.new(status: 200, body: records.to_json, headers: {}))
    client = client_with(transport)

    page = client.guilds(access_token: "access-secret", after: "previous-id", limit: 100)

    assert_equal 100, page.guilds.length
    assert_equal "100", page.next_after
    assert_equal "https://discord.com/api/v10/users/@me/guilds?after=previous-id&limit=100",
      transport.requests.first.fetch(:uri).to_s
    assert_equal "Bearer access-secret", transport.requests.first.fetch(:headers).fetch("Authorization")
  end

  test "lists Discord text channel candidates using only bot authority" do
    transport = FakeTransport.new(Response.new(
      status: 200,
      body: [
        { id: "20", name: "Voice", type: 2, position: 1 },
        { id: "10", name: "Deployments", type: 0, position: 2 }
      ].to_json,
      headers: {}
    ))
    client = client_with(transport)

    channels = client.channels(guild_id: "9001")

    assert_equal [ "20", "10" ], channels.map(&:id)
    request = transport.requests.first
    assert_equal "https://discord.com/api/v10/guilds/9001/channels", request.fetch(:uri).to_s
    assert_equal "Bot bot-secret", request.fetch(:headers).fetch("Authorization")
  end

  test "sends a test message without allowing provider mentions" do
    transport = FakeTransport.new(Response.new(
      status: 200,
      body: { id: "message-42" }.to_json,
      headers: {}
    ))
    client = client_with(transport)

    message = client.send_message(channel_id: "100", content: "Dirigent test notification.")

    assert_equal "message-42", message.id
    request = transport.requests.first
    assert_equal :post, request.fetch(:method)
    assert_equal "https://discord.com/api/v10/channels/100/messages", request.fetch(:uri).to_s
    assert_equal({ "content" => "Dirigent test notification.", "allowed_mentions" => { "parse" => [] } },
      JSON.parse(request.fetch(:body)))
  end

  test "sends an enforced bounded nonce for recoverable notification delivery" do
    transport = FakeTransport.new(Response.new(
      status: 200,
      body: { id: "message-67" }.to_json,
      headers: {}
    ))
    client = client_with(transport)

    message = client.send_message(
      channel_id: "100",
      content: "Merge-ready handoff.",
      nonce: "abcdef1234567890abcdef12",
      enforce_nonce: true,
      allowed_user_ids: [ "123" ]
    )

    assert_equal "message-67", message.id
    payload = JSON.parse(transport.requests.first.fetch(:body))
    assert_equal "abcdef1234567890abcdef12", payload.fetch("nonce")
    assert_equal true, payload.fetch("enforce_nonce")
    assert_equal({ "parse" => [], "users" => [ "123" ] }, payload.fetch("allowed_mentions"))
  end

  test "classifies a lost delivery response as ambiguous" do
    error = assert_raises(Discord::AmbiguousDelivery) do
      client_with(FailingTransport.new).send_message(
        channel_id: "100",
        content: "Merge-ready handoff.",
        nonce: "abcdef1234567890abcdef12",
        enforce_nonce: true
      )
    end

    assert_equal "discord_ambiguous_delivery", error.code
  end

  test "refreshes and revokes Discord credentials without putting secrets in URLs" do
    transport = FakeTransport.new(
      Response.new(
        status: 200,
        body: {
          access_token: "rotated-access",
          refresh_token: "rotated-refresh",
          expires_in: 28_800,
          scope: "identify guilds"
        }.to_json,
        headers: {}
      ),
      Response.new(status: 200, body: "", headers: {})
    )
    client = client_with(transport)

    token = client.refresh_token(refresh_token: "old-refresh")
    revoked = client.revoke_token(access_token: "rotated-access")

    assert_equal "rotated-access", token.access_token
    assert_equal "rotated-refresh", token.refresh_token
    assert revoked
    refresh_parameters = Rack::Utils.parse_query(transport.requests.first.fetch(:body))
    assert_equal "refresh_token", refresh_parameters.fetch("grant_type")
    assert_equal "old-refresh", refresh_parameters.fetch("refresh_token")
    revoke_parameters = Rack::Utils.parse_query(transport.requests.second.fetch(:body))
    assert_equal "rotated-access", revoke_parameters.fetch("token")
    assert_not_includes transport.requests.second.fetch(:uri).to_s, "rotated-access"
  end

  test "classifies provider failures without retaining the secret-bearing response" do
    cases = [
      [ 401, {}, Discord::Unavailable, "discord_bot_unavailable" ],
      [ 404, {}, Discord::BotNotInstalled, "discord_bot_not_installed" ],
      [ 403, {}, Discord::PermissionDenied, "discord_missing_permission" ],
      [ 429, { "retry-after" => "2.5" }, Discord::RateLimited, "discord_rate_limited" ],
      [ 503, {}, Discord::Unavailable, "discord_unavailable" ]
    ]

    cases.each do |status, headers, error_class, code|
      transport = FakeTransport.new(Response.new(
        status: status,
        body: '{"message":"provider secret bot-secret"}',
        headers: headers
      ))

      error = assert_raises(error_class) { client_with(transport).channels(guild_id: "9001") }

      assert_equal code, error.code
      assert_not_includes error.message, "bot-secret"
    end
  end

  test "a missing delivery channel is a permission failure rather than a user reconnect" do
    transport = FakeTransport.new(Response.new(
      status: 404,
      body: '{"message":"unknown channel bot-secret"}',
      headers: {}
    ))

    error = assert_raises(Discord::PermissionDenied) do
      client_with(transport).send_message(channel_id: "100", content: "Test")
    end

    assert_equal "discord_missing_permission", error.code
    assert_not_includes error.message, "bot-secret"
  end

  test "builds a provider-owned bot installation URL with bounded permissions" do
    client = client_with(FakeTransport.new)

    uri = URI.parse(client.bot_invite_url)
    query = Rack::Utils.parse_query(uri.query)

    assert_equal "discord.com", uri.host
    assert_equal "bot-client-id", query.fetch("client_id")
    assert_equal "bot applications.commands", query.fetch("scope")
    assert_equal "117760", query.fetch("permissions")
  end

  test "rejects untrusted provider identifiers before building a request path" do
    transport = FakeTransport.new

    error = assert_raises(Discord::PermissionDenied) do
      client_with(transport).channels(guild_id: "../other-tenant")
    end

    assert_equal "discord_invalid_provider_identifier", error.code
    assert_empty transport.requests
  end

  private

  def client_with(transport)
    Discord::Client.new(
      client_id: "client-id",
      client_secret: "client-secret",
      bot_token: "bot-secret",
      bot_client_id: "bot-client-id",
      transport: transport,
      clock: -> { Time.zone.parse("2026-09-04 12:00:00") }
    )
  end
end
