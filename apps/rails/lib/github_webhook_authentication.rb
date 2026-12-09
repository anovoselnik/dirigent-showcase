require "json"
require "openssl"
require "stringio"

class GithubWebhookAuthentication
  MAX_BODY_BYTES = 1024 * 1024
  BODY_ENV_KEY = "dirigent.verified_github_webhook_payload"

  def initialize(app)
    @app = app
  end

  def call(env)
    return app.call(env) unless env["REQUEST_METHOD"] == "POST" && env["PATH_INFO"] == "/github/webhooks"

    secret = ENV["GITHUB_WEBHOOK_SECRET"]
    return json_response(503, status: "unavailable", error: "webhooks_not_configured") if secret.nil? || secret.empty?

    content_length = Integer(env["CONTENT_LENGTH"], exception: false)
    return too_large if content_length && content_length > MAX_BODY_BYTES

    raw_body = env.fetch("rack.input").read(MAX_BODY_BYTES + 1)
    return too_large if raw_body.bytesize > MAX_BODY_BYTES
    return invalid_signature unless authentic?(secret, raw_body, env["HTTP_X_HUB_SIGNATURE_256"])

    payload = JSON.parse(raw_body)
    return json_response(400, status: "rejected", error: "malformed_payload") unless payload.is_a?(Hash)

    env[BODY_ENV_KEY] = payload
    # Rails logs parsed request parameters. The controller consumes the verified
    # payload above, so replace the downstream body to keep arbitrary provider
    # fields and secrets out of request logs.
    env["rack.input"] = StringIO.new("{}")
    env["CONTENT_LENGTH"] = "2"
    app.call(env)
  rescue JSON::ParserError
    json_response(400, status: "rejected", error: "malformed_payload")
  ensure
    env["rack.input"]&.rewind
  end

  private

  attr_reader :app

  def authentic?(secret, raw_body, signature_header)
    return false unless signature_header&.match?(/\Asha256=[0-9a-f]{64}\z/i)

    expected = OpenSSL::HMAC.hexdigest("SHA256", secret, raw_body)
    ActiveSupport::SecurityUtils.secure_compare(expected, signature_header.delete_prefix("sha256=").downcase)
  end

  def invalid_signature
    json_response(401, status: "rejected", error: "invalid_signature")
  end

  def too_large
    json_response(413, status: "rejected", error: "payload_too_large")
  end

  def json_response(status_code, body)
    encoded = JSON.generate(body)
    [ status_code, {
      "content-type" => "application/json; charset=utf-8",
      "content-length" => encoded.bytesize.to_s,
      "cache-control" => "no-store"
    }, [ encoded ] ]
  end
end
