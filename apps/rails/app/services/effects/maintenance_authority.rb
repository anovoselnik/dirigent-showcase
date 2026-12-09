module Effects
  module MaintenanceAuthority
    LISTS = %w[maintenance_authors maintenance_labels maintenance_branches bot_logins].freeze

    def self.valid_policy?(policy, automatic: false)
      return false unless BranchUpdatePolicy.valid?(policy.fetch("branch_update", {}), automatic: automatic)
      LISTS.all? do |key|
        values = policy.fetch(key, [])
        values.is_a?(Array) && values.length <= 100 && values.uniq == values &&
          values.all? { |value| value.is_a?(String) && value.length.in?(1..200) && !value.match?(/[\r\n\0]/) }
      end && (policy["shadow_evidence_sha256"].blank? || policy["shadow_evidence_sha256"].match?(/\A[0-9a-f]{64}\z/))
    end
  end
end
