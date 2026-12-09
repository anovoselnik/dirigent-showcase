require "json"

class JsonLogFormatter < Logger::Formatter
  SAFE_KEYS = %i[
    event request_id delivery_id intent_id session_id organization_id project_id
    status state error_class events_count fanouts_count recovered_count
  ].freeze
  MAX_VALUE_BYTES = 255

  def call(severity, time, _progname, message)
    payload = {
      timestamp: time.utc.iso8601(6),
      severity: severity,
      service: "dirigent-rails"
    }
    if message.respond_to?(:to_h)
      payload.merge!(message.to_h.symbolize_keys.slice(*SAFE_KEYS).transform_values { |value| bounded(value) })
    else
      payload[:message] = bounded(message)
    end
    JSON.generate(payload) << "\n"
  end

  private

  def bounded(value)
    return value if value.is_a?(Numeric) || value == true || value == false || value.nil?

    value.to_s.byteslice(0, MAX_VALUE_BYTES)
  end
end
