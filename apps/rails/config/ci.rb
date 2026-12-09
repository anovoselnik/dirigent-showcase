# Run using bin/ci

CI.run do
  step "Setup", "bin/setup --skip-server"

  step "Style: Ruby", "bin/rubocop"

  step "Security: Gem audit", "bin/bundler-audit"
  step "Security: Importmap vulnerability audit", "bin/importmap audit"
  step "Security: Brakeman code analysis", "bin/brakeman --quiet --no-pager --exit-on-warn --exit-on-error"
  step "Tests: Rails", "bin/rails test"
  step "Tests: System", "bin/rails test:system"
  step "Tests: Solid Queue restart", "test/operations/solid_queue_restart_test.sh"
  step "Tests: Waitlist operator workflow", "test/operations/waitlist_operator_test.sh"
  step "Tests: Production launch smoke", "env -u ORIGIN test/operations/production_launch_smoke.sh"
  step "Performance: Landing page budgets", "env -u PERFORMANCE_URL bin/marketing-performance"
  step "Tests: Seeds", "env RAILS_ENV=test bin/rails db:seed:replant"
  step "Contract: OpenAPI", "bin/rails worker_contract:validate"
  step "Load: Zeitwerk", "bin/rails zeitwerk:check"

  # Optional: set a green GitHub commit status to unblock PR merge.
  # Requires the `gh` CLI and `gh extension install basecamp/gh-signoff`.
  # if success?
  #   step "Signoff: All systems go. Ready for merge and deploy.", "gh signoff"
  # else
  #   failure "Signoff: CI failed. Do not merge or deploy.", "Fix the issues and try again."
  # end
end
