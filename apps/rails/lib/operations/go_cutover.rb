module Operations
  # Issue #52's owner acceptance supersedes historical measurement/rehearsal
  # prerequisites. This checks the checkout only; CI and signing remain separate.
  # Issue #77 adds the legacy setup, runbook and planning paths it removed.
  class GoCutover
    LEGACY_PATHS = %w[apps/api apps/web apps/worker/src apps/worker/package.json apps/worker/tsconfig.json
      apps/worker/templates apps/worker/scripts apps/worker/test/fixtures/node-worker-parity.v1.json
      scripts/update-dirigent.sh docs/vps-deployment.md packages/openapi package.json pnpm-lock.yaml
      pnpm-workspace.yaml .node-version .nvmrc .github/workflows/node-worker-baseline.yml
      packages/.gitkeep docs/node-worker-baseline.md dirigent-build-prompt.md .disco/disco-analysis.md
      tasks/main-plan.md tasks/jwt-api-key-auth-plan.md tasks/dirigent-v2-plan.md
      prompts/implement-integrations-settings-pages.md prompts/implement-pr-previews-disco.md].freeze

    def self.evaluate(version:, root:, revision:)
      blocked = []
      blocked << "A stable release version (vX.Y.Z) is required" unless version.is_a?(String) && version.match?(/\Av\d+\.\d+\.\d+\z/)
      blocked << "The current checkout revision is required" unless revision.is_a?(String) && revision.match?(/\A[0-9a-f]{40}\z/)
      LEGACY_PATHS.each do |path|
        target = File.join(root, path)
        blocked << "Legacy deletion pending: #{path}" if File.exist?(target) || File.symlink?(target)
      end
      { "schema_version" => 2, "revision" => revision,
        "status" => blocked.empty? ? "ready-for-stable-review" : "blocked",
        "acceptance_policy" => "issue-52-owner-acceptance-2026-09-20",
        "stop_conditions" => blocked, "deployment_authorized" => false }
    end
  end
end
