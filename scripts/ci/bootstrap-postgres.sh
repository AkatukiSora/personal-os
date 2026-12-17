#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
admin_dsn="${PERSONAL_OS_TEST_ADMIN_DSN:-}"
migrator_dsn="${PERSONAL_OS_MIGRATOR_DSN:-}"
runtime_dsn="${PERSONAL_OS_TEST_DSN:-}"

if [[ -z "$admin_dsn" || -z "$migrator_dsn" || -z "$runtime_dsn" ]]; then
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

existing_roles="$(python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN psql -X -v ON_ERROR_STOP=1 -At -c "SELECT count(*) FROM pg_roles WHERE rolname IN ('personal_os_migrator', 'personal_os_runtime')" 2>/dev/null)" || {
  printf 'PostgreSQL role preflight failed\n' >&2
  exit 69
}
if [[ "$existing_roles" != 0 ]]; then
  printf 'unexpected PostgreSQL CI role already exists\n' >&2
  exit 69
fi

if ! python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN psql -X -v ON_ERROR_STOP=1 -q -f - >/dev/null 2>&1 <<'SQL'
\getenv runtime_password PERSONAL_OS_CI_SYNTHETIC_PASSWORD
CREATE ROLE personal_os_migrator LOGIN PASSWORD :'runtime_password' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION NOINHERIT;
CREATE ROLE personal_os_runtime LOGIN PASSWORD :'runtime_password' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION NOINHERIT;
CREATE SCHEMA ci_runtime_fixture AUTHORIZATION personal_os;
CREATE TABLE ci_runtime_fixture.fixture (value text NOT NULL);
GRANT CONNECT ON DATABASE personal_os_ci TO personal_os_migrator, personal_os_runtime;
GRANT CREATE ON DATABASE personal_os_ci TO personal_os_migrator;
GRANT CREATE ON SCHEMA public TO personal_os_migrator;
GRANT USAGE ON SCHEMA public, ci_runtime_fixture TO personal_os_runtime;
GRANT INSERT, SELECT ON TABLE ci_runtime_fixture.fixture TO personal_os_runtime;
SQL
then
  printf 'PostgreSQL CI role or synthetic fixture bootstrap failed\n' >&2
  exit 1
fi

migrator_identity="$(python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_MIGRATOR_DSN psql -X -v ON_ERROR_STOP=1 -At -c "SELECT session_user || '|' || current_user" 2>/dev/null)" || {
  printf 'PostgreSQL migration connection failed\n' >&2
  exit 69
}
if [[ "$migrator_identity" != 'personal_os_migrator|personal_os_migrator' ]]; then
  printf 'PostgreSQL migration connection has an unexpected role\n' >&2
  exit 69
fi
runtime_identity="$(python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_DSN psql -X -v ON_ERROR_STOP=1 -At -c "SELECT session_user || '|' || current_user" 2>/dev/null)" || {
  printf 'PostgreSQL runtime connection failed\n' >&2
  exit 69
}
if [[ "$runtime_identity" != 'personal_os_runtime|personal_os_runtime' ]]; then
  printf 'PostgreSQL runtime connection has an unexpected role\n' >&2
  exit 69
fi
