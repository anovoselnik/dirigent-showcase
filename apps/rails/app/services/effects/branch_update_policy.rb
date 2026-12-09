module Effects
  # The worker applies this project policy to watched and published PR branches.
  module BranchUpdatePolicy
    DEFAULT = { "strategy" => "manual", "conflicts" => "manual", "max_attempts" => 0, "timeout_seconds" => 0, "owned_pull_requests" => [] }.freeze

    AUTOMATIC = DEFAULT.merge("strategy" => "rebase", "conflicts" => "agent", "max_attempts" => 3, "timeout_seconds" => 600).freeze

    def self.effective(project)
      (project.development_mode == "automatic" ? AUTOMATIC : DEFAULT).merge(project.effect_policy.fetch("branch_update", {}))
    end

    def self.valid?(value, automatic: false)
      return false unless value.is_a?(Hash) && (value.keys - DEFAULT.keys).empty?
      p = (automatic ? AUTOMATIC : DEFAULT).merge(value)
      %w[manual merge rebase].include?(p["strategy"]) && %w[manual agent].include?(p["conflicts"]) &&
        p["max_attempts"].is_a?(Integer) && p["max_attempts"].in?(0..10) &&
        p["timeout_seconds"].is_a?(Integer) && p["timeout_seconds"].in?(0..1800) &&
        (p["conflicts"] != "agent" || p["max_attempts"].positive? && p["timeout_seconds"].positive?) &&
        p["owned_pull_requests"].is_a?(Array) && p["owned_pull_requests"].size <= 100 &&
        p["owned_pull_requests"].all? { |n| n.is_a?(Integer) && n.positive? }
    end
  end
end
