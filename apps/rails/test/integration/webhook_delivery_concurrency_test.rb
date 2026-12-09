require "test_helper"

class WebhookDeliveryConcurrencyTest < ActiveSupport::TestCase
  self.use_transactional_tests = false

  setup do
    clear_records
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Widget")
    @binding = @project.create_repository_binding!(
      organization: @organization,
      provider: "github",
      provider_repository_id: "4242",
      provider_node_id: "R_4242",
      owner: "Acme",
      name: "Widget",
      full_name: "Acme/Widget",
      default_branch: "main",
      private: true,
      archived: false,
      disabled: false,
      html_url: "https://github.com/Acme/Widget"
    )
  end

  teardown do
    clear_records
  end

  test "concurrent copies of one provider delivery fan out exactly once" do
    ready = Queue.new
    start = Queue.new
    results = Queue.new
    failures = Queue.new
    payload = {
      "action" => "opened",
      "repository" => { "id" => 4242, "full_name" => "Acme/Widget" },
      "pull_request" => { "labels" => [ { "name" => "dirigent:watch" } ],
        "number" => 61,
        "updated_at" => "2026-09-04T09:01:00Z",
        "head" => { "ref" => "dirigent/issue-61", "sha" => "b" * 40 }
      }
    }

    threads = 2.times.map do
      Thread.new do
        ready << true
        start.pop
        results << GithubWebhooks::Accept.call(
          delivery_id: "same-concurrent-delivery",
          event_type: "pull_request",
          payload: payload
        )
      rescue StandardError => error
        failures << error
      ensure
        ActiveRecord::Base.connection_handler.clear_active_connections!
      end
    end

    2.times { ready.pop(timeout: 2) }
    2.times { start << true }
    threads.each(&:join)

    assert_empty failures
    semantic_results = 2.times.map { results.pop }
    assert_equal [ false, true ], semantic_results.map(&:duplicate).sort_by(&:to_s)
    assert semantic_results.all? { |result| result.status == "accepted" }
    assert semantic_results.all? { |result| result.events_count == 1 && result.fanouts_count == 1 }
    assert_equal 1, GithubWebhookDelivery.where(provider_delivery_id: "same-concurrent-delivery").count
    assert_equal 1, RepositoryEvent.count
    assert_equal 1, RepositoryEventFanout.count
    monitor = ResourceMonitor.find_by!(project: @project, resource_number: 61)
    assert_equal RepositoryEvent.sole.id, monitor.event_cursor
  end

  private

  def clear_records
    Publication.delete_all
    TaskAttempt.delete_all
    Task.delete_all
    RepositoryEventFanout.delete_all
    ResourceMonitor.delete_all
    RepositoryEvent.delete_all
    GithubWebhookDelivery.delete_all
    WorkerSession.delete_all
    RepositoryBinding.delete_all
    Project.delete_all
    GithubOauthAttempt.delete_all
    GithubConnection.delete_all
    NoopCommand.delete_all
    OrganizationStatus.delete_all
    BrowserSession.delete_all
    Membership.delete_all
    User.delete_all
    Organization.delete_all
  end
end
