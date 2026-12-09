class MetricsController < ActionController::API
  def show
    token = ENV["METRICS_BEARER_TOKEN"]
    if token.present? && !valid_token?(token)
      response.headers["WWW-Authenticate"] = "Bearer"
      return head :unauthorized
    end

    render plain: Operations::Metrics.render, content_type: "text/plain; version=0.0.4; charset=utf-8"
  end

  private

  def valid_token?(expected)
    supplied = request.authorization.to_s.delete_prefix("Bearer ")
    supplied.bytesize == expected.bytesize && ActiveSupport::SecurityUtils.secure_compare(supplied, expected)
  end
end
