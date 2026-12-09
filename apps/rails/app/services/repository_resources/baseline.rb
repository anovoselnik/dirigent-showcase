module RepositoryResources
  # Normalizes provider identities carried by repository hints.
  module Baseline
    def self.normalize_sha(value)
      sha = value.to_s.downcase
      sha if sha.match?(/\A[0-9a-f]{40,64}\z/)
    end

    def self.normalize_time(value)
      Time.iso8601(value.to_s).utc.iso8601(6)
    rescue ArgumentError
      nil
    end
  end
end
