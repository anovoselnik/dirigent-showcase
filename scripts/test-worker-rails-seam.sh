#!/usr/bin/env bash
set -euo pipefail

REPOSITORY_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SERVER_PORT="${WORKER_V1_TEST_PORT:-3217}"
SERVER_LOG="$(mktemp)"
WORKER_SEAM_BOOT_LOG="$(mktemp)"
export WORKER_SEAM_BOOT_LOG
WORKER_SEAM_AUTHORITY_DIR="$(mktemp -d)"
export WORKER_SEAM_AUTHORITY_DIR
SERVER_PID=""
WORKER_V1_PROJECT_ID=""
WORKER_OWNERSHIP_PROJECT_ID=""
WORKER_V1_ORGANIZATION_ID=""
WORKER_V1_USER_ID=""
BROWSER_COOKIES="$(mktemp)"
WORKER_BROWSER_RESPONSE="$(mktemp)"
WORKER_COMMAND_LOG="$(mktemp)"
JOURNEY_LOG="$(mktemp)"
WORKER_CONFIG_ROOT="$(mktemp -d)"
OWNERSHIP_ORIGIN="$(mktemp -d)"
git -C "$OWNERSHIP_ORIGIN" init -b main --quiet
printf 'base\n' >"$OWNERSHIP_ORIGIN/README"
git -C "$OWNERSHIP_ORIGIN" add README
git -C "$OWNERSHIP_ORIGIN" -c user.name=Ownership -c user.email=ownership@example.com commit -m Base --quiet
git -C "$OWNERSHIP_ORIGIN" branch feature
OWNERSHIP_BASE="$(git -C "$OWNERSHIP_ORIGIN" rev-parse HEAD)"
export OWNERSHIP_ORIGIN OWNERSHIP_BASE

cleanup() {
  if [[ -n "$SERVER_PID" ]] && kill -0 "$SERVER_PID" 2>/dev/null; then
    kill -TERM "$SERVER_PID"
    wait "$SERVER_PID" || true
  fi
  if [[ -n "$WORKER_V1_PROJECT_ID" ]]; then
    cd "$REPOSITORY_ROOT/apps/rails"
    WORKER_V1_PROJECT_ID="$WORKER_V1_PROJECT_ID" WORKER_OWNERSHIP_PROJECT_ID="$WORKER_OWNERSHIP_PROJECT_ID" \
      WORKER_V1_ORGANIZATION_ID="$WORKER_V1_ORGANIZATION_ID" \
      WORKER_V1_USER_ID="$WORKER_V1_USER_ID" \
      RAILS_ENV=test ./bin/rails runner '
      Project.where(id: [ ENV.fetch("WORKER_V1_PROJECT_ID"), ENV.fetch("WORKER_OWNERSHIP_PROJECT_ID") ]).each do |project|
        Publication.where(project: project).delete_all
        TaskAttempt.where(task_id: project.tasks.select(:id)).delete_all
        NotificationIntent.where(project: project).delete_all
        project.tasks.delete_all
        ResourceMonitor.where(project: project).delete_all
        WorkerSession.where(project: project).delete_all
        project.destroy!
      end
      Organization.find_by(id: ENV.fetch("WORKER_V1_ORGANIZATION_ID"))&.destroy!
      User.find_by(id: ENV.fetch("WORKER_V1_USER_ID"))&.destroy!
    ' >/dev/null
  fi
  unlink "$SERVER_LOG"
  unlink "$WORKER_SEAM_BOOT_LOG"
  unlink "$BROWSER_COOKIES"
  unlink "$WORKER_BROWSER_RESPONSE"
  unlink "$WORKER_COMMAND_LOG"
  unlink "$JOURNEY_LOG"
  rm -r -- "$WORKER_CONFIG_ROOT" "$OWNERSHIP_ORIGIN" "$WORKER_SEAM_AUTHORITY_DIR"
}
trap cleanup EXIT

cd "$REPOSITORY_ROOT/apps/rails"
# The full release journey, from dirigent login through setup, stays out of the
# default system suite.
WORKER_JOURNEY_TEST=1 RAILS_ENV=test ./bin/rails test test/system/worker_setup_test.rb \
  --name "/automatic_setup_continues_through_a_maintained_PR/" | tee "$JOURNEY_LOG"
grep -q '^Release evidence (full journey): ' "$JOURNEY_LOG"

