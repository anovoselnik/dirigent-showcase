class RetiredWorkerProtocolsController < ActionController::API
  def show
    # Record only the route so observation can prove no caller remains.
    Rails.logger.warn(
      event: "retired_worker_protocol_request",
      request_id: request.request_id,
      method: request.request_method,
      path: request.path
    )

    render json: {
      error: {
        code: RetiredWorkerProtocol::ERROR_CODE,
        message: "The Node worker protocol is retired; install the current Dirigent worker",
        request_id: request.request_id,
        retryable: false
      }
    }, status: :gone
  end
end
