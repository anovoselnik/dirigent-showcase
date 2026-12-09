require "net/http"
require "openssl"
require "base64"

module Github
  class Client
    AUTHORIZE_URI = URI("https://github.com/login/oauth/authorize")
    TOKEN_URI = URI("https://github.com/login/oauth/access_token")
    API_URI = URI("https://api.github.com")
    API_VERSION = "2022-11-28"
    MAX_RESPONSE_BYTES = 2.megabytes
    MAX_READ_ATTEMPTS = 3
    RETRY_BASE_DELAY = 0.05

    Response = Data.define(:status, :body, :headers)

    def initialize(
      client_id: ENV["GITHUB_CLIENT_ID"],
      client_secret: ENV["GITHUB_CLIENT_SECRET"],
      app_id: ENV["GITHUB_APP_ID"],
      app_private_key: ENV["GITHUB_APP_PRIVATE_KEY"],
      transport: Transport.new,
      clock: -> { Time.current },
      sleeper: ->(delay) { sleep(delay) },
      random: Random.new
    )
      @client_id = client_id
      @client_secret = client_secret
      @app_id = app_id
      @app_private_key = app_private_key
      @transport = transport
      @clock = clock
      @sleeper = sleeper
      @random = random
    end

    def configured?
      @client_id.present? && @client_secret.present?
    end

    def authorization_url(redirect_uri:, state:, code_challenge:, scopes:)
      ensure_configured!
      uri = AUTHORIZE_URI.dup
      uri.query = URI.encode_www_form(
        client_id: @client_id,
        redirect_uri: redirect_uri,
        state: state,
        scope: scopes.join(" "),
        code_challenge: code_challenge,
        code_challenge_method: "S256"
      )
      uri.to_s
    end

    def exchange_code(code:, code_verifier:, redirect_uri:)
      ensure_configured!
      token_request(
        client_id: @client_id,
        client_secret: @client_secret,
        code: code,
        code_verifier: code_verifier,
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

    def user(access_token:)
      json = api_json(method: :get, path: "/user", access_token: access_token)
      id = json["id"]
      login = json["login"]
      raise Unavailable, "github_invalid_response" if id.blank? || login.blank?

      User.new(id: id.to_s, login: login)
    end

    def repositories(access_token:, page:, per_page:)
      with_safe_read_retry do
        uri = api_uri(
          "/user/repos",
          affiliation: "owner,collaborator,organization_member",
          direction: "desc",
          page: page,
          per_page: per_page,
          sort: "updated"
        )
        response = request(method: :get, uri: uri, headers: api_headers(access_token))
        raise_for_status!(response)
        json = parse_json(response.body)
        raise Unavailable, "github_invalid_response" unless json.is_a?(Array)

        RepositoryPage.new(
          repositories: json.filter_map { |record| repository_from(record) },
          page: page,
          previous_page: linked_page(response.headers["link"], "prev"),
          next_page: linked_page(response.headers["link"], "next")
        )
      end
    end

    def repository(access_token:, id:)
      normalized_id = id.to_s
      raise RepositoryUnavailable, "github_repository_unavailable" unless normalized_id.match?(/\A[1-9]\d*\z/)

      json = api_json(
        method: :get,
        path: "/repositories/#{normalized_id}",
        access_token: access_token,
        repository_request: true
      )
      repository_from(json) || raise(RepositoryUnavailable, "github_repository_unavailable")
    end

    def repository_by_name(access_token:, full_name:)
      raise RepositoryUnavailable, "github_repository_unavailable" unless full_name.to_s.match?(/\A[a-zA-Z0-9][a-zA-Z0-9_.-]*\/[a-zA-Z0-9_.-]+\z/)
      json = api_json(method: :get, path: "/repos/#{full_name}", access_token: access_token, repository_request: true)
      repository_from(json) || raise(RepositoryUnavailable, "github_repository_unavailable")
    end

    def installation_token(installation_id:, repository_id:, permissions:)
      unless installation_id.to_s.match?(/\A[1-9]\d*\z/) && repository_id.to_s.match?(/\A[1-9]\d*\z/)
        raise PermissionDenied, "github_installation_not_configured"
      end
      unless [ ReadAuthorization::PERMISSIONS, ControllerAuthorization::PERMISSIONS ].include?(permissions)
        raise PermissionDenied, "github_installation_permission_denied"
      end

      response = request(
        method: :post,
        uri: api_uri("/app/installations/#{installation_id}/access_tokens"),
        headers: {
          "Accept" => "application/vnd.github+json",
          "Authorization" => "Bearer #{app_jwt}",
          "Content-Type" => "application/json",
          "X-GitHub-Api-Version" => API_VERSION
        },
        body: { repository_ids: [ Integer(repository_id) ], permissions: permissions }.to_json
      )
      raise_for_status!(response)
      json = parse_json(response.body)
      raise Unavailable, "github_invalid_response" unless json.is_a?(Hash)
      expires_at = Time.iso8601(json["expires_at"].to_s)
      expected_permissions = permissions.stringify_keys
      # GitHub adds read-only repository metadata to installation tokens.
      allowed_permissions = [ expected_permissions, expected_permissions.merge("metadata" => "read") ]
      unless json["token"].is_a?(String) && json["token"].present? && expires_at > @clock.call &&
          allowed_permissions.include?(json["permissions"])
        raise Unavailable, "github_invalid_response"
      end
      repositories = json["repositories"]
      unless expires_at <= @clock.call + 1.hour + 30.seconds && repositories.is_a?(Array) &&
          repositories.map { |record| record.is_a?(Hash) && record["id"].to_s } == [ repository_id.to_s ]
        raise Unavailable, "github_invalid_response"
      end

      InstallationToken.new(
        access_token: json.fetch("token"),
        expires_at: expires_at,
        permissions: json.fetch("permissions"),
        repository_id: repository_id.to_s
      )
    rescue ArgumentError
      raise Unavailable, "github_invalid_response"
    end

    def repository_installation_id(repository:)
      owner, name = repository_path(repository)
      response = request(
        method: :get,
        uri: api_uri("/repos/#{owner}/#{name}/installation"),
        headers: app_headers
      )
      raise_for_status!(response, repository_request: true)
      json = parse_json(response.body)
      raise Unavailable, "github_invalid_response" unless json.is_a?(Hash)
      installation_id = json["id"]
      unless installation_id.to_s.match?(/\A[1-9]\d*\z/)
        raise Unavailable, "github_invalid_response"
      end

      installation_id.to_s
    rescue RepositoryUnavailable
      raise PermissionDenied, "github_app_not_installed"
    end

    def revoke_installation_token(access_token:)
      response = request(method: :delete, uri: api_uri("/installation/token"), headers: api_headers(access_token))
      return true if response.status.in?([ 204, 401 ]) # Revoked, already revoked, or expired.
      raise_for_status!(response)
      raise Unavailable, "github_revocation_unconfirmed"
    end

    def handoff_read(access_token:, repository:, path:, query: {}, missing: false)
      owner, name = repository_path(repository)
      with_safe_read_retry do
        response = request(method: :get, uri: api_uri("/repos/#{owner}/#{name}/#{path}", **query), headers: api_headers(access_token))
        return nil if missing && response.status == 404
        raise_for_status!(response, repository_request: true)
        raise Unavailable, "github_invalid_response" unless response.status == 200
        json = parse_json(response.body)
        raise Unavailable, "github_invalid_response" unless json.is_a?(Hash) || json.is_a?(Array)
        json
      end
    end

    def app_bot_login
      response = request(method: :get, uri: api_uri("/app"), headers: app_headers)
      raise_for_status!(response)
      json = parse_json(response.body)
      raise Unavailable, "github_invalid_response" unless json.is_a?(Hash)
      slug = json["slug"]
      raise Unavailable, "github_invalid_response" unless response.status == 200 && slug.is_a?(String) && slug.match?(/\A[a-zA-Z0-9-]+\z/)
      "#{slug}[bot]"
    end

    # Where an account installs the GitHub App, or changes its installation to
    # accept new permissions.
    def app_installation_url
      response = request(method: :get, uri: api_uri("/app"), headers: app_headers)
      raise_for_status!(response)
      json = parse_json(response.body)
      url = json["html_url"] if json.is_a?(Hash)
      raise Unavailable, "github_invalid_response" unless url.is_a?(String) && url.match?(%r{\Ahttps://github\.com/apps/[a-zA-Z0-9-]+\z})

      "#{url}/installations/new"
    end

    def handoff_thread(access_token:, id:)
      response = request(method: :post, uri: api_uri("/graphql"), headers: api_headers(access_token).merge("Content-Type" => "application/json"),
        body: { query: "query($id: ID!) { node(id: $id) { ... on PullRequestReviewThread { isResolved } } }", variables: { id: id } }.to_json)
      raise_for_status!(response)
      json = parse_json(response.body)
      unless response.status == 200 && json.is_a?(Hash) && json["errors"].blank? && json["data"].is_a?(Hash)
        raise Unavailable, "github_invalid_response"
      end
      node = json["data"]["node"]
      return nil if node.nil?
      unless node.is_a?(Hash) && [ true, false ].include?(node["isResolved"])
        raise Unavailable, "github_invalid_response"
      end
      node["isResolved"]
    end

    def revoke_token(access_token:)
      ensure_configured!
      uri = api_uri("/applications/#{URI.encode_www_form_component(@client_id)}/token")
      response = request(
        method: :delete,
        uri: uri,
        headers: {
          "Accept" => "application/vnd.github+json",
          "Authorization" => "Basic #{Base64.strict_encode64("#{@client_id}:#{@client_secret}")}",
          "Content-Type" => "application/json",
          "X-GitHub-Api-Version" => API_VERSION
        },
        body: { access_token: access_token }.to_json
      )
      raise_for_status!(response)
      true
    end

    private

    def app_jwt
      raise Unavailable, "github_app_not_configured" if @app_id.blank? || @app_private_key.blank?

      now = @clock.call.to_i
      header = base64url({ alg: "RS256", typ: "JWT" }.to_json)
      payload = base64url({ iat: now - 30, exp: now + 9.minutes.to_i, iss: @app_id }.to_json)
      signing_input = "#{header}.#{payload}"
      material = @app_private_key.strip
      material = if material.start_with?("-----BEGIN")
        material.gsub('\\n', "\n")
      else
        Base64.strict_decode64(material)
      end
      key = OpenSSL::PKey::RSA.new(material)
      signature = key.sign(OpenSSL::Digest::SHA256.new, signing_input)
      "#{signing_input}.#{base64url(signature)}"
    rescue OpenSSL::PKey::RSAError, ArgumentError
      raise Unavailable, "github_app_not_configured"
    end

    def app_headers
      {
        "Accept" => "application/vnd.github+json",
        "Authorization" => "Bearer #{app_jwt}",
        "X-GitHub-Api-Version" => API_VERSION
      }
    end

    def base64url(value)
      Base64.urlsafe_encode64(value, padding: false)
    end

    def ensure_configured!
      raise Unavailable, "github_not_configured" unless configured?
    end

    def token_request(parameters)
      # Authorization codes and rotating refresh tokens are one-time credentials;
      # an ambiguous POST response must not be retried blindly.
      response = request(
        method: :post,
        uri: TOKEN_URI,
        headers: { "Accept" => "application/json", "Content-Type" => "application/x-www-form-urlencoded" },
        body: URI.encode_www_form(parameters)
      )
      raise_for_status!(response)
      json = parse_json(response.body)
      raise AuthenticationRequired, "github_authentication_required" if json["error"].present?
      raise Unavailable, "github_invalid_response" if json["access_token"].blank?

      Token.new(
        access_token: json.fetch("access_token"),
        refresh_token: json["refresh_token"],
        access_token_expires_at: expiry_from(json["expires_in"]),
        refresh_token_expires_at: expiry_from(json["refresh_token_expires_in"]),
        scopes: json.fetch("scope", "").split(/[\s,]+/).reject(&:blank?)
      )
    end

    def expiry_from(seconds)
      return if seconds.blank?

      @clock.call + Integer(seconds).seconds
    rescue ArgumentError, TypeError
      raise Unavailable, "github_invalid_response"
    end

    def api_json(method:, path:, access_token:, repository_request: false)
      with_safe_read_retry do
        response = request(method: method, uri: api_uri(path), headers: api_headers(access_token))
        raise_for_status!(response, repository_request: repository_request)
        json = parse_json(response.body)
        raise Unavailable, "github_invalid_response" unless json.is_a?(Hash)

        json
      end
    end

    def repository_path(repository)
      owner, name = repository.to_s.split("/", 2)
      unless owner.present? && name.present? && owner.match?(/\A[A-Za-z0-9_.-]+\z/) && name.match?(/\A[A-Za-z0-9_.-]+\z/)
        raise RepositoryUnavailable, "github_repository_unavailable"
      end

      [ URI.encode_www_form_component(owner), URI.encode_www_form_component(name) ]
    end

    def nonnegative_integer(value)
      number = Integer(value, exception: false)
      number if number && number >= 0
    end

    def unix_time(value)
      seconds = nonnegative_integer(value)
      Time.at(seconds).utc if seconds
    end

    def api_headers(access_token)
      {
        "Accept" => "application/vnd.github+json",
        "Authorization" => "Bearer #{access_token}",
        "X-GitHub-Api-Version" => API_VERSION
      }
    end

    def api_uri(path, query = {})
      uri = API_URI.dup
      uri.path = path
      uri.query = URI.encode_www_form(query) if query.any?
      uri
    end

    def request(method:, uri:, headers:, body: nil)
      @transport.call(method: method, uri: uri, headers: headers, body: body)
    rescue Error
      raise
    rescue StandardError
      raise Unavailable, "github_unavailable"
    end

    def with_safe_read_retry
      attempt = 1
      begin
        yield
      rescue Unavailable
        raise if attempt >= MAX_READ_ATTEMPTS

        delay = RETRY_BASE_DELAY * (2**(attempt - 1)) + @random.rand * RETRY_BASE_DELAY
        @sleeper.call(delay)
        attempt += 1
        retry
      end
    end

    def parse_json(body)
      JSON.parse(body)
    rescue JSON::ParserError, TypeError
      raise Unavailable, "github_invalid_response"
    end

    def raise_for_status!(response, repository_request: false)
      return if response.status.between?(200, 299)
      if response.status == 401
        raise AuthenticationRequired, "github_authentication_required"
      end
      if response.status == 429 || response.status == 403 && rate_limited?(response)
        raise RateLimited.new("github_rate_limited", retry_at: rate_limit_retry_at(response))
      end
      if response.status == 403
        raise PermissionDenied, "github_permission_denied"
      end
      if response.status == 404 && repository_request
        raise RepositoryUnavailable, "github_repository_unavailable"
      end
      # Any other client error is GitHub's answer, not an outage. A request
      # timeout and every server error stay retryable.
      if response.status.between?(400, 499) && response.status != 408
        raise Rejected.new("github_request_rejected", status: response.status, reason: rejection_reason(response.body))
      end

      raise Unavailable, "github_unavailable"
    end

    # GitHub's own explanation, bounded and never carrying credential-like text.
    def rejection_reason(body)
      json = JSON.parse(body)
      reason = json.is_a?(Hash) ? json["message"].to_s.gsub(/[[:cntrl:]]+/, " ").squish : ""
      return if reason.blank? || WorkerContract::StructuredContent::SECRET_PATTERNS.any? { |pattern| pattern.match?(reason) }
      reason.truncate(Rejected::REASON_LIMIT, omission: "…")
    rescue JSON::ParserError, TypeError
      nil
    end

    def rate_limit_retry_at(response)
      retry_after = nonnegative_integer(response.headers["retry-after"])
      return @clock.call + retry_after.seconds if retry_after

      unix_time(response.headers["x-ratelimit-reset"])
    end

    def rate_limited?(response)
      response.headers["x-ratelimit-remaining"] == "0" ||
        response.headers.key?("retry-after") ||
        secondary_rate_limit_body?(response.body)
    end

    def secondary_rate_limit_body?(body)
      json = JSON.parse(body)
      return false unless json.is_a?(Hash)
      message = json["message"].to_s.downcase
      message.include?("secondary rate limit") || message.include?("abuse detection mechanism")
    rescue JSON::ParserError, TypeError
      false
    end

    def linked_page(header, relation)
      return if header.blank?

      entry = header.split(",").find { |part| part.include?(%(rel="#{relation}")) }
      match = entry&.match(/<([^>]+)>/)
      return unless match

      uri = URI.parse(match[1])
      return unless uri.scheme == "https" && uri.host == API_URI.host

      page = Integer(Rack::Utils.parse_query(uri.query)["page"], exception: false)
      page if page&.positive?
    rescue URI::InvalidURIError
      nil
    end

    def repository_from(record)
      return unless record.is_a?(Hash)
      owner = record.dig("owner", "login")
      required = %w[id name full_name default_branch html_url]
      return unless required.all? { |key| record[key].present? } && owner.present?

      Repository.new(
        id: record.fetch("id").to_s,
        node_id: record["node_id"],
        owner: owner,
        name: record.fetch("name"),
        full_name: record.fetch("full_name"),
        default_branch: record.fetch("default_branch"),
        private: record["private"] == true,
        archived: record["archived"] == true,
        disabled: record["disabled"] == true,
        html_url: record.fetch("html_url")
      )
    end

    class Transport
      OPEN_TIMEOUT = 5
      READ_TIMEOUT = 15

      def call(method:, uri:, headers:, body: nil)
        request = request_class(method).new(uri)
        headers.each { |name, value| request[name] = value }
        request.body = body if body
        response = Net::HTTP.start(
          uri.host,
          uri.port,
          use_ssl: true,
          open_timeout: OPEN_TIMEOUT,
          read_timeout: READ_TIMEOUT
        ) { |http| http.request(request) }
        response_body = response.body.to_s
        raise Unavailable, "github_response_too_large" if response_body.bytesize > MAX_RESPONSE_BYTES

        Response.new(status: response.code.to_i, body: response_body, headers: response.each_header.to_h)
      rescue Error
        raise
      rescue IOError, SystemCallError, Timeout::Error, OpenSSL::SSL::SSLError
        raise Unavailable, "github_unavailable"
      end

      private

      def request_class(method)
        {
          get: Net::HTTP::Get,
          post: Net::HTTP::Post,
          delete: Net::HTTP::Delete
        }.fetch(method)
      end
    end
  end
end
