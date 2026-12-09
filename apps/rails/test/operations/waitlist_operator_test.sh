#!/usr/bin/env bash
# Operator waitlist workflow with synthetic addresses: export, delete, encrypted
# backup, and restore into temporary rehearsal databases with the standard
# bin/backup and bin/restore-rehearsal procedure.
set -euo pipefail

TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RAILS_ROOT="$(cd "$TEST_DIR/../.." && pwd)"
RUN_SUFFIX="${CI_JOB_ID:-$$}"
RUN_SUFFIX="${RUN_SUFFIX//[^a-zA-Z0-9_]/_}"
SOURCE_DB="dirigent_waitlist_source_test_${RUN_SUFFIX}"
SOURCE_QUEUE_DB="dirigent_waitlist_source_queue_test_${RUN_SUFFIX}"
REHEARSAL_DB="dirigent_waitlist_rehearsal_test_${RUN_SUFFIX}"
REHEARSAL_QUEUE_DB="dirigent_waitlist_queue_rehearsal_test_${RUN_SUFFIX}"

if [[ ! "$RUN_SUFFIX" =~ ^[a-zA-Z0-9_]+$ ]]; then
  echo "Refusing unsafe test database names" >&2
  exit 1
fi

database_url() {
  if [[ -n "${WAITLIST_DATABASE_URL_PREFIX:-}" ]]; then
    echo "${WAITLIST_DATABASE_URL_PREFIX%/}/$1"
  else
    echo "postgresql:///$1"
  fi
}

export RAILS_ENV=test
export RAILS_LOG_LEVEL=warn
export DATABASE_URL="$(database_url "$SOURCE_DB")"
export QUEUE_DATABASE_URL="$(database_url "$SOURCE_QUEUE_DB")"
export BACKUP_ENCRYPTION_PASSPHRASE="waitlist-test-only-passphrase"
WORK_DIRECTORY="$(mktemp -d)"

drop_databases() {
  for database in "$REHEARSAL_QUEUE_DB" "$REHEARSAL_DB" "$SOURCE_QUEUE_DB" "$SOURCE_DB"; do
    dropdb --if-exists "$database"
  done
}

cleanup() {
  drop_databases
  rm -rf "$WORK_DIRECTORY"
}
trap cleanup EXIT

fail() {
  echo "Waitlist operator proof failed: $1" >&2
  exit 1
}

cd "$RAILS_ROOT"
drop_databases
./bin/rails db:prepare >/dev/null

./bin/rails runner '
  WaitlistSignup.create!(email_address: "operator-proof@example.test", utm_source: "newsletter", utm_medium: "email", utm_campaign: "launch-2026")
  WaitlistSignup.create!(email_address: "=1+2@example.test")
  WaitlistSignup.create!(email_address: "remove-me@example.test", utm_source: "friends")
'

WAITLIST_EXPORT_PATH="$WORK_DIRECTORY/export.csv" ./bin/rails waitlist:export
[[ "$(stat -c %a "$WORK_DIRECTORY/export.csv")" == "600" ]] || fail "export is readable by other users"
grep -qx '"email_address","signed_up_at","utm_source","utm_medium","utm_campaign"' <(tr -d '\r' <"$WORK_DIRECTORY/export.csv") ||
  fail "export header is missing"
grep -q "^\"operator-proof@example.test\",\"[0-9TZ:-]*\",\"newsletter\",\"email\",\"launch-2026\"" "$WORK_DIRECTORY/export.csv" ||
  fail "export omits attribution"
grep -q "^\"'=1+2@example.test\"," "$WORK_DIRECTORY/export.csv" || fail "formula-like email was not neutralized"
if WAITLIST_EXPORT_PATH="$WORK_DIRECTORY/export.csv" ./bin/rails waitlist:export 2>/dev/null; then
  fail "export overwrote an existing file"
fi

[[ "$(EMAIL=" Remove-Me@Example.TEST " ./bin/rails waitlist:delete)" == "Deleted the waitlist signup for remove-me@example.test." ]] ||
  fail "deletion did not report removal"
[[ "$(EMAIL="remove-me@example.test" ./bin/rails waitlist:delete)" == "No waitlist signup exists for remove-me@example.test; nothing was deleted." ]] ||
  fail "absent deletion did not report that nothing matched"
./bin/rails waitlist:export >"$WORK_DIRECTORY/after-delete.csv"
if grep -q "remove-me@example.test" "$WORK_DIRECTORY/after-delete.csv"; then
  fail "deleted address is still exported"
fi

manifest="$(BACKUP_DIRECTORY="$WORK_DIRECTORY/backups" ./bin/backup)"
createdb "$REHEARSAL_DB"
createdb "$REHEARSAL_QUEUE_DB"
RESTORE_MANIFEST_PATH="$manifest" \
  RESTORE_APPLICATION_DATABASE_URL="$(database_url "$REHEARSAL_DB")" \
  RESTORE_QUEUE_DATABASE_URL="$(database_url "$REHEARSAL_QUEUE_DB")" \
  ./bin/restore-rehearsal >/dev/null

DATABASE_URL="$(database_url "$REHEARSAL_DB")" QUEUE_DATABASE_URL="$(database_url "$REHEARSAL_QUEUE_DB")" \
  ./bin/rails waitlist:export >"$WORK_DIRECTORY/restored.csv"
cmp -s "$WORK_DIRECTORY/after-delete.csv" "$WORK_DIRECTORY/restored.csv" || fail "restored waitlist differs from the backup source"

echo "Waitlist operator proof passed"
