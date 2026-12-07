#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
admin_dsn="${PERSONAL_OS_TEST_ADMIN_DSN:-}"
test_dsn="${PERSONAL_OS_TEST_DSN:-}"

if [[ -z "$admin_dsn" || -z "$test_dsn" ]]; then
  printf 'required PostgreSQL DSN is unavailable\n' >&2
  exit 69
fi
if [[ -z "${PERSONAL_OS_CI_SYNTHETIC_PASSWORD:-}" ]]; then
  printf 'required synthetic PostgreSQL password is unavailable\n' >&2
  exit 69
fi

for tool in python3 psql; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'required PostgreSQL client tool is unavailable: %s\n' "$tool" >&2
    exit 69
  fi
done

admin_identity="$(python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN psql -X -v ON_ERROR_STOP=1 -At -c "SELECT session_user || '|' || current_user" 2>/dev/null)" || {
  printf 'PostgreSQL admin connection failed\n' >&2
  exit 69
}
if [[ "$admin_identity" != 'personal_os|personal_os' ]]; then
  printf 'PostgreSQL admin connection has an unexpected role\n' >&2
  exit 69
fi

existing_role="$(python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN psql -X -v ON_ERROR_STOP=1 -At -c "SELECT 1 FROM pg_roles WHERE rolname = 'personal_os_ci_runtime'" 2>/dev/null)" || {
  printf 'PostgreSQL role preflight failed\n' >&2
  exit 69
}
if [[ -n "$existing_role" ]]; then
  printf 'unexpected PostgreSQL CI role already exists\n' >&2
  exit 69
fi

if ! python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN psql -X -v ON_ERROR_STOP=1 -q -f - >/dev/null 2>&1 <<'SQL'
\getenv runtime_password PERSONAL_OS_CI_SYNTHETIC_PASSWORD
CREATE ROLE personal_os_ci_runtime LOGIN PASSWORD :'runtime_password' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION NOINHERIT;
CREATE SCHEMA ci_runtime_fixture AUTHORIZATION personal_os;
CREATE TABLE ci_runtime_fixture.fixture (value text NOT NULL);
GRANT CONNECT ON DATABASE personal_os_ci TO personal_os_ci_runtime;
GRANT USAGE ON SCHEMA ci_runtime_fixture TO personal_os_ci_runtime;
GRANT INSERT, SELECT ON TABLE ci_runtime_fixture.fixture TO personal_os_ci_runtime;
SQL
then
  printf 'PostgreSQL CI role or synthetic fixture bootstrap failed\n' >&2
  exit 1
fi
