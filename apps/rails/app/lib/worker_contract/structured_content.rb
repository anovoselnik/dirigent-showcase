module WorkerContract
  class StructuredContent
    SECRET_PATTERNS = [
      /\bgithub_pat_[A-Za-z0-9_]{20,}\b/,
      /\bgh[opusr]_[A-Za-z0-9]{20,}\b/,
      /dgm_v1_[A-Za-z0-9_-]{43}/,
      /\bBearer\s+[A-Za-z0-9._~-]{20,}\b/i,
      /-----BEGIN [A-Z ]*PRIVATE KEY-----/,
      /^diff --git /,
      /^@@ -\d+(?:,\d+)? \+\d+(?:,\d+)? @@/
    ].freeze

    def self.validate!(value)
      strings(value).each do |content|
        if SECRET_PATTERNS.any? { |pattern| pattern.match?(content) }
          raise InvalidRequest, "Structured outcome contains content that must remain local"
        end
      end

      value
    end

    def self.strings(value)
      case value
      when Hash
        value.values.flat_map { |nested| strings(nested) }
      when Array
        value.flat_map { |nested| strings(nested) }
      when String
        [ value ]
      else
        []
      end
    end
    private_class_method :strings
  end
end
