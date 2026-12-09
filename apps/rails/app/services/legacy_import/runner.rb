require "digest"
require "json"
require "stringio"
require_dependency "legacy_import/record"

module LegacyImport
  class Runner
    class InvalidSource < StandardError; end
    class ArchiveOnlyRow < StandardError; end

    class QuarantinedRow < StandardError
      attr_reader :code, :safe_detail

      def initialize(code, safe_detail)
        @code = code
        @safe_detail = safe_detail
        super(code)
      end
    end

    MODELS = {
      "Organization" => OrganizationRecord,
      "User" => UserRecord,
      "IntegrationConnection" => IntegrationConnectionRecord,
      "OrganizationMembership" => OrganizationMembershipRecord,
      "RefreshToken" => RefreshTokenRecord,
      "ApiKey" => ApiKeyRecord,
      "Project" => ProjectRecord,
      "Worker" => WorkerRecord,
      "WorkerSession" => WorkerSessionRecord,
      "Run" => RunRecord,
      "Event" => EventRecord,
      "LogLine" => LogLineRecord,
      "GithubWebhookDelivery" => GithubWebhookDeliveryRecord,
      "Job" => JobRecord,
      "DiscordNotificationTarget" => DiscordNotificationTargetRecord,
      "DiscordPullRequestThread" => DiscordPullRequestThreadRecord,
      "DiscordFeedbackAddressedEvent" => DiscordFeedbackAddressedEventRecord
    }.freeze
    RUN_KINDS = %w[ISSUE PR_CARE PR_FEEDBACK PR_CONFLICT PR_STACK_REBASE MAINTENANCE].freeze
    RUN_STATUSES = %w[QUEUED RUNNING SUCCESS ERROR CANCELLED].freeze
    EVENT_LEVELS = %w[DEBUG INFO WARN ERROR].freeze
    FEEDBACK_STATUSES = %w[PENDING DELIVERED].freeze
    SOURCE_METADATA_TABLES = %w[_prisma_migrations].freeze
    TARGET_SCAN_MODELS = [
      Organization, OrganizationStatus, User, Membership, Project, RepositoryBinding,
      GithubConnection, DiscordConnection, DiscordNotificationTarget,
      DiscordPullRequestThread, LegacyIdMapping, LegacyImportQuarantine, LegacyHistoryEntry
    ].freeze

    def self.run(
      connection_config:,
      manifest: Manifest.load,
      recovery_evidence: nil,
      at: Time.current,
      log_paths: [ Rails.root.join("log/#{Rails.env}.log") ]
    )
      new(connection_config:, manifest:, recovery_evidence:, at:, log_paths:).run
    end

    def initialize(connection_config:, manifest:, recovery_evidence:, at:, log_paths:)
      @connection_config = connection_config
      @manifest = manifest
      @recovery_evidence = recovery_evidence
      @at = at
      @tables = {}
      @archive_only_entries = []
      @secret_values = []
      @transcript = []
      @log_markers = Array(log_paths).to_h { |path| [ Pathname(path), File.file?(path) ? File.size(path) : 0 ] }
      @application_log_output = StringIO.new
      @capture_logger = ActiveSupport::Logger.new(@application_log_output)
    end

    def run
      Rails.logger.broadcast_to(capture_logger)
      raise InvalidSource, "legacy import classifications are not approved" unless manifest.approved?

      connect_legacy
      Record.connection.transaction(isolation: :repeatable_read) do
        Record.connection.execute("SET TRANSACTION READ ONLY")
        validate_source_schema!
        initialize_counts
        import_in_dependency_order
        build_report
      end
    ensure
      Rails.logger.stop_broadcasting_to(capture_logger)
    end

    private

    attr_reader :connection_config, :manifest, :at, :tables, :secret_values, :transcript, :log_markers,
      :application_log_output, :capture_logger, :recovery_evidence, :archive_only_entries

    def connect_legacy
      requested_search_path = if connection_config.is_a?(Hash)
        connection_config[:schema_search_path] || connection_config["schema_search_path"]
      end
      return if Record.connected? && requested_search_path.present? &&
        Record.connection.schema_search_path == requested_search_path

      Record.establish_connection(connection_config)
    end

    def validate_source_schema!
      classified_tables = manifest.tables.keys.sort
      source_tables = (Record.connection.data_sources - SOURCE_METADATA_TABLES).sort
      unless source_tables == classified_tables
        raise InvalidSource, "legacy source tables do not match the approved classification"
      end

      manifest.tables.each do |table, classification|
        unless Record.connection.data_source_exists?(table)
          raise InvalidSource, "legacy source is missing classified table #{table}"
        end

        actual = Record.connection.columns(table).map(&:name).sort
        expected = classification.fetch("columns").keys.sort
        next if actual == expected

        raise InvalidSource, "legacy source columns do not match approved classification for #{table}"
      end
    end

    def initialize_counts
      MODELS.each do |table, model|
        tables[table] = {
          source: model.count,
          imported: 0,
          derived: 0,
          archived: 0,
          archive_only: 0,
          discarded: 0,
          quarantined: 0
        }
      end
    end

    def import_in_dependency_order
      process("Organization", :imported) { |row| import_organization(row) }
      process("User", :imported) { |row| import_user(row) }
      process("OrganizationMembership", :imported) { |row| import_membership(row) }
      process("Project", :imported) { |row| import_project(row) }
      process("IntegrationConnection", :imported) { |row| import_integration_connection(row) }
      process("Worker", :derived) { |row| import_worker_history(row) }
      process("WorkerSession", :archived, retain: ->(row) { retained_history?(row["lastHeartbeatAt"] || row["endedAt"] || row["startedAt"]) }) { |row| import_worker_session_history(row) }
      process("Run", :archived, retain: ->(row) { retained_history?(row["completedAt"] || row["startedAt"] || row["createdAt"]) }) { |row| import_run_history(row) }
      process("Event", :archived, retain: ->(row) { retained_history?(row["occurredAt"]) }) { |row| import_event_history(row) }
      process("GithubWebhookDelivery", :archived, retain: ->(row) { retained_history?(row["receivedAt"]) }) { |row| import_webhook_history(row) }
      process("DiscordNotificationTarget", :imported) { |row| import_notification_target(row) }
      process("DiscordPullRequestThread", :imported) { |row| import_pull_request_thread(row) }
      process("DiscordFeedbackAddressedEvent", :derived, retain: ->(row) { retained_history?(row["deliveredAt"] || row["createdAt"]) }) { |row| import_feedback_history(row) }
      discard("RefreshToken")
      discard("ApiKey")
      discard("LogLine")
      discard("Job")
    end

    def process(table, outcome, retain: nil)
      MODELS.fetch(table).find_each do |row|
        capture_secrets(row) if table == "IntegrationConnection"
        existing = LegacyIdMapping.find_by(legacy_table: table, legacy_id: row.id.to_s)
        if existing
          tables.fetch(table)[outcome] += 1
          next
        end
        if retain && !retain.call(row)
          tables.fetch(table)[:discarded] += 1
          next
        end

        ApplicationRecord.transaction(requires_new: true) do
          target = yield(row)
          LegacyIdMapping.create!(
            legacy_table: table,
            legacy_id: row.id.to_s,
            target: target,
            metadata: mapping_metadata(table, row)
          )
          LegacyImportQuarantine.where(legacy_table: table, legacy_id: row.id.to_s).delete_all
        end
        tables.fetch(table)[outcome] += 1
        transcript << "#{outcome} #{table} #{row.id}"
      rescue ArchiveOnlyRow => error
        tables.fetch(table)[:archive_only] += 1
        archive_only_entries << { legacy_table: table, legacy_id: row.id.to_s, reason: error.message }
        LegacyImportQuarantine.where(legacy_table: table, legacy_id: row.id.to_s).delete_all
      rescue QuarantinedRow => error
        quarantine(table, row, error.code, error.safe_detail)
      rescue ActiveRecord::RecordInvalid, ActiveRecord::RecordNotUnique, ActiveRecord::StatementInvalid
        quarantine(table, row, "validation_failed", "row does not satisfy the Rails-native model")
      end
    end

    def discard(table)
      tables.fetch(table)[:discarded] = tables.fetch(table)[:source]
      transcript << "discarded #{tables.fetch(table)[:source]} #{table} rows"
    end

    def import_organization(row)
      Organization.create!(
        slug: required(row, "slug").strip.downcase,
        name: required(row, "name").strip,
        created_at: time(row["createdAt"]),
        updated_at: time(row["updatedAt"])
      ).tap do |organization|
        organization.create_organization_status!(state: "idle", detail: "Startup reconciliation required")
      end
    end

    def import_user(row)
      user = User.new(
        email_address: required(row, "email"),
        disabled_at: time(row["disabledAt"]),
        created_at: time(row["createdAt"]),
        updated_at: time(row["updatedAt"])
      )
      user.password_digest = required(row, "passwordHash")
      user.save!
      user
    end

    def import_membership(row)
      role = { "OWNER" => "admin", "ADMIN" => "admin", "MEMBER" => "member" }[row["role"]]
      reject!("invalid_enum", "membership role is not approved") unless role

      Membership.create!(
        organization: mapped!("Organization", row["organizationId"], Organization),
        user: mapped!("User", row["userId"], User),
        role: role,
        created_at: time(row["createdAt"]),
        updated_at: time(row["updatedAt"])
      )
    end

    def import_project(row)
      organization = mapped!("Organization", row["organizationId"], Organization)
      owner = required(row, "repoOwner").strip
      name = required(row, "repoName").strip
      full_name = required(row, "repoFullName").strip
      valid_repository = full_name.casecmp?("#{owner}/#{name}") &&
        full_name.match?(/\A[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\z/)
      reject!("invalid_repository_identity", "repository owner, name, and full name disagree") unless valid_repository
      created_by = organization.memberships.where(role: "admin").order(:created_at, :id).first&.user
      reject!("invalid_authorization_ownership", "project organization has no imported administrator") unless created_by

      Project.create!(
        organization: organization,
        created_by: created_by,
        name: name,
        created_at: time(row["createdAt"]),
        updated_at: time(row["updatedAt"])
      ).tap do |project|
        project.create_repository_binding!(
          organization: organization,
          provider: "github",
          provider_repository_id: legacy_provider_repository_id(full_name),
          owner: owner,
          name: name,
          full_name: full_name,
          default_branch: required(row, "defaultBranch"),
          private: true,
          html_url: "https://github.com/#{full_name}",
          created_at: time(row["createdAt"]),
          updated_at: time(row["updatedAt"])
        )
      end
    end

    def import_integration_connection(row)
      validate_json_object!(row["metadata"], "integration metadata") unless row["metadata"].nil?
      scopes = string_array(row["scopes"], "integration scopes")
      organization = mapped!("Organization", row["organizationId"], Organization)
      actor = mapped!("User", row["connectedByUserId"], User)
      unless Membership.exists?(organization: organization, user: actor)
        reject!("invalid_authorization_ownership", "connection actor is not a member of its organization")
      end

      attributes = {
        organization: organization,
        connected_by: actor,
        account_id: required(row, "externalAccountId"),
        access_token: required(row, "accessToken"),
        refresh_token: row["refreshToken"],
        scopes: scopes,
        access_token_expires_at: time(row["accessTokenExpiresAt"]),
        refresh_token_expires_at: time(row["refreshTokenExpiresAt"]),
        created_at: time(row["createdAt"]),
        updated_at: time(row["updatedAt"])
      }

      case row["provider"]
      when "GITHUB"
        GithubConnection.create!(**attributes, account_login: required(row, "externalAccountName"))
      when "DISCORD"
        DiscordConnection.create!(**attributes, account_username: required(row, "externalAccountName"))
      else
        reject!("invalid_enum", "integration provider is not approved")
      end
    end

    def import_worker_history(row)
      history(
        row,
        category: "worker",
        organization: mapped!("Organization", row["organizationId"], Organization),
        occurred_at: time(row["lastSeenAt"]),
        summary: compact_summary(row, %w[workerExternalId name hostname platform version])
      )
    end

    def import_worker_session_history(row)
      validate_json_object!(row["metadata"], "worker session metadata") unless row["metadata"].nil?
      organization = mapped!("Organization", row["organizationId"], Organization)
      owned_history_dependency!("Worker", row["workerId"], organization)
      history(
        row,
        category: "worker_session",
        organization: organization,
        occurred_at: time(row["lastHeartbeatAt"]) || time(row["endedAt"]),
        summary: compact_summary(row, %w[workerId sessionExternalId startedAt endedAt])
      )
    end

    def import_run_history(row)
      validate_json_object!(row["metadata"], "run metadata") unless row["metadata"].nil?
      reject!("invalid_enum", "run kind is not approved") unless RUN_KINDS.include?(row["kind"])
      reject!("invalid_enum", "run status is not approved") unless RUN_STATUSES.include?(row["status"])
      organization = mapped!("Organization", row["organizationId"], Organization)
      project = mapped_optional("Project", row["projectId"], Project)
      reject!("invalid_authorization_ownership", "run project crosses tenant ownership") if project && project.organization != organization
      owned_history_dependency!("Worker", row["workerId"], organization)
      owned_history_dependency!("WorkerSession", row["sessionId"], organization)
      history(
        row,
        category: "run",
        organization: organization,
        project: project,
        occurred_at: time(row["completedAt"]) || time(row["startedAt"]),
        outcome: row["status"].downcase,
        summary: compact_summary(row, %w[workerId sessionId runExternalId kind issueNumber issueTitle branchName pullRequestNumber pullRequestUrl startedAt])
      )
    end

    def import_event_history(row)
      validate_json_object!(row["payload"], "event payload") unless row["payload"].nil?
      reject!("invalid_enum", "event level is not approved") unless EVENT_LEVELS.include?(row["level"])
      organization = mapped!("Organization", row["organizationId"], Organization)
      project = mapped_optional("Project", row["projectId"], Project)
      reject!("invalid_authorization_ownership", "event project crosses tenant ownership") if project && project.organization != organization
      owned_history_dependency!("Worker", row["workerId"], organization)
      owned_history_dependency!("WorkerSession", row["sessionId"], organization)
      run = owned_history_dependency!("Run", row["runId"], organization)
      if project && run&.project && run.project != project
        reject!("invalid_authorization_ownership", "event run crosses project ownership")
      end
      history(
        row,
        category: "event",
        organization: organization,
        project: project,
        occurred_at: time(row["occurredAt"]),
        outcome: row["level"].downcase,
        summary: compact_summary(row, %w[workerId sessionId runId eventExternalId eventType ingestedAt])
      )
    end

    def import_webhook_history(row)
      validate_json_object!(row["payload"], "webhook payload")
      bindings = RepositoryBinding.where(normalized_full_name: row["repoFullName"].to_s.downcase).to_a
      source_project = ProjectRecord.where('lower("repoFullName") = ?', row["repoFullName"].to_s.downcase).exists?
      if recovery_evidence && bindings.empty? && !source_project
        raise ArchiveOnlyRow, "webhook_without_current_project"
      end
      unless bindings.one?
        reject!("invalid_repository_identity", "webhook repository does not identify exactly one imported project")
      end
      binding = bindings.first
      history(
        row,
        category: "webhook_delivery",
        organization: binding&.organization,
        project: binding&.project,
        occurred_at: time(row["receivedAt"]),
        outcome: row["ignoredReason"].presence || "accepted",
        summary: compact_summary(row, %w[deliveryId eventType action repoFullName jobsCreated])
      )
    end

    def import_notification_target(row)
      organization = mapped!("Organization", row["organizationId"], Organization)
      project = mapped!("Project", row["projectId"], Project)
      reject!("invalid_authorization_ownership", "notification target project belongs to another organization") unless project.organization == organization
      connection = organization.discord_connection
      reject!("invalid_authorization_ownership", "notification target has no imported Discord connection") unless connection
      connected_user_id = row["connectedDiscordUserId"]
      if connected_user_id.present? && connected_user_id != connection.account_id
        reject!("invalid_authorization_ownership", "notification target account does not own its Discord connection")
      end

      DiscordNotificationTarget.create!(
        organization: organization,
        project: project,
        discord_connection: connection,
        guild_id: required(row, "guildId"),
        guild_name: required(row, "guildName"),
        channel_id: required(row, "channelId"),
        channel_name: required(row, "channelName"),
        connected_account_id: connection.account_id,
        created_at: time(row["createdAt"]),
        updated_at: time(row["updatedAt"])
      )
    end

    def import_pull_request_thread(row)
      organization = mapped!("Organization", row["organizationId"], Organization)
      project = mapped!("Project", row["projectId"], Project)
      target = project.discord_notification_target
      reject!("invalid_authorization_ownership", "pull request thread has no imported project target") unless target
      unless project.organization == organization && target.organization == organization
        reject!("invalid_authorization_ownership", "pull request thread crosses tenant ownership")
      end
      if recovery_evidence && row["threadChannelId"].blank?
        raise ArchiveOnlyRow, "notification_without_discord_thread"
      end

      DiscordPullRequestThread.create!(
        organization: organization,
        project: project,
        discord_notification_target: target,
        pull_request_number: integer(row["pullRequestNumber"]),
        channel_id: required(row, "channelId"),
        thread_channel_id: required(row, "threadChannelId"),
        anchor_message_id: required(row, "reviewReadyMessageId"),
        created_at: time(row["createdAt"]),
        updated_at: time(row["updatedAt"])
      )
    end

    def import_feedback_history(row)
      reject!("invalid_delivery_state", "notification delivery state is not approved") unless FEEDBACK_STATUSES.include?(row["status"])
      organization = mapped!("Organization", row["organizationId"], Organization)
      project = mapped!("Project", row["projectId"], Project)
      reject!("invalid_authorization_ownership", "notification history crosses tenant ownership") unless project.organization == organization
      history(
        row,
        category: "notification_delivery",
        organization: organization,
        project: project,
        occurred_at: time(row["deliveredAt"]) || time(row["createdAt"]),
        outcome: row["status"].downcase,
        summary: compact_summary(row, %w[pullRequestNumber headRefOid commentId commentUrl commentKind commentAuthorLogin discordMessageId])
      )
    end

    def history(row, category:, summary:, organization: nil, project: nil, occurred_at: nil, outcome: nil)
      LegacyHistoryEntry.create!(
        organization: organization,
        project: project,
        category: category,
        outcome: outcome.to_s.truncate(100, omission: "").presence,
        occurred_at: occurred_at,
        summary: summary,
        created_at: time(row["createdAt"]) || at,
        updated_at: time(row["updatedAt"]) || time(row["createdAt"]) || at
      )
    end

    def compact_summary(row, keys)
      keys.to_h do |key|
        value = row[key]
        value = value.iso8601 if value.respond_to?(:iso8601)
        value = value.truncate(500, omission: "") if value.is_a?(String)
        [ key.underscore, value ]
      end.compact
    end

    def mapping_metadata(table, row)
      case table
      when "User"
        compact_metadata(last_login_at: time(row["lastLoginAt"])&.iso8601(3))
      when "DiscordNotificationTarget"
        compact_metadata(
          connected_discord_username: row["connectedDiscordUsername"].to_s.truncate(100, omission: "").presence
        )
      when "DiscordPullRequestThread"
        compact_metadata(last_head_ref_oid: row["lastHeadRefOid"].to_s.truncate(64, omission: "").presence)
      else
        {}
      end
    end

    def compact_metadata(attributes)
      attributes.compact.transform_keys(&:to_s)
    end

    def legacy_provider_repository_id(full_name)
      delivery = GithubWebhookDeliveryRecord
        .where("lower(\"repoFullName\") = ?", full_name.downcase)
        .order(receivedAt: :desc)
        .find { |candidate| candidate["payload"].is_a?(Hash) && candidate["payload"].dig("repository", "id").present? }
      provider_id = delivery&.[]("payload")&.dig("repository", "id").to_s
      recovered_id = recovery_evidence&.repository_id(full_name)
      if provider_id.present? && recovered_id && provider_id != recovered_id
        reject!("invalid_repository_identity", "webhook and verified repository identities disagree")
      end
      provider_id = recovered_id if provider_id.blank? && recovered_id
      unless provider_id.match?(/\A[1-9]\d*\z/)
        reject!("invalid_repository_identity", "repository has no approved numeric provider identity")
      end

      provider_id
    end

    def retained_history?(value)
      timestamp = time(value)
      timestamp.present? && timestamp >= 30.days.ago(at)
    end

    def mapped!(table, legacy_id, target_class)
      reject!("invalid_authorization_ownership", "required imported owner is missing") if legacy_id.blank?
      mapping = LegacyIdMapping.find_by(legacy_table: table, legacy_id: legacy_id.to_s)
      unless mapping && mapping.target_type == target_class.name && mapping.target
        reject!("missing_dependency", "required imported dependency is missing")
      end

      mapping.target
    end

    def mapped_optional(table, legacy_id, target_class)
      return if legacy_id.blank?

      mapped!(table, legacy_id, target_class)
    end

    def owned_history_dependency!(table, legacy_id, organization)
      target = mapped_optional(table, legacy_id, LegacyHistoryEntry)
      return unless target
      return target if target.organization == organization

      reject!("invalid_authorization_ownership", "#{table.underscore.humanize.downcase} crosses tenant ownership")
    end

    def quarantine(table, row, code, safe_detail)
      LegacyImportQuarantine.upsert(
        {
          legacy_table: table,
          legacy_id: row.id.to_s,
          reason_code: code,
          safe_detail: safe_detail,
          source_fingerprint: Digest::SHA256.hexdigest([ table, row.id, row["updatedAt"] ].join(":")),
          created_at: at,
          updated_at: at
        },
        unique_by: %i[legacy_table legacy_id]
      )
      tables.fetch(table)[:quarantined] += 1
      transcript << "quarantined #{table} #{row.id}: #{code}"
    end

    def capture_secrets(row)
      secret_values << row["accessToken"].to_s if row["accessToken"].present?
      secret_values << row["refreshToken"].to_s if row["refreshToken"].present?
    end

    def validate_json_object!(value, label)
      parsed = value.is_a?(String) ? JSON.parse(value) : value
      reject!("invalid_json", "#{label} is not an object") unless parsed.is_a?(Hash)
      parsed
    rescue JSON::ParserError
      reject!("invalid_json", "#{label} cannot be decoded")
    end

    def string_array(value, label)
      parsed = value.is_a?(String) ? JSON.parse(value) : value
      unless parsed.is_a?(Array) && parsed.all? { |item| item.is_a?(String) }
        reject!("invalid_json", "#{label} is not a string array")
      end
      parsed
    rescue JSON::ParserError
      reject!("invalid_json", "#{label} cannot be decoded")
    end

    def required(row, attribute)
      row[attribute].presence || reject!("validation_failed", "required classified value is missing")
    end

    def integer(value)
      value.is_a?(Integer) ? value : Integer(value, 10)
    rescue ArgumentError, TypeError
      reject!("validation_failed", "numeric classified value is invalid")
    end

    def time(value)
      return if value.blank?
      return value if value.respond_to?(:iso8601)

      Time.zone.parse(value.to_s)
    rescue ArgumentError
      reject!("validation_failed", "timestamp classified value is invalid")
    end

    def reject!(code, safe_detail)
      raise QuarantinedRow.new(code, safe_detail)
    end

    def build_report
      mappings = LegacyIdMapping.order(:legacy_table, :legacy_id)
      report = {
        manifest_version: manifest.version,
        recovery_evidence: recovery_evidence&.report,
        archive_only_entries: archive_only_entries,
        generated_at: at.iso8601,
        tables: tables,
        totals: totals,
        checks: {
          foreign_keys: mappings.all? { |mapping| mapping.target.present? },
          mapping_uniqueness: mappings.count == LegacyIdMapping.group(:legacy_table, :legacy_id).count.length,
          counts: count_reconciliation,
          uniqueness: uniqueness_checks,
          tenant_ownership: tenant_ownership_valid?
        },
        per_tenant: per_tenant,
        per_project: per_project,
        samples: sampled_outcomes(mappings.limit(10)),
        browser_comparisons: browser_comparisons,
        startup_reconciliation_project_ids: Project.joins(:repository_binding).order(:id).pluck(:id)
      }
      security = security_evidence(report)
      report.merge(security: security)
    end

    def totals
      %i[source imported derived archived archive_only discarded quarantined].to_h do |key|
        [ key, tables.values.sum { |counts| counts.fetch(key) } ]
      end
    end

    def tenant_ownership_valid?
      RepositoryBinding.joins(:project).where("repository_bindings.organization_id <> projects.organization_id").none? &&
        DiscordNotificationTarget.joins(:project).where("discord_notification_targets.organization_id <> projects.organization_id").none? &&
        LegacyHistoryEntry.joins(:project).where("legacy_history_entries.organization_id <> projects.organization_id").none?
    end

    def per_tenant
      LegacyIdMapping.where(legacy_table: "Organization").order(:legacy_id).filter_map do |mapping|
        organization = mapping.target
        next unless organization.is_a?(Organization)
        legacy_id = mapping.legacy_id
        {
          legacy_organization_id: legacy_id,
          organization_id: organization.id,
          source: {
            memberships: OrganizationMembershipRecord.where(organizationId: legacy_id).count,
            projects: ProjectRecord.where(organizationId: legacy_id).count,
            notification_targets: DiscordNotificationTargetRecord.where(organizationId: legacy_id).count,
            workers: WorkerRecord.where(organizationId: legacy_id).count
          },
          target: {
            memberships: organization.memberships.count,
            projects: organization.projects.count,
            notification_targets: organization.discord_notification_targets.count,
            workers: organization.legacy_history_entries.where(category: "worker").count
          }
        }
      end
    end

    def per_project
      LegacyIdMapping.where(legacy_table: "Project").order(:legacy_id).filter_map do |mapping|
        project = mapping.target
        next unless project.is_a?(Project)
        legacy_id = mapping.legacy_id
        {
          legacy_project_id: legacy_id,
          project_id: project.id,
          source: {
            notification_targets: DiscordNotificationTargetRecord.where(projectId: legacy_id).count,
            threads: DiscordPullRequestThreadRecord.where(projectId: legacy_id).count
          },
          target: {
            notification_targets: project.discord_notification_target ? 1 : 0,
            threads: project.discord_pull_request_threads.count
          }
        }
      end
    end

    def sampled_outcomes(mappings)
      mappings.map do |mapping|
        source = MODELS.fetch(mapping.legacy_table).find_by(id: mapping.legacy_id)
        {
          legacy_table: mapping.legacy_table,
          legacy_id: mapping.legacy_id,
          target_type: mapping.target_type,
          target_id: mapping.target_id,
          before: safe_source_sample(mapping.legacy_table, source),
          after: safe_target_sample(mapping.target)
        }
      end
    end

    def browser_comparisons
      LegacyIdMapping.where(legacy_table: "Project").order(:legacy_id).limit(10).filter_map do |mapping|
        source = ProjectRecord.find_by(id: mapping.legacy_id)
        project = mapping.target
        next unless source && project.is_a?(Project)

        source_organization = OrganizationRecord.find_by(id: source["organizationId"])
        before = {
          organization_name: source_organization&.name,
          project_name: source["repoName"],
          repository: source["repoFullName"],
          default_branch: source["defaultBranch"]
        }
        after = {
          organization_name: project.organization.name,
          project_name: project.name,
          repository: project.repository_binding.full_name,
          default_branch: project.repository_binding.default_branch
        }
        {
          legacy_project_id: mapping.legacy_id,
          project_id: project.id,
          surface: "projects#show",
          path: Rails.application.routes.url_helpers.project_path(project),
          before: before,
          after: after,
          matches: before[:organization_name] == after[:organization_name] &&
            before[:project_name] == after[:project_name] &&
            before[:repository].to_s.casecmp?(after[:repository].to_s) &&
            before[:default_branch] == after[:default_branch]
        }
      end
    end

    def safe_source_sample(table, source)
      return {} unless source
      keys = {
        "Organization" => %w[slug name],
        "User" => %w[email disabledAt],
        "Project" => %w[repoFullName defaultBranch],
        "IntegrationConnection" => %w[provider externalAccountId],
        "OrganizationMembership" => %w[role]
      }.fetch(table, [])
      compact_summary(source, keys)
    end

    def safe_target_sample(target)
      case target
      when Organization then { slug: target.slug, name: target.name }
      when User then { email_address: target.email_address, disabled_at: target.disabled_at&.iso8601 }
      when Project then { repository: target.repository_binding.normalized_full_name, default_branch: target.repository_binding.default_branch }
      when GithubConnection then { provider: "github", account_id: target.account_id }
      when DiscordConnection then { provider: "discord", account_id: target.account_id }
      when Membership then { role: target.role }
      else { retained_as: target.class.name }
      end
    end

    def uniqueness_checks
      {
        legacy_mappings: unique_groups?(LegacyIdMapping, %i[legacy_table legacy_id]),
        organization_slugs: unique_groups?(Organization, %i[slug]),
        user_emails: unique_groups?(User, [ Arel.sql("lower(email_address)") ]),
        memberships: unique_groups?(Membership, %i[organization_id user_id]),
        repositories: unique_groups?(RepositoryBinding, %i[organization_id provider normalized_full_name]),
        provider_connections: unique_groups?(GithubConnection, %i[organization_id]) &&
          unique_groups?(DiscordConnection, %i[organization_id]),
        notification_targets: unique_groups?(DiscordNotificationTarget, %i[project_id]),
        notification_threads: unique_groups?(DiscordPullRequestThread, %i[project_id pull_request_number])
      }
    end

    def count_reconciliation
      tables.to_h do |table, counts|
        retained = counts.values_at(:imported, :derived, :archived).sum
        accounted_for = retained + counts.values_at(:archive_only, :discarded, :quarantined).sum
        target = LegacyIdMapping.where(legacy_table: table).count
        [ table, { source: counts.fetch(:source), target: target, reconciled: accounted_for == counts.fetch(:source) && target == retained } ]
      end
    end

    def unique_groups?(model, columns)
      model.group(*columns).having("COUNT(*) > 1").count.empty?
    end

    def security_evidence(report)
      report_json = JSON.generate(report)
      transcript_text = transcript.join("\n")
      target_values = TARGET_SCAN_MODELS.flat_map do |model|
        model.connection.select_all("SELECT * FROM #{model.connection.quote_table_name(model.table_name)}")
          .flat_map { |row| row.values.filter_map { |value| plaintext_scan_value(value) } }
      end
      log_text = application_log_output.string + log_markers.sum("") { |path, offset| log_tail(path, offset) }
      {
        provider_credentials_scanned: secret_values.length,
        target_fields_scanned: target_values.length,
        log_files_scanned: log_markers.keys.count { |path| File.file?(path) },
        application_log_streams_scanned: 1 + log_markers.keys.count { |path| File.file?(path) },
        ciphertext_non_plaintext: secret_values.none? { |secret| target_values.any? { |value| value.include?(secret) } },
        report_non_plaintext: secret_values.none? { |secret| report_json.include?(secret) },
        log_non_plaintext: secret_values.none? do |secret|
          transcript_text.include?(secret) || log_text.include?(secret)
        end
      }
    end

    def plaintext_scan_value(value)
      case value
      when String then value
      when Hash, Array then JSON.generate(value)
      end
    end

    def log_tail(path, offset)
      return "" unless File.file?(path)

      File.open(path, "rb") do |file|
        file.seek([ offset, file.size ].min)
        file.read
      end
    rescue SystemCallError
      ""
    end
  end
end
