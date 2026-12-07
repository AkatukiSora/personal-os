"""Strict parsers and allowlisted constructors for public CI evidence."""

from __future__ import annotations

import json
import os
import re
import stat
import sys
import tempfile
from pathlib import Path
from urllib.parse import unquote_plus, urlsplit

OMITTED = "<omitted>"
MAX_JSON_DEPTH = 16
MAX_MANIFEST_BYTES = 16_777_216
MAX_PINS_BYTES = 65_536
MAX_JSONL_LINE_BYTES = 1_048_576
MAX_JSONL_STREAM_BYTES = 134_217_728
MAX_JSONL_RECORDS = 1_000_000
SHELL_CASE_IDS = frozenset(
    {
        "postgres-ready",
        "postgres-version",
        "synthetic-write-read-cleanup",
        "missing-dsn-rejected",
        "zero-case-rejected",
        "runtime-role-verified",
        "privileged-dsn-rejected",
        "cleanup-schema-absent",
    }
)
POC_IDS = frozenset(("dependency-audit", "data", "delivery", "wire", "identity"))
EVIDENCE_ENV_NAMES = frozenset(
    {
        "PERSONAL_OS_EVIDENCE_STEP",
        "PERSONAL_OS_EVIDENCE_ACTION",
        "PERSONAL_OS_EVIDENCE_EXIT",
        "PERSONAL_OS_EVIDENCE_HOOK_PATH",
        "PERSONAL_OS_EVIDENCE_HOOK_SHA256",
        "PERSONAL_OS_EVIDENCE_CASE_ID",
    }
)
RUNNER_STEPS = frozenset(
    {
        "gofmt",
        "go-vet-root",
        "golangci-lint-version",
        "golangci-lint",
        "go-build-root",
        "bootstrap-postgres",
        "strict-wave1",
        "unit",
        "runtime-smoke",
        "integration",
        "contracts",
        "storage",
        "oidc",
        "credentials",
        "authorization",
        "registration",
        "messaging",
        "commands",
        "ingestion",
        "scheduling",
        "execution",
        "notification",
        "license",
    }
)


class EvidenceError(ValueError):
    """An invalid evidence input carrying only a fixed diagnostic code."""

    def __init__(self, code: str):
        self.code = code
        super().__init__(code)


