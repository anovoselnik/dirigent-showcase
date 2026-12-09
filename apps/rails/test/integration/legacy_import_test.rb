require "test_helper"

class LegacyImportTest < ActionDispatch::IntegrationTest
  setup do
    @legacy_schema = "legacy_import_#{SecureRandom.hex(8)}"
    @legacy_configuration = ActiveRecord::Base.connection_db_config.configuration_hash.merge(
      schema_search_path: @legacy_schema
    )
    LegacyImport::Record.establish_connection(@legacy_configuration)
    LegacyImport::Record.connection.execute(%(CREATE SCHEMA "#{@legacy_schema}"))
    LegacyImport::Record.connection.schema_search_path = @legacy_schema
    legacy_migrations.each do |path|
      sql = File.read(path)
      sql = sql.sub("('WORKER', 'ADMIN', 'LEGACY')", "('WORKER', 'ADMIN', 'LEGACY', 'PROJECT')")
      sql = sql.sub("('PENDING', 'DELIVERED')", "('PENDING', 'DELIVERED', 'UNKNOWN')")
      sql = sql.sub(%(ALTER TYPE "ApiKeyKind" ADD VALUE 'PROJECT';), "")
      LegacyImport::Record.connection.raw_connection.exec(sql)
    end
  end

  teardown do
    LegacyImport::Record.connection.execute(%(DROP SCHEMA IF EXISTS "#{@legacy_schema}" CASCADE))
    LegacyImport::Record.remove_connection
  end

  test "approved manifest classifies every legacy table and column" do
    manifest = LegacyImport::Manifest.load

    assert_equal 1, manifest.version
    assert manifest.approved?
    assert_equal expected_legacy_columns.keys.sort, manifest.tables.keys.sort

    expected_legacy_columns.each do |table, columns|
      classification = manifest.table(table)

      assert_includes %w[import derive archive-only discard], classification.fetch("disposition")
      assert_equal columns.sort, classification.fetch("columns").keys.sort
      classification.fetch("columns").each_value do |column|
        assert_includes %w[import derive archive-only discard], column.fetch("disposition")
      end
    end
  end

  test "offline import is rerunnable and reports reconciled safe outcomes" do
    ids = seed_valid_legacy_snapshot
    notification_count = NotificationIntent.count
    task_count = Task.count

    first_report = run_import
    second_report = run_import

    organization = mapped_target("Organization", ids.fetch(:organization), Organization)
    user = mapped_target("User", ids.fetch(:user), User)
    project = mapped_target("Project", ids.fetch(:project), Project)
    github = mapped_target("IntegrationConnection", ids.fetch(:github_connection), GithubConnection)
    discord = LegacyIdMapping.find_by!(legacy_table: "IntegrationConnection", legacy_id: ids.fetch(:discord_connection))
      .target

    assert_equal organization, project.organization
    assert_equal user, project.created_by
    assert_equal "acme/repository", project.repository_binding.normalized_full_name
    assert_equal "123456", project.repository_binding.provider_repository_id
    assert_equal "github-account", github.account_login
    assert_instance_of DiscordConnection, discord
    assert project.discord_notification_target
    assert_equal 1, project.discord_pull_request_threads.count, LegacyImportQuarantine.all.map(&:attributes).inspect
    assert_equal 6, LegacyHistoryEntry.where(organization: organization).count
    assert_equal notification_count, NotificationIntent.count
    assert_equal task_count, Task.count

    assert_equal first_report.fetch(:tables), second_report.fetch(:tables)
    assert_equal 0, second_report.fetch(:totals).fetch(:quarantined)
    assert_equal 1, second_report.dig(:tables, "Job", :discarded)
    assert_equal 1, second_report.dig(:tables, "LogLine", :discarded)
    assert second_report.dig(:checks, :foreign_keys)
    assert second_report.dig(:checks, :mapping_uniqueness)
    assert second_report.fetch(:checks).fetch(:counts).values.all? { |counts| counts.fetch(:reconciled) }
    assert_equal 1, second_report.dig(:checks, :counts, "Project", :target)
    assert_equal 0, second_report.dig(:checks, :counts, "Job", :target)
    assert second_report.fetch(:checks).fetch(:uniqueness).values.all?
    assert second_report.dig(:security, :ciphertext_non_plaintext)
    assert second_report.dig(:security, :report_non_plaintext)
    assert second_report.dig(:security, :log_non_plaintext)
    assert_operator second_report.dig(:security, :application_log_streams_scanned), :>=, 1
    assert_equal [ project.id ], second_report.fetch(:startup_reconciliation_project_ids)
    assert_equal 1, second_report.fetch(:per_tenant).first.dig(:source, :projects)
    assert_equal 1, second_report.fetch(:per_tenant).first.dig(:target, :projects)
    assert_equal 1, second_report.dig(:tables, "ApiKey", :discarded)
    assert second_report.fetch(:samples).all? { |sample| sample.key?(:before) && sample.key?(:after) }
    browser = second_report.fetch(:browser_comparisons).first
    assert_equal "/projects/#{project.id}", browser.fetch(:path)
    assert_equal "projects#show", browser.fetch(:surface)
    assert_equal "Acme/Repository", browser.dig(:before, :repository)
    assert_equal "Acme/Repository", browser.dig(:after, :repository)
    assert_equal "main", browser.dig(:after, :default_branch)
    assert browser.fetch(:matches)

    post session_path, params: {
      email_address: "admin@example.com",
      password: "legacy password",
      organization_slug: organization.slug
    }
    get browser.fetch(:path)
    assert_response :success
    assert_select "h1", text: "Repository"
    assert_select "[data-testid='repository-binding']", text: /Acme\/Repository/

    assert_equal now_iso, LegacyIdMapping.find_by!(legacy_table: "User", legacy_id: ids[:user])
      .metadata.fetch("last_login_at")
    assert_not LegacyIdMapping.exists?(legacy_table: "ApiKey")
    assert_equal "discord-account", LegacyIdMapping.find_by!(legacy_table: "DiscordNotificationTarget", legacy_id: ids[:target])
      .metadata.fetch("connected_discord_username")
    assert_equal "a" * 40, LegacyIdMapping.find_by!(legacy_table: "DiscordPullRequestThread", legacy_id: ids[:thread])
      .metadata.fetch("last_head_ref_oid")

    raw_ciphertext = GithubConnection.connection.select_value(
      "SELECT access_token FROM github_connections WHERE id = #{github.id}"
    )
    refute_equal "github-secret-token", raw_ciphertext
    refute_includes JSON.generate(second_report), "github-secret-token"
    assert_equal 14, LegacyIdMapping.count
  end

  test "only approved recent history is loaded and summaries are bounded" do
    ids = seed_valid_legacy_snapshot
    old = Time.utc(2026, 7, 1, 12)
    LegacyImport::Record.connection.execute(%(UPDATE "Event" SET "occurredAt" = '#{old.iso8601}' WHERE id = '#{ids[:event]}'))
    LegacyImport::Record.connection.execute(
      %(UPDATE "Run" SET "issueTitle" = #{LegacyImport::Record.connection.quote("x" * 2_000)} WHERE id = '#{ids[:run]}')
    )

    report = run_import(at: Time.utc(2026, 9, 4, 12))

    assert_equal 0, report.dig(:tables, "Event", :archived)
    assert_equal 1, report.dig(:tables, "Event", :discarded)
    assert_not LegacyIdMapping.exists?(legacy_table: "Event", legacy_id: ids[:event])
    run = mapped_target("Run", ids.fetch(:run), LegacyHistoryEntry)
    assert_equal 500, run.summary.fetch("issue_title").length
    assert LegacyHistoryEntry.all.all? { |entry| JSON.generate(entry.summary).bytesize <= 8.kilobytes }
  end

  test "retained history remains retained when the frozen snapshot is rerun later" do
    ids = seed_valid_legacy_snapshot
    run_import(at: Time.utc(2026, 9, 4, 12))

    report = run_import(at: Time.utc(2026, 10, 15, 12))

    assert_equal 1, report.dig(:tables, "Event", :archived)
    assert_equal 0, report.dig(:tables, "Event", :discarded)
    assert LegacyIdMapping.exists?(legacy_table: "Event", legacy_id: ids[:event])
    assert report.dig(:checks, :counts, "Event", :reconciled)
  end

  test "archived outcomes are bounded" do
    ids = seed_valid_legacy_snapshot
    LegacyImport::Record.connection.execute(
      %(UPDATE "GithubWebhookDelivery" SET "ignoredReason" = #{LegacyImport::Record.connection.quote("x" * 1_000)} WHERE id = '#{ids[:webhook]}')
    )

    run_import

    webhook = mapped_target("GithubWebhookDelivery", ids.fetch(:webhook), LegacyHistoryEntry)
    assert_equal 100, webhook.outcome.length
  end

  test "invalid security-sensitive source rows are quarantined without leaking their values" do
    ids = seed_valid_legacy_snapshot
    connection = LegacyImport::Record.connection
    connection.execute(%(UPDATE "Project" SET "repoFullName" = 'Other/Repository' WHERE id = '#{ids[:project]}'))
    connection.execute(%(UPDATE "IntegrationConnection" SET metadata = '[]'::jsonb WHERE id = '#{ids[:github_connection]}'))
    connection.execute(%(UPDATE "IntegrationConnection" SET "connectedByUserId" = NULL WHERE id = '#{ids[:discord_connection]}'))
    connection.execute(%(UPDATE "DiscordFeedbackAddressedEvent" SET status = 'UNKNOWN' WHERE id = '#{ids[:feedback]}'))

    report = run_import

    reason_codes = LegacyImportQuarantine.pluck(:reason_code)
    assert_includes reason_codes, "invalid_repository_identity"
    assert_includes reason_codes, "invalid_json"
    assert_includes reason_codes, "invalid_authorization_ownership"
    assert_includes reason_codes, "invalid_delivery_state"
    assert_operator report.fetch(:totals).fetch(:quarantined), :>=, 4
    refute_includes LegacyImportQuarantine.pluck(:safe_detail).join(" "), "secret-token"
    refute_includes JSON.generate(report), "secret-token"
  end

  test "a project without webhook repository identity is quarantined without aborting the report" do
    ids = seed_valid_legacy_snapshot
    LegacyImport::Record.connection.execute(%(DELETE FROM "GithubWebhookDelivery"))

    report = run_import

    quarantine = LegacyImportQuarantine.find_by!(legacy_table: "Project", legacy_id: ids.fetch(:project))
    assert_equal "invalid_repository_identity", quarantine.reason_code
    assert_equal 1, report.dig(:tables, "Project", :quarantined)
    assert report.dig(:checks, :counts, "Project", :reconciled)
    assert_empty report.fetch(:startup_reconciliation_project_ids)
  end

  test "verified offline identity evidence imports a project without webhook history" do
    ids = seed_valid_legacy_snapshot
    LegacyImport::Record.connection.execute(%(DELETE FROM "GithubWebhookDelivery"))

    with_recovery_evidence do |evidence|
      report = run_import(recovery_evidence: evidence)

      project = mapped_target("Project", ids.fetch(:project), Project)
      assert_equal "123456", project.repository_binding.provider_repository_id
      assert_equal 0, report.dig(:totals, :quarantined)
      assert_equal evidence.report, report.fetch(:recovery_evidence)
    end
  end

  test "unmappable history stays in the verified archive and reconciles on rerun" do
    ids = seed_valid_legacy_snapshot
    connection = LegacyImport::Record.connection
    connection.execute(%(UPDATE "GithubWebhookDelivery" SET "repoFullName" = 'Other/Retired'))
    connection.execute(%(UPDATE "DiscordPullRequestThread" SET "threadChannelId" = NULL))

    with_recovery_evidence do |evidence|
      report = run_import(recovery_evidence: evidence)
      repeated = run_import(recovery_evidence: evidence)

      assert_equal 0, report.dig(:totals, :quarantined)
      assert_equal 2, report.dig(:totals, :archive_only)
      assert_equal 1, report.dig(:tables, "GithubWebhookDelivery", :archive_only)
      assert_equal 1, report.dig(:tables, "DiscordPullRequestThread", :archive_only)
      assert report.fetch(:checks).fetch(:counts).values.all? { |counts| counts.fetch(:reconciled) }
      assert_equal report.fetch(:tables), repeated.fetch(:tables)
      assert_equal report.fetch(:archive_only_entries), repeated.fetch(:archive_only_entries)
      assert_equal [ ids.fetch(:webhook), ids.fetch(:thread) ].sort, report.fetch(:archive_only_entries).map { |entry| entry.fetch(:legacy_id) }.sort
    end
  end

  test "verified identity cannot override conflicting webhook identity" do
    ids = seed_valid_legacy_snapshot

    with_recovery_evidence(repository_id: 654321) do |evidence|
      report = run_import(recovery_evidence: evidence)

      assert_equal 1, report.dig(:tables, "Project", :quarantined)
      assert_equal "invalid_repository_identity", LegacyImportQuarantine.find_by!(legacy_table: "Project", legacy_id: ids.fetch(:project)).reason_code
      assert_equal 0, report.dig(:tables, "GithubWebhookDelivery", :archive_only)
      assert_equal 1, report.dig(:tables, "GithubWebhookDelivery", :quarantined)
    end
  end

  test "history recovery rejects a changed retained archive" do
    assert_raises(LegacyImport::RecoveryEvidence::Invalid) do
      with_recovery_evidence(tamper_archive: true) { flunk "unverified archive was accepted" }
    end
  end

  test "cross-tenant worker history references are quarantined" do
    ids = seed_valid_legacy_snapshot
    second_organization_id = SecureRandom.uuid
    insert_legacy("Organization", id: second_organization_id, slug: "other", name: "Other",
      createdAt: Time.utc(2026, 9, 3, 12), updatedAt: Time.utc(2026, 9, 3, 12))
    LegacyImport::Record.connection.execute(
      %(UPDATE "Worker" SET "organizationId" = '#{second_organization_id}' WHERE id = '#{ids[:worker]}')
    )

    run_import

    assert_equal "invalid_authorization_ownership",
      LegacyImportQuarantine.find_by!(legacy_table: "WorkerSession", legacy_id: ids[:worker_session]).reason_code
    assert_equal "invalid_authorization_ownership",
      LegacyImportQuarantine.find_by!(legacy_table: "Run", legacy_id: ids[:run]).reason_code
    assert_equal "invalid_authorization_ownership",
      LegacyImportQuarantine.find_by!(legacy_table: "Event", legacy_id: ids[:event]).reason_code
    assert_not LegacyIdMapping.exists?(legacy_table: "WorkerSession", legacy_id: ids[:worker_session])
    assert_not LegacyIdMapping.exists?(legacy_table: "Run", legacy_id: ids[:run])
    assert_not LegacyIdMapping.exists?(legacy_table: "Event", legacy_id: ids[:event])
  end

  test "unclassified legacy schema drift stops before target writes" do
    LegacyImport::Record.connection.execute(%(ALTER TABLE "Organization" ADD COLUMN "unexpectedSecret" text))

    assert_no_difference -> { Organization.count } do
      error = assert_raises(LegacyImport::Runner::InvalidSource) do
        run_import
      end
      assert_equal "legacy source columns do not match approved classification for Organization", error.message
    end
  end

  test "an unclassified legacy table stops before target writes" do
    LegacyImport::Record.connection.execute(%(CREATE TABLE "UnexpectedLegacy" (id uuid PRIMARY KEY)))

    assert_no_difference -> { Organization.count } do
      error = assert_raises(LegacyImport::Runner::InvalidSource) do
        run_import
      end
      assert_equal "legacy source tables do not match the approved classification", error.message
    end
  end

  test "security evidence fails when a provider secret reaches another plaintext target field" do
    ids = seed_valid_legacy_snapshot
    LegacyImport::Record.connection.execute(
      %(UPDATE "IntegrationConnection" SET "externalAccountName" = "accessToken" WHERE id = '#{ids[:github_connection]}')
    )

    report = run_import

    assert_not report.dig(:security, :ciphertext_non_plaintext)
  end

  test "security evidence scans structured target values" do
    ids = seed_valid_legacy_snapshot
    LegacyImport::Record.connection.execute(
      %(UPDATE "DiscordNotificationTarget" SET "connectedDiscordUsername" = 'github-secret-token' WHERE id = '#{ids[:target]}')
    )

    report = run_import

    assert_not report.dig(:security, :ciphertext_non_plaintext)
  end

  test "security evidence scans application log output without requiring a log file" do
    seed_valid_legacy_snapshot
    emitted = false
    subscriber = ActiveSupport::Notifications.subscribe("sql.active_record") do
      next if emitted

      emitted = true
      Rails.logger.info("github-secret-token")
    end

    report = run_import(log_paths: [])

    assert_equal 1, report.dig(:security, :application_log_streams_scanned)
    assert_not report.dig(:security, :log_non_plaintext)
  ensure
    ActiveSupport::Notifications.unsubscribe(subscriber) if subscriber
  end

  private

  def with_recovery_evidence(repository_id: 123456, tamper_archive: false)
    Dir.mktmpdir do |directory|
      archive = Pathname(directory).join("legacy.dump.enc")
      archive.write("encrypted test archive")
      path = Pathname(directory).join("recovery.json")
      path.write(JSON.generate(
        schema_version: 1,
        approved_by: "migration-owner",
        approved_at: Time.current.iso8601,
        archive: { path: archive.to_s, sha256: Digest::SHA256.file(archive).hexdigest, retained_until: 90.days.from_now.iso8601 },
        repository_identities: [ { full_name: "Acme/Repository", id: repository_id } ]
      ))
      archive.write("changed archive") if tamper_archive
      yield LegacyImport::RecoveryEvidence.load(path)
    end
  end

  # The seeded snapshot is dated 2026-09-03 and the runner retains 30 days of
  # history relative to its clock, so imports run at a fixed time to stay
  # deterministic.
  IMPORT_CLOCK = Time.utc(2026, 9, 4, 12)

  def run_import(at: IMPORT_CLOCK, **options)
    LegacyImport::Runner.run(connection_config: @legacy_configuration, at:, **options)
  end

  def legacy_migrations
    Rails.root.join("test/fixtures/legacy_schema/*.sql").then { |glob| Dir[glob].sort }
  end

  def mapped_target(table, legacy_id, target_class)
    mapping = LegacyIdMapping.find_by!(legacy_table: table, legacy_id: legacy_id)
    assert_equal target_class.name, mapping.target_type
    mapping.target
  end

  def insert_legacy(table, attributes)
    connection = LegacyImport::Record.connection
    columns = attributes.keys.map { |column| connection.quote_column_name(column) }.join(", ")
    values = attributes.values.map do |value|
      if value.is_a?(Array)
        "ARRAY[#{value.map { |item| connection.quote(item) }.join(", ")}]::text[]"
      elsif value.is_a?(Hash)
        "#{connection.quote(JSON.generate(value))}::jsonb"
      else
        connection.quote(value)
      end
    end.join(", ")
    connection.execute("INSERT INTO \"#{table}\" (#{columns}) VALUES (#{values})")
  end

  def seed_valid_legacy_snapshot
    now = Time.utc(2026, 9, 3, 12)
    ids = %i[
      organization user membership project github_connection discord_connection api_key worker
      worker_session run event webhook target thread feedback refresh_token log job
    ].index_with { SecureRandom.uuid }

    insert_legacy("Organization", id: ids[:organization], slug: "acme", name: "Acme", createdAt: now, updatedAt: now)
    insert_legacy("User", id: ids[:user], email: "ADMIN@EXAMPLE.COM", passwordHash: BCrypt::Password.create("legacy password"),
      displayName: "Legacy Admin", createdAt: now, updatedAt: now, lastLoginAt: now, disabledAt: nil)
    insert_legacy("OrganizationMembership", id: ids[:membership], organizationId: ids[:organization],
      userId: ids[:user], role: "OWNER", createdAt: now, updatedAt: now)
    insert_legacy("Project", id: ids[:project], organizationId: ids[:organization], repoOwner: "Acme",
      repoName: "Repository", repoFullName: "Acme/Repository", defaultBranch: "main", projectNumber: 7,
      projectColumnName: "Queued", createdAt: now, updatedAt: now)
    insert_legacy("IntegrationConnection", id: ids[:github_connection], organizationId: ids[:organization],
      provider: "GITHUB", connectedByUserId: ids[:user], externalAccountId: "github-1",
      externalAccountName: "github-account", accessToken: "github-secret-token", refreshToken: "github-refresh-token",
      accessTokenExpiresAt: now + 1.day, refreshTokenExpiresAt: now + 2.days, scopes: %w[repo], metadata: {},
      createdAt: now, updatedAt: now)
    insert_legacy("IntegrationConnection", id: ids[:discord_connection], organizationId: ids[:organization],
      provider: "DISCORD", connectedByUserId: ids[:user], externalAccountId: "discord-1",
      externalAccountName: "discord-account", accessToken: "discord-secret-token", refreshToken: nil,
      accessTokenExpiresAt: now + 1.day, refreshTokenExpiresAt: nil, scopes: %w[identify guilds], metadata: {},
      createdAt: now, updatedAt: now)
    insert_legacy("ApiKey", id: ids[:api_key], organizationId: ids[:organization], projectId: ids[:project],
      name: "Legacy worker", keyPrefix: "0123456789abcdef", keyHash: BCrypt::Password.create("legacy-key"), # gitleaks:allow -- test fixture
      kind: "PROJECT", scopes: %w[project:read telemetry:write notifications:write], createdByUserId: ids[:user],
      expiresAt: now + 365.days, createdAt: now, updatedAt: now, lastUsedAt: now, lastUsedIp: "127.0.0.1",
      usageCount: 3, revokedAt: nil, revokedByUserId: nil, revokeReason: nil)
    insert_legacy("Worker", id: ids[:worker], organizationId: ids[:organization], workerExternalId: "worker-1",
      name: "Worker One", hostname: "host", platform: "linux", version: "0.1.0", isOnline: true,
      lastSeenAt: now, createdAt: now, updatedAt: now)
    insert_legacy("WorkerSession", id: ids[:worker_session], organizationId: ids[:organization], workerId: ids[:worker],
      sessionExternalId: "session-1", startedAt: now - 1.hour, endedAt: now, lastHeartbeatAt: now,
      metadata: {}, createdAt: now - 1.hour, updatedAt: now)
    insert_legacy("Run", id: ids[:run], organizationId: ids[:organization], projectId: ids[:project],
      workerId: ids[:worker], sessionId: ids[:worker_session], runExternalId: "issue-71", kind: "ISSUE",
      status: "SUCCESS", issueNumber: 71, issueTitle: "Import", branchName: "dirigent/71", pullRequestNumber: 72,
      pullRequestUrl: "https://github.com/acme/repository/pull/72", startedAt: now - 30.minutes, completedAt: now,
      metadata: {}, createdAt: now - 30.minutes, updatedAt: now)
    insert_legacy("Event", id: ids[:event], organizationId: ids[:organization], projectId: ids[:project],
      workerId: ids[:worker], sessionId: ids[:worker_session], runId: ids[:run], eventExternalId: "event-1",
      eventType: "run.completed", level: "INFO", payload: { "raw" => "not imported" }, occurredAt: now,
      ingestedAt: now, createdAt: now)
    insert_legacy("GithubWebhookDelivery", id: ids[:webhook], deliveryId: "delivery-1", eventType: "issues",
      action: "opened", repoFullName: "Acme/Repository", payload: { "repository" => { "id" => 123_456 } }, jobsCreated: 1,
      ignoredReason: nil, receivedAt: now)
    insert_legacy("DiscordNotificationTarget", id: ids[:target], organizationId: ids[:organization],
      projectId: ids[:project], guildId: "guild-1", guildName: "Acme", channelId: "channel-1",
      channelName: "delivery", connectedDiscordUserId: "discord-1", connectedDiscordUsername: "discord-account",
      createdAt: now, updatedAt: now)
    insert_legacy("DiscordPullRequestThread", id: ids[:thread], organizationId: ids[:organization],
      projectId: ids[:project], pullRequestNumber: 72, channelId: "channel-1", reviewReadyMessageId: "message-1",
      threadChannelId: "thread-1", lastHeadRefOid: "a" * 40, createdAt: now, updatedAt: now)
    insert_legacy("DiscordFeedbackAddressedEvent", id: ids[:feedback], organizationId: ids[:organization],
      projectId: ids[:project], pullRequestNumber: 72, headRefOid: "a" * 40, commentId: "comment-1",
      commentUrl: "https://github.com/acme/repository/pull/72#discussion_r1", commentKind: "review",
      commentAuthorLogin: "reviewer", commentSnippet: "raw human text", status: "DELIVERED", deliveredAt: now,
      discordMessageId: "message-2", createdAt: now, updatedAt: now)
    insert_legacy("RefreshToken", id: ids[:refresh_token], tokenHash: "refresh-hash", userId: ids[:user],
      organizationId: ids[:organization], expiresAt: now + 1.day, revokedAt: nil, rotatedFromId: nil,
      createdAt: now, lastUsedAt: now)
    insert_legacy("LogLine", organizationId: ids[:organization], projectId: ids[:project], workerId: ids[:worker],
      sessionId: ids[:worker_session], runId: ids[:run], level: "INFO", source: "AGENT_STDOUT",
      message: "raw secret output", meta: {}, occurredAt: now, createdAt: now)
    insert_legacy("Job", id: ids[:job], organizationId: ids[:organization], projectId: ids[:project], type: "issue",
      repoFullName: "Acme/Repository", issueNumber: 71, pullRequestNumber: nil, headSha: nil, dedupKey: "issue:71",
      payload: {}, status: "QUEUED", attempts: 0, maxAttempts: 2, leasedByWorkerName: nil, leaseExpiresAt: nil,
      lastError: nil, completedAt: nil, createdAt: now, updatedAt: now)

    ids
  end

  def now_iso
    Time.utc(2026, 9, 3, 12).iso8601(3)
  end

  def expected_legacy_columns
    {
      "Organization" => %w[id slug name createdAt updatedAt],
      "User" => %w[id email passwordHash displayName createdAt updatedAt lastLoginAt disabledAt],
      "IntegrationConnection" => %w[id organizationId provider connectedByUserId externalAccountId externalAccountName accessToken refreshToken accessTokenExpiresAt refreshTokenExpiresAt scopes metadata createdAt updatedAt],
      "OrganizationMembership" => %w[id organizationId userId role createdAt updatedAt],
      "RefreshToken" => %w[id tokenHash userId organizationId expiresAt revokedAt rotatedFromId createdAt lastUsedAt],
      "ApiKey" => %w[id organizationId projectId name keyPrefix keyHash kind scopes createdByUserId expiresAt createdAt updatedAt lastUsedAt lastUsedIp usageCount revokedAt revokedByUserId revokeReason],
      "Project" => %w[id organizationId repoOwner repoName repoFullName defaultBranch projectNumber projectColumnName createdAt updatedAt],
      "Worker" => %w[id organizationId workerExternalId name hostname platform version isOnline lastSeenAt createdAt updatedAt],
      "WorkerSession" => %w[id organizationId workerId sessionExternalId startedAt endedAt lastHeartbeatAt metadata createdAt updatedAt],
      "Run" => %w[id organizationId projectId workerId sessionId runExternalId kind status issueNumber issueTitle branchName pullRequestNumber pullRequestUrl startedAt completedAt metadata createdAt updatedAt],
      "Event" => %w[id organizationId projectId workerId sessionId runId eventExternalId eventType level payload occurredAt ingestedAt createdAt],
      "LogLine" => %w[id organizationId projectId workerId sessionId runId level source message meta occurredAt createdAt],
      "GithubWebhookDelivery" => %w[id deliveryId eventType action repoFullName payload jobsCreated ignoredReason receivedAt],
      "Job" => %w[id organizationId projectId type repoFullName issueNumber pullRequestNumber headSha dedupKey payload status attempts maxAttempts leasedByWorkerName leaseExpiresAt lastError completedAt createdAt updatedAt],
      "DiscordNotificationTarget" => %w[id organizationId projectId guildId guildName channelId channelName connectedDiscordUserId connectedDiscordUsername createdAt updatedAt],
      "DiscordPullRequestThread" => %w[id organizationId projectId pullRequestNumber channelId reviewReadyMessageId threadChannelId lastHeadRefOid createdAt updatedAt],
      "DiscordFeedbackAddressedEvent" => %w[id organizationId projectId pullRequestNumber headRefOid commentId commentUrl commentKind commentAuthorLogin commentSnippet status deliveredAt discordMessageId createdAt updatedAt]
    }
  end
end
