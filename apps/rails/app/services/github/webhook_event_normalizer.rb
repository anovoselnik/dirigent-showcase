module Github
  class WebhookEventNormalizer
    Result = Data.define(:events, :ignored_reason, :repository, :action)
    Event = Data.define(:resource_kind, :resource_number, :head_sha, :metadata)
    RepositoryIdentity = Data.define(:provider_id, :full_name, :normalized_full_name, :default_branch)

    DIRIGENT_READY_LABEL = "dirigent:ready"
    MANAGED_ISSUE_BRANCH = %r{\Adirigent/issue-([1-9][0-9]{0,18})\z}
    PULL_REQUEST_ACTIONS = %w[opened synchronize reopened ready_for_review converted_to_draft labeled unlabeled edited].to_set.freeze

    def self.call(event_type:, payload:)
      new(event_type: event_type, payload: payload).call
    end

    def initialize(event_type:, payload:)
      @event_type = event_type
      @payload = payload
    end

    def call
      events = case event_type
      when "pull_request" then pull_request_events
      when "pull_request_review" then pull_request_review_events
      when "pull_request_review_comment" then pull_request_review_comment_events
      when "issue_comment" then issue_comment_events
      when "check_run" then completed_pull_request_events(payload["check_run"])
      when "check_suite" then completed_pull_request_events(payload["check_suite"])
      when "workflow_run" then completed_pull_request_events(payload["workflow_run"])
      when "issues" then issue_events
      when "push" then push_events
      else []
      end

      reason = if events.empty?
        "event #{event_type}/#{bounded_string(payload["action"], 100) || "-"} maps to no repository events"
      end
      Result.new(
        events: events,
        ignored_reason: reason&.truncate(255),
        repository: repository_identity,
        action: bounded_string(payload["action"], 100)
      )
    end

    private

    attr_reader :event_type, :payload

    def repository_identity
      repository = payload["repository"]
      repository = {} unless repository.is_a?(Hash)
      provider_id = repository["id"]
      provider_id = provider_id.to_s if provider_id.is_a?(Integer)
      provider_id = bounded_string(provider_id, 100)
      full_name = bounded_string(repository["full_name"], 255)
      RepositoryIdentity.new(
        provider_id: provider_id,
        full_name: full_name,
        normalized_full_name: full_name&.strip&.downcase,
        default_branch: bounded_string(repository["default_branch"], 255)
      )
    end

    def pull_request_events
      pull_request = payload["pull_request"]
      return [] unless pull_request.is_a?(Hash)

      return event_for_pull_request(pull_request, closed: true) + published_issue_events(pull_request) if payload["action"] == "closed"
      return [] unless PULL_REQUEST_ACTIONS.include?(payload["action"])

      event_for_pull_request(pull_request)
    end

    def pull_request_review_events
      return [] unless %w[submitted edited dismissed].include?(payload["action"])

      current_pull_request_event
    end

    def pull_request_review_comment_events
      return [] unless %w[created edited deleted].include?(payload["action"])

      current_pull_request_event
    end

    def current_pull_request_event
      pull_request = payload["pull_request"]
      return [] unless pull_request.is_a?(Hash)

      event_for_pull_request(pull_request)
    end

    def issue_comment_events
      issue = payload["issue"]
      return [] unless %w[created edited deleted].include?(payload["action"]) && issue.is_a?(Hash)

      number = positive_number(issue["number"])
      return [] unless number
      updated_at = RepositoryResources::Baseline.normalize_time(issue["updated_at"])
      return [] unless updated_at

      [ Event.new(
        resource_kind: issue["pull_request"].is_a?(Hash) ? "pull_request" : "issue",
        resource_number: number,
        head_sha: nil,
        metadata: { "updated_at" => updated_at }
      ) ]
    end

    def completed_pull_request_events(container)
      return [] unless payload["action"] == "completed" && container.is_a?(Hash)

      pull_requests = container["pull_requests"]
      return [] unless pull_requests.is_a?(Array)

      head = RepositoryResources::Baseline.normalize_sha(container["head_sha"])
      return [] unless head
      pull_requests.filter_map do |pull_request|
        next unless pull_request.is_a?(Hash)
        number = positive_number(pull_request["number"])
        next unless number
        Event.new(resource_kind: "pull_request", resource_number: number, head_sha: head,
          metadata: { "ci_head_sha" => head, "ci_provider_id" => positive_number(container["id"]),
            "ci_conclusion" => bounded_string(container["conclusion"], 40),
            "ci_evidence_url" => bounded_string(container["html_url"] || container["details_url"], 300) }.compact)
      end.uniq { |event| event.resource_number }
    end

    def issue_events
      issue = payload["issue"]
      return [] unless issue.is_a?(Hash)

      action = payload["action"]
      return [] unless action.in?(%w[opened edited labeled unlabeled closed reopened transferred milestoned demilestoned])
      number = positive_number(issue["number"])
      return [] unless number

      [ Event.new(resource_kind: "issue", resource_number: number, head_sha: nil, metadata: {}) ]
    end

    def push_events
      ref = bounded_string(payload["ref"], 255)
      return [] unless ref&.start_with?("refs/heads/") && Effects::Payload.safe_branch?(ref.delete_prefix("refs/heads/"))

      [ Event.new(
        resource_kind: "repository",
        resource_number: nil,
        head_sha: bounded_sha(payload["after"]),
        metadata: { "ref" => ref, "before" => bounded_sha(payload["before"]) }.compact
      ) ]
    end

    def event_for_pull_request(pull_request, closed: false)
      number = positive_number(pull_request["number"])
      return [] unless number

      head_ref = bounded_string(pull_request.dig("head", "ref"), 255)
      metadata = RepositoryMonitoring::PullRequestSnapshot.from(pull_request)
      metadata["head_ref"] = head_ref if head_ref
      metadata["merged"] = true if pull_request["merged"] == true
      metadata["state"] = "closed_or_unselected" if closed
      head_sha = RepositoryResources::Baseline.normalize_sha(pull_request.dig("head", "sha"))
      return [] unless closed || head_sha && RepositoryResources::Baseline.normalize_time(pull_request["updated_at"])

      [ Event.new(
        resource_kind: "pull_request",
        resource_number: number,
        head_sha: head_sha,
        metadata: metadata
      ) ]
    end

    # A merged or closed issue PR settles the originating issue's merge wait, so
    # its close also wakes that issue instead of leaving it to a slow recheck.
    def published_issue_events(pull_request)
      number = bounded_string(pull_request.dig("head", "ref"), 255)&.match(MANAGED_ISSUE_BRANCH)&.then { |match| positive_number(match[1]) }
      return [] unless number

      [ Event.new(resource_kind: "issue", resource_number: number, head_sha: nil, metadata: {}) ]
    end

    def positive_number(value)
      number = Integer(value, exception: false)
      number if number&.positive? && number <= 9_223_372_036_854_775_807
    end

    def bounded_sha(value)
      sha = bounded_string(value, 64)
      sha if sha&.match?(/\A[0-9a-f]{7,64}\z/i)
    end

    def bounded_string(value, maximum)
      value if value.is_a?(String) && value.bytesize <= maximum
    end
  end
end
