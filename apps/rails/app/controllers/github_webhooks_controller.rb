class GithubWebhooksController < ActionController::API
  DELIVERY_ID = /\A[A-Za-z0-9-]{1,100}\z/
  EVENT_TYPE = /\A[A-Za-z0-9_]{1,100}\z/

  def create
    delivery_id = request.headers["X-GitHub-Delivery"]
    event_type = request.headers["X-GitHub-Event"]
    unless delivery_id&.match?(DELIVERY_ID) && event_type&.match?(EVENT_TYPE)
      return render json: { status: "rejected", error: "invalid_headers" }, status: :bad_request
    end

    result = GithubWebhooks::Accept.call(
      delivery_id: delivery_id,
      event_type: event_type,
      payload: request.env.fetch(GithubWebhookAuthentication::BODY_ENV_KEY)
    )

    body = {
      status: result.status,
      duplicate: result.duplicate,
      events: result.events_count,
      fanouts: result.fanouts_count
    }
    body[:ignored_reason] = result.ignored_reason if result.ignored_reason
    Rails.logger.info(
      event: "github_webhook_accepted",
      request_id: request.request_id,
      delivery_id: delivery_id,
      status: result.status,
      events_count: result.events_count,
      fanouts_count: result.fanouts_count
    )
    render json: body, status: :ok
  rescue StandardError => error
    Rails.logger.error(
      event: "github_webhook_rolled_back",
      request_id: request.request_id,
      delivery_id: delivery_id,
      error_class: error.class.name
    )
    render json: { status: "rolled_back", error: "fanout_failed" }, status: :internal_server_error
  end
end
