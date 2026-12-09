require "json"
require "net/http"

module Operations
  # Production smoke for the Node worker retirement: every retired endpoint is
  # rejected by the deployed origin, and every connected worker speaks the
  # current protocol and reports healthy.
  class RetiredWorkerProtocolSmoke
    HEALTHY_STATES = %w[idle busy].freeze

    def self.run(origin:, at: Time.current)
      base = URI(origin)
      raise ArgumentError, "An http(s) origin is required" unless base.is_a?(URI::HTTP) && base.host.present?

      probe = lambda do |method, path|
        response = Net::HTTP.start(base.host, base.port, use_ssl: base.scheme == "https",
          open_timeout: 5, read_timeout: 10) do |http|
          http.send_request(method, path, method == "GET" ? nil : "{}", "Content-Type" => "application/json")
        end
        [ response.code.to_i, response.body ]
      end
      evaluate(probe: probe, at: at)
    end

    def self.evaluate(probe:, at: Time.current)
      stop_conditions = []

      protocol = RetiredWorkerProtocol::PROBES.map do |method, path|
        status, body = probe.call(method, path)
        code = begin
          JSON.parse(body.to_s).dig("error", "code")
        rescue JSON::ParserError
          nil
        end
        rejected = status == 410 && code == RetiredWorkerProtocol::ERROR_CODE
        stop_conditions << "Retired endpoint was not rejected: #{method} #{path} (#{status})" unless rejected
        { "method" => method, "path" => path, "status" => status, "rejected" => rejected }
      end

      active = WorkerSession.where(released_at: nil)
        .where(last_seen_at: WorkerSession::CONNECTED_WITHIN.ago(at)..)
        .order(:id)
      workers = active.map do |session|
        current = session.protocol_version == WorkerContract::V1::Session::PROTOCOL_VERSION
        healthy = current && HEALTHY_STATES.include?(session.health_state)
        stop_conditions << "Active worker #{session.public_id} is not healthy on the current protocol" unless healthy
        { "public_id" => session.public_id, "project_id" => session.project_id,
          "protocol_version" => session.protocol_version, "health_state" => session.health_state, "healthy" => healthy }
      end
      stop_conditions << "No active worker is connected" if workers.empty?

      { "status" => stop_conditions.empty? ? "passed" : "failed", "checked_at" => at.utc.iso8601,
        "retired_protocol" => protocol, "active_workers" => workers, "stop_conditions" => stop_conditions }
    end
  end
end
