module Effects
  # Controller action kinds a project may allow and the branch names they may target.
  module Payload
    KINDS = %w[issue_comment repair_pull_request resolve_bot_thread promote_pull_request].freeze

    def self.safe_branch?(value)
      value.is_a?(String) && value.match?(/\A[A-Za-z0-9][A-Za-z0-9._\/-]{0,199}\z/) &&
        !value.include?("..") && !value.include?("//") && !value.end_with?("/", ".", ".lock")
    end
  end
end