def _object_without_duplicates(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result = {}
    for key, value in pairs:
        if key in result:
            raise EvidenceError("E_JSON_DUPLICATE")
        result[key] = value
    return result


def _reject_constant(_value: str) -> None:
    raise EvidenceError("E_JSON_NONFINITE")


def _check_depth(text: str) -> None:
    depth = 0
    in_string = False
    escaped = False
    for character in text:
        if in_string:
            if escaped:
                escaped = False
            elif character == "\\":
                escaped = True
            elif character == '"':
                in_string = False
        elif character == '"':
            in_string = True
        elif character in "[{":
            depth += 1
            if depth > MAX_JSON_DEPTH:
                raise EvidenceError("E_LIMIT")
        elif character in "]}":
            depth -= 1
            if depth < 0:
                raise EvidenceError("E_JSON_INVALID")
    if depth != 0 or in_string:
        raise EvidenceError("E_JSON_INVALID")


def check_json_depth(text: str) -> None:
    _check_depth(text)


def strict_json_loads(value: str | bytes, max_bytes: int = MAX_MANIFEST_BYTES) -> object:
    if isinstance(value, bytes):
        if len(value) > max_bytes:
            raise EvidenceError("E_LIMIT")
        try:
            text = value.decode("utf-8", errors="strict")
        except UnicodeDecodeError as error:
            raise EvidenceError("E_JSON_UTF8") from error
    else:
        try:
            encoded = value.encode("utf-8", errors="strict")
        except UnicodeEncodeError as error:
            raise EvidenceError("E_JSON_UTF8") from error
        if len(encoded) > max_bytes:
            raise EvidenceError("E_LIMIT")
        text = value
    _check_depth(text)
    try:
        parsed = json.loads(
            text,
            object_pairs_hook=_object_without_duplicates,
            parse_constant=_reject_constant,
        )
    except (json.JSONDecodeError, RecursionError) as error:
        raise EvidenceError("E_JSON_INVALID") from error
    return parsed


def strict_json_decoder() -> json.JSONDecoder:
    return json.JSONDecoder(
        object_pairs_hook=_object_without_duplicates,
        parse_constant=_reject_constant,
    )


def canonical_json_bytes(value: object) -> bytes:
    try:
        return (
            json.dumps(
                value,
                ensure_ascii=False,
                sort_keys=True,
                allow_nan=False,
                separators=(",", ":"),
            )
            + "\n"
        ).encode("utf-8", errors="strict")
    except (TypeError, ValueError, UnicodeEncodeError) as error:
        raise EvidenceError("E_SCHEMA") from error


def atomic_write_bytes(target: Path, payload: bytes) -> None:
    descriptor, temporary_name = tempfile.mkstemp(prefix="." + target.name + ".", dir=target.parent)
    temporary = Path(temporary_name)
    try:
        with os.fdopen(descriptor, "wb") as stream:
            stream.write(payload)
        os.replace(temporary, target)
    finally:
        temporary.unlink(missing_ok=True)


def shell_case(case_id: str, action: str) -> dict[str, str]:
    return {"kind": "shell_case", "case_id": case_id, "action": action}


def _repo_root() -> Path:
    return Path(__file__).resolve().parents[2]


def _public_events_path() -> Path:
    return _repo_root() / ".ci-evidence/run/events.jsonl"


def _append_public_record(path: Path, record: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("ab") as stream:
        stream.write(canonical_json_bytes(record))


def _capture_path(env: dict[str, str]) -> Path:
    raw = env.get("PERSONAL_OS_SHELL_EVENTS_FILE")
    if not raw:
        raise EvidenceError("E_CAPTURE_PATH")
    path = Path(raw)
    if not path.is_absolute() or path.is_symlink():
        raise EvidenceError("E_CAPTURE_PATH")
    lexical_parts = path.parts
    if ".ci-evidence" in lexical_parts:
        raise EvidenceError("E_CAPTURE_PATH")
    try:
        resolved = path.resolve(strict=True)
        parent = path.parent
        parent_stat = parent.stat()
        file_stat = path.stat()
    except OSError as error:
        raise EvidenceError("E_CAPTURE_PATH") from error
    root = _repo_root().resolve()
    public_root = (root / ".ci-evidence").resolve()
    if public_root == resolved or public_root in resolved.parents:
        raise EvidenceError("E_CAPTURE_PATH")
    if ".ci-evidence" in resolved.parts:
        raise EvidenceError("E_CAPTURE_PATH")
    if (
        not stat.S_ISDIR(parent_stat.st_mode)
        or stat.S_IMODE(parent_stat.st_mode) != 0o700
        or parent_stat.st_uid != os.getuid()
        or not stat.S_ISREG(file_stat.st_mode)
        or stat.S_IMODE(file_stat.st_mode) != 0o600
        or file_stat.st_uid != os.getuid()
    ):
        raise EvidenceError("E_CAPTURE_PATH")
    return resolved


def validate_shell_capture(data: bytes) -> list[dict[str, str]]:
    if len(data) > MAX_JSONL_STREAM_BYTES:
        raise EvidenceError("E_LIMIT")
    try:
        text = data.decode("utf-8", errors="strict")
    except UnicodeDecodeError as error:
        raise EvidenceError("E_JSON_UTF8") from error
    lines = text.splitlines(keepends=True)
    if len(lines) > 16:
        raise EvidenceError("E_LIMIT")
    events = []
    for line in lines:
        if len(line.encode("utf-8")) > MAX_JSONL_LINE_BYTES:
            raise EvidenceError("E_LIMIT")
        if not line.endswith("\n"):
            raise EvidenceError("E_JSON_INVALID")
        event = strict_json_loads(line, MAX_JSONL_LINE_BYTES)
        if (
            not isinstance(event, dict)
            or set(event) != {"kind", "case_id", "action"}
            or event.get("kind") != "shell_case"
            or not isinstance(event.get("case_id"), str)
            or event["case_id"] not in SHELL_CASE_IDS
            or not isinstance(event.get("action"), str)
            or event["action"] not in {"run", "pass", "fail"}
        ):
            raise EvidenceError("E_SCHEMA")
        events.append(shell_case(event["case_id"], event["action"]))
    return events


def _runner_step(value: str) -> str:
    if value in RUNNER_STEPS:
        return value
    for prefix in ("go-vet-", "go-build-"):
        if value.startswith(prefix) and value[len(prefix):] in POC_IDS:
            return value
    if value.startswith("poc:") and value[4:] in POC_IDS:
        return value
    raise EvidenceError("E_SCHEMA")


def _reject_unexpected_evidence_fields(env: dict[str, str], allowed: set[str]) -> None:
    if any(name in env for name in EVIDENCE_ENV_NAMES - allowed):
        raise EvidenceError("E_SCHEMA")


def _runner_event(env: dict[str, str]) -> dict:
    _reject_unexpected_evidence_fields(
        env,
        {"PERSONAL_OS_EVIDENCE_STEP", "PERSONAL_OS_EVIDENCE_ACTION", "PERSONAL_OS_EVIDENCE_EXIT"},
    )
    step = require_identifier(env.get("PERSONAL_OS_EVIDENCE_STEP", ""), env, 64)
    action = env.get("PERSONAL_OS_EVIDENCE_ACTION", "")
    if action not in {"run", "pass", "fail"}:
        raise EvidenceError("E_SCHEMA")
    step = _runner_step(step)
    if action == "run":
        if "PERSONAL_OS_EVIDENCE_EXIT" in env:
            raise EvidenceError("E_SCHEMA")
        return {"kind": "runner_step", "step": step, "action": "run"}
    raw_exit = env.get("PERSONAL_OS_EVIDENCE_EXIT", "")
    if not re.fullmatch(r"-?(?:0|[1-9][0-9]*)", raw_exit):
        raise EvidenceError("E_SCHEMA")
    exit_code = int(raw_exit)
    if not -64 <= exit_code <= 255 or (action == "pass" and exit_code != 0):
        raise EvidenceError("E_SCHEMA")
    return {"kind": "runner_step", "step": step, "action": action, "exit_code": exit_code}


def _hook_event(env: dict[str, str]) -> dict:
    _reject_unexpected_evidence_fields(
        env,
        {
            "PERSONAL_OS_EVIDENCE_HOOK_PATH",
            "PERSONAL_OS_EVIDENCE_ACTION",
            "PERSONAL_OS_EVIDENCE_HOOK_SHA256",
            "PERSONAL_OS_EVIDENCE_EXIT",
        },
    )
    path = require_identifier(env.get("PERSONAL_OS_EVIDENCE_HOOK_PATH", ""), env, 4096)
    digest = env.get("PERSONAL_OS_EVIDENCE_HOOK_SHA256", "")
    action = env.get("PERSONAL_OS_EVIDENCE_ACTION", "")
    require_secret_free(digest, env, 64)
    if (
        not re.fullmatch(r"scripts/checks/[^/]+\.sh", path)
        or action not in {"run", "pass", "fail"}
        or not re.fullmatch(r"[0-9a-f]{64}", digest)
    ):
        raise EvidenceError("E_SCHEMA")
    hook = _repo_root() / path
    if hook.is_symlink() or not hook.is_file():
        raise EvidenceError("E_SCHEMA")
    if action == "run":
        if "PERSONAL_OS_EVIDENCE_EXIT" in env:
            raise EvidenceError("E_SCHEMA")
        return {"kind": "hook", "path": path, "action": "run", "sha256": digest}
    raw_exit = env.get("PERSONAL_OS_EVIDENCE_EXIT", "")
    if not re.fullmatch(r"-?(?:0|[1-9][0-9]*)", raw_exit):
        raise EvidenceError("E_SCHEMA")
    exit_code = int(raw_exit)
    if not -64 <= exit_code <= 255 or (action == "pass" and exit_code != 0):
        raise EvidenceError("E_SCHEMA")
    return {
        "kind": "hook",
        "path": path,
        "action": action,
        "sha256": digest,
        "exit_code": exit_code,
    }


def main() -> int:
    if len(sys.argv) != 2:
        print("E_SCHEMA", file=sys.stderr)
        return 65
    mode = sys.argv[1]
    env = dict(os.environ)
    try:
        if mode == "shell-capture-check":
            _reject_unexpected_evidence_fields(env, set())
            if "PERSONAL_OS_SMOKE_PROBE" in env and env.get("PERSONAL_OS_SHELL_EVENTS_FILE") == "/dev/null":
                return 0
            _capture_path(env)
            return 0
        if mode == "shell-capture-append":
            _reject_unexpected_evidence_fields(
                env,
                {"PERSONAL_OS_EVIDENCE_CASE_ID", "PERSONAL_OS_EVIDENCE_ACTION"},
            )
            case_id = env.get("PERSONAL_OS_EVIDENCE_CASE_ID", "")
            action = env.get("PERSONAL_OS_EVIDENCE_ACTION", "")
            if case_id not in SHELL_CASE_IDS or action not in {"run", "pass", "fail"}:
                raise EvidenceError("E_SCHEMA")
            value = {"kind": "shell_case", "case_id": case_id, "action": action}
            if env.get("PERSONAL_OS_SMOKE_PROBE") != "1":
                _capture_path(env)
            with Path(env["PERSONAL_OS_SHELL_EVENTS_FILE"]).open("ab") as stream:
                stream.write(canonical_json_bytes(value))
            return 0
        if mode == "runner-init":
            _reject_unexpected_evidence_fields(env, set())
            path = _public_events_path()
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b"")
            return 0
        if mode == "runner-step":
            record = _runner_event(env)
        elif mode == "runner-hook":
            record = _hook_event(env)
        else:
            raise EvidenceError("E_SCHEMA")
        _append_public_record(_public_events_path(), record)
        return 0
    except EvidenceError as error:
        print(error.code, file=sys.stderr)
        return 65
    except OSError:
        print("E_IO", file=sys.stderr)
        return 65


def _decoded_views(value: str):
    current = value
    seen = set()
    while current not in seen:
        seen.add(current)
        yield current
        next_value = unquote_plus(current)
        if next_value == current:
            return
        current = next_value


def known_secret_views(env: dict[str, str]) -> set[str]:
    sources = ["ci-only-synthetic"]
    for name in ("PERSONAL_OS_CI_SYNTHETIC_PASSWORD", "PERSONAL_OS_TEST_DSN", "PERSONAL_OS_TEST_ADMIN_DSN"):
        value = env.get(name, "")
        if value:
            sources.append(value)
            parsed = urlsplit(value)
            if parsed.password:
                sources.append(parsed.password)
    secrets = set()
    for source in sources:
        secrets.update(view for view in _decoded_views(source) if view)
    return secrets


def contains_known_secret(value: str, env: dict[str, str]) -> bool:
    candidate_views = tuple(_decoded_views(value))
    if any(re.search(r"(?i)postgres(?:ql)?://", candidate) for candidate in candidate_views):
        return True
    return any(secret in candidate for secret in known_secret_views(env) for candidate in candidate_views)


def require_secret_free(value: str, env: dict[str, str], max_bytes: int) -> str:
    try:
        encoded_size = len(value.encode("utf-8", errors="strict"))
    except UnicodeEncodeError as error:
        raise EvidenceError("E_SCHEMA") from error
    if encoded_size > max_bytes:
        raise EvidenceError("E_LIMIT")
    if contains_known_secret(value, env):
        raise EvidenceError("E_SECRET")
    return value


def require_identifier(value: str, env: dict[str, str], max_bytes: int = 4096) -> str:
    require_secret_free(value, env, max_bytes)
    if not value.strip() or any(character in value for character in "\x00\r\n"):
        raise EvidenceError("E_SCHEMA")
    return value


def project_go_event(event: dict) -> dict:
    """Build a public Go event from fields already validated by the dispatcher."""
    action = event["Action"]
    if action == "build-output":
        return {"Action": action, "ImportPath": event["ImportPath"], "Output": OMITTED}
    if action == "build-fail":
        return {"Action": action, "ImportPath": event["ImportPath"]}

    projected = {
        "Time": event["Time"],
        "Action": action,
        "Package": event["Package"],
    }
    for key in ("Test", "Elapsed", "OutputType", "FailedBuild"):
        if key in event:
            projected[key] = event[key]
    if action == "output":
        projected["Output"] = event.get("Output", "")
    elif action == "attr":
        projected["Key"] = OMITTED
        projected["Value"] = OMITTED
    return projected


if __name__ == "__main__":
    sys.exit(main())
