#!/usr/bin/env bash
# Production launch smoke for the public page and waitlist, using synthetic
# addresses only. Without ORIGIN it boots the production server against
# disposable PostgreSQL databases and drives the HTTP surface: health, internal
# navigation, signup, restart persistence, duplicate signup, a failed write and
# its retry, operator export and deletion, and a log check for the addresses.
#
# With ORIGIN=https://host it runs the deployment-safe subset against that
# origin: health, navigation and a synthetic signup submitted twice. It never
# exports or deletes entries there. Set SMOKE_EMAIL to choose the synthetic
# address; the default is launch-smoke-YYYYMMDD@example.test (UTC date).
#
# Each check prints one PASS, FAIL or SKIP line. Email addresses are never
# printed. Any failed check exits non-zero.
set -uo pipefail

TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RAILS_ROOT="$(cd "$TEST_DIR/../.." && pwd)"
WORK_DIRECTORY="$(mktemp -d)"
COOKIE_JAR="$WORK_DIRECTORY/cookies"
BODY="$WORK_DIRECTORY/body"
SYNTHETIC_ADDRESS='^[a-z0-9._+-]+@(example\.(com|net|org)|[a-z0-9.-]+\.(test|example|invalid))$'

FAILURES=0
REASON=""
HTTP_STATUS=""
SERVER_PID=""
CURL_ARGS=()

# Runs a check function, which sets REASON before returning non-zero.
check() {
  local name="$1"
  shift
  REASON=""
  if "$@"; then
    echo "PASS $name"
  else
    echo "FAIL $name: ${REASON:-unexpected error}"
    FAILURES=$((FAILURES + 1))
  fi
}

skip() {
  echo "SKIP $1: $2"
}

finish() {
  if (( FAILURES > 0 )); then
    echo "Production launch smoke failed: $FAILURES check(s) failed"
    exit 1
  fi
  echo "Production launch smoke passed"
  exit 0
}

# Requests a path on the target with the session cookie jar. Sets HTTP_STATUS
# and writes the body to $BODY. Extra arguments are passed to curl.
request() {
  local path="$1"
  shift
  HTTP_STATUS="$(curl --silent --max-time 20 --output "$BODY" --write-out '%{http_code}' \
    --cookie "$COOKIE_JAR" --cookie-jar "$COOKIE_JAR" "${CURL_ARGS[@]}" "$@" "${BASE_URL}${path}")" ||
    HTTP_STATUS="000"
}

body_contains() {
  grep -qF -- "$1" "$BODY"
}

