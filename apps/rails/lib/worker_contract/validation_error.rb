module WorkerContract
  class ValidationError < Committee::ValidationError
    def error_body
      {
        error: {
          code: error_code,
          message: safe_message,
          request_id: request_id,
          retryable: false
        }
      }
    end

    private

    def error_code
      return "invalid_request" if status == 400
      return "not_found" if status == 404

      "invalid_response"
    end

    def safe_message
      if status == 400 && (version = incompatible_protocol)
        return "Worker protocol #{version} is not #{current_protocol}; update Dirigent and the Rails coordinator to the same protocol revision"
      end
      return "Request does not match worker contract v1" if status == 400
      return "Worker contract endpoint not found" if status == 404

      "Response does not match worker contract v1"
    end

    def current_protocol
      WorkerContract::V1::Session::PROTOCOL_VERSION
    end

    # A worker from another coordinated revision gets an update action instead
    # of a schema diagnostic. Only the bounded version string is echoed.
    def incompatible_protocol
      body = request&.body
      return unless body
      body.rewind
      version = JSON.parse(body.read(64.kilobytes).to_s)["protocol_version"]
      version if version.is_a?(String) && version != current_protocol && version.match?(/\A[A-Za-z0-9.-]{1,32}\z/)
    rescue JSON::ParserError, NoMethodError, TypeError
      nil
    ensure
      body&.rewind
    end

    def request_id
      request&.get_header("action_dispatch.request_id") ||
        request&.get_header("HTTP_X_REQUEST_ID") ||
        "unavailable"
    end
  end
end
