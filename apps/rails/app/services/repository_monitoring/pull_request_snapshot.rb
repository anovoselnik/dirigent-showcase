module RepositoryMonitoring
  # Bounded pull request facts retained with a repository hint for diagnosis.
  # The worker rereads current GitHub state before acting on any hint.
  class PullRequestSnapshot
    def self.from(record)
      snapshot = { "authority" => "observation_only" }
      snapshot["state"] = record["state"] == "closed" ? "closed_or_unselected" : "open" if record.key?("state")
      snapshot["author"] = record.dig("user", "login").to_s.first(100) if record["user"].is_a?(Hash)
      if record.key?("labels")
        snapshot["labels"] = Array(record["labels"]).filter_map { |label| label["name"].to_s.first(100) if label.is_a?(Hash) }.first(100)
      end
      snapshot["draft"] = record["draft"] == true if record.key?("draft")
      head_repository = record.dig("head", "repo", "id")
      base_repository = record.dig("base", "repo", "id")
      snapshot["fork"] = head_repository != base_repository if head_repository && base_repository
      snapshot["head_ref"] = record.dig("head", "ref").to_s.first(255) if record.dig("head", "ref")
      snapshot["base_ref"] = record.dig("base", "ref").to_s.first(200) if record.dig("base", "ref")
      snapshot["base_sha"] = record.dig("base", "sha") if RepositoryResources::Baseline.normalize_sha(record.dig("base", "sha"))
      snapshot["merged"] = record["merged"] == true if record.key?("merged")
      snapshot
    end
  end
end
