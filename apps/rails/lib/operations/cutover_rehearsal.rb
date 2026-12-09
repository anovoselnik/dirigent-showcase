require "time"

module Operations
  class CutoverRehearsal
    CHECKPOINTS = %w[freeze backup_import rails_go canary rollback].freeze
    RAILS_CHECKS = %w[
      web jobs readiness browser_authentication tenant_scope provider_reads webhook_duplicates due_work_sweeping
    ].freeze
    CANARY_CHECKS = %w[webhook generation claim structured_result reversible_effect discord_delivery].freeze
    TOP_LEVEL_FIELDS = %w[
      schema_version rehearsal_id environment repeated_from source timing authority freeze backup_import rails
      go_worker canary rollback external_recovery misses full_repeat_completed
    ].freeze
    OBJECT_FIELDS = {
      "source" => %w[production_shaped baseline_report baseline_sha256 captured_counts],
      "source.captured_counts" => %w[organizations users projects workers project_credentials queued_jobs],
      "timing" => %w[started_at completed_at maintenance_budget_seconds restore_rto_seconds backup_rpo_seconds rollback_deadline],
      "authority" => %w[
        decision_owner freeze_authorized cancellation_authorized canary_effect_authorized rollback_authorized evidence
      ],
      "freeze" => %w[
        ingress_frozen deploy_automation_frozen new_node_work_stopped queued_before leased_before queued_after
        leased_after cancelled node_processes_stopped node_mutations_after_stop observation_seconds evidence
      ],
      "backup_import" => %w[
        backup_captured_at checksum_verified restored restore_duration_seconds migrated imported import_duration_seconds
        reconciled quarantined_rows backup_manifest_sha256 restore_evidence import_report
      ],
      "go_worker" => %w[contract_negotiated active_projects startup_projects_scheduled duplicate_current_work evidence],
      "rollback" => %w[restored node_and_rails_concurrent cross_schema_connections captured_set restored_set evidence],
      "rollback.captured_set" => %w[
        application_revision worker_revision proxy_config_revision secrets_config_revision legacy_database_manifest_sha256
      ],
      "rollback.restored_set" => %w[
        application_revision worker_revision proxy_config_revision secrets_config_revision legacy_database_manifest_sha256
      ],
      "external_recovery" => %w[
        effect_report notification_report ambiguous_effects reconciled_effects ambiguous_notifications
        reconciled_notifications replay_authorized
      ]
    }.freeze
    NON_NEGATIVE_INTEGER_PATHS = %w[
      source.captured_counts.organizations source.captured_counts.users source.captured_counts.projects
      source.captured_counts.workers source.captured_counts.project_credentials source.captured_counts.queued_jobs
      timing.maintenance_budget_seconds timing.restore_rto_seconds timing.backup_rpo_seconds freeze.queued_before
      freeze.leased_before freeze.queued_after freeze.leased_after freeze.cancelled freeze.node_mutations_after_stop
      freeze.observation_seconds backup_import.restore_duration_seconds backup_import.import_duration_seconds
      backup_import.quarantined_rows go_worker.active_projects go_worker.startup_projects_scheduled
      go_worker.duplicate_current_work rollback.cross_schema_connections external_recovery.ambiguous_effects
      external_recovery.reconciled_effects external_recovery.ambiguous_notifications
      external_recovery.reconciled_notifications
    ].freeze
    SHA256_PATHS = %w[
      source.baseline_sha256 backup_import.backup_manifest_sha256
      rollback.captured_set.legacy_database_manifest_sha256 rollback.restored_set.legacy_database_manifest_sha256
    ].freeze
    BOOLEAN_PATHS = %w[
      source.production_shaped authority.freeze_authorized authority.cancellation_authorized
      authority.canary_effect_authorized authority.rollback_authorized
      freeze.ingress_frozen freeze.deploy_automation_frozen freeze.new_node_work_stopped freeze.node_processes_stopped
      backup_import.checksum_verified backup_import.restored backup_import.migrated backup_import.imported
      backup_import.reconciled go_worker.contract_negotiated rollback.restored rollback.node_and_rails_concurrent
      external_recovery.replay_authorized full_repeat_completed
    ].freeze
    MAX_MAINTENANCE_SECONDS = 4 * 60 * 60
    MAX_RESTORE_RTO_SECONDS = 4 * 60 * 60
    MAX_BACKUP_RPO_SECONDS = 24 * 60 * 60
    MAX_ROLLBACK_WINDOW_SECONDS = 24 * 60 * 60

    class InvalidEvidence < StandardError
      attr_reader :errors

      def initialize(errors)
        @errors = errors
        super("cutover rehearsal evidence is invalid")
      end
    end

    def self.evaluate(evidence)
      errors = check_name_errors(nil, evidence, TOP_LEVEL_FIELDS)
      OBJECT_FIELDS.each do |path, expected|
        object = dig_path(evidence, path)
        errors.concat(check_name_errors(path, object, expected)) if object.is_a?(Hash)
      end
      rails = evidence["rails"]
      canary = evidence["canary"]
      errors.concat(check_name_errors("rails", rails, RAILS_CHECKS)) if rails.is_a?(Hash)
      errors.concat(check_name_errors("canary", canary, CANARY_CHECKS)) if canary.is_a?(Hash)
      [ [ "rails", rails ], [ "canary", canary ] ].each do |group_name, checks|
        next unless checks.is_a?(Hash)

        checks.each do |name, check|
          errors.concat(check_name_errors("#{group_name}.#{name}", check, %w[passed evidence])) if check.is_a?(Hash)
        end
      end
      errors << "schema_version must equal 1" unless evidence["schema_version"] == 1

      timing_input = evidence["timing"]
      started_at = parsed_time(timing_input&.fetch("started_at", nil), "timing.started_at", errors)
      completed_at = parsed_time(timing_input&.fetch("completed_at", nil), "timing.completed_at", errors)
      backup_captured_at = parsed_time(
        evidence.dig("backup_import", "backup_captured_at"),
        "backup_import.backup_captured_at",
        errors
      )
      rollback_deadline = parsed_time(timing_input&.fetch("rollback_deadline", nil), "timing.rollback_deadline", errors)
      if started_at && completed_at && completed_at < started_at
        errors << "timing.completed_at must not precede timing.started_at"
      end
      NON_NEGATIVE_INTEGER_PATHS.each do |path|
        value = dig_path(evidence, path)
        errors << "#{path} must be a non-negative integer" unless value.is_a?(Integer) && value >= 0
      end
      SHA256_PATHS.each do |path|
        value = dig_path(evidence, path)
        errors << "#{path} must be a SHA-256 digest" unless value.is_a?(String) && value.match?(/\A[0-9a-f]{64}\z/)
      end
      BOOLEAN_PATHS.each do |path|
        value = dig_path(evidence, path)
        errors << "#{path} must be boolean" unless value == true || value == false
      end
      [ [ "rails", rails ], [ "canary", canary ] ].each do |group_name, checks|
        next unless checks.is_a?(Hash)

        checks.each do |name, check|
          passed = check["passed"] if check.is_a?(Hash)
          errors << "#{group_name}.#{name}.passed must be boolean" unless passed == true || passed == false
        end
      end
      errors << "environment must equal isolated-production-rehearsal" unless evidence["environment"] == "isolated-production-rehearsal"
      recovery_input = evidence["external_recovery"]
      if recovery_input.is_a?(Hash)
        if recovery_input["reconciled_effects"].is_a?(Integer) && recovery_input["ambiguous_effects"].is_a?(Integer) &&
            recovery_input["reconciled_effects"] > recovery_input["ambiguous_effects"]
          errors << "external_recovery.reconciled_effects cannot exceed ambiguous_effects"
        end
        if recovery_input["reconciled_notifications"].is_a?(Integer) &&
            recovery_input["ambiguous_notifications"].is_a?(Integer) &&
            recovery_input["reconciled_notifications"] > recovery_input["ambiguous_notifications"]
          errors << "external_recovery.reconciled_notifications cannot exceed ambiguous_notifications"
        end
      end
      raise InvalidEvidence, errors if errors.any?
      timing = evidence.fetch("timing")
      source = evidence.fetch("source")
      freeze = evidence.fetch("freeze")
      backup_import = evidence.fetch("backup_import")
      rails = evidence.fetch("rails")
      go_worker = evidence.fetch("go_worker")
      canary = evidence.fetch("canary")
      rollback = evidence.fetch("rollback")
      recovery = evidence.fetch("external_recovery")
      blockers = []
      maintenance_duration = (completed_at - started_at).to_i
      authority = evidence.fetch("authority")

      blockers << "source.production_shaped did not pass" unless source.fetch("production_shaped")
      %w[baseline_report baseline_sha256].each do |field|
        blockers << "source.#{field} is required" if blank?(source.fetch(field))
      end
      blockers << "authority.decision_owner is required" if blank?(authority.fetch("decision_owner"))
      blockers << "authority.evidence is required" if blank?(authority.fetch("evidence"))
      %w[freeze_authorized canary_effect_authorized rollback_authorized].each do |check|
        blockers << "authority.#{check} did not pass" unless authority.fetch(check)
      end
      if freeze.fetch("cancelled").positive? && !authority.fetch("cancellation_authorized")
        blockers << "authority.cancellation_authorized did not pass for cancelled Node work"
      end
      if maintenance_duration > timing.fetch("maintenance_budget_seconds")
        blockers << "timing exceeds the #{timing.fetch("maintenance_budget_seconds")} second maintenance budget"
      end
      if timing.fetch("maintenance_budget_seconds") > MAX_MAINTENANCE_SECONDS
        blockers << "timing.maintenance_budget_seconds exceeds the approved #{MAX_MAINTENANCE_SECONDS} seconds"
      end
      if timing.fetch("restore_rto_seconds") > MAX_RESTORE_RTO_SECONDS
        blockers << "timing.restore_rto_seconds exceeds the approved #{MAX_RESTORE_RTO_SECONDS} seconds"
      end
      if timing.fetch("backup_rpo_seconds") > MAX_BACKUP_RPO_SECONDS
        blockers << "timing.backup_rpo_seconds exceeds the approved #{MAX_BACKUP_RPO_SECONDS} seconds"
      end
      if backup_captured_at < started_at || backup_captured_at > completed_at
        blockers << "backup was captured outside the rehearsal maintenance window"
      end
      if rollback_deadline > completed_at + MAX_ROLLBACK_WINDOW_SECONDS
        blockers << "rollback deadline exceeds the approved 24 hour decision window"
      end
      %w[ingress_frozen deploy_automation_frozen new_node_work_stopped node_processes_stopped].each do |check|
        blockers << "freeze.#{check} did not pass" unless freeze.fetch(check)
      end
      blockers << "freeze.evidence is required" if blank?(freeze.fetch("evidence"))
      blockers << "freeze observation must be at least 300 seconds" if freeze.fetch("observation_seconds") < 300
      blockers << "freeze.queued_after must be zero" unless freeze.fetch("queued_after").zero?
      blockers << "freeze.leased_after must be zero" unless freeze.fetch("leased_after").zero?
      if freeze.fetch("node_mutations_after_stop").positive?
        blockers << "freeze observed #{freeze.fetch("node_mutations_after_stop")} Node mutation after stop"
      end
      %w[checksum_verified restored migrated imported reconciled].each do |check|
        blockers << "backup_import.#{check} did not pass" unless backup_import.fetch(check)
      end
      if backup_import.fetch("quarantined_rows").positive?
        blockers << "backup_import has #{backup_import.fetch("quarantined_rows")} quarantined row"
      end
      if backup_import.fetch("restore_duration_seconds") > timing.fetch("restore_rto_seconds")
        blockers << "backup_import.restore_duration_seconds exceeds the #{timing.fetch("restore_rto_seconds")} second RTO"
      end
      %w[backup_manifest_sha256 restore_evidence import_report].each do |field|
        blockers << "backup_import.#{field} is required" if blank?(backup_import.fetch(field))
      end
      append_check_blockers(blockers, "rails", rails)
      blockers << "go_worker.contract_negotiated did not pass" unless go_worker.fetch("contract_negotiated")
      blockers << "go_worker.evidence is required" if blank?(go_worker.fetch("evidence"))
      unless go_worker.fetch("startup_projects_scheduled") == go_worker.fetch("active_projects") &&
          go_worker.fetch("duplicate_current_work").zero?
        blockers << "go_worker did not schedule every active project exactly once"
      end
      append_check_blockers(blockers, "canary", canary)
      blockers << "rollback.restored did not pass" unless rollback.fetch("restored")
      blockers << "rollback observed Rails and Node running concurrently" if rollback.fetch("node_and_rails_concurrent")
      if rollback.fetch("cross_schema_connections").positive?
        blockers << "rollback has #{rollback.fetch("cross_schema_connections")} cross-schema connection"
      end
      captured_set = rollback.fetch("captured_set")
      restored_set = rollback.fetch("restored_set")
      %w[application_revision worker_revision proxy_config_revision secrets_config_revision legacy_database_manifest_sha256].each do |field|
        blockers << "rollback.#{field} is required" if blank?(captured_set.fetch(field))
      end
      blockers << "rollback.evidence is required" if blank?(rollback.fetch("evidence"))
      blockers << "rollback restored set does not match the captured set" unless restored_set == captured_set
      unresolved_effects = recovery.fetch("ambiguous_effects") - recovery.fetch("reconciled_effects")
      blockers << "external_recovery has #{unresolved_effects} unresolved effect" if unresolved_effects.positive?
      unresolved_notifications = recovery.fetch("ambiguous_notifications") - recovery.fetch("reconciled_notifications")
      if unresolved_notifications.positive?
        blockers << "external_recovery has #{unresolved_notifications} unresolved notification"
      end
      %w[effect_report notification_report].each do |field|
        blockers << "external_recovery.#{field} is required" if blank?(recovery.fetch(field))
      end
      if recovery.fetch("replay_authorized") && (unresolved_effects.positive? || unresolved_notifications.positive?)
        blockers << "external_recovery replay cannot be authorized with unresolved outcomes"
      end
      if evidence.fetch("misses").any? && !evidence.fetch("full_repeat_completed")
        blockers << "recorded misses require a corrected full rehearsal repeat"
      end
      blockers << "full rehearsal was not completed" unless evidence.fetch("full_repeat_completed")
      evidence.fetch("misses").each_with_index do |miss, index|
        %w[checkpoint failure correction].each do |field|
          blockers << "misses[#{index}].#{field} is required" if blank?(miss[field])
        end
      end
      if evidence.fetch("misses").any? && blank?(evidence.fetch("repeated_from"))
        blockers << "repeated_from is required after a rehearsal miss"
      end

      status = blockers.empty? ? "ready-for-production" : "blocked"

      {
        "schema_version" => 1,
        "rehearsal_id" => evidence.fetch("rehearsal_id"),
        "status" => status,
        "maintenance_duration_seconds" => maintenance_duration,
        "unresolved_external_effects" => unresolved_effects,
        "unresolved_external_notifications" => unresolved_notifications,
        "decision_owner" => authority.fetch("decision_owner"),
        "maintenance_budget_seconds" => timing.fetch("maintenance_budget_seconds"),
        "restore_rto_seconds" => timing.fetch("restore_rto_seconds"),
        "backup_rpo_seconds" => timing.fetch("backup_rpo_seconds"),
        "rollback_deadline" => timing.fetch("rollback_deadline"),
        "production_shape" => {
          "baseline_report" => source.fetch("baseline_report"),
          "baseline_sha256" => source.fetch("baseline_sha256"),
          "captured_counts" => source.fetch("captured_counts")
        },
        "repeat_required" => status == "blocked",
        "blockers" => blockers,
        "checkpoints" => CHECKPOINTS.map { |name| { "name" => name, "passed" => checkpoint_passed?(name, blockers) } }
      }
    end

    def self.checkpoint_passed?(name, blockers)
      global_prefixes = [ "full rehearsal", "recorded misses", "misses[", "repeated_from" ]
      return false if blockers.any? { |blocker| global_prefixes.any? { |prefix| blocker.start_with?(prefix) } }

      prefixes = {
        "freeze" => %w[authority freeze.],
        "backup_import" => %w[source. timing backup_import.],
        "rails_go" => %w[rails. go_worker],
        "canary" => %w[canary.],
        "rollback" => %w[rollback external_recovery]
      }.fetch(name)
      blockers.none? { |blocker| prefixes.any? { |prefix| blocker.start_with?(prefix) } }
    end
    private_class_method :checkpoint_passed?

    def self.blank?(value)
      !value.is_a?(String) || value.strip.empty?
    end
    private_class_method :blank?

    def self.append_check_blockers(blockers, group_name, checks)
      checks.each do |name, check|
        blockers << "#{group_name}.#{name} did not pass" unless check.fetch("passed")
        blockers << "#{group_name}.#{name}.evidence is required" if blank?(check.fetch("evidence"))
      end
    end
    private_class_method :append_check_blockers

    def self.check_name_errors(group_name, checks, expected)
      actual = checks.keys
      prefix = group_name ? "#{group_name}." : ""
      errors = (expected - actual).map { |name| "#{prefix}#{name} is required" }
      errors.concat((actual - expected).map { |name| "#{prefix}#{name} is not allowed" })
      errors
    end
    private_class_method :check_name_errors

    def self.dig_path(document, path)
      path.split(".").reduce(document) { |value, key| value.is_a?(Hash) ? value[key] : nil }
    end
    private_class_method :dig_path

    def self.parsed_time(value, path, errors)
      return if value.nil?

      Time.iso8601(value)
    rescue ArgumentError, TypeError
      errors << "#{path} must be an ISO 8601 timestamp"
      nil
    end
    private_class_method :parsed_time
  end
end
