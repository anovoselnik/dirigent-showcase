module Effects
  module PublicationPolicy
    DEFAULT = { "readiness" => "ready" }.freeze
    READINESS = %w[ready draft].freeze

    def self.effective(project)
      DEFAULT.merge(project.effect_policy.fetch("publication", {}))
    end

    def self.valid?(value)
      value.is_a?(Hash) && (value.keys - DEFAULT.keys).empty? && READINESS.include?(DEFAULT.merge(value)["readiness"])
    end
  end
end
