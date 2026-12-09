# Synthetic evidence for gate tests; never production attestation.
module CutoverEvidenceFixture
  private

  def complete_evidence
    {
      schema_version: 1,
      rehearsal_id: "2026-09-05-production-shape-1",
      environment: "isolated-production-rehearsal",
      repeated_from: nil,
      source: {
        production_shaped: true,
        baseline_report: "docs/migration/production-baseline.json",
        baseline_sha256: "b" * 64,
        captured_counts: {
          organizations: 1,
          users: 1,
          projects: 3,
          workers: 5,
          project_credentials: 6,
          queued_jobs: 44
        }
      },
      timing: {
        started_at: "2026-09-05T08:00:00Z",
        completed_at: "2026-09-05T08:22:00Z",
        maintenance_budget_seconds: 3_600,
        restore_rto_seconds: 14_400,
        backup_rpo_seconds: 86_400,
        rollback_deadline: "2026-09-06T08:22:00Z"
      },
      authority: {
        decision_owner: "repository-owner",
        freeze_authorized: true,
        cancellation_authorized: true,
        canary_effect_authorized: true,
        rollback_authorized: true,
        evidence: "release-record/approvals.json"
      },
      freeze: {
        ingress_frozen: true,
        deploy_automation_frozen: true,
        new_node_work_stopped: true,
        queued_before: 44,
        leased_before: 0,
        queued_after: 0,
        leased_after: 0,
        cancelled: 44,
        node_processes_stopped: true,
        node_mutations_after_stop: 0,
        observation_seconds: 300,
        evidence: "release-record/freeze.json"
      },
      backup_import: {
        backup_captured_at: "2026-09-05T08:04:00Z",
        checksum_verified: true,
        restored: true,
        restore_duration_seconds: 180,
        migrated: true,
        imported: true,
        import_duration_seconds: 240,
        reconciled: true,
        quarantined_rows: 0,
        backup_manifest_sha256: "a" * 64,
        restore_evidence: "release-record/restore.json",
        import_report: "release-record/import.json"
      },
      rails: {
        web: passing_check("release-record/web.txt"),
        jobs: passing_check("release-record/jobs.txt"),
        readiness: passing_check("release-record/readiness.json"),
        browser_authentication: passing_check("release-record/browser-auth.txt"),
        tenant_scope: passing_check("release-record/tenant-scope.txt"),
        provider_reads: passing_check("release-record/provider-reads.json"),
        webhook_duplicates: passing_check("release-record/webhook-duplicate.json"),
        due_work_sweeping: passing_check("release-record/sweeper.json")
      },
      go_worker: {
        contract_negotiated: true,
        active_projects: 3,
        startup_projects_scheduled: 3,
        duplicate_current_work: 0,
        evidence: "release-record/go-worker.json"
      },
      canary: {
        webhook: passing_check("release-record/canary-webhook.json"),
        generation: passing_check("release-record/canary-generation.json"),
        claim: passing_check("release-record/canary-claim.json"),
        structured_result: passing_check("release-record/canary-result.json"),
        reversible_effect: passing_check("release-record/canary-effect.json"),
        discord_delivery: passing_check("release-record/canary-discord.json")
      },
      rollback: {
        restored: true,
        node_and_rails_concurrent: false,
        cross_schema_connections: 0,
        captured_set: rollback_set,
        restored_set: rollback_set,
        evidence: "release-record/rollback.json"
      },
      external_recovery: {
        effect_report: "release-record/effects.json",
        notification_report: "release-record/notifications.json",
        ambiguous_effects: 1,
        reconciled_effects: 1,
        ambiguous_notifications: 1,
        reconciled_notifications: 1,
        replay_authorized: true
      },
      misses: [],
      full_repeat_completed: true
    }
  end

  def passing_check(reference)
    { passed: true, evidence: reference }
  end

  def rollback_set
    {
      application_revision: "29f6c37d",
      worker_revision: "29f6c37d",
      proxy_config_revision: "proxy-v4",
      secrets_config_revision: "secrets-v7",
      legacy_database_manifest_sha256: "a" * 64
    }
  end
end