# Submits the hero form like a browser: load the page for its session cookie and
# form token, then post. The address is read from a file so it never appears in
# process arguments.
submit_signup() {
  local address_file="$WORK_DIRECTORY/address"
  request /
  [[ "$HTTP_STATUS" == "200" ]] || { REASON="landing page returned $HTTP_STATUS"; return 1; }
  local token
  token="$(grep -o 'name="authenticity_token" value="[^"]*"' "$BODY" | head -n 1 | sed 's/.*value="//; s/"$//')"
  [[ -n "$token" ]] || { REASON="signup form has no authenticity token"; return 1; }
  printf '%s' "$1" >"$address_file"
  request /waitlist --data-urlencode "authenticity_token=$token" --data-urlencode "signup_form=waitlist" \
    --data-urlencode "email_address@$address_file"
  rm -f "$address_file"
}

# A saved signup redirects back to the form, which then confirms it.
expect_signup_confirmed() {
  [[ "$HTTP_STATUS" == "303" ]] || { REASON="signup returned $HTTP_STATUS instead of 303"; return 1; }
  request /
  body_contains "re on the list." || { REASON="landing page did not confirm the signup"; return 1; }
}

check_health() {
  request /up
  [[ "$HTTP_STATUS" == "200" ]] || { REASON="/up returned $HTTP_STATUS"; return 1; }
  request /ready
  [[ "$HTTP_STATUS" == "200" ]] || { REASON="/ready returned $HTTP_STATUS"; return 1; }
}

# Landing → how it works → FAQ → privacy → back to the landing page.
check_navigation() {
  request /
  [[ "$HTTP_STATUS" == "200" ]] || { REASON="landing page returned $HTTP_STATUS"; return 1; }
  local expected
  for expected in 'href="#how-it-works"' 'id="how-it-works"' 'href="#faq"' 'id="faq"' 'href="/privacy"' \
    'action="/waitlist"'; do
    body_contains "$expected" || { REASON="landing page lacks $expected"; return 1; }
  done
  request /privacy
  [[ "$HTTP_STATUS" == "200" ]] || { REASON="privacy page returned $HTTP_STATUS"; return 1; }
  for expected in 'id="privacy-title"' 'href="/#how-it-works"' 'href="/#faq"' 'href="/"'; do
    body_contains "$expected" || { REASON="privacy page lacks $expected"; return 1; }
  done
  request /
  [[ "$HTTP_STATUS" == "200" ]] || { REASON="return to landing page returned $HTTP_STATUS"; return 1; }
}

check_signup() {
  submit_signup "$1" || return 1
  expect_signup_confirmed
}

# Repeating an address shows the same confirmation, so the page never reveals
# whether an address was already on the list.
check_duplicate_signup() {
  submit_signup "$1" || return 1
  expect_signup_confirmed
}

run_remote() {
  ORIGIN="${ORIGIN%/}"
  if [[ ! "$ORIGIN" =~ ^https://[A-Za-z0-9.-]+(:[0-9]+)?$ ]]; then
    echo "ORIGIN must be a bare https:// origin" >&2
    exit 2
  fi
  local address="${SMOKE_EMAIL:-launch-smoke-$(date -u +%Y%m%d)@example.test}"
  if [[ ! "$address" =~ $SYNTHETIC_ADDRESS ]]; then
    echo "SMOKE_EMAIL must use a reserved example or .test/.example/.invalid domain" >&2
    exit 2
  fi
  BASE_URL="$ORIGIN"

  check "health: /up and /ready respond" check_health
  check "navigation: landing, how it works, FAQ, privacy and back" check_navigation
  check "signup: synthetic address is confirmed" check_signup "$address"
  check "duplicate signup: repeated address shows the same confirmation" check_duplicate_signup "$address"
  skip "restart persistence" "restarting the deployment is an operator action; run without ORIGIN"
  skip "failure and retry" "inducing a storage failure is local only; run without ORIGIN"
  skip "export" "never exports real entries remotely"
  skip "deletion" "never deletes remotely; on the host run bin/rails waitlist:delete with EMAIL set to the synthetic address"
  skip "logs omit addresses" "server logs are not visible from the client; search the deployment logs for launch-smoke"
  finish
}

# ---- Local production-mode run ----

database_url() {
  if [[ -n "${SMOKE_DATABASE_URL_PREFIX:-}" ]]; then
    echo "${SMOKE_DATABASE_URL_PREFIX%/}/$1"
  else
    echo "postgresql:///$1"
  fi
}

count_signups() {
  psql "$DATABASE_URL" --no-psqlrc --quiet --tuples-only --no-align -v ON_ERROR_STOP=1 -v address="$1" \
    <<<"SELECT count(*) FROM waitlist_signups WHERE email_address = :'address';"
}

expect_signup_count() {
  local count
  count="$(count_signups "$1")" || { REASON="could not count stored signups"; return 1; }
  [[ "$count" == "$2" ]] || { REASON="expected $2 stored signup(s), found $count"; return 1; }
}

start_server() {
  ./bin/rails server -b 127.0.0.1 -p "$PORT" >>"$SERVER_LOG" 2>&1 &
  SERVER_PID=$!
  for _attempt in {1..120}; do
    kill -0 "$SERVER_PID" 2>/dev/null || return 1
    request /up
    [[ "$HTTP_STATUS" == "200" ]] && return 0
    sleep 0.25
  done
  return 1
}

stop_server() {
  if [[ -n "$SERVER_PID" ]] && kill -0 "$SERVER_PID" 2>/dev/null; then
    kill -TERM "$SERVER_PID"
    wait "$SERVER_PID" 2>/dev/null
  fi
  SERVER_PID=""
}

drop_databases() {
  dropdb --if-exists "$QUEUE_DB" 2>/dev/null
  dropdb --if-exists "$APP_DB" 2>/dev/null
}

cleanup() {
  stop_server
  if [[ -z "${ORIGIN:-}" ]]; then
    drop_databases
  fi
  rm -rf "$WORK_DIRECTORY"
}
trap cleanup EXIT

check_restart_persistence() {
  stop_server
  start_server || { REASON="server did not come back after restart"; return 1; }
  expect_signup_count "$1" 1 || return 1
  request /
  [[ "$HTTP_STATUS" == "200" ]] || { REASON="landing page returned $HTTP_STATUS after restart"; return 1; }
}

check_signup_stored() {
  check_signup "$1" || return 1
  expect_signup_count "$1" 1
}

check_duplicate_stored_once() {
  check_duplicate_signup "$1" || return 1
  expect_signup_count "$1" 1
}

# A trigger makes storage reject the insert; the form reports the failure, and
# the same submission succeeds once storage recovers.
check_failure_and_retry() {
  psql "$DATABASE_URL" --no-psqlrc --quiet -v ON_ERROR_STOP=1 >/dev/null <<'SQL' ||
    CREATE FUNCTION launch_smoke_reject_signup() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN
      RAISE EXCEPTION 'launch smoke rejected the write';
    END
    $$;
    CREATE TRIGGER launch_smoke_reject_signup BEFORE INSERT ON waitlist_signups
      FOR EACH ROW EXECUTE FUNCTION launch_smoke_reject_signup();
SQL
    { REASON="could not install the failing-write trigger"; return 1; }
  submit_signup "$1"
  local failed_status="$HTTP_STATUS"
  local failed_message=0
  body_contains "We couldn’t save your signup. Please try again." && failed_message=1
  psql "$DATABASE_URL" --no-psqlrc --quiet -v ON_ERROR_STOP=1 >/dev/null <<'SQL' ||
    DROP TRIGGER launch_smoke_reject_signup ON waitlist_signups;
    DROP FUNCTION launch_smoke_reject_signup();
SQL
    { REASON="could not remove the failing-write trigger"; return 1; }
  [[ "$failed_status" == "503" ]] || { REASON="failed write returned $failed_status instead of 503"; return 1; }
  (( failed_message )) || { REASON="failed write did not ask the visitor to try again"; return 1; }
  expect_signup_count "$1" 0 || return 1
  submit_signup "$1" || return 1
  expect_signup_confirmed || return 1
  expect_signup_count "$1" 1
}

check_export() {
  local export_path="$WORK_DIRECTORY/export.csv"
  WAITLIST_EXPORT_PATH="$export_path" ./bin/rails waitlist:export >/dev/null 2>&1 ||
    { REASON="export task failed"; return 1; }
  [[ "$(stat -c %a "$export_path")" == "600" ]] || { REASON="export is readable by other users"; return 1; }
  [[ "$(head -n 1 "$export_path" | tr -d '\r')" == '"email_address","signed_up_at","utm_source","utm_medium","utm_campaign"' ]] ||
    { REASON="export header is missing"; return 1; }
  [[ "$(wc -l <"$export_path")" == "3" ]] || { REASON="export does not contain exactly the two synthetic signups"; return 1; }
  local address
  for address in "$@"; do
    [[ "$(grep -cF "\"$address\"," "$export_path")" == "1" ]] || { REASON="export does not list each signup once"; return 1; }
  done
}

check_deletion() {
  local output
  output="$(EMAIL="$1" ./bin/rails waitlist:delete 2>/dev/null)" || { REASON="delete task failed"; return 1; }
  [[ "$output" == "Deleted the waitlist signup for $1." ]] || { REASON="delete task did not report the removal"; return 1; }
  expect_signup_count "$1" 0 || return 1
  ./bin/rails waitlist:export >"$WORK_DIRECTORY/after-delete.csv" 2>/dev/null || { REASON="export after deletion failed"; return 1; }
  if grep -qF "\"$1\"," "$WORK_DIRECTORY/after-delete.csv"; then
    REASON="deleted signup is still exported"
    return 1
  fi
}

check_logs_omit_addresses() {
  [[ -s "$SERVER_LOG" ]] || { REASON="server log is empty"; return 1; }
  grep -q '/waitlist' "$SERVER_LOG" || { REASON="server log does not record the signup requests"; return 1; }
  local address
  for address in "$@"; do
    if grep -qiF -- "${address%@*}" "$SERVER_LOG"; then
      REASON="server log contains a submitted address"
      return 1
    fi
  done
}

run_local() {
  local run_suffix="${CI_JOB_ID:-$$}"
  run_suffix="${run_suffix//[^a-zA-Z0-9_]/_}"
  APP_DB="dirigent_launch_smoke_test_${run_suffix}"
  QUEUE_DB="dirigent_launch_smoke_queue_test_${run_suffix}"
  if [[ ! "$run_suffix" =~ ^[a-zA-Z0-9_]+$ ]]; then
    echo "Refusing unsafe test database names" >&2
    exit 1
  fi

  PORT="${SMOKE_PORT:-$((20000 + $$ % 20000))}"
  BASE_URL="http://localhost:$PORT"
  SERVER_LOG="$WORK_DIRECTORY/server.log"
  # Production assumes a TLS proxy, so plain HTTP to the APP_ORIGIN host is
  # served as HTTPS. The forwarded client address gives this run its own signup
  # rate-limit bucket.
  CURL_ARGS=(--resolve "localhost:$PORT:127.0.0.1" --header "X-Forwarded-For: 2001:db8::$(printf '%x' "$$")")

  export RAILS_ENV=production
  export RAILS_LOG_LEVEL=info
  export APP_ORIGIN="https://localhost:$PORT"
  export SECRET_KEY_BASE="launch-smoke-secret-key-base-0000000000000000000000000000000000000"
  export ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY="launch-smoke-primary-key-0000000000000000000000000000000"
  export ACTIVE_RECORD_ENCRYPTION_DETERMINISTIC_KEY="launch-smoke-deterministic-key-000000000000000000000000"
  export ACTIVE_RECORD_ENCRYPTION_KEY_DERIVATION_SALT="launch-smoke-key-derivation-salt-00000000000000000000"
  export DATABASE_URL="$(database_url "$APP_DB")"
  export QUEUE_DATABASE_URL="$(database_url "$QUEUE_DB")"

  local signup_address="launch-smoke-signup@example.test"
  local retry_address="launch-smoke-retry@example.test"

  cd "$RAILS_ROOT" || exit 1
  drop_databases
  if ! RAILS_LOG_LEVEL=warn ./bin/release >"$WORK_DIRECTORY/release.log" 2>&1; then
    echo "FAIL release: bin/release could not prepare the disposable databases"
    cat "$WORK_DIRECTORY/release.log" >&2
    exit 1
  fi
  if ! start_server; then
    echo "FAIL server: production server did not respond on /up"
    cat "$SERVER_LOG" >&2
    exit 1
  fi

  check "health: /up and /ready respond" check_health
  check "navigation: landing, how it works, FAQ, privacy and back" check_navigation
  check "signup: synthetic address is confirmed and stored" check_signup_stored "$signup_address"
  check "restart persistence: signup survives a server restart" check_restart_persistence "$signup_address"
  check "duplicate signup: repeated address is confirmed and stored once" check_duplicate_stored_once "$signup_address"
  check "failure and retry: rejected write asks to retry, and the retry is stored" \
    check_failure_and_retry "$retry_address"
  check "export: operator CSV lists each signup once with mode 0600" check_export "$signup_address" "$retry_address"
  check "deletion: operator task removes the signup from storage and export" check_deletion "$retry_address"
  stop_server
  check "logs omit addresses: server log never records a submitted address" \
    check_logs_omit_addresses "$signup_address" "$retry_address"
  finish
}

if [[ -n "${ORIGIN:-}" ]]; then
  run_remote
else
  run_local
fi
