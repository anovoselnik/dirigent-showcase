require "test_helper"

class ProductionOperabilityTest < ActionDispatch::IntegrationTest
  include ActiveJob::TestHelper

  test "operators can scrape bounded coordinator and dependency metrics" do
    get metrics_path

    assert_response :success
    assert response.media_type.start_with?("text/plain")
    %w[
      dirigent_webhook_deliveries_total
      dirigent_webhook_fanouts_total
      dirigent_pending_repository_hints
      dirigent_tasks
      dirigent_tasks_retrying
      dirigent_sweeper_recoverable_work
      dirigent_notification_intents_ambiguous
      dirigent_jobs
      dirigent_live_connections
      dirigent_provider_rate_limited
      dirigent_database_pool_saturation_ratio
      dirigent_backup_age_seconds
    ].each { |name| assert_includes response.body, name }

    refute_match(/lease_token|token_digest|parameters|message_payload|repository_full_name/, response.body)
  end


  test "retention removes expired history in batches without deleting current durable work" do
    organization, admin, = create_foundation_records
    project = Project.create!(organization: organization, created_by: admin, name: "Retention")
    binding = project.create_repository_binding!(
      organization: organization,
      provider_repository_id: "retention",
      owner: "Acme",
      name: "Retention",
      full_name: "Acme/Retention",
      normalized_full_name: "acme/retention",
      default_branch: "main",
      private: true,
      html_url: "https://github.com/Acme/Retention"
    )
    monitor = project.resource_monitors.create!(
      organization: organization,
      repository_binding: binding,
      resource_kind: "issue",
      resource_number: 70
    )
    task = monitor.create_task!(project: project, repository_binding: binding, public_id: SecureRandom.uuid,
      status: "completed", created_at: 45.days.ago, updated_at: 45.days.ago)
    expired_session = BrowserSession.create!(
      organization: organization,
      user: admin,
      token_digest: Digest::SHA256.hexdigest("expired-history"),
      created_at: 60.days.ago,
      last_used_at: 50.days.ago,
      expires_at: 45.days.ago
    )
    oauth_attempt = GithubOauthAttempt.create!(
      organization: organization,
      browser_session: expired_session,
      initiated_by: admin,
      state_digest: Digest::SHA256.hexdigest("expired-oauth-state"),
      code_verifier: "expired-code-verifier",
      return_to: "/projects",
      created_at: 50.days.ago,
      updated_at: 50.days.ago,
      expires_at: 45.days.ago
    )
    old_delivery = GithubWebhookDelivery.create!(
      provider_delivery_id: "delivery-retention-70",
      event_type: "ping",
      status: "ignored",
      ignored_reason: "unsupported",
      received_at: 45.days.ago,
      created_at: 45.days.ago,
      updated_at: 45.days.ago
    )

    result = Operations::Retention.sweep(at: Time.current, batch_size: 10)

    assert_equal 1, result.fetch(:browser_sessions)
    assert_equal 1, result.fetch(:oauth_attempts)
    assert_equal 0, result.fetch(:webhook_bodies)
    assert_not BrowserSession.exists?(expired_session.id)
    assert_not GithubOauthAttempt.exists?(oauth_attempt.id)
    assert GithubWebhookDelivery.exists?(old_delivery.id), "delivery identity must remain replay-protected"
    assert ResourceMonitor.exists?(monitor.id)
    assert Task.exists?(task.id), "durable task history is never age-deleted"
  end

  test "production capacity defaults leave database headroom" do
    snapshot = Operations::Capacity.snapshot(
      web_processes: 2,
      web_threads: 5,
      job_processes: 2,
      job_threads: 3,
      database_max_connections: 100,
      database_headroom: 20
    )

    assert_equal 20, snapshot.fetch(:application_connections)
    assert_equal 12, snapshot.fetch(:queue_connections)
    assert_equal 48, snapshot.fetch(:connection_headroom)
    assert snapshot.fetch(:valid)

    database_configs = ActiveRecord::Base.configurations.configs_for(env_name: Rails.env).index_by(&:name)
    assert_equal 5, database_configs.fetch("primary").max_connections
    assert_equal 3, database_configs.fetch("queue").max_connections
    queue_worker = SolidQueue::Configuration.new.configured_processes.find { |process| process.kind == :worker }
    assert_equal 3, queue_worker.attributes.fetch(:threads)
    assert_equal 1, queue_worker.attributes.fetch(:processes)
  end

  test "metrics authentication is available without changing metric labels" do
    previous = ENV["METRICS_BEARER_TOKEN"]
    ENV["METRICS_BEARER_TOKEN"] = "operator-metrics-token"

    get metrics_path
    assert_response :unauthorized

    get metrics_path, headers: { "Authorization" => "Bearer operator-metrics-token" }
    assert_response :success
    assert_includes response.body, "dirigent_database_pool_saturation_ratio"
  ensure
    ENV["METRICS_BEARER_TOKEN"] = previous
  end
end
