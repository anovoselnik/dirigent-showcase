module RepositoryMonitoring
  class Selection
    WATCH_LABEL = "dirigent:watch".freeze
    FIELDS = {
      "excluded_authors" => /\A[A-Za-z0-9_\[\]-]+\z/,
      "excluded_labels" => /\A[^\r\n]+\z/
    }.freeze

    def self.valid?(policy)
      return false unless policy.is_a?(Hash) && policy.keys.sort == FIELDS.keys.sort
      FIELDS.all? do |key, pattern|
        values = policy[key]
        values.is_a?(Array) && values.length <= 100 && values.uniq == values &&
          values.all? { |value| value.is_a?(String) && value.length.between?(1, 100) && pattern.match?(value) }
      end
    end
  end
end
