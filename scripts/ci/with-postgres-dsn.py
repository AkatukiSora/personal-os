#!/usr/bin/env python3
"""Run a PostgreSQL client with URI fields kept out of its argument list."""

from __future__ import annotations

import os
import sys
from urllib.parse import parse_qs, unquote, urlsplit


def main() -> int:
    if len(sys.argv) < 3:
        print("usage: with-postgres-dsn.py <dsn-env-name> <command> [args...]", file=sys.stderr)
        return 64
    dsn = os.environ.get(sys.argv[1], "")
    if not dsn:
        print("required PostgreSQL DSN is unavailable", file=sys.stderr)
        return 69
    try:
        parsed = urlsplit(dsn)
        port = parsed.port or 5432
        database = unquote(parsed.path.removeprefix("/"))
        if (
            parsed.scheme not in {"postgres", "postgresql"}
            or not parsed.hostname
            or not parsed.username
            or not database
            or not 1 <= port <= 65535
        ):
            raise ValueError
    except ValueError:
        print("required PostgreSQL DSN is malformed", file=sys.stderr)
        return 69

    query = parse_qs(parsed.query, strict_parsing=False)
    child_env = os.environ.copy()
    child_env.update(
        {
            "PGHOST": parsed.hostname,
            "PGPORT": str(port),
            "PGUSER": unquote(parsed.username),
            "PGDATABASE": database,
        }
    )
    child_env.pop("PGPASSWORD", None)
    if parsed.password is not None:
        child_env["PGPASSWORD"] = unquote(parsed.password)
    if "sslmode" in query:
        child_env["PGSSLMODE"] = query["sslmode"][-1]
    if "connect_timeout" in query:
        child_env["PGCONNECT_TIMEOUT"] = query["connect_timeout"][-1]
    if "application_name" in query:
        child_env["PGAPPNAME"] = query["application_name"][-1]

    try:
        os.execvpe(sys.argv[2], sys.argv[2:], child_env)
    except FileNotFoundError:
        print("required PostgreSQL client tool is unavailable", file=sys.stderr)
        return 69
    return 0


if __name__ == "__main__":
    sys.exit(main())
