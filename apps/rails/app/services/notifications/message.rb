module Notifications
  class Message
    MAX_LENGTH = 1_900

    def self.for_intent(intent)
      intent.kind == "merge_ready" ? merge_ready(intent.message_payload) : handoff(intent.message_payload)
    end

    def self.handoff(payload)
      truncate([ "Dirigent: #{payload.fetch('result').humanize}",
        "#{payload.fetch('repository')} · #{payload.fetch('resource_kind').humanize} ##{payload.fetch('resource_number')}",
        payload.fetch("url"), payload.fetch("summary"), "Action: #{payload.fetch('action')}" ].join("\n"))
    end

    def self.merge_ready(payload)
      pull_request = payload.fetch("pull_request")
      headline = payload["mention"].present? ?
        "#{payload.fetch("mention")} Dirigent says this PR is merge-ready." :
        "Dirigent says this PR is merge-ready."
      lines = [
        headline,
        "PR ##{pull_request.fetch("number")}: #{pull_request.fetch("title")}",
        pull_request.fetch("url"),
        "Head: #{payload.fetch("head_sha").first(7)}",
        "Checks: #{payload.fetch("checks_summary")}",
        "Review: #{payload.fetch("review_evidence")}",
        "Spec:",
        *payload.fetch("resolved_spec_evidence").map { |evidence| "- #{evidence}" }
      ]
      truncate(lines.join("\n"))
    end

    def self.allowed_user_ids(payload)
      match = /\A<@!?([1-9]\d{0,99})>\z/.match(payload["mention"].to_s)
      match ? [ match[1] ] : []
    end

    def self.truncate(content)
      return content if content.length <= MAX_LENGTH

      "#{content.first(MAX_LENGTH - 15)}... [truncated]"
    end
    private_class_method :truncate
  end
end
