require "test_helper"

class GithubWebhookEventNormalizerTest < ActiveSupport::TestCase
  test "issue changes and edited feedback remain hints without prior selection" do
    %w[opened edited closed labeled unlabeled].each do |action|
      result = Github::WebhookEventNormalizer.call(event_type: "issues", payload: { "action" => action, "issue" => { "number" => 10 } })
      assert_equal [ [ "issue", 10 ] ], result.events.map { |event| [ event.resource_kind, event.resource_number ] }
    end
    %w[created edited deleted].each do |action|
      result = Github::WebhookEventNormalizer.call(event_type: "issue_comment", payload: { "action" => action, "issue" => { "number" => 10, "updated_at" => "2026-09-22T00:00:00Z" } })
      assert_equal "issue", result.events.sole.resource_kind
    end
  end

  test "closing a managed issue PR also wakes its originating issue" do
    pull_request = ->(ref) { { "number" => 70, "merged" => true, "head" => { "ref" => ref, "sha" => "a" * 40 }, "updated_at" => "2026-11-13T18:54:00Z" } }
    result = Github::WebhookEventNormalizer.call(event_type: "pull_request", payload: { "action" => "closed", "pull_request" => pull_request.call("dirigent/issue-347") })
    assert_equal [ [ "pull_request", 70 ], [ "issue", 347 ] ], result.events.map { |event| [ event.resource_kind, event.resource_number ] }
    %w[feature/issue-347 dirigent/issue-0 dirigent/issue-347x].each do |ref|
      result = Github::WebhookEventNormalizer.call(event_type: "pull_request", payload: { "action" => "closed", "pull_request" => pull_request.call(ref) })
      assert_equal [ "pull_request" ], result.events.map(&:resource_kind)
    end
    result = Github::WebhookEventNormalizer.call(event_type: "pull_request", payload: { "action" => "synchronize", "pull_request" => pull_request.call("dirigent/issue-347") })
    assert_equal [ "pull_request" ], result.events.map(&:resource_kind)
  end

  test "feedback comments are hints without comment bodies or effect correlation" do
    payload = {
      "action" => "created",
      "issue" => { "number" => 65, "updated_at" => "2026-09-04T09:01:00Z", "pull_request" => {} },
      "comment" => { "id" => 6501, "body" => "Explanation\n\n<!-- dirigent-effect:11111111-1111-1111-1111-111111111111 -->" }
    }
    event = Github::WebhookEventNormalizer.call(event_type: "issue_comment", payload: payload).events.sole
    assert_equal [ "pull_request", 65 ], [ event.resource_kind, event.resource_number ]
    assert_equal({ "updated_at" => "2026-09-04T09:01:00.000000Z" }, event.metadata)
  end
end
