#!/usr/bin/env bash
set -euo pipefail

TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RAILS_ROOT="$(cd "$TEST_DIR/../.." && pwd)"
RUN_SUFFIX="${CI_JOB_ID:-$$}"
RUN_SUFFIX="${RUN_SUFFIX//[^a-zA-Z0-9_]/_}"
APP_DB="dirigent_restart_test_${RUN_SUFFIX}"
QUEUE_DB="dirigent_queue_restart_test_${RUN_SUFFIX}"

if [[ ! "$APP_DB" =~ ^dirigent_restart_test_[a-zA-Z0-9_]+$ ]] ||
   [[ ! "$QUEUE_DB" =~ ^dirigent_queue_restart_test_[a-zA-Z0-9_]+$ ]]; then
  echo "Refusing unsafe test database names" >&2
  exit 1
fi

export RAILS_ENV=production
export SECRET_KEY_BASE="restart-test-secret-key-base-000000000000000000000000000000000000"
export ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY="restart-test-primary-key-000000000000000000000000000000"
export ACTIVE_RECORD_ENCRYPTION_DETERMINISTIC_KEY="restart-test-deterministic-key-00000000000000000000000"
export ACTIVE_RECORD_ENCRYPTION_KEY_DERIVATION_SALT="restart-test-key-derivation-salt-0000000000000000000"
if [[ -n "${RESTART_DATABASE_URL_PREFIX:-}" ]]; then
  DATABASE_URL_PREFIX="${RESTART_DATABASE_URL_PREFIX%/}"
  export DATABASE_URL="${DATABASE_URL_PREFIX}/${APP_DB}"
  export QUEUE_DATABASE_URL="${DATABASE_URL_PREFIX}/${QUEUE_DB}"
else
  export DATABASE_URL="postgresql:///${APP_DB}"
  export QUEUE_DATABASE_URL="postgresql:///${QUEUE_DB}"
fi
export RAILS_LOG_LEVEL=warn

JOB_PID=""
JOB_LOG="$(mktemp)"

stop_jobs() {
  if [[ -n "$JOB_PID" ]] && kill -0 "$JOB_PID" 2>/dev/null; then
    kill -TERM "$JOB_PID"
    wait "$JOB_PID" || true
  fi
  JOB_PID=""
}

cleanup() {
  stop_jobs
  dropdb --if-exists "$QUEUE_DB"
  dropdb --if-exists "$APP_DB"
  rm -f "$JOB_LOG"
}
trap cleanup EXIT

cd "$RAILS_ROOT"
dropdb --if-exists "$QUEUE_DB"
dropdb --if-exists "$APP_DB"
./bin/release

./bin/jobs >"$JOB_LOG" 2>&1 &
JOB_PID=$!
sleep 1
stop_jobs

COMMAND_ID="$(./bin/rails runner '
  organization = Organization.create!(name: "Restart proof", slug: "restart-proof")
  status = OrganizationStatus.create!(organization: organization, state: "idle", detail: "Awaiting sweep")
  puts NoopCommand.create!(organization_status: status).id
')"
./bin/rails runner "SweepDueNoopCommandsJob.perform_later"

./bin/jobs >>"$JOB_LOG" 2>&1 &
JOB_PID=$!

for _attempt in {1..80}; do
  if ./bin/rails runner "exit(NoopCommand.find(${COMMAND_ID}).completed? ? 0 : 1)"; then
    break
  fi
  sleep 0.25
done

./bin/rails runner "
  command = NoopCommand.find(${COMMAND_ID})
  abort('command did not complete after job restart') unless command.completed?
  abort('command executed more than once') unless command.executions_count == 1
  abort('durable status was not updated') unless command.organization_status.state == 'ready'
"

stop_jobs
echo "Solid Queue restart proof passed"
