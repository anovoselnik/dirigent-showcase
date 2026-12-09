require "test_helper"
require "open3"
require "tempfile"
require_relative "../support/cutover_evidence_fixture"

class CutoverRehearsalTest < ActiveSupport::TestCase
  include CutoverEvidenceFixture
  test "complete rehearsal evidence clears the production gate" do
    result, status = run_rehearsal(complete_evidence)

    assert status.success?, result
    assert_equal "ready-for-production", result.fetch("status")
    assert_equal 1_320, result.fetch("maintenance_duration_seconds")
    assert_equal 0, result.fetch("unresolved_external_effects")
    assert_equal "repository-owner", result.fetch("decision_owner")
    assert_equal 3_600, result.fetch("maintenance_budget_seconds")
    assert_equal 14_400, result.fetch("restore_rto_seconds")
    assert_equal 86_400, result.fetch("backup_rpo_seconds")
    assert_equal "2026-09-06T08:22:00Z", result.fetch("rollback_deadline")
    assert_equal "b" * 64, result.dig("production_shape", "baseline_sha256")
    assert_equal 3, result.dig("production_shape", "captured_counts", "projects")
    assert_empty result.fetch("blockers")
    assert_equal %w[freeze backup_import rails_go canary rollback], result.fetch("checkpoints").map { |item| item.fetch("name") }
  end

  test "any rehearsal miss blocks production and requires a corrected full repeat" do
    evidence = complete_evidence
    evidence[:freeze][:leased_after] = 1
    evidence[:backup_import][:restore_duration_seconds] = 14_401
    evidence[:rails][:provider_reads][:passed] = false
    evidence[:go_worker][:startup_projects_scheduled] = 2
    evidence[:canary][:discord_delivery][:passed] = false
    evidence[:rollback][:node_and_rails_concurrent] = true
    evidence[:external_recovery][:reconciled_effects] = 0
    evidence[:misses] = [
      {
        checkpoint: "rails_go",
        failure: "provider read used an expired rehearsal token",
        correction: "rotate the rehearsal token and rerun from freeze"
      }
    ]
    evidence[:full_repeat_completed] = false

    result, status = run_rehearsal(evidence)

    assert_equal 2, status.exitstatus
    assert_equal "blocked", result.fetch("status")
    assert result.fetch("repeat_required")
    assert_includes result.fetch("blockers"), "freeze.leased_after must be zero"
    assert_includes result.fetch("blockers"), "backup_import.restore_duration_seconds exceeds the 14400 second RTO"
    assert_includes result.fetch("blockers"), "rails.provider_reads did not pass"
    assert_includes result.fetch("blockers"), "go_worker did not schedule every active project exactly once"
    assert_includes result.fetch("blockers"), "canary.discord_delivery did not pass"
    assert_includes result.fetch("blockers"), "rollback observed Rails and Node running concurrently"
    assert_includes result.fetch("blockers"), "external_recovery has 1 unresolved effect"
    assert_includes result.fetch("blockers"), "recorded misses require a corrected full rehearsal repeat"
  end

  test "freeze backup import and maintenance budget are all stop conditions" do
    evidence = complete_evidence
    evidence[:timing][:completed_at] = "2026-09-05T09:00:01Z"
    evidence[:freeze].merge!(
      ingress_frozen: false,
      deploy_automation_frozen: false,
      new_node_work_stopped: false,
      queued_after: 2,
      node_processes_stopped: false,
      node_mutations_after_stop: 1
    )
    evidence[:backup_import].merge!(
      checksum_verified: false,
      restored: false,
      migrated: false,
      imported: false,
      reconciled: false,
      quarantined_rows: 1
    )

    result, status = run_rehearsal(evidence)

    assert_equal 2, status.exitstatus
    assert_includes result.fetch("blockers"), "timing exceeds the 3600 second maintenance budget"
    assert_includes result.fetch("blockers"), "freeze.ingress_frozen did not pass"
    assert_includes result.fetch("blockers"), "freeze.deploy_automation_frozen did not pass"
    assert_includes result.fetch("blockers"), "freeze.new_node_work_stopped did not pass"
    assert_includes result.fetch("blockers"), "freeze.queued_after must be zero"
    assert_includes result.fetch("blockers"), "freeze.node_processes_stopped did not pass"
    assert_includes result.fetch("blockers"), "freeze observed 1 Node mutation after stop"
    assert_includes result.fetch("blockers"), "backup_import.checksum_verified did not pass"
    assert_includes result.fetch("blockers"), "backup_import.restored did not pass"
    assert_includes result.fetch("blockers"), "backup_import.migrated did not pass"
    assert_includes result.fetch("blockers"), "backup_import.imported did not pass"
    assert_includes result.fetch("blockers"), "backup_import.reconciled did not pass"
    assert_includes result.fetch("blockers"), "backup_import has 1 quarantined row"
  end

  test "authorization service checks canary rollback and recovery evidence are mandatory" do
    evidence = complete_evidence
    evidence[:authority].merge!(
      decision_owner: "",
      freeze_authorized: false,
      cancellation_authorized: false,
      canary_effect_authorized: false,
      rollback_authorized: false,
      evidence: ""
    )
    evidence[:rails][:web][:passed] = false
    evidence[:rails][:jobs][:evidence] = ""
    evidence[:go_worker][:contract_negotiated] = false
    evidence[:canary][:webhook][:passed] = false
    evidence[:canary][:reversible_effect][:evidence] = ""
    evidence[:rollback].merge!(
      restored: false,
      cross_schema_connections: 1,
      evidence: ""
    )
    evidence[:freeze][:evidence] = ""
    evidence[:freeze][:observation_seconds] = 299
    evidence[:rollback][:captured_set][:application_revision] = ""
    evidence[:rollback][:captured_set][:proxy_config_revision] = ""
    evidence[:rollback][:restored_set] = evidence[:rollback][:captured_set]
    evidence[:external_recovery].merge!(
      ambiguous_notifications: 2,
      reconciled_notifications: 1,
      replay_authorized: true,
      notification_report: ""
    )

    result, status = run_rehearsal(evidence)

    assert_equal 2, status.exitstatus
    assert_includes result.fetch("blockers"), "authority.decision_owner is required"
    assert_includes result.fetch("blockers"), "authority.freeze_authorized did not pass"
    assert_includes result.fetch("blockers"), "authority.cancellation_authorized did not pass for cancelled Node work"
    assert_includes result.fetch("blockers"), "authority.canary_effect_authorized did not pass"
    assert_includes result.fetch("blockers"), "authority.rollback_authorized did not pass"
    assert_includes result.fetch("blockers"), "authority.evidence is required"
    assert_includes result.fetch("blockers"), "freeze.evidence is required"
    assert_includes result.fetch("blockers"), "freeze observation must be at least 300 seconds"
    assert_includes result.fetch("blockers"), "rails.web did not pass"
    assert_includes result.fetch("blockers"), "rails.jobs.evidence is required"
    assert_includes result.fetch("blockers"), "go_worker.contract_negotiated did not pass"
    assert_includes result.fetch("blockers"), "canary.webhook did not pass"
    assert_includes result.fetch("blockers"), "canary.reversible_effect.evidence is required"
    assert_includes result.fetch("blockers"), "rollback.restored did not pass"
    assert_includes result.fetch("blockers"), "rollback has 1 cross-schema connection"
    assert_includes result.fetch("blockers"), "rollback.application_revision is required"
    assert_includes result.fetch("blockers"), "rollback.proxy_config_revision is required"
    assert_includes result.fetch("blockers"), "rollback.evidence is required"
    assert_includes result.fetch("blockers"), "external_recovery has 1 unresolved notification"
    assert_includes result.fetch("blockers"), "external_recovery.notification_report is required"
    assert_includes result.fetch("blockers"), "external_recovery replay cannot be authorized with unresolved outcomes"
  end

  test "malformed or incomplete evidence is rejected separately from a failed rehearsal" do
    evidence = complete_evidence
    evidence[:rails].delete(:readiness)
    evidence[:canary][:unexpected] = passing_check("release-record/unexpected.json")
    evidence[:unexpected_top] = "must not be accepted"

    result, status = run_rehearsal(evidence)

    assert_equal 1, status.exitstatus
    assert_equal "invalid-evidence", result.fetch("status")
    assert_includes result.fetch("errors"), "rails.readiness is required"
    assert_includes result.fetch("errors"), "canary.unexpected is not allowed"
    assert_includes result.fetch("errors"), "unexpected_top is not allowed"
  end

  test "the source must be production shaped and rollback must restore its captured compatible set" do
    evidence = complete_evidence
    evidence[:source][:production_shaped] = false
    evidence[:rollback][:restored_set][:worker_revision] = "different-worker"

    result, status = run_rehearsal(evidence)

    assert_equal 2, status.exitstatus
    assert_includes result.fetch("blockers"), "source.production_shaped did not pass"
    assert_includes result.fetch("blockers"), "rollback restored set does not match the captured set"
  end

  test "invalid versions nested fields and timing fail safely" do
    evidence = complete_evidence
    evidence[:schema_version] = 2
    evidence[:timing].delete(:rollback_deadline)
    evidence[:timing][:completed_at] = "2026-09-05T07:59:59Z"
    evidence[:backup_import][:backup_captured_at] = "not-a-time"
    evidence[:go_worker][:active_projects] = -1
    evidence[:freeze][:leased_after] = "zero"
    evidence[:source][:baseline_sha256] = "not-a-sha256"

    result, status = run_rehearsal(evidence)

    assert_equal 1, status.exitstatus
    assert_equal "invalid-evidence", result.fetch("status")
    assert_includes result.fetch("errors"), "schema_version must equal 1"
    assert_includes result.fetch("errors"), "timing.rollback_deadline is required"
    assert_includes result.fetch("errors"), "timing.completed_at must not precede timing.started_at"
    assert_includes result.fetch("errors"), "backup_import.backup_captured_at must be an ISO 8601 timestamp"
    assert_includes result.fetch("errors"), "go_worker.active_projects must be a non-negative integer"
    assert_includes result.fetch("errors"), "freeze.leased_after must be a non-negative integer"
    assert_includes result.fetch("errors"), "source.baseline_sha256 must be a SHA-256 digest"
  end

  test "the gate cannot be pointed at production or accept invalid truth values" do
    evidence = complete_evidence
    evidence[:environment] = "production"
    evidence[:source][:production_shaped] = "yes"
    evidence[:external_recovery][:reconciled_effects] = 2

    result, status = run_rehearsal(evidence)

    assert_equal 1, status.exitstatus
    assert_includes result.fetch("errors"), "environment must equal isolated-production-rehearsal"
    assert_includes result.fetch("errors"), "source.production_shaped must be boolean"
    assert_includes result.fetch("errors"), "external_recovery.reconciled_effects cannot exceed ambiguous_effects"
  end

  test "a corrected miss names its correction and prior failed rehearsal" do
    evidence = complete_evidence
    evidence[:misses] = [ { checkpoint: "canary", failure: "delivery timed out", correction: "" } ]
    evidence[:repeated_from] = nil

    result, status = run_rehearsal(evidence)

    assert_equal 2, status.exitstatus
    assert_includes result.fetch("blockers"), "misses[0].correction is required"
    assert_includes result.fetch("blockers"), "repeated_from is required after a rehearsal miss"
  end

  test "malformed JSON fails with a safe machine-readable error" do
    result, status = run_raw_rehearsal("{")

    assert_equal 1, status.exitstatus
    assert_equal "invalid-evidence", result.fetch("status")
    assert_equal [ "input is not valid JSON" ], result.fetch("errors")
  end

  test "caller supplied timing cannot relax the approved RTO RPO or rollback window" do
    evidence = complete_evidence
    evidence[:timing].merge!(
      maintenance_budget_seconds: 14_401,
      restore_rto_seconds: 14_401,
      backup_rpo_seconds: 86_401,
      rollback_deadline: "2026-09-06T08:22:01Z"
    )
    evidence[:backup_import][:backup_captured_at] = "2026-09-04T08:21:59Z"

    result, status = run_rehearsal(evidence)

    assert_equal 2, status.exitstatus
    assert_includes result.fetch("blockers"), "timing.maintenance_budget_seconds exceeds the approved 14400 seconds"
    assert_includes result.fetch("blockers"), "timing.restore_rto_seconds exceeds the approved 14400 seconds"
    assert_includes result.fetch("blockers"), "timing.backup_rpo_seconds exceeds the approved 86400 seconds"
    assert_includes result.fetch("blockers"), "backup was captured outside the rehearsal maintenance window"
    assert_includes result.fetch("blockers"), "rollback deadline exceeds the approved 24 hour decision window"
  end

  test "an incomplete full rehearsal fails every checkpoint" do
    evidence = complete_evidence
    evidence[:full_repeat_completed] = false

    result, status = run_rehearsal(evidence)

    assert_equal 2, status.exitstatus
    assert_includes result.fetch("blockers"), "full rehearsal was not completed"
    assert result.fetch("checkpoints").none? { |checkpoint| checkpoint.fetch("passed") }
  end

  private

  def run_rehearsal(evidence)
    run_raw_rehearsal(JSON.generate(evidence))
  end

  def run_raw_rehearsal(input)
    Tempfile.create([ "cutover-rehearsal", ".json" ]) do |file|
      file.write(input)
      file.flush
      stdout, stderr, status = Open3.capture3(
        Rails.root.join("bin/cutover-rehearsal").to_s,
        "--input", file.path
      )
      [ JSON.parse(stdout), status ]
    rescue JSON::ParserError
      flunk("expected JSON output, got stdout=#{stdout.inspect} stderr=#{stderr.inspect}")
    end
  end
end
