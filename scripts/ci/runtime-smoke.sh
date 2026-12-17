#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
admin_dsn="${PERSONAL_OS_TEST_ADMIN_DSN:-}"
runtime_dsn="${PERSONAL_OS_TEST_DSN:-}"

if [[ -z "$runtime_dsn" || -z "$admin_dsn" ]]; then
  printf 'required PostgreSQL DSN is unavailable\n' >&2
  exit 69
fi
for tool in pg_isready psql python3; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'required PostgreSQL client tool is unavailable: %s\n' "$tool" >&2
    exit 69
  fi
done

pg_runtime() {
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_DSN "$@"
}
pg_admin() {
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN "$@"
}

if ! pg_runtime pg_isready >/dev/null 2>&1; then
  printf 'PostgreSQL runtime login failed\n' >&2
  exit 69
fi
identity="$(pg_runtime psql -X -v ON_ERROR_STOP=1 -At -c 'SELECT session_user || chr(124) || current_user' 2>/dev/null)" || {
  printf 'PostgreSQL runtime login failed\n' >&2
  exit 69
}
if [[ "$identity" != 'personal_os_runtime|personal_os_runtime' ]]; then
  printf 'PERSONAL_OS_TEST_DSN is not the non-privileged runtime role\n' >&2
  exit 69
fi
version="$(pg_runtime psql -X -v ON_ERROR_STOP=1 -At -c 'SHOW server_version_num' 2>/dev/null)" || {
  printf 'PostgreSQL version query failed\n' >&2
  exit 69
}
if [[ "$version" != 180007 ]]; then
  printf 'PostgreSQL server version does not match the pin\n' >&2
  exit 69
fi
attrs="$(pg_runtime psql -X -v ON_ERROR_STOP=1 -At -c "SELECT r.rolcanlogin::text || chr(124) || r.rolsuper::text || chr(124) || r.rolbypassrls::text || chr(124) || r.rolcreatedb::text || chr(124) || r.rolcreaterole::text || chr(124) || r.rolreplication::text || chr(124) || r.rolinherit::text || chr(124) || (SELECT count(*) FROM pg_auth_members m WHERE m.member = r.oid)::text FROM pg_roles r WHERE r.rolname = current_user" 2>/dev/null)" || {
  printf 'PostgreSQL runtime role inspection failed\n' >&2
  exit 69
}
if [[ "$attrs" != 'true|false|false|false|false|false|false|0' ]]; then
  printf 'PostgreSQL runtime role attributes do not match the contract\n' >&2
  exit 69
fi

if ! pg_admin psql -X -v ON_ERROR_STOP=1 -q \
  -c 'CREATE SCHEMA ci_runtime_fixture AUTHORIZATION personal_os; CREATE TABLE ci_runtime_fixture.fixture (value text NOT NULL); GRANT USAGE ON SCHEMA ci_runtime_fixture TO personal_os_runtime; GRANT INSERT, SELECT ON TABLE ci_runtime_fixture.fixture TO personal_os_runtime' >/dev/null 2>&1; then
  printf 'PostgreSQL CI runtime fixture setup failed\n' >&2
  exit 1
fi

marker="ci-runtime-smoke-$(date +%s)-$$"
if ! pg_runtime psql -X -v ON_ERROR_STOP=1 -q -c "INSERT INTO ci_runtime_fixture.fixture VALUES ('$marker')" >/dev/null 2>&1; then
  printf 'runtime role fixture write failed\n' >&2
  exit 1
fi
fixture_value="$(pg_runtime psql -X -v ON_ERROR_STOP=1 -At -c "SELECT value FROM ci_runtime_fixture.fixture WHERE value = '$marker'" 2>/dev/null)" || {
  printf 'runtime role fixture read failed\n' >&2
  exit 1
}
if [[ "$fixture_value" != "$marker" ]]; then
  printf 'runtime role fixture read-back did not match\n' >&2
  exit 1
fi

schema="ci_fixture_$(date +%s)_$$"
schema_created=0
cleanup() {
  local status=$?
  trap - EXIT
  if [[ "$schema_created" == 1 ]]; then
    if pg_admin psql -X -v ON_ERROR_STOP=1 -q -c "DROP SCHEMA IF EXISTS \"$schema\" CASCADE" >/dev/null 2>&1; then
      schema_created=0
    else
      printf 'synthetic PostgreSQL fixture cleanup failed\n' >&2
      status=1
    fi
  fi
  exit "$status"
}
trap cleanup EXIT

pg_admin psql -X -v ON_ERROR_STOP=1 -q -c "CREATE SCHEMA \"$schema\"" >/dev/null 2>&1 || {
  printf 'synthetic PostgreSQL schema creation failed\n' >&2
  exit 1
}
schema_created=1
if ! pg_admin psql -X -v ON_ERROR_STOP=1 -q \
  -c "CREATE TABLE \"$schema\".fixture (value text NOT NULL); GRANT USAGE ON SCHEMA \"$schema\" TO personal_os_runtime; GRANT INSERT, SELECT ON TABLE \"$schema\".fixture TO personal_os_runtime" >/dev/null 2>&1; then
  printf 'synthetic PostgreSQL fixture bootstrap failed\n' >&2
  exit 1
fi
if ! pg_runtime psql -X -v ON_ERROR_STOP=1 -q -c "INSERT INTO \"$schema\".fixture VALUES ('$marker')" >/dev/null 2>&1; then
  printf 'runtime role synthetic fixture write failed\n' >&2
  exit 1
fi
value="$(pg_runtime psql -X -v ON_ERROR_STOP=1 -At -c "SELECT value FROM \"$schema\".fixture" 2>/dev/null)" || {
  printf 'synthetic PostgreSQL fixture read-back failed\n' >&2
  exit 1
}
if [[ "$value" != "$marker" ]]; then
  printf 'synthetic PostgreSQL fixture read-back did not match\n' >&2
  exit 1
fi
pg_admin psql -X -v ON_ERROR_STOP=1 -q -c "DROP SCHEMA \"$schema\" CASCADE" >/dev/null 2>&1
schema_created=0
remaining="$(pg_admin psql -X -v ON_ERROR_STOP=1 -At -c "SELECT count(*) FROM pg_namespace WHERE nspname = '$schema'" 2>/dev/null)" || {
  printf 'cleanup verification query failed\n' >&2
  exit 1
}
if [[ "$remaining" != 0 ]]; then
  printf 'synthetic schema remained after cleanup\n' >&2
  exit 1
fi
