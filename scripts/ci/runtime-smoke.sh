#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
evidence="$root/.ci-evidence/runtime-smoke"
events="${PERSONAL_OS_SHELL_EVENTS_FILE:-}"
admin_dsn="${PERSONAL_OS_TEST_ADMIN_DSN:-}"
user_dsn="${PERSONAL_OS_TEST_DSN:-}"

if [[ -z "$user_dsn" || -z "$admin_dsn" ]]; then
  printf 'required PostgreSQL DSN is unavailable\n' >&2
  exit 69
fi

capture_dir=""
if [[ "${PERSONAL_OS_SMOKE_PROBE:-}" == 1 ]]; then
  events=/dev/null
  export PERSONAL_OS_SHELL_EVENTS_FILE="$events"
elif [[ -z "$events" ]]; then
  capture_dir="$(mktemp -d)"
  chmod 700 "$capture_dir"
  events="$capture_dir/events.jsonl"
  : > "$events"
  chmod 600 "$events"
  export PERSONAL_OS_SHELL_EVENTS_FILE="$events"
fi
python3 "$script_dir/evidence.py" shell-capture-check
if [[ "$events" != /dev/null ]]; then
  : > "$events"
fi
schema="ci_fixture_$(date +%s)_$$"
schema_created=0
smoke_started=0
smoke_finished=0
zero_root=""
probe_root=""
missing_root=""

record() {
  PERSONAL_OS_EVIDENCE_CASE_ID="$1" PERSONAL_OS_EVIDENCE_ACTION="$2" \
    python3 "$script_dir/evidence.py" shell-capture-append >/dev/null
}

pg_user() {
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_DSN "$@"
}

pg_admin() {
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN "$@"
}

cleanup() {
  local status=$?
  local remaining
  trap - EXIT
  if [[ "$schema_created" == 1 ]]; then
    if ! pg_admin psql -X -v ON_ERROR_STOP=1 -q -c "DROP SCHEMA IF EXISTS \"$schema\" CASCADE" >/dev/null 2>&1; then
      printf 'synthetic PostgreSQL fixture cleanup failed\n' >&2
      status=1
    else
      schema_created=0
    fi
  fi
  if [[ "$smoke_started" == 1 && "$smoke_finished" == 0 ]]; then
    record synthetic-write-read-cleanup fail
    if remaining="$(pg_admin psql -X -v ON_ERROR_STOP=1 -At -c "SELECT count(*) FROM pg_namespace WHERE nspname = '$schema'" 2>/dev/null)"; then
      if [[ "$remaining" != 0 ]]; then
        printf 'synthetic schema remained after failed cleanup\n' >&2
        status=1
      fi
    else
      printf 'cleanup verification query failed after synthetic fixture failure\n' >&2
      status=1
    fi
  fi
  if [[ -n "$zero_root" ]]; then
    rm -rf -- "$zero_root"
  fi
  if [[ -n "$probe_root" ]]; then
    rm -rf -- "$probe_root"
  fi
  if [[ -n "$missing_root" ]]; then
    rm -rf -- "$missing_root"
  fi
  if [[ -n "$capture_dir" ]]; then
    rm -rf -- "$capture_dir"
  fi
  exit "$status"
}
trap cleanup EXIT

for tool in pg_isready psql; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'required PostgreSQL client tool is unavailable: %s\n' "$tool" >&2
    exit 69
  fi
done

record postgres-ready run
if ! pg_user pg_isready >/dev/null 2>&1; then
  record postgres-ready fail
  printf 'PostgreSQL service is not ready\n' >&2
  exit 69
fi
identity="$(pg_user psql -X -v ON_ERROR_STOP=1 -At -c 'SELECT session_user || chr(124) || current_user' 2>/dev/null)" || {
  record postgres-ready fail
  printf 'PostgreSQL runtime login failed\n' >&2
  exit 69
}
if [[ "$identity" != 'personal_os_ci_runtime|personal_os_ci_runtime' ]]; then
  record postgres-ready fail
  printf 'PERSONAL_OS_TEST_DSN is not the non-privileged runtime role\n' >&2
  exit 69
fi
record postgres-ready pass

record postgres-version run
version="$(pg_user psql -X -v ON_ERROR_STOP=1 -At -c 'SHOW server_version_num' 2>/dev/null)" || {
  record postgres-version fail
  printf 'PostgreSQL version query failed\n' >&2
  exit 69
}
if [[ "$version" != 180007 ]]; then
  record postgres-version fail
  printf 'PostgreSQL server version does not match the pin\n' >&2
  exit 69
fi
record postgres-version pass

