# Shared by every worker endpoint, all authenticated by the machine login of
# `dirigent login`: some responses carry secrets, so nothing may cache them,
# and a revoked or unknown login gets one message that says how to recover.
module MachineLoginEndpoint
  extend ActiveSupport::Concern

  SIGNED_OUT = "Machine login is invalid or was revoked; run `dirigent login`".freeze
  class SignedOut < StandardError; end

  included do
    before_action { response.headers["Cache-Control"] = "no-store" }
    rescue_from(SignedOut) { render_worker_error(:unauthorized, "unauthenticated", SIGNED_OUT) }
  end

  private

  def bearer_token
    scheme, token = request.authorization.to_s.split(" ", 2)
    token if scheme&.casecmp?("Bearer") && token.present? && !token.match?(/\s/)
  end

  def authenticate_machine_login!
    MachineLogin.authenticate(bearer_token) || raise(SignedOut)
  end

  def render_rate_limited
    render_worker_error(:too_many_requests, "temporarily_unavailable", "Too many requests; retry in a minute", retryable: true)
  end
end
