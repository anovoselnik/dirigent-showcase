require "json"

namespace :legacy do
  desc "Import a frozen legacy database through the approved read-only migration plan"
  task import: :environment do
    source_url = ENV.fetch("LEGACY_DATABASE_URL")
    recovery_evidence = LegacyImport::RecoveryEvidence.load(ENV.fetch("LEGACY_IMPORT_EVIDENCE")) if ENV["LEGACY_IMPORT_EVIDENCE"].present?
    report = LegacyImport::Runner.run(connection_config: source_url, recovery_evidence: recovery_evidence)
    json = JSON.pretty_generate(report)

    if ENV["LEGACY_IMPORT_REPORT"].present?
      path = Pathname(ENV.fetch("LEGACY_IMPORT_REPORT")).expand_path
      path.dirname.mkpath
      path.write("#{json}\n")
    end

    puts json
    checks = report.fetch(:checks)
    checks_pass = checks.fetch_values(:foreign_keys, :mapping_uniqueness, :tenant_ownership).all? &&
      checks.fetch(:counts).values.all? { |counts| counts.fetch(:reconciled) } &&
      checks.fetch(:uniqueness).values.all?
    security_pass = report.fetch(:security)
      .fetch_values(:ciphertext_non_plaintext, :report_non_plaintext, :log_non_plaintext)
      .all? && report.dig(:security, :application_log_streams_scanned).positive?
    next if report.dig(:totals, :quarantined).zero? && checks_pass && security_pass

    abort "Legacy import evidence failed; inspect the safe report before cutover"
  ensure
    LegacyImport::Record.remove_connection if LegacyImport::Record.connected?
  end
end
