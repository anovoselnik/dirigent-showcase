require "test_helper"

class GithubClientTest < ActiveSupport::TestCase
  Response = Data.define(:status, :body, :headers)

  class FakeTransport
    attr_reader :requests

    def initialize(*responses)
      @responses = responses
      @requests = []
    end

    def call(**request)
      @requests << request
      @responses.shift || raise("unexpected GitHub request")
    end
  end

  test "exchanges a PKCE code without exposing credentials in the request URL" do
    transport = FakeTransport.new(Response.new(
      status: 200,
      body: {
        access_token: "access-secret",
        refresh_token: "refresh-secret",
        expires_in: 28_800,
        refresh_token_expires_in: 15_897_600,
        scope: "read:user repo"
      }.to_json,
      headers: {}
    ))
    client = client_with(transport)

    token = client.exchange_code(
      code: "temporary-code",
      code_verifier: "pkce-verifier",
      redirect_uri: "https://dirigent.example/integrations/github/oauth/callback"
    )

    assert_equal "access-secret", token.access_token
    assert_equal "refresh-secret", token.refresh_token
    assert_equal %w[read:user repo], token.scopes
    request = transport.requests.first
    assert_equal "https://github.com/login/oauth/access_token", request.fetch(:uri).to_s
    assert_equal "temporary-code", Rack::Utils.parse_query(request.fetch(:body)).fetch("code")
    assert_equal "pkce-verifier", Rack::Utils.parse_query(request.fetch(:body)).fetch("code_verifier")
    assert_not_includes request.fetch(:uri).to_s, "temporary-code"
  end

  test "returns one provider page with safe next and previous page numbers" do
    transport = FakeTransport.new(Response.new(
      status: 200,
      body: [
        {
          id: 202,
          node_id: "R_202",
          name: "Dirigent",
          full_name: "Acme/Dirigent",
          private: true,
          html_url: "https://github.com/Acme/Dirigent",
          default_branch: "main",
          archived: true,
          disabled: false,
          owner: { login: "Acme" }
        }
      ].to_json,
      headers: {
        "link" => '<https://api.github.com/user/repos?per_page=100&page=1>; rel="prev", <https://api.github.com/user/repos?per_page=100&page=3>; rel="next"'
      }
    ))
    client = client_with(transport)

    page = client.repositories(access_token: "access-secret", page: 2, per_page: 100)

    assert_equal 2, page.page
    assert_equal 1, page.previous_page
    assert_equal 3, page.next_page
    assert_equal "Acme/Dirigent", page.repositories.first.full_name
    assert page.repositories.first.archived
    assert_equal "https://api.github.com/user/repos?affiliation=owner%2Ccollaborator%2Corganization_member&direction=desc&page=2&per_page=100&sort=updated",
      transport.requests.first.fetch(:uri).to_s
  end

  test "refreshes and rotates credentials with the provider refresh token grant" do
    transport = FakeTransport.new(Response.new(
      status: 200,
      body: {
        access_token: "rotated-access",
        refresh_token: "rotated-refresh",
        expires_in: 28_800,
        refresh_token_expires_in: 15_897_600,
        scope: "read:user repo"
      }.to_json,
      headers: {}
    ))
    client = client_with(transport)

    token = client.refresh_token(refresh_token: "old-refresh")

    assert_equal "rotated-access", token.access_token
    assert_equal "rotated-refresh", token.refresh_token
    request_parameters = Rack::Utils.parse_query(transport.requests.first.fetch(:body))
    assert_equal "refresh_token", request_parameters.fetch("grant_type")
    assert_equal "old-refresh", request_parameters.fetch("refresh_token")
  end

  test "revokes an app token through GitHub's application endpoint" do
    transport = FakeTransport.new(Response.new(status: 204, body: "", headers: {}))
    client = client_with(transport)

    assert client.revoke_token(access_token: "access-secret")

    request = transport.requests.first
    assert_equal :delete, request.fetch(:method)
    assert_equal "https://api.github.com/applications/client-id/token", request.fetch(:uri).to_s
    assert_equal({ "access_token" => "access-secret" }, JSON.parse(request.fetch(:body)))
    assert_match(/\ABasic /, request.fetch(:headers).fetch("Authorization"))
  end

  test "mints repository-scoped controller and read installation tokens only" do
    now = Time.zone.parse("2026-09-04 12:00:00")
    private_key = OpenSSL::PKey::RSA.generate(2048)
    [ Github::ControllerAuthorization::PERMISSIONS, Github::ReadAuthorization::PERMISSIONS ].each do |permissions|
      transport = FakeTransport.new(Response.new(
        status: 201,
        body: {
          token: "short-lived-installation-secret",
          expires_at: (now + 1.hour).iso8601,
          permissions: permissions.merge(metadata: "read"),
          repositories: [ { id: 650 } ]
        }.to_json,
        headers: {}
      ))
      client = Github::Client.new(
        client_id: "client-id",
        client_secret: "client-secret",
        app_id: "1234",
        app_private_key: private_key.to_pem,
        transport: transport,
        clock: -> { now }
      )

      token = client.installation_token(installation_id: "9001", repository_id: "650", permissions: permissions)

      assert_equal "short-lived-installation-secret", token.access_token
      request = transport.requests.sole
      assert_equal "https://api.github.com/app/installations/9001/access_tokens", request.fetch(:uri).to_s
      assert_equal({ "repository_ids" => [ 650 ], "permissions" => permissions.stringify_keys }, JSON.parse(request.fetch(:body)))
      assert_match(/\ABearer [^.]+\.[^.]+\.[^.]+\z/, request.fetch(:headers).fetch("Authorization"))
    end
    transport = FakeTransport.new
    error = assert_raises(Github::PermissionDenied) do
      Github::Client.new(app_id: "1234", app_private_key: private_key.to_pem, transport: transport, clock: -> { now })
        .installation_token(installation_id: "9001", repository_id: "650", permissions: { issues: "write" })
    end
    assert_equal "github_installation_permission_denied", error.message
    assert_empty transport.requests
  end

  test "rejects installation tokens with changed authority, extra permissions, or other repositories" do
    now = Time.zone.parse("2026-09-04 12:00:00")
    private_key = OpenSSL::PKey::RSA.generate(2048)
    permissions = Github::ReadAuthorization::PERMISSIONS
    [
      [ permissions.merge(issues: "write"), [ { id: 650 } ] ],
      [ permissions.merge(metadata: "write"), [ { id: 650 } ] ],
      [ permissions.merge(workflows: "read"), [ { id: 650 } ] ],
      [ { metadata: "read" }, [ { id: 650 } ] ],
      [ nil, [ { id: 650 } ] ],
      [ permissions, [ { id: 651 } ] ],
      [ permissions, nil ]
    ].each do |returned_permissions, repositories|
      transport = FakeTransport.new(Response.new(
        status: 201,
        body: {
          token: "unexpected-authority-secret",
          expires_at: (now + 1.hour).iso8601,
          permissions: returned_permissions,
          repositories: repositories
        }.to_json,
        headers: {}
      ))
      client = Github::Client.new(
        app_id: "1234", app_private_key: private_key.to_pem,
        transport: transport, clock: -> { now }
      )

      error = assert_raises(Github::Unavailable) do
        client.installation_token(installation_id: "9001", repository_id: "650", permissions: permissions)
      end
      assert_equal "github_invalid_response", error.message
    end
  end

  test "discovers the target repository GitHub App installation without OAuth authority" do
    private_key = OpenSSL::PKey::RSA.generate(2048)
    transport = FakeTransport.new(Response.new(status: 200, body: { id: 9001 }.to_json, headers: {}))
    client = Github::Client.new(
      app_id: "1234",
      app_private_key: private_key.to_pem,
      transport: transport,
      clock: -> { Time.zone.parse("2026-09-04 12:00:00") }
    )

    assert_equal "9001", client.repository_installation_id(repository: "acme/effects")
    request = transport.requests.sole
    assert_equal :get, request.fetch(:method)
    assert_equal "https://api.github.com/repos/acme/effects/installation", request.fetch(:uri).to_s
    assert_match(/\ABearer [^.]+\.[^.]+\.[^.]+\z/, request.fetch(:headers).fetch("Authorization"))
  end

  test "read broker tokens require exact repositories permissions and bounded expiry" do
    now = Time.current.change(usec: 0)
    private_key = OpenSSL::PKey::RSA.generate(2048)
    valid = { token: "ghs_observation_secret", expires_at: (now + 1.hour).iso8601,
      permissions: Github::ReadAuthorization::PERMISSIONS.merge(metadata: "read"), repositories: [ { id: 650 } ] }
    cases = [ valid, valid.merge(repositories: [ { id: 651 } ]), valid.merge(repositories: [ { id: 650 }, { id: 651 } ]),
      valid.except(:repositories), valid.merge(expires_at: (now + 2.hours).iso8601), valid.merge(token: true), valid.merge(token: [ "invalid" ]),
      valid.merge(permissions: valid.fetch(:permissions).merge(contents: "write")) ]
    cases.each_with_index do |body, index|
      transport = FakeTransport.new(Response.new(status: 201, body: body.to_json, headers: {}))
      client = Github::Client.new(app_id: "1234", app_private_key: private_key.to_pem, transport: transport, clock: -> { now })
      call = -> { client.installation_token(installation_id: "9001", repository_id: "650", permissions: Github::ReadAuthorization::PERMISSIONS) }
      if index.zero?
        assert_equal "ghs_observation_secret", call.call.access_token
      else
        assert_raises(Github::Unavailable, &call)
      end
      assert_equal [ 650 ], JSON.parse(transport.requests.sole.fetch(:body)).fetch("repository_ids")
    end
  end

  test "non-object installation responses are unavailable rather than uncaught errors" do
    private_key = OpenSSL::PKey::RSA.generate(2048)
    [ [], nil, false, 17, "unexpected" ].each do |body|
      transport = FakeTransport.new(Response.new(status: 201, body: body.to_json, headers: {}), Response.new(status: 200, body: body.to_json, headers: {}))
      client = Github::Client.new(app_id: "1234", app_private_key: private_key.to_pem, transport: transport)
      assert_raises(Github::Unavailable) do
        client.installation_token(installation_id: "9001", repository_id: "650", permissions: Github::ReadAuthorization::PERMISSIONS)
      end
      assert_raises(Github::Unavailable) { client.repository_installation_id(repository: "acme/repo") }
    end
  end

  test "a GitHub client error is a rejection carrying its status and reason, not an outage" do
    private_key = OpenSSL::PKey::RSA.generate(2048)
    mint = ->(status, message) {
      transport = FakeTransport.new(Response.new(status: status, body: { message: message }.to_json, headers: {}))
      Github::Client.new(app_id: "1234", app_private_key: private_key.to_pem, transport: transport)
        .installation_token(installation_id: "9001", repository_id: "650", permissions: Github::ReadAuthorization::PERMISSIONS)
    }
    error = assert_raises(Github::Rejected) { mint.call(422, "The permissions requested are not granted to this installation.") }
    assert_equal 422, error.status
    assert_equal "GitHub rejected the request (HTTP 422): The permissions requested are not granted to this installation.", error.summary
    assert_not_kind_of Github::Unavailable, error
    assert_equal "GitHub rejected the request (HTTP 404): Not Found", assert_raises(Github::Rejected) { mint.call(404, "Not Found") }.summary
    withheld = assert_raises(Github::Rejected) { mint.call(422, "Bad credentials for ghs_#{'a' * 36}") }
    assert_equal "GitHub rejected the request (HTTP 422): no reason given", withheld.summary
    assert_operator assert_raises(Github::Rejected) { mint.call(409, "x" * 500) }.summary.length, :<=, 300
    [ 408, 500, 502, 503 ].each do |status|
      assert_raises(Github::Unavailable, "HTTP #{status} stays retryable") { mint.call(status, "Server Error") }
    end
  end

  test "maps provider errors without retaining a secret-bearing body" do
    transport = FakeTransport.new(Response.new(
      status: 403,
      body: '{"message":"token access-secret lacks permission"}',
      headers: {}
    ))
    client = client_with(transport)

    error = assert_raises(Github::PermissionDenied) do
      client.repository(access_token: "access-secret", id: "202")
    end

    assert_equal "github_permission_denied", error.message
    assert_not_includes error.message, "access-secret"
  end

  test "signs installation requests with existing encoded deployment keys" do
    private_key = OpenSSL::PKey::RSA.generate(2048)
    [ Base64.strict_encode64(private_key.to_pem), private_key.to_pem.gsub("\n", '\\n') ].each do |encoded_key|
      transport = FakeTransport.new(Response.new(status: 200, body: { id: 9001 }.to_json, headers: {}))
      client = Github::Client.new(app_id: "1234", app_private_key: encoded_key, transport: transport)

      assert_equal "9001", client.repository_installation_id(repository: "acme/effects")
      jwt = transport.requests.sole.fetch(:headers).fetch("Authorization").delete_prefix("Bearer ")
      header, payload, signature = jwt.split(".")
      assert private_key.public_key.verify(OpenSSL::Digest::SHA256.new, Base64.urlsafe_decode64(signature), "#{header}.#{payload}")
    end
  end

  test "recognizes a secondary rate limit without exposing the provider body" do
    transport = FakeTransport.new(Response.new(
      status: 403,
      body: '{"message":"You have exceeded a secondary rate limit. token access-secret"}',
      headers: { "x-ratelimit-remaining" => "42" }
    ))
    client = client_with(transport)

    error = assert_raises(Github::RateLimited) do
      client.repositories(access_token: "access-secret", page: 1, per_page: 100)
    end

    assert_equal "github_rate_limited", error.message
    assert_not_includes error.message, "access-secret"
  end

  test "exposes a safe retry time from provider rate-limit headers" do
    transport = FakeTransport.new(Response.new(
      status: 429,
      body: '{"message":"slow down access-secret"}',
      headers: { "retry-after" => "120" }
    ))
    client = client_with(transport)

    error = assert_raises(Github::RateLimited) do
      client.repository_by_name(access_token: "access-secret", full_name: "acme/widget")
    end

    assert_equal Time.zone.parse("2026-09-04 12:02:00"), error.retry_at
    assert_equal "github_rate_limited", error.code
  end

  test "retries transient repository reads with bounded backoff" do
    success = Response.new(
      status: 200,
      body: {
        id: 202,
        node_id: "R_202",
        name: "Dirigent",
        full_name: "Acme/Dirigent",
        private: true,
        archived: false,
        disabled: false,
        html_url: "https://github.com/Acme/Dirigent",
        default_branch: "main",
        owner: { login: "Acme" }
      }.to_json,
      headers: {}
    )
    transport = FakeTransport.new(
      Response.new(status: 500, body: "", headers: {}),
      Response.new(status: 502, body: "", headers: {}),
      success
    )
    delays = []
    client = Github::Client.new(
      client_id: "client-id",
      client_secret: "client-secret",
      transport: transport,
      clock: -> { Time.zone.parse("2026-09-04 12:00:00") },
      sleeper: ->(delay) { delays << delay },
      random: Random.new(58)
    )

    repository = client.repository(access_token: "access-secret", id: "202")

    assert_equal "Acme/Dirigent", repository.full_name
    assert_equal 3, transport.requests.length
    assert_equal 2, delays.length
    assert_operator delays.first, :>, 0
    assert_operator delays.last, :>, delays.first
  end

  test "OAuth codes, PKCE verifiers, and authorization headers are filtered" do
    filter = ActiveSupport::ParameterFilter.new(Rails.application.config.filter_parameters)

    filtered = filter.filter(
      "code" => "temporary-secret",
      "code_verifier" => "pkce-secret",
      "Authorization" => "Bearer access-secret"
    )

    assert_equal "[FILTERED]", filtered.fetch("code")
    assert_equal "[FILTERED]", filtered.fetch("code_verifier")
    assert_equal "[FILTERED]", filtered.fetch("Authorization")
  end

  test "handoff reads a thread through the authenticated JSON GraphQL API" do
    transport = FakeTransport.new(Response.new(status: 200, body: { data: { node: { isResolved: true } } }.to_json, headers: {}))
    assert client_with(transport).handoff_thread(access_token: "read-secret", id: "PRRT_193")
    request = transport.requests.sole
    assert_equal :post, request.fetch(:method)
    assert_equal "/graphql", request.fetch(:uri).path
    assert_equal "application/json", request.fetch(:headers).fetch("Content-Type")
    assert_equal "Bearer read-secret", request.fetch(:headers).fetch("Authorization")
    assert_equal({ "id" => "PRRT_193" }, JSON.parse(request.fetch(:body)).fetch("variables"))

    [ "null", "[]", '{"errors":[{"message":"Unavailable"}]}', '{"data":[]}', '{"data":{"node":[]}}',
      '{"data":{"node":{"isResolved":"true"}}}', '{"data":{"node":{}}}' ].each do |body|
      invalid = FakeTransport.new(Response.new(status: 200, body: body, headers: {}))
      assert_raises(Github::Unavailable) { client_with(invalid).handoff_thread(access_token: "read-secret", id: "PRRT_193") }
    end
  end

  test "handoff permits an unresolved or missing thread without treating it as resolved" do
    [ [ { data: { node: { isResolved: false } } }, false ], [ { data: { node: nil } }, nil ] ].each do |body, expected|
      transport = FakeTransport.new(Response.new(status: 200, body: body.to_json, headers: {}))
      actual = client_with(transport).handoff_thread(access_token: "read-secret", id: "PRRT_193")
      expected.nil? ? assert_nil(actual) : assert_equal(expected, actual)
    end
  end

  test "handoff read errors and unexpected successful statuses never confirm external state" do
    [ [ 202, "[]" ], [ 403, "null" ], [ 403, "[]" ], [ 200, "invalid-json" ], [ 200, "null" ], [ 200, "true" ] ].each do |status, body|
      transport = FakeTransport.new(*Array.new(3) { Response.new(status: status, body: body, headers: {}) })
      assert_raises(Github::Error) do
        client_with(transport).handoff_read(access_token: "read-secret", repository: "acme/repo", path: "git/ref/heads/feature", missing: true)
      end
    end
  end

  test "installation revocation authenticates with that token and requires a definite result" do
    [ 204, 401, 200, 202, 403, 500 ].each do |status|
      transport = FakeTransport.new(Response.new(status: status, body: "{}", headers: {}))
      client = client_with(transport)
      if status.in?([ 204, 401 ])
        assert client.revoke_installation_token(access_token: "installation-secret")
      else
        assert_raises(Github::Error) { client.revoke_installation_token(access_token: "installation-secret") }
      end
      request = transport.requests.sole
      assert_equal :delete, request.fetch(:method)
      assert_equal "/installation/token", request.fetch(:uri).path
      assert_equal "Bearer installation-secret", request.fetch(:headers).fetch("Authorization")
      assert_nil request.fetch(:body)
    end
  end

  test "malformed app identity cannot authenticate a handoff comment" do
    private_key = OpenSSL::PKey::RSA.generate(2048)
    [ [ 200, nil ], [ 200, [] ], [ 200, { slug: [] } ], [ 202, { slug: "dirigent" } ] ].each do |status, body|
      transport = FakeTransport.new(Response.new(status: status, body: body.to_json, headers: {}))
      client = Github::Client.new(app_id: "1234", app_private_key: private_key.to_pem, transport: transport)
      assert_raises(Github::Unavailable) { client.app_bot_login }
    end
  end

  test "the app installation link comes only from GitHub's own app page" do
    private_key = OpenSSL::PKey::RSA.generate(2048)
    transport = FakeTransport.new(Response.new(status: 200, body: { html_url: "https://github.com/apps/dirigent" }.to_json, headers: {}))
    client = Github::Client.new(app_id: "1234", app_private_key: private_key.to_pem, transport: transport)
    assert_equal "https://github.com/apps/dirigent/installations/new", client.app_installation_url
    assert_equal "/app", transport.requests.sole.fetch(:uri).path
    [ "https://evil.example/apps/dirigent", "https://github.com/apps/dirigent/../x", nil ].each do |url|
      transport = FakeTransport.new(Response.new(status: 200, body: { html_url: url }.to_json, headers: {}))
      client = Github::Client.new(app_id: "1234", app_private_key: private_key.to_pem, transport: transport)
      assert_raises(Github::Unavailable) { client.app_installation_url }
    end
  end

  test "malformed revocation denial still denies handoff" do
    [ "null", "[]" ].each do |body|
      transport = FakeTransport.new(Response.new(status: 403, body: body, headers: {}))
      assert_raises(Github::PermissionDenied) { client_with(transport).revoke_installation_token(access_token: "installation-secret") }
    end
  end

  private

  def client_with(transport)
    Github::Client.new(
      client_id: "client-id",
      client_secret: "client-secret",
      transport: transport,
      clock: -> { Time.zone.parse("2026-09-04 12:00:00") }
    )
  end
end
