require "test_helper"

# Readiness and terminal outcomes arrive only through ordered worker task
# reports. Delivery keeps the durable nonce, thread reuse and deduplication.
class WorkerTaskNotificationsTest < ActionDispatch::IntegrationTest
  class RecordingDiscordClient
    attr_reader :deliveries

    def initialize(*results)
      @results = results
      @deliveries = []
    end

    def send_message(channel_id:, content:, nonce:, enforce_nonce:, allowed_user_ids: [])
      persisted = NotificationIntent.find_by!(provider_nonce: nonce)
      raise "intent was not durable before delivery" unless persisted.state == "delivering"

      @deliveries << { channel_id: channel_id, content: content, nonce: nonce, enforce_nonce: enforce_nonce, allowed_user_ids: allowed_user_ids }
      result = @results.shift || Discord::Message.new(id: "message-67")
      raise result if result.is_a?(Exception)

      result
    end
  end

  setup do
    @organization, @user, = create_foundation_records
    @project = Project.create!(organization: @organization, created_by: @user, name: "Readiness", development_mode: "automatic")
    @binding = @project.create_repository_binding!(organization: @organization, provider_repository_id: "194", provider_installation_id: "9001",
      owner: "Acme", name: "first", full_name: "Acme/first", normalized_full_name: "acme/first", default_branch: "main", private: true, html_url: "https://github.com/Acme/first")
    issued = issue_machine_login(@user)
    @headers = { "Authorization" => "Bearer #{issued.plaintext}", "Content-Type" => "application/json" }
    @worker = create_execution_session!(organization: @organization, project: @project, machine_login: issued.login,
      public_id: SecureRandom.uuid, protocol_version: WorkerContract::V1::Session::PROTOCOL_VERSION, client_name: "test", client_version: "test",
      development_mode: "automatic", development_policy_version: @project.development_policy_version, last_seen_at: Time.current)
    @path = "/worker/v1/sessions/#{@worker.public_id}"
    @previous_client = Discord.client
  end

  teardown do
    Discord.client = @previous_client
  end

  test "a ready care outcome records one durable merge-ready intent before delivery" do
    target = configure_discord_target

    assert_enqueued_with(job: DeliverNotificationIntentJob) { care(ready) }

    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")
    assert_equal "pending", intent.state
    assert_equal target, intent.discord_notification_target
    assert_equal @project.tasks.sole, intent.task
    assert_equal [ "pull_request", 67, "a" * 40, "workflow-v1", "evidence-v1" ],
      [ intent.resource_kind, intent.resource_number, intent.head_sha, intent.workflow_fingerprint, intent.evidence_version ]
    assert_equal target.channel_id, intent.destination_channel_id
    assert_nil intent.destination_thread_id
    assert_nil intent.delivery_attempted_at
  end

  test "waiting blocked and not-ready outcomes create no notification" do
    configure_discord_target
    outcomes = [
      [ "deferred", { summary: "Waiting for current-head CI checks" }, nil ],
      [ "blocked", { summary: "Needs input", handoff: { summary: "Choose behavior", unresolved_action: "Choose behavior" } }, nil ],
      [ "deferred", { summary: "Not ready", merge_readiness: readiness_payload(decision: "not_ready") }, nil ],
      [ "deferred", { summary: "Blocked", merge_readiness: readiness_payload(decision: "blocked") }, nil ],
      [ "blocked", { summary: "Verification failed" }, "verification_failed" ]
    ]
    assert_no_enqueued_jobs(only: DeliverNotificationIntentJob) do
      outcomes.each do |status, outcome, failure_code|
        care(outcome_body(**outcome), status: status, failure_code: failure_code, retry_count: failure_code ? 1 : 0)
      end
    end
    assert_empty @project.notification_intents
  end

  test "repeated reports and fresh attempts deduplicate one head workflow and evidence" do
    configure_discord_target
    attempt = care(ready)
    report(attempt)
    assert_response :ok
    care(ready)
    assert_equal 1, @project.notification_intents.where(kind: "merge_ready").count
    care(ready(head: "b" * 40), head: "b" * 40)
    assert_equal [ "a" * 40, "b" * 40 ], @project.notification_intents.order(:id).pluck(:head_sha)
  end

  test "readiness observed before a newer hint waits for the next attempt" do
    configure_discord_target
    first = hint
    attempt = care_report(sequence: 1, status: "running", event_cursor: first)
    report(attempt)
    assert_response :ok
    hint
    assert_no_enqueued_jobs(only: DeliverNotificationIntentJob) do
      report(attempt.merge(sequence: 2, status: "deferred", next_check_at: 15.minutes.from_now.iso8601, summary: "Ready", outcome: ready))
      assert_response :ok
    end
    assert_empty @project.notification_intents
    get "#{@path}/tasks", headers: @headers
    newer = response.parsed_body.fetch("events").sole.fetch("cursor")
    care(ready, event_cursor: newer)
    assert_equal 1, @project.notification_intents.count
  end

  test "readiness must name the head and pull request the attempt observed" do
    configure_discord_target
    [ ready(head: "c" * 40), ready(url: "https://github.com/acme/other/pull/67"), ready(number: 68) ].each do |outcome|
      attempt = care_report(sequence: 1, status: "running")
      report(attempt)
      report(attempt.merge(sequence: 2, status: "deferred", summary: "Ready", outcome: outcome))
      assert_response :bad_request
      report(attempt.merge(sequence: 2, status: "interrupted", summary: "Interrupted"))
    end
    assert_empty @project.notification_intents
  end

  test "credentials in readiness evidence never reach durable storage" do
    configure_discord_target
    attempt = care_report(sequence: 1, status: "running")
    report(attempt)
    outcome = ready
    outcome[:merge_readiness][:review_evidence] = "ghp_#{'x' * 36}"
    report(attempt.merge(sequence: 2, status: "deferred", summary: "Ready", outcome: outcome))
    assert_response :bad_request
    assert_empty @project.notification_intents
    assert_empty @project.tasks.sole.outcome
  end

  test "a missing Discord target records an actionable failed handoff" do
    assert_no_enqueued_jobs(only: DeliverNotificationIntentJob) { care(ready) }
    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")
    assert_equal [ "failed", "missing_target" ], [ intent.state, intent.failure_code ]
    assert_nil intent.discord_notification_target
    assert_not_nil intent.completed_at
  end

  test "merge-ready delivery reuses the pull request thread and a stable provider nonce" do
    target = configure_discord_target
    DiscordPullRequestThread.create!(organization: @organization, project: @project, discord_notification_target: target,
      pull_request_number: 67, channel_id: target.channel_id, thread_channel_id: "200", anchor_message_id: "anchor-67")
    discord = Discord.client = RecordingDiscordClient.new
    perform_enqueued_jobs(only: DeliverNotificationIntentJob) { care(ready) }

    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")
    assert_equal [ "delivered", "message-67", "200", 1 ], [ intent.state, intent.provider_message_id, intent.provider_thread_id, intent.attempt_count ]
    delivery = discord.deliveries.sole
    assert_equal [ "200", true, intent.provider_nonce, [ "123" ] ], delivery.values_at(:channel_id, :enforce_nonce, :nonce, :allowed_user_ids)
    assert_match(/^<@123> Dirigent says this PR is merge-ready\.$/, delivery.fetch(:content))
    assert_includes delivery.fetch(:content), "PR #67: Report readiness once"
    assert_includes delivery.fetch(:content), "Head: aaaaaaa"
    assert_includes delivery.fetch(:content), "- Issue #194 acceptance criteria verified"
    perform_enqueued_jobs(only: DeliverNotificationIntentJob) { care(ready) }
    DeliverNotificationIntentJob.perform_now(intent.public_id)
    assert_equal 1, discord.deliveries.length
  end

  test "a stale pull request thread falls back once to the configured channel" do
    target = configure_discord_target
    thread = DiscordPullRequestThread.create!(organization: @organization, project: @project, discord_notification_target: target,
      pull_request_number: 67, channel_id: target.channel_id, thread_channel_id: "200", anchor_message_id: "anchor-67")
    discord = Discord.client = RecordingDiscordClient.new(Discord::PermissionDenied.new("discord_missing_permission"), Discord::Message.new(id: "message-fallback"))
    care(ready)
    clear_enqueued_jobs
    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")

    assert_enqueued_with(job: DeliverNotificationIntentJob, args: [ intent.public_id ]) { DeliverNotificationIntentJob.perform_now(intent.public_id) }
    assert_equal [ "retrying", target.channel_id, nil ], [ intent.reload.state, intent.destination_channel_id, intent.destination_thread_id ]
    assert_not DiscordPullRequestThread.exists?(thread.id)
    DeliverNotificationIntentJob.perform_now(intent.public_id)
    assert_equal [ "delivered", "message-fallback", nil ], [ intent.reload.state, intent.provider_message_id, intent.provider_thread_id ]
    assert_equal [ "200", target.channel_id ], discord.deliveries.map { |delivery| delivery.fetch(:channel_id) }
  end

  test "an ambiguous Discord result retries with the same nonce instead of duplicating" do
    configure_discord_target
    discord = Discord.client = RecordingDiscordClient.new(Discord::AmbiguousDelivery.new("response lost"), Discord::Message.new(id: "message-recovered"))
    care(ready)
    clear_enqueued_jobs
    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")
    travel_to Time.utc(2026, 9, 23, 10) do
      DeliverNotificationIntentJob.perform_now(intent.public_id)
      assert_equal [ "ambiguous", "ambiguous_result", 1 ], [ intent.reload.state, intent.failure_code, intent.attempt_count ]
      assert_operator intent.run_after, :>, Time.current
    end
    travel_to(intent.run_after + 1.second) { DeliverNotificationIntentJob.perform_now(intent.public_id) }
    assert_equal [ "delivered", "message-recovered", 2 ], [ intent.reload.state, intent.provider_message_id, intent.attempt_count ]
    assert_equal [ intent.provider_nonce ] * 2, discord.deliveries.map { |delivery| delivery.fetch(:nonce) }
    assert discord.deliveries.all? { |delivery| delivery.fetch(:enforce_nonce) }
  end

  test "rate limits and temporary failures retry durably while a target failure remains actionable" do
    configure_discord_target
    Discord.client = RecordingDiscordClient.new(Discord::RateLimited.new("discord_rate_limited", retry_after: 120),
      Discord::Unavailable.new("discord_unavailable"), Discord::PermissionDenied.new("discord_missing_permission"))
    care(ready)
    clear_enqueued_jobs
    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")
    travel_to Time.utc(2026, 9, 23, 10) do
      DeliverNotificationIntentJob.perform_now(intent.public_id)
      assert_equal [ "retrying", "rate_limited" ], [ intent.reload.state, intent.failure_code ]
      assert_equal 2.minutes, intent.run_after - Time.current
    end
    travel_to intent.run_after + 1.second do
      DeliverNotificationIntentJob.perform_now(intent.public_id)
      assert_equal [ "retrying", "temporary_failure" ], [ intent.reload.state, intent.failure_code ]
    end
    travel_to(intent.run_after + 1.second) { DeliverNotificationIntentJob.perform_now(intent.public_id) }
    assert_equal [ "failed", "missing_permission", 3 ], [ intent.reload.state, intent.failure_code, intent.attempt_count ]
  end

  test "the sweeper recovers a delivery crash as ambiguous before retrying" do
    configure_discord_target
    care(ready)
    clear_enqueued_jobs
    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")
    crashed_at = Time.utc(2026, 9, 23, 10)
    intent.update!(state: "delivering", attempt_count: 1, delivery_attempted_at: crashed_at)
    assert_enqueued_with(job: DeliverNotificationIntentJob, args: [ intent.public_id ]) { SweepNotificationIntentsJob.perform_now(at: crashed_at + 1.minute) }
    assert_equal [ "ambiguous", "ambiguous_result", crashed_at + 1.minute ], [ intent.reload.state, intent.failure_code, intent.run_after ]
    intent.update!(state: "delivering", failure_code: nil, run_after: nil, attempt_count: 1, delivery_attempted_at: crashed_at)
    assert_no_enqueued_jobs(only: DeliverNotificationIntentJob) { SweepNotificationIntentsJob.perform_now(at: crashed_at + 4.minutes) }
    assert_equal [ "ambiguous", nil ], [ intent.reload.state, intent.run_after ]
  end

  test "an exhausted execution budget notifies once and survives ambiguous delivery" do
    configure_discord_target
    discord = Discord.client = RecordingDiscordClient.new(Discord::AmbiguousDelivery.new("unknown"))
    issue = { resource_kind: "issue", number: 194, attempt_id: SecureRandom.uuid, sequence: 1, status: "running", retry_count: 2, retry_limit: 3, summary: "Implementing" }
    report(issue)
    exhausted = issue.merge(sequence: 2, status: "blocked", retry_count: 3, failure_code: "verification_failed", summary: "Configured verification failed: correct the failure")
    2.times { report(exhausted); assert_response :ok }
    intent = NotificationIntent.find_by!(project: @project, kind: "terminal_failure")
    assert_equal [ "issue", 194, @project.tasks.sole ], [ intent.resource_kind, intent.resource_number, intent.task ]
    DeliverNotificationIntentJob.perform_now(intent.public_id)
    assert_equal "ambiguous", intent.reload.state
    intent.update!(run_after: Time.current)
    DeliverNotificationIntentJob.perform_now(intent.public_id)
    assert_equal "delivered", intent.reload.state
    assert_equal [ intent.provider_nonce ] * 2, discord.deliveries.map { |delivery| delivery[:nonce] }
    content = discord.deliveries.last.fetch(:content)
    assert_includes content, "https://github.com/acme/first/issues/194"
    assert_includes content, "Configured verification failed"
    assert_not_includes content, "Generation"
    assert discord.deliveries.all? { |delivery| delivery[:allowed_user_ids].empty? }
    assert_equal 1, @project.notification_intents.count
  end

  test "a failure that stops automatic work notifies once per head" do
    configure_discord_target
    3.times { care(outcome_body(summary: "Care readiness lacks review evidence"), status: "blocked", failure_code: "invalid_conclusion") }
    care(outcome_body(summary: "Care readiness lacks review evidence"), status: "blocked", failure_code: "invalid_conclusion", head: "b" * 40)
    intents = @project.notification_intents.where(kind: "terminal_failure").order(:id)
    assert_equal [ "a" * 40, "b" * 40 ], intents.pluck(:head_sha)
    assert_includes Notifications::Message.for_intent(intents.first), "https://github.com/acme/first/pull/67"
    care(outcome_body(summary: "Choose behavior", handoff: { summary: "Choose", unresolved_action: "Choose behavior" }), status: "blocked", head: "c" * 40)
    assert_equal 2, @project.notification_intents.count
  end

  test "the notifications tab shows concise durable handoff states" do
    configure_discord_target
    care(ready)
    intent = NotificationIntent.find_by!(project: @project, kind: "merge_ready")
    post session_path, params: { email_address: @user.email_address, password: "correct horse battery staple", organization_slug: @organization.slug }
    { "pending" => "Retrying", "ambiguous" => "Ambiguous", "failed" => "Failed", "delivered" => "Delivered" }.each do |state, label|
      intent.update!({ "pending" => { state: state }, "ambiguous" => { state: state, failure_code: "ambiguous_result" },
        "failed" => { state: state, failure_code: "missing_permission", completed_at: Time.current },
        "delivered" => { state: state, failure_code: nil, completed_at: Time.current, provider_message_id: "message-visible" } }.fetch(state))
      get project_path(@project, tab: "notifications")
      assert_select "[data-testid='notification-intent-#{intent.public_id}']", text: /Merge-ready handoff: #{label}/
    end
  end

  private

  def care(outcome, status: "deferred", head: "a" * 40, event_cursor: nil, failure_code: nil, retry_count: 0)
    attempt = care_report(sequence: 1, status: "running", head: head, event_cursor: event_cursor, retry_count: retry_count)
    report(attempt)
    assert_response :ok
    final = attempt.merge(sequence: 2, status: status, summary: outcome.fetch(:summary), outcome: outcome,
      next_check_at: 15.minutes.from_now.iso8601, failure_code: failure_code).compact
    report(final)
    assert_response :ok
    final
  end

  def care_report(sequence:, status:, head: "a" * 40, event_cursor: nil, retry_count: 0)
    { resource_kind: "pull_request", attempt_id: SecureRandom.uuid, number: 67, sequence: sequence, status: status, retry_count: retry_count,
      retry_limit: 3, summary: "Reviewing current head", observed_head: head, event_cursor: event_cursor }.compact
  end

  def ready(head: "a" * 40, url: "https://github.com/acme/first/pull/67", number: 67)
    outcome_body(summary: "Merge-ready for a human decision", merge_readiness: readiness_payload(head: head, url: url, number: number))
  end

  def outcome_body(summary:, **extra)
    { schema_version: "v1", status: "succeeded", summary: summary, evidence: [], **extra }
  end

  def readiness_payload(decision: "ready", head: "a" * 40, url: "https://github.com/acme/first/pull/67", number: 67)
    { decision: decision, head_sha: head, workflow_fingerprint: "workflow-v1", evidence_version: "evidence-v1",
      pull_request: { number: number, title: "Report readiness once", url: url },
      checks_summary: "Current-head checks: 3 successful, 0 skipped, 0 failed, 0 pending",
      review_evidence: "Dirigent PR review pass cleared this head.",
      resolved_spec_evidence: [ "Issue #194 acceptance criteria verified" ], mention: "<@123>" }
  end

  def hint
    RepositoryEvents::Record.call(repository_binding: @binding, source: "manual", event_type: "pull_request", action: "synchronize",
      resource_kind: "pull_request", resource_number: 67, head_sha: nil, metadata: {}).repository_event.id
  end

  def report(body)
    post "#{@path}/task-reports", params: body.to_json, headers: @headers
  end

  def configure_discord_target
    connection = DiscordConnection.connect!(organization: @organization, actor: @user, account: Discord::User.new(id: "4242", username: "octocat"),
      token: Discord::Token.new(access_token: "discord-access-token", refresh_token: "discord-refresh-token",
        access_token_expires_at: 8.hours.from_now, refresh_token_expires_at: 6.months.from_now, scopes: %w[identify guilds]))
    DiscordNotificationTarget.configure!(project: @project, connection: connection, guild: Discord::Guild.new(id: "9001", name: "Engineering"),
      channel: Discord::Channel.new(id: "100", name: "Deployments", type: 0, position: 1))
  end
end
