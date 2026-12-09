require "test_helper"
require "openssl"

class GithubWebhookIntakeTest < ActionDispatch::IntegrationTest
  include ActiveJob::TestHelper

  WEBHOOK_SECRET = "webhook-test-secret"

  class UnavailableQueueAdapter
    def enqueue(_job)
      raise ActiveJob::EnqueueError, "queue unavailable"
    end

    def enqueue_at(_job, _timestamp)
      raise ActiveJob::EnqueueError, "queue unavailable"
    end
  end

  setup do
    @original_webhook_secret = ENV["GITHUB_WEBHOOK_SECRET"]
    ENV["GITHUB_WEBHOOK_SECRET"] = WEBHOOK_SECRET

    @organization, @user, = create_foundation_records
    @project = create_bound_project(
      organization: @organization,
      creator: @user,
      repository_id: "4242",
      full_name: "Acme/Widget"
    )
  end

  teardown do
    ENV["GITHUB_WEBHOOK_SECRET"] = @original_webhook_secret
    clear_enqueued_jobs
  end

  test "one authenticated delivery advances every active project bound to the repository" do
    other_organization, other_user, = create_foundation_records(
      email: "other@example.com",
      slug: "other"
    )
    other_project = create_bound_project(
      organization: other_organization,
      creator: other_user,
      repository_id: "4242",
      full_name: "ACME/widget"
    )
    inactive_organization, inactive_user, = create_foundation_records(
      email: "inactive@example.com",
      slug: "inactive"
    )
    inactive_project = create_bound_project(
      organization: inactive_organization,
      creator: inactive_user,
      repository_id: "4242",
      full_name: "Acme/Widget",
      disabled: true
    )

    assert_no_enqueued_jobs do
      post_signed_webhook(
        delivery_id: "delivery-multi-project",
        event_type: "pull_request",
        payload: pull_request_payload(number: 60)
      )
    end

    assert_response :success
    assert_equal({
      "status" => "accepted",
      "duplicate" => false,
      "events" => 1,
      "fanouts" => 2
    }, response.parsed_body)

    delivery = GithubWebhookDelivery.find_by!(provider_delivery_id: "delivery-multi-project")
    assert_equal "accepted", delivery.status
    assert_equal 1, delivery.repository_events.count
    assert_equal 2, delivery.repository_event_fanouts.count

    monitors = ResourceMonitor.where(project: [ @project, other_project ]).order(:project_id)
    assert_equal 2, monitors.count
    assert monitors.all? { |monitor| monitor.resource_kind == "pull_request" }
    assert monitors.all? { |monitor| monitor.resource_number == 60 }
    assert monitors.all? { |monitor| monitor.event_cursor == delivery.repository_events.sole.id && monitor.consumed_event_cursor.zero? }
    assert_empty ResourceMonitor.where(project: inactive_project)
  end

  test "authentication precedes parsing and rejected requests leave no durable records" do
    post github_webhooks_path,
      params: "{not-json",
      headers: {
        "CONTENT_TYPE" => "application/json",
        "X-GitHub-Delivery" => "invalid-signature",
        "X-GitHub-Event" => "pull_request",
        "X-Hub-Signature-256" => "sha256=#{"0" * 64}"
      }

    assert_response :unauthorized
    assert_equal "invalid_signature", response.parsed_body.fetch("error")
    assert_empty GithubWebhookDelivery.all
    assert_empty RepositoryEvent.all
    assert_empty ResourceMonitor.all
    assert_empty RepositoryEventFanout.all
  end

  test "signed malformed and oversized payloads leave no durable records" do
    post_signed_raw_webhook(
      delivery_id: "malformed-delivery",
      event_type: "pull_request",
      body: "{not-json"
    )
    assert_response :bad_request
    assert_equal "malformed_payload", response.parsed_body.fetch("error")

    oversized_body = JSON.generate("padding" => "x" * GithubWebhookAuthentication::MAX_BODY_BYTES)
    post_signed_raw_webhook(
      delivery_id: "oversized-delivery",
      event_type: "pull_request",
      body: oversized_body
    )
    assert_response :content_too_large
    assert_equal "payload_too_large", response.parsed_body.fetch("error")

    assert_empty GithubWebhookDelivery.all
    assert_empty RepositoryEvent.all
    assert_empty ResourceMonitor.all
    assert_empty RepositoryEventFanout.all
  end

  test "a duplicate delivery returns its original semantic result without advancing work" do
    post_signed_webhook(
      delivery_id: "duplicate-delivery",
      event_type: "pull_request",
      payload: pull_request_payload(number: 61)
    )
    assert_response :success
    first_result = response.parsed_body
    monitor = ResourceMonitor.find_by!(project: @project)
    clear_enqueued_jobs

    assert_no_difference -> { GithubWebhookDelivery.count } do
      assert_no_difference -> { RepositoryEvent.count } do
        assert_no_difference -> { RepositoryEventFanout.count } do
          assert_no_difference -> { monitor.reload.event_cursor } do
            assert_no_enqueued_jobs do
              post_signed_webhook(
                delivery_id: "duplicate-delivery",
                event_type: "issues",
                payload: {
                  action: "labeled",
                  repository: { id: 4242, full_name: "Acme/Widget" },
                  label: { name: "dirigent:ready" },
                  issue: { number: 999 }
                }
              )
            end
          end
        end
      end
    end

    assert_response :success
    assert_equal first_result.except("duplicate"), response.parsed_body.except("duplicate")
    assert_equal true, response.parsed_body.fetch("duplicate")
  end

  test "an unknown event is durably ignored with a bounded reason" do
    assert_no_enqueued_jobs do
      post_signed_webhook(
        delivery_id: "unknown-delivery",
        event_type: "repository_vulnerability_alert",
        payload: {
          action: "create",
          repository: { id: 4242, full_name: "Acme/Widget" },
          secret: "must-not-be-stored"
        }
      )
    end

    assert_response :success
    assert_equal "ignored", response.parsed_body.fetch("status")
    assert_equal false, response.parsed_body.fetch("duplicate")
    assert_equal 0, response.parsed_body.fetch("events")
    assert_equal 0, response.parsed_body.fetch("fanouts")
    assert_operator response.parsed_body.fetch("ignored_reason").bytesize, :<=, 255

    delivery = GithubWebhookDelivery.find_by!(provider_delivery_id: "unknown-delivery")
    assert_equal "ignored", delivery.status
    assert_operator delivery.ignored_reason.bytesize, :<=, 255
    assert_empty delivery.repository_events
    assert_empty ResourceMonitor.all
    assert_not_includes delivery.attributes.to_json, "must-not-be-stored"
  end

  test "accepted GitHub facts survive a queue outage without dispatch" do
    original_adapter = ActiveJob::Base.queue_adapter
    ActiveJob::Base.queue_adapter = UnavailableQueueAdapter.new
    begin
      post_signed_webhook(
        delivery_id: "queue-outage-delivery",
        event_type: "pull_request",
        payload: pull_request_payload(number: 63)
      )
    ensure
      ActiveJob::Base.queue_adapter = original_adapter
    end

    assert_response :success
    assert_equal "accepted", response.parsed_body.fetch("status")
    monitor = ResourceMonitor.find_by!(project: @project, resource_number: 63)
    assert_equal RepositoryEvent.last.id, monitor.event_cursor
    assert_equal 0, monitor.consumed_event_cursor
    assert_empty @project.tasks
  end

  test "issue events remain durable hints without Rails issue dispatch" do
    post_signed_webhook(delivery_id: "issue-hint", event_type: "issues", payload: {
      action: "labeled", label: { name: "dirigent:ready" }, repository: { id: 4242, full_name: "Acme/Widget" },
      issue: { number: 65, state: "open", updated_at: "2026-09-04T09:00:00Z", labels: [ { name: "dirigent:ready" } ] }
    })
    assert_response :success
    assert RepositoryEvent.where(resource_kind: "issue", resource_number: 65).exists?
    assert_empty @project.tasks
    assert_equal 0, @project.resource_monitors.find_by!(resource_kind: "issue", resource_number: 65).consumed_event_cursor
  end

  test "only safe normalized metadata is durable and webhook signatures are filtered" do
    secret_marker = "provider-secret-must-not-survive"
    log_path = Rails.root.join("log/test.log")
    log_offset = File.size(log_path)
    payload = pull_request_payload(number: 64).merge(
      sender: { login: secret_marker },
      installation: { token: secret_marker },
      hook: { config: { secret: secret_marker } }
    )

    post_signed_webhook(
      delivery_id: "redacted-delivery",
      event_type: "pull_request",
      payload: payload
    )
    assert_response :success
    Rails.logger.flush
    emitted_log = File.binread(log_path, File.size(log_path) - log_offset, log_offset)
    assert_not_includes emitted_log, secret_marker

    %w[
      github_webhook_deliveries
      repository_events
      repository_event_fanouts
      resource_monitors
    ].each do |table|
      persisted_rows = ActiveRecord::Base.connection.select_value(<<~SQL)
        SELECT COALESCE(jsonb_agg(to_jsonb(rows))::text, '') FROM #{table} rows
      SQL
      assert_not_includes persisted_rows, secret_marker
    end

    event = RepositoryEvent.find_by!(github_webhook_delivery: GithubWebhookDelivery.last)
    assert_equal({ "labels" => [ "dirigent:watch" ], "head_ref" => "dirigent/issue-64", "authority" => "observation_only" }, event.metadata)
    filter = ActiveSupport::ParameterFilter.new(Rails.application.config.filter_parameters)
    assert_equal "[FILTERED]", filter.filter("X-Hub-Signature-256" => secret_marker).fetch("X-Hub-Signature-256")
  end

  private

  def create_bound_project(organization:, creator:, repository_id:, full_name:, archived: false, disabled: false)
    project = Project.create!(organization: organization, created_by: creator, name: full_name.split("/").last)
    project.update!(development_mode: "observation_only") if RepositoryBinding.where(provider_repository_id: repository_id.to_s).exists?
    owner, name = full_name.split("/", 2)
    project.create_repository_binding!(
      organization: organization,
      provider: "github",
      provider_repository_id: repository_id,
      provider_node_id: "R_#{repository_id}",
      owner: owner,
      name: name,
      full_name: full_name,
      default_branch: "main",
      private: true,
      archived: archived,
      disabled: disabled,
      html_url: "https://github.com/#{full_name}"
    )
    project
  end

  def post_signed_webhook(delivery_id:, event_type:, payload:)
    post_signed_raw_webhook(
      delivery_id: delivery_id,
      event_type: event_type,
      body: JSON.generate(payload)
    )
  end

  def post_signed_raw_webhook(delivery_id:, event_type:, body:)
    signature = OpenSSL::HMAC.hexdigest("SHA256", WEBHOOK_SECRET, body)
    post github_webhooks_path,
      params: body,
      headers: {
        "CONTENT_TYPE" => "application/json",
        "X-GitHub-Delivery" => delivery_id,
        "X-GitHub-Event" => event_type,
        "X-Hub-Signature-256" => "sha256=#{signature}"
      }
  end

  def pull_request_payload(number:)
    {
      action: "opened",
      repository: { id: 4242, full_name: "Acme/Widget", default_branch: "main" },
      pull_request: {
        labels: [ { name: "dirigent:watch" } ],
        number: number,
        updated_at: "2026-09-04T09:00:00Z",
        head: { ref: "dirigent/issue-#{number}", sha: "a" * 40 }
      },
      sender: { login: "should-not-be-persisted" }
    }
  end
end