WEB_CONCURRENCY=0 RUBYOPT="-r$REPOSITORY_ROOT/apps/rails/test/support/worker_seam_github.rb" GITHUB_WEBHOOK_SECRET=guidance-seam-webhook GITHUB_APP_ID=123 RAILS_ENV=test \
  ./bin/rails server --binding 127.0.0.1 --port "$SERVER_PORT" >"$SERVER_LOG" 2>&1 &
SERVER_PID=$!

for _attempt in {1..80}; do
  if curl --fail --silent "http://127.0.0.1:${SERVER_PORT}/up" >/dev/null; then
    break
  fi
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then
    sed -n '1,200p' "$SERVER_LOG" >&2
    exit 1
  fi
  sleep 0.25
done

curl --fail --silent "http://127.0.0.1:${SERVER_PORT}/up" >/dev/null

mapfile -t worker_fixture < <(RAILS_ENV=test ./bin/rails runner '
  suffix = SecureRandom.hex(6)
  organization = Organization.create!(name: "Worker seam", slug: "worker-seam-#{suffix}")
  user = User.create!(email_address: "worker-seam-#{suffix}@example.com", password: "worker-seam-password")
  Membership.create!(organization: organization, user: user, role: "admin")
  project = Project.create!(
    organization: organization,
    created_by: user,
    name: "Worker seam",
    development_mode: "supervised",
    effect_policy: { "enabled" => true, "pull_requests" => [ 61, 62, 65, 66, 67, 68 ], "allowed_kinds" => [ "issue_comment", "request_guidance", "reply_feedback", "retry_ci" ] }
  )
  binding = RepositoryBinding.create!(
    organization: organization,
    project: project,
    provider_repository_id: SecureRandom.random_number(1_000_000_000).to_s,
    provider_installation_id: "9001",
    owner: "Dirigent",
    name: "worker-seam",
    full_name: "Dirigent/worker-seam-#{suffix}",
    normalized_full_name: "dirigent/worker-seam-#{suffix}",
    default_branch: "main",
    private: true,
    html_url: "https://github.com/Dirigent/worker-seam"
  )
  # Rails knows only which resources have hints; the worker observes GitHub.
  [ [ "pull_request", 61 ], [ "pull_request", 62 ], [ "pull_request", 65 ], [ "pull_request", 66 ], [ "issue", 61 ] ].each do |kind, number|
    ResourceMonitor.create!(organization: organization, project: project, repository_binding: binding, resource_kind: kind, resource_number: number)
  end
  puts project.id
  puts organization.id
  puts user.id
  puts suffix
  ownership = Project.create!(organization: organization, created_by: user, name: "Ownership seam", development_mode: "automatic", effect_policy: { "enabled" => false, "allowed_kinds" => [], "branch_update" => { "strategy" => "manual", "conflicts" => "manual", "max_attempts" => 0, "timeout_seconds" => 0, "owned_pull_requests" => [] } })
  owned_binding = ownership.create_repository_binding!(organization: organization, provider_repository_id: (900_000_000 + SecureRandom.random_number(100_000_000)).to_s, provider_installation_id: "9001", owner: "Dirigent", name: "ownership", full_name: "Dirigent/ownership-#{suffix}", default_branch: "main", private: true, html_url: "https://github.com/Dirigent/ownership-#{suffix}")
  ResourceMonitor.create!(organization: organization, project: ownership, repository_binding: owned_binding, resource_kind: "issue", resource_number: 841)
  ResourceMonitor.create!(organization: organization, project: ownership, repository_binding: owned_binding, resource_kind: "pull_request", resource_number: 842)
  # One machine login of the administering user acts for both projects.
  _, login = MachineLogin.issue!(user: user, name: "worker seam")
  puts ownership.id
  puts login
  puts owned_binding.normalized_full_name
')
WORKER_V1_PROJECT_ID="${worker_fixture[0]}"
WORKER_V1_ORGANIZATION_ID="${worker_fixture[1]}"
WORKER_V1_USER_ID="${worker_fixture[2]}"
WORKER_FIXTURE_SUFFIX="${worker_fixture[3]}"
WORKER_OWNERSHIP_PROJECT_ID="${worker_fixture[4]}"
WORKER_V1_MACHINE_LOGIN="${worker_fixture[5]}"

browser_curl=(
  curl --fail-with-body --silent --show-error
  --user-agent "Mozilla/5.0 Chrome/140.0.0.0 Safari/537.36"
)
"${browser_curl[@]}" --cookie-jar "$BROWSER_COOKIES" --request POST \
  --data-urlencode "email_address=worker-seam-${WORKER_FIXTURE_SUFFIX}@example.com" \
  --data-urlencode "password=worker-seam-password" \
  --data-urlencode "organization_slug=worker-seam-${WORKER_FIXTURE_SUFFIX}" \
  "http://127.0.0.1:${SERVER_PORT}/session" >/dev/null

export WORKER_V1_PROJECT_ID WORKER_V1_MACHINE_LOGIN

cd "$REPOSITORY_ROOT/apps/worker"
WORKER_V1_BASE_URL="http://127.0.0.1:${SERVER_PORT}" go test ./...
WORKER_V1_BASE_URL="http://127.0.0.1:${SERVER_PORT}" WORKER_V1_RELEASE_TEST=1 go test ./cmd/dirigent -run TestReleaseBinaryNegotiatesRealRails -count=1
WORKER_V1_BASE_URL="http://127.0.0.1:${SERVER_PORT}" WORKER_V1_IMPLEMENTATION_TEST=1 go test ./internal/reconcile -run TestIssueAgainstRealRails -count=1
WORKER_V1_BASE_URL="http://127.0.0.1:${SERVER_PORT}" WORKER_V1_CARE_TEST=1 go test ./internal/prcare -run TestCareProposalsAgainstRealRails -count=1
WORKER_V1_BASE_URL="http://127.0.0.1:${SERVER_PORT}" WORKER_V1_READY_TEST=1 go test ./internal/prcare -run TestReadyCareAgainstRealRails -count=1

WORKER_V1_BASE_URL="http://127.0.0.1:${SERVER_PORT}" WORKER_V1_GUIDANCE_TEST=1 go test ./internal/prcare -run 'Test(GuidanceCrashes|CareExternalWritesRecover)AgainstRealRails' -count=1

WORKER_V1_BASE_URL="http://127.0.0.1:${SERVER_PORT}" WORKER_V1_PROJECT_ID="$WORKER_OWNERSHIP_PROJECT_ID" OWNERSHIP_REPOSITORY="${worker_fixture[6]}" WORKER_OWNERSHIP_TEST=1 WORKER_RAILS_PID="$SERVER_PID" go test -v ./cmd/dirigent -run "${WORKER_PROCESS_TEST_PATTERN:-^Test(ExclusiveOwnership|CrossMachineHandoff|TransferredIssue|InterruptedIssuePhases|InterruptedCare|ObservationScheduling)AgainstRealRails$}" -count=1

"${browser_curl[@]}" --cookie "$BROWSER_COOKIES" \
  "http://127.0.0.1:${SERVER_PORT}/projects/${WORKER_OWNERSHIP_PROJECT_ID}" >"$WORKER_BROWSER_RESPONSE"
(
  cd "$REPOSITORY_ROOT/apps/rails"
  bundle exec ruby -rnokogiri -e '
    page = Nokogiri::HTML(File.read(ARGV.fetch(0)))
    task = page.css("article[data-task-id]").find { |row| row.at_css("h3")&.text&.include?("Issue #841") }
    abort "durable task missing in browser" unless task && task.text.include?("Completed") && task.text.include?("Interrupted") &&
      task.css("[data-attempt-id]").length >= 2 && task.at_css("a[href$=\"/pull/843\"]")
  ' "$WORKER_BROWSER_RESPONSE"
)

cd "$REPOSITORY_ROOT/apps/rails"
RAILS_ENV=test WORKER_V1_PROJECT_ID="$WORKER_V1_PROJECT_ID" ./bin/rails runner '
  guidance = Task.joins(:resource_monitor).find_by!(project_id: ENV.fetch("WORKER_V1_PROJECT_ID"), resource_monitors: { resource_kind: "pull_request", resource_number: 61 })
  abort "guidance verification missing" unless guidance.actions.one? && guidance.actions.sole.fetch("state") == "applied"
  care_task = Task.joins(:resource_monitor).find_by!(project_id: ENV.fetch("WORKER_V1_PROJECT_ID"), resource_monitors: { resource_kind: "pull_request", resource_number: 62 })
  care = care_task.outcome.fetch("care")
  abort "shadow care projection missing proposals" unless care.fetch("proposed_effects").one? && care.fetch("outcome") == "needs_human"
  ready = Task.joins(:resource_monitor).find_by!(project_id: ENV.fetch("WORKER_V1_PROJECT_ID"), resource_monitors: { resource_kind: "pull_request", resource_number: 66 })
  abort "production readiness reports missing" unless ready.task_attempts.count == 2 && ready.outcome.dig("merge_readiness", "decision") == "ready"
  identity = ready.outcome.fetch("merge_readiness").slice("head_sha", "workflow_fingerprint", "evidence_version")
  intents = NotificationIntent.where(project_id: ENV.fetch("WORKER_V1_PROJECT_ID"), kind: "merge_ready", **identity)
  abort "production readiness did not deduplicate" unless intents.count == 1
' >/dev/null

cd "$REPOSITORY_ROOT/apps/worker"
# Sign the seam's own configuration directory in, with no OS keyring, as
# dirigent login would; the developer's login and keyring are never touched.
export XDG_CONFIG_HOME="$WORKER_CONFIG_ROOT"
export DBUS_SESSION_BUS_ADDRESS="unix:path=${WORKER_CONFIG_ROOT}/unavailable-keyring"
WORKER_SEAM_ORIGIN="http://127.0.0.1:${SERVER_PORT}" WORKER_SEAM_MACHINE_LOGIN="$WORKER_V1_MACHINE_LOGIN" \
  go test ./cmd/dirigent -run '^TestStoreSeamMachineLogin$' -count=1 >/dev/null
SEAM_MACHINE_LOGIN="$WORKER_V1_MACHINE_LOGIN"
unset WORKER_V1_MACHINE_LOGIN
go run ./cmd/dirigent worker heartbeat \
  --api-origin "http://127.0.0.1:${SERVER_PORT}" \
  --project-id "$WORKER_V1_PROJECT_ID" \
  --client-name "dirigent-go-browser-seam" \
  --client-version "0.2.0"

"${browser_curl[@]}" --cookie "$BROWSER_COOKIES" \
  "http://127.0.0.1:${SERVER_PORT}/projects/${WORKER_V1_PROJECT_ID}/workers" \
  >"$WORKER_BROWSER_RESPONSE"
(
  cd "$REPOSITORY_ROOT/apps/rails"
  bundle exec ruby -rnokogiri -e '
    workers = Nokogiri::HTML(File.read(ARGV.fetch(0))).css("article[data-testid^=worker-]")
    visible = workers.any? do |worker|
      worker.at_css("h2 a")&.text == "dirigent-go-browser-seam" &&
        worker.css("p").any? { |detail| detail.text == "0.2.0 · Protocol 2026-12-04.1" }
    end
    abort "Worker screen is missing the reported client name and version" unless visible
  ' "$WORKER_BROWSER_RESPONSE"
)

# Revoking the login in browser settings stops the worker at its next request.
MACHINE_LOGIN_ID="$(cd "$REPOSITORY_ROOT/apps/rails" && SEAM_MACHINE_LOGIN="$SEAM_MACHINE_LOGIN" RAILS_ENV=test ./bin/rails runner \
  'puts MachineLogin.active.find_by!(token_digest: MachineLogin.digest(ENV.fetch("SEAM_MACHINE_LOGIN"))).id' | tail -n 1)"
unset SEAM_MACHINE_LOGIN
"${browser_curl[@]}" --cookie "$BROWSER_COOKIES" --request DELETE \
  "http://127.0.0.1:${SERVER_PORT}/settings/machine-logins/${MACHINE_LOGIN_ID}" \
  >/dev/null

if go run ./cmd/dirigent worker heartbeat \
  --api-origin "http://127.0.0.1:${SERVER_PORT}" \
  --project-id "$WORKER_V1_PROJECT_ID" \
  --client-version "0.2.0" >"$WORKER_COMMAND_LOG" 2>&1; then
  echo "revoked machine login unexpectedly authenticated" >&2
  exit 1
fi
grep -q 'run `dirigent login`' "$WORKER_COMMAND_LOG"
if grep -q "dgm_v1_" "$WORKER_COMMAND_LOG"; then
  echo "worker command exposed a machine login" >&2
  exit 1
fi