record runtime-role-verified run
identity="$(pg_user psql -X -v ON_ERROR_STOP=1 -At -c 'SELECT session_user || chr(124) || current_user' 2>/dev/null)" || {
  record runtime-role-verified fail
  printf 'PostgreSQL runtime login failed\n' >&2
  exit 69
}
if [[ "$identity" != 'personal_os_ci_runtime|personal_os_ci_runtime' ]]; then
  record runtime-role-verified fail
  printf 'PERSONAL_OS_TEST_DSN is not the non-privileged runtime role\n' >&2
  exit 69
fi
attrs="$(pg_user psql -X -v ON_ERROR_STOP=1 -At -c "SELECT r.rolcanlogin::text || chr(124) || r.rolsuper::text || chr(124) || r.rolbypassrls::text || chr(124) || r.rolcreatedb::text || chr(124) || r.rolcreaterole::text || chr(124) || r.rolreplication::text || chr(124) || r.rolinherit::text || chr(124) || (SELECT count(*) FROM pg_auth_members m WHERE m.member = r.oid)::text FROM pg_roles r WHERE r.rolname = current_user" 2>/dev/null)" || {
  record runtime-role-verified fail
  printf 'PostgreSQL runtime role inspection failed\n' >&2
  exit 69
}
if [[ "$attrs" != 'true|false|false|false|false|false|false|0' ]]; then
  record runtime-role-verified fail
  printf 'PostgreSQL runtime role attributes do not match the contract\n' >&2
  exit 69
fi
if ! pg_user psql -X -v ON_ERROR_STOP=1 -q -c "INSERT INTO ci_runtime_fixture.fixture VALUES ('ci-runtime-smoke')" >/dev/null 2>&1; then
  record runtime-role-verified fail
  printf 'runtime role fixture write failed\n' >&2
  exit 1
fi
fixture_value="$(pg_user psql -X -v ON_ERROR_STOP=1 -At -c "SELECT value FROM ci_runtime_fixture.fixture LIMIT 1" 2>/dev/null)" || {
  record runtime-role-verified fail
  printf 'runtime role fixture read failed\n' >&2
  exit 1
}
if [[ "$fixture_value" != ci-runtime-smoke ]]; then
  record runtime-role-verified fail
  printf 'runtime role fixture read-back did not match\n' >&2
  exit 1
fi
record runtime-role-verified pass
record privileged-dsn-rejected run
probe_root="$(mktemp -d)"
mkdir -p "$probe_root/scripts/ci" "$probe_root/.github/workflows"
cp "$script_dir/check.sh" "$script_dir/dispatcher.py" "$script_dir/evidence.py" "$script_dir/tool-pins.json" \
  "$script_dir/with-postgres-dsn.py" "$script_dir/runtime-smoke.sh" \
  "$script_dir/runtime-smoke-cases.json" "$probe_root/scripts/ci/"
cp "$root/.github/workflows/go.yaml" "$root/.github/workflows/ci.yaml" "$probe_root/.github/workflows/"
if PERSONAL_OS_SMOKE_PROBE=1 PERSONAL_OS_TEST_DSN="$admin_dsn" \
  bash "$probe_root/scripts/ci/check.sh" runtime-smoke >/dev/null 2>&1; then
  record privileged-dsn-rejected fail
  printf 'dispatcher accepted the admin login as PERSONAL_OS_TEST_DSN\n' >&2
  exit 1
else
  result=$?
  if [[ "$result" != 69 ]]; then
    record privileged-dsn-rejected fail
    printf 'dispatcher returned %s for the admin login; expected 69\n' "$result" >&2
    exit 1
  fi
fi
rm -rf -- "$probe_root"
probe_root=""
record privileged-dsn-rejected pass

record synthetic-write-read-cleanup run
smoke_started=1
schema_created=1
if ! pg_admin psql -X -v ON_ERROR_STOP=1 -q \
  -c "CREATE SCHEMA \"$schema\"; CREATE TABLE \"$schema\".fixture (value text NOT NULL); GRANT USAGE ON SCHEMA \"$schema\" TO personal_os_ci_runtime; GRANT INSERT, SELECT ON TABLE \"$schema\".fixture TO personal_os_ci_runtime" >/dev/null 2>&1; then
  printf 'synthetic PostgreSQL fixture write failed\n' >&2
  exit 1
fi
if ! pg_user psql -X -v ON_ERROR_STOP=1 -q -c "INSERT INTO \"$schema\".fixture VALUES ('ci-runtime-smoke')" >/dev/null 2>&1; then
  printf 'runtime role synthetic fixture write failed\n' >&2
  exit 1
