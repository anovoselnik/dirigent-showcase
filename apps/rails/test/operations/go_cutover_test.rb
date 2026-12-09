require "minitest/autorun"
require "fileutils"
require "tmpdir"
require_relative "../../lib/operations/go_cutover"

class GoCutoverTest < Minitest::Test
  def test_owner_acceptance_requires_no_fabricated_historical_evidence_and_grants_no_deployment_authority
    Dir.mktmpdir do |root|
      result = evaluate(root: root)
      assert_equal "ready-for-stable-review", result["status"]
      assert_equal false, result["deployment_authorized"]
      assert_equal "issue-52-owner-acceptance-2026-09-20", result["acceptance_policy"]
    end
  end

  def test_retired_consumers_including_dangling_links_block_promotion
    Dir.mktmpdir do |root|
      Operations::GoCutover::LEGACY_PATHS.each do |path|
        target = File.join(root, path)
        FileUtils.mkdir_p(File.dirname(target))
        File.symlink("/nonexistent-retired-consumer", target)
        assert_includes evaluate(root: root)["stop_conditions"], "Legacy deletion pending: #{path}"
        File.unlink(target)
      end
    end
  end

  def test_preview_malformed_versions_and_absent_revisions_cannot_promote
    [ "v1.0.0-preview.1", "1.0.0", "v1.0.0\n", nil ].each do |version|
      assert_equal "blocked", evaluate(version: version)["status"]
    end
    assert_equal "blocked", evaluate(revision: "unknown")["status"]
  end

  def test_current_checkout_has_removed_obsolete_consumers
    assert_empty evaluate(root: File.expand_path("../../../..", __dir__))["stop_conditions"]
  end

  private

  def evaluate(root: "/nonexistent-cutover-test-root", version: "v1.0.0", revision: "a" * 40)
    Operations::GoCutover.evaluate(version: version, root: root, revision: revision)
  end
end