fi
value="$(pg_user psql -X -v ON_ERROR_STOP=1 -At -c "SELECT value FROM \"$schema\".fixture" 2>/dev/null)" || {
  printf 'synthetic PostgreSQL fixture read-back failed\n' >&2
  exit 1
}
if [[ "$value" != ci-runtime-smoke ]]; then
  printf 'synthetic PostgreSQL fixture read-back did not match\n' >&2
  exit 1
fi
pg_admin psql -X -v ON_ERROR_STOP=1 -q \
  -c "DROP SCHEMA \"$schema\" CASCADE" >/dev/null 2>&1
schema_created=0
smoke_finished=1
record synthetic-write-read-cleanup pass

record cleanup-schema-absent run
remaining="$(pg_admin psql -X -v ON_ERROR_STOP=1 -At -c "SELECT count(*) FROM pg_namespace WHERE nspname = '$schema'" 2>/dev/null)" || {
  record cleanup-schema-absent fail
  printf 'cleanup verification query failed\n' >&2
  exit 1
}
if [[ "$remaining" != 0 ]]; then
  record cleanup-schema-absent fail
  printf 'synthetic schema remained after cleanup\n' >&2
  exit 1
fi
record cleanup-schema-absent pass

record missing-dsn-rejected run
missing_root="$(mktemp -d)"
mkdir -p "$missing_root/scripts/ci" "$missing_root/.github/workflows"
cp "$script_dir/check.sh" "$script_dir/dispatcher.py" "$script_dir/evidence.py" \
  "$script_dir/tool-pins.json" "$script_dir/with-postgres-dsn.py" \
  "$script_dir/runtime-smoke.sh" "$script_dir/runtime-smoke-cases.json" \
  "$missing_root/scripts/ci/"
cp "$root/.github/workflows/go.yaml" "$root/.github/workflows/ci.yaml" \
  "$missing_root/.github/workflows/"
parent_evidence_snapshot() {
  local path
  for path in "$evidence/events.jsonl" "$evidence/summary.json" "$evidence/tool-inventory.json"; do
    if [[ -f "$path" && ! -L "$path" ]]; then
      sha256sum -- "$path"
    else
      printf 'missing %s\n' "$path"
    fi
  done | sha256sum | awk '{print $1}'
}
parent_before="$(parent_evidence_snapshot)"
if env -u PERSONAL_OS_TEST_DSN -u PERSONAL_OS_TEST_ADMIN_DSN \
  -u PERSONAL_OS_SHELL_EVENTS_FILE \
  bash "$missing_root/scripts/ci/check.sh" runtime-smoke >/dev/null 2>&1; then
  child_exit=0
else
  child_exit=$?
fi
parent_after="$(parent_evidence_snapshot)"
if [[ "$parent_before" != "$parent_after" ]]; then
  record missing-dsn-rejected fail
  printf 'missing-DSN child changed parent evidence\n' >&2
  exit 1
fi
if [[ "$child_exit" == 0 ]]; then
  record missing-dsn-rejected fail
  printf 'dispatcher accepted runtime-smoke without a DSN\n' >&2
  exit 1
fi
if [[ "$child_exit" != 69 ]]; then
  record missing-dsn-rejected fail
  printf 'dispatcher returned %s for missing DSN; expected 69\n' "$child_exit" >&2
  exit 1
fi
rm -rf -- "$missing_root"
missing_root=""
record missing-dsn-rejected pass

record zero-case-rejected run
zero_root="$(mktemp -d)"
mkdir -p "$zero_root/scripts/ci" "$zero_root/internal/empty" "$zero_root/.github/workflows"
cp "$script_dir/check.sh" "$script_dir/dispatcher.py" "$script_dir/evidence.py" "$script_dir/tool-pins.json" "$script_dir/with-postgres-dsn.py" "$zero_root/scripts/ci/"
cp "$root/.github/workflows/go.yaml" "$root/.github/workflows/ci.yaml" "$zero_root/.github/workflows/"
printf 'module fixture.invalid/empty\n\ngo 1.27.4\n' > "$zero_root/go.mod"
printf 'package empty\n' > "$zero_root/internal/empty/empty.go"
if bash "$zero_root/scripts/ci/check.sh" unit >/dev/null 2>&1; then
  record zero-case-rejected fail
  printf 'dispatcher accepted a Go module with zero test cases\n' >&2
  exit 1
else
  result=$?
  if [[ "$result" != 65 ]]; then
    record zero-case-rejected fail
    printf 'dispatcher returned %s for zero cases; expected 65\n' "$result" >&2
    exit 1
  fi
fi
rm -rf -- "$zero_root"
zero_root=""
record zero-case-rejected pass
