#!/usr/bin/env python3
"""Exercise the public dispatcher contract through subprocesses."""

from collections.abc import Callable
from pathlib import Path
import hashlib
import io
import json
import os
import runpy
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
from typing import Any


ROOT = Path(__file__).resolve().parents[2]
FIXTURE_SHA256 = "df43a3cb78b8131fb91e2e0e7d1f2ade3d2120c443ac14d08279200ed3dde3db"
GO_SHA256 = "de0ae3e082ce7599eae4fb69fa2ef1e43b8f31ffd3fce62cdf81930aa9005050"
ADOPTED_FIXTURE_SHA256 = "df43a3cb78b8131fb91e2e0e7d1f2ade3d2120c443ac14d08279200ed3dde3db"
GO_JSON_TIMESTAMP = "2026-12-06T00:00:00Z"


def prepare_fixture_root(fixture_root: Path, cases: list[dict] | None) -> Path:
    scripts = fixture_root / "scripts/ci"
    scripts.mkdir(parents=True)
    shutil.copytree(ROOT / ".github/workflows", fixture_root / ".github/workflows")
    for name in ("check.sh", "dispatcher.py", "evidence.py", "install-syft.sh", "tool-pins.json", "with-postgres-dsn.py"):
        shutil.copy(ROOT / "scripts/ci" / name, scripts / name)
    (fixture_root / "go.mod").write_text(
        "module fixture/root\n\ngo 1.27.4\n", encoding="utf-8"
    )
    suite_dir = fixture_root / "tests/persistence"
    suite_dir.mkdir(parents=True)
    (suite_dir / "persistence_test.go").write_text(
        """package persistence

import "testing"

// Why: round trips must preserve persisted fixture values.
// Risk: lost values break durable workflows.
// Contract: ci-v1/result-validation.
func TestRoundTrip(t *testing.T) {}
""",
        encoding="utf-8",
    )
    fake_go = fixture_root / "bin/go"
    fake_go.parent.mkdir()
    fake_go.write_text(
        """#!/usr/bin/env python3
import json, os, sys, time
from pathlib import Path
args = sys.argv[1:]
if os.environ.get('CI_FAKE_GO_LOG'):
    with open(os.environ['CI_FAKE_GO_LOG'], 'a', encoding='utf-8') as output:
        output.write(' '.join(args) + '\\n')
if args == ['version']:
    print('go version go1.27.4 linux/amd64')
elif args and args[0] == 'list':
    if not (Path.cwd() / 'internal/empty').is_dir():
        package = {'ImportPath': 'fixture/persistence', 'Dir': str(Path.cwd() / 'tests/persistence'), 'TestGoFiles': ['persistence_test.go'], 'XTestGoFiles': []}
        print(json.dumps(package))
elif args and args[0] == 'test' and '-list' in args:
    print(os.environ.get('CI_FAKE_TESTS', 'TestRoundTrip'))
elif args and args[0] == 'test' and '-json' in args:
    sys.stdout.write(Path(os.environ['CI_FAKE_EVENTS']).read_text())
    sys.exit(int(os.environ.get('CI_FAKE_GO_EXIT', '0')))
else:
    sys.exit(0)
""",
        encoding="utf-8",
    )
    fake_go.chmod(0o755)
    fake_hash = hashlib.sha256(fake_go.read_bytes()).hexdigest()
    pin_path = scripts / "tool-pins.json"
    pins = json.loads(pin_path.read_text(encoding="utf-8"))
    pins["go"]["binary_sha256"] = fake_hash
    pin_path.write_text(json.dumps(pins), encoding="utf-8")
    dispatcher_path = scripts / "dispatcher.py"
    dispatcher = dispatcher_path.read_text(encoding="utf-8")
    if GO_SHA256 not in dispatcher:
        raise AssertionError("expected Go pin was not found in copied dispatcher")
    dispatcher_path.write_text(dispatcher.replace(GO_SHA256, fake_hash), encoding="utf-8")
    expected_cases = cases if cases is not None else [
        {
            "package": "fixture/persistence",
            "test": "TestRoundTrip",
            "why": "Prevent loss of persisted fixture values.",
            "risk": "Durable workflows can lose state.",
            "contract": "ci-v1/result-validation",
        }
    ]
    (suite_dir / "cases.json").write_text(
        json.dumps({"schema_version": 1, "suite": "storage", "cases": expected_cases}),
        encoding="utf-8",
    )
    (fake_go.parent / "pg_isready").write_text(
        """#!/bin/sh
[ "${CI_FAKE_DB_READY:-1}" = 1 ]
""",
        encoding="utf-8",
    )
    (fake_go.parent / "psql").write_text(
        """#!/bin/sh
echo 180007
""",
        encoding="utf-8",
    )
    (fake_go.parent / "pg_isready").chmod(0o755)
    (fake_go.parent / "psql").chmod(0o755)
    baseline_events = [
        {"Action": "start", "Package": "fixture/persistence", "Time": GO_JSON_TIMESTAMP},
        {
            "Action": "run",
            "Package": "fixture/persistence",
            "Test": "TestRoundTrip",
            "Time": GO_JSON_TIMESTAMP,
        },
        {
            "Action": "pass",
            "Package": "fixture/persistence",
            "Test": "TestRoundTrip",
            "Time": GO_JSON_TIMESTAMP,
        },
        {"Action": "pass", "Package": "fixture/persistence", "Time": GO_JSON_TIMESTAMP},
    ]
    (fixture_root / "fake-events.jsonl").write_text(
        "".join(json.dumps(event) + "\n" for event in baseline_events),
        encoding="utf-8",
    )
    return fake_go


def run_runtime_failure_fixture(exit_code: int) -> tuple[subprocess.CompletedProcess[str], dict, list[dict]]:
    with tempfile.TemporaryDirectory() as directory:
        fixture_root = Path(directory) / "repo"
        fake_go = prepare_fixture_root(fixture_root, None)
        shutil.copy(ROOT / "scripts/ci/runtime-smoke-cases.json", fixture_root / "scripts/ci/runtime-smoke-cases.json")
        runtime_smoke = fixture_root / "scripts/ci/runtime-smoke.sh"
        runtime_smoke.write_text(
            "#!/bin/sh\nprintf '%s\\n' '{\"kind\":\"shell_case\",\"case_id\":\"postgres-ready\",\"action\":\"run\"}' > \"$PERSONAL_OS_SHELL_EVENTS_FILE\"\n"
            "printf '%s\\n' '{\"kind\":\"shell_case\",\"case_id\":\"postgres-ready\",\"action\":\"fail\"}' >> \"$PERSONAL_OS_SHELL_EVENTS_FILE\"\n"
            f"exit {exit_code}\n",
            encoding="utf-8",
        )
        runtime_smoke.chmod(0o755)
        env = os.environ.copy()
        env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
        env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@localhost:5432/fixture"
        env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:***@localhost:5432/fixture"
        result = subprocess.run(
            ["bash", str(fixture_root / "scripts/ci/check.sh"), "runtime-smoke"],
            cwd=fixture_root,
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        summary = json.loads(
            (fixture_root / ".ci-evidence/runtime-smoke/summary.json").read_text(encoding="utf-8")
        )
        events = [
            json.loads(line)
            for line in (fixture_root / ".ci-evidence/runtime-smoke/events.jsonl")
            .read_text(encoding="utf-8")
            .splitlines()
        ]
    return result, summary, events


def prepare_manifest_inputs(root: Path, manifest_text: str) -> tuple[Path, list[dict], dict[str, list[str]], Path]:
    package_dir = root / "tests/persistence"
    package_dir.mkdir(parents=True)
    (package_dir / "persistence_test.go").write_text(
        "package persistence\n\nimport \"testing\"\n\n"
        "// Why: preserve the case fixture.\n// Risk: state loss breaks workflows.\n"
        "// Contract: ci-v1/result-validation.\nfunc TestRoundTrip(t *testing.T) {}\n",
        encoding="utf-8",
    )
    manifest_path = package_dir / "cases.json"
    manifest_path.write_text(manifest_text, encoding="utf-8")
    output = root / ".ci-evidence/storage"
    output.mkdir(parents=True)
    package = {
        "ImportPath": "fixture/persistence",
        "Dir": str(package_dir),
        "TestGoFiles": ["persistence_test.go"],
        "XTestGoFiles": [],
    }
    return package_dir, [package], {"fixture/persistence": ["TestRoundTrip"]}, output


def prepare_unit_intent(root: Path, why: str) -> tuple[list[dict], dict[str, list[str]], Path]:
    package_dir = root / "tests/persistence"
    package_dir.mkdir(parents=True)
    (package_dir / "persistence_test.go").write_text(
        "package persistence\n\nimport \"testing\"\n\n"
        "// Why: verify the architecture boundary.\n// Risk: lost boundaries permit coupling.\n"
        "func TestRepositoryTestIntent(t *testing.T) {}\n\n"
        "// Why: verify intent extraction.\n// Risk: missing intent weakens CI evidence.\n"
        "func TestTestIntentBoundaries(t *testing.T) {}\n\n"
        f"// Why: {why}\n// Risk: arbitrary intent can leak metadata.\n"
        "func TestRoundTrip(t *testing.T) {}\n",
        encoding="utf-8",
    )
    packages = [
        {
            "ImportPath": package,
            "Dir": str(package_dir),
            "TestGoFiles": ["persistence_test.go"],
            "XTestGoFiles": [],
        }
        for package in ("fixture/internal/archtest", "fixture/persistence")
    ]
    tests = {
        "fixture/internal/archtest": ["TestRepositoryTestIntent", "TestTestIntentBoundaries"],
        "fixture/persistence": ["TestRoundTrip"],
    }
    return packages, tests, root / ".ci-evidence/unit"


def prepare_private_capture(root: Path) -> Path:
    capture_dir = root / "private-capture"
    capture_dir.mkdir(mode=0o700)
    capture_dir.chmod(0o700)
    capture_path = capture_dir / "events.jsonl"
    capture_path.touch(mode=0o600)
    capture_path.chmod(0o600)
    return capture_path


class DispatcherContractTests(unittest.TestCase):
    def test_bootstrap_creates_the_restricted_runtime_role_and_fixture(self) -> None:
        # Why: the runtime role must have only the grants required by the synthetic smoke table.
        # Risk: excess ownership or role attributes could bypass application authorization.
        # Contract: ci-v1/rev3/runtime-role-bootstrap.
        script = ROOT / "scripts/ci/bootstrap-postgres.sh"
        self.assertTrue(script.is_file(), "bootstrap-postgres.sh must be present")
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            scripts = fixture_root / "scripts/ci"
            scripts.mkdir(parents=True)
            shutil.copy(script, scripts / script.name)
            shutil.copy(ROOT / "scripts/ci/with-postgres-dsn.py", scripts / "with-postgres-dsn.py")
            fake_bin = fixture_root / "bin"
            fake_bin.mkdir()
            psql = fake_bin / "psql"
            psql.write_text(
                "#!/usr/bin/env python3\n"
                "import json, os, sys\n"
                "args = sys.argv[1:]\n"
                "query = ' '.join(args)\n"
                "record = {'args': args, 'stdin': sys.stdin.read(), 'password_matches': os.environ.get('PGPASSWORD') == os.environ.get('CI_EXPECTED_PASSWORD')}\n"
                "with open(os.environ['CI_FAKE_PSQL_ARGS'], 'a', encoding='utf-8') as output:\n"
                "    output.write(json.dumps(record) + '\\n')\n"
                "if 'session_user' in query:\n"
                "    print('personal_os|personal_os')\n"
                "",
                encoding="utf-8",
            )
            psql.chmod(0o755)
            log = fixture_root / "psql.args"
            password = "ci-only-synthetic"
            admin_dsn = f"postgresql://personal_os:{password}@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = admin_dsn
            env["PERSONAL_OS_TEST_DSN"] = f"postgresql://personal_os_ci_runtime:{password}@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["PERSONAL_OS_CI_SYNTHETIC_PASSWORD"] = password
            env["CI_EXPECTED_PASSWORD"] = password
            env["CI_FAKE_PSQL_ARGS"] = str(log)
            result = subprocess.run(
                ["bash", str(scripts / script.name)],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            raw_log = log.read_text(encoding="utf-8")
            records = [json.loads(line) for line in raw_log.splitlines()]
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(all(record["password_matches"] for record in records))
        self.assertTrue(any(record["args"][-2:] == ["-f", "-"] for record in records))
        sql_input = "\n".join(record["stdin"] for record in records)
        self.assertIn("\\getenv runtime_password PERSONAL_OS_CI_SYNTHETIC_PASSWORD", sql_input)
        self.assertIn("CREATE ROLE personal_os_ci_runtime LOGIN PASSWORD :'runtime_password'", sql_input)
        self.assertIn("GRANT CONNECT ON DATABASE personal_os_ci TO personal_os_ci_runtime", sql_input)
        self.assertIn("GRANT USAGE ON SCHEMA ci_runtime_fixture TO personal_os_ci_runtime", sql_input)
        self.assertIn("GRANT INSERT, SELECT ON TABLE ci_runtime_fixture.fixture TO personal_os_ci_runtime", sql_input)
        self.assertNotIn("ALTER ROLE", sql_input)
        safe_output = raw_log + result.stdout + result.stderr
        self.assertNotIn(password, safe_output)
        self.assertNotIn(admin_dsn, safe_output)
        self.assertTrue(all(password not in " ".join(record["args"]) for record in records))

    def test_bootstrap_refuses_an_unexpected_existing_runtime_role(self) -> None:
        # Why: runner evidence must preserve bootstrap refusal instead of reporting a pass.
        # Risk: repairing an existing role could reuse unintended privileges in CI.
        # Contract: ci-v1/rev3/runtime-role-bootstrap.
        fixture = json.loads((ROOT / "scripts/ci/runtime-role-fixtures.json").read_text(encoding="utf-8"))
        role_case = next(case for case in fixture["cases"] if case["id"] == "role-already-exists")
        self.assertTrue(role_case["patch"]["existing_role"])
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            scripts = fixture_root / "scripts/ci"
            shutil.copy(ROOT / "scripts/ci/run.sh", scripts / "run.sh")
            shutil.copy(ROOT / "scripts/ci/bootstrap-postgres.sh", scripts / "bootstrap-postgres.sh")
            (fixture_root / "tests/walking_skeleton").mkdir(parents=True)
            fake_bin = fake_go.parent
            (fake_bin / "gofmt").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            (fake_bin / "golangci-lint").write_text(
                "#!/bin/sh\n"
                "if [ \"$1\" = version ]; then echo 'golangci-lint has version v2.15.0'; fi\n"
                "exit 0\n",
                encoding="utf-8",
            )
            (fake_bin / "gofmt").chmod(0o755)
            (fake_bin / "golangci-lint").chmod(0o755)
            psql = fake_bin / "psql"
            psql.write_text(
                "#!/usr/bin/env python3\n"
                "import json, os, sys\n"
                "args = sys.argv[1:]\n"
                "query = ' '.join(args)\n"
                "with open(os.environ['CI_FAKE_PSQL_ARGS'], 'a', encoding='utf-8') as output:\n"
                "    output.write(json.dumps({'args': args}) + '\\n')\n"
                "if 'session_user' in query: print('personal_os|personal_os')\n"
                "elif 'FROM pg_roles' in query: print(os.environ['CI_FAKE_EXISTING_ROLE'])\n",
                encoding="utf-8",
            )
            psql.chmod(0o755)
            log = fixture_root / "psql.args.jsonl"
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://personal_os:***@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["PERSONAL_OS_TEST_DSN"] = "postgresql://personal_os_ci_runtime:***@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["PERSONAL_OS_CI_SYNTHETIC_PASSWORD"] = "ci-only-synthetic"
            env["CI_FAKE_EXISTING_ROLE"] = "1" if role_case["patch"]["existing_role"] else ""
            env["CI_FAKE_PSQL_ARGS"] = str(log)
            result = subprocess.run(
                ["bash", str(scripts / "run.sh")],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            arguments = [json.loads(line)["args"] for line in log.read_text(encoding="utf-8").splitlines()]
            runner_events = [
                json.loads(line)
                for line in (fixture_root / ".ci-evidence/run/events.jsonl").read_text(encoding="utf-8").splitlines()
            ]
        self.assertEqual(result.returncode, role_case["expected_exit"], result.stdout + result.stderr)
        self.assertTrue(any("FROM pg_roles" in " ".join(args) for args in arguments))
        self.assertFalse(any("CREATE ROLE" in " ".join(args) for args in arguments))
        self.assertFalse(any("ALTER ROLE" in " ".join(args) for args in arguments))
        self.assertIn(
            {"kind": "runner_step", "step": "bootstrap-postgres", "action": "run"},
            runner_events,
        )
        self.assertIn(
            {"kind": "runner_step", "step": "bootstrap-postgres", "action": "fail", "exit_code": role_case["expected_exit"]},
            runner_events,
        )
        self.assertFalse(any(event.get("step") == "runtime-smoke" for event in runner_events))

    def test_runtime_smoke_manifest_matches_the_adopted_case_set(self) -> None:
        # Why: required runtime cases and their rationale, risk, and contract metadata must remain complete.
        # Risk: missing coverage or traceability could hide a broken smoke or misstate its boundary.
        # Contract: ci-v1/rev3/runtime-smoke.
        manifest = json.loads((ROOT / "scripts/ci/runtime-smoke-cases.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["schema_version"], 1)
        self.assertEqual(manifest["suite"], "runtime-smoke")
        self.assertEqual(
            {case["case_id"] for case in manifest["cases"]},
            {
                "postgres-ready",
                "postgres-version",
                "synthetic-write-read-cleanup",
                "missing-dsn-rejected",
                "zero-case-rejected",
                "runtime-role-verified",
                "privileged-dsn-rejected",
                "cleanup-schema-absent",
            },
        )

    def test_runtime_dispatcher_rejects_missing_and_unknown_manifest_cases(self) -> None:
        # Why: dispatcher, manifest, and emitted shell cases must describe the same required smoke.
        # Risk: missing or unrecognized checks could be counted as a complete CI pass.
        # Contract: ci-v1/rev3/runtime-smoke.
        required = {
            "postgres-ready",
            "postgres-version",
            "synthetic-write-read-cleanup",
            "missing-dsn-rejected",
            "zero-case-rejected",
            "runtime-role-verified",
            "privileged-dsn-rejected",
            "cleanup-schema-absent",
        }
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            manifest_path = fixture_root / "scripts/ci/runtime-smoke-cases.json"
            manifest_path.write_bytes((ROOT / "scripts/ci/runtime-smoke-cases.json").read_bytes())
            smoke = fixture_root / "scripts/ci/runtime-smoke.sh"
            events = [
                json.dumps(
                    {"kind": "shell_case", "case_id": case_id, "action": action},
                    separators=(",", ":"),
                )
                for case_id in sorted(required)
                for action in ("run", "pass")
            ]
            smoke.write_text(
                "#!/usr/bin/env bash\nset -euo pipefail\n"
                "cat > \"$PERSONAL_OS_SHELL_EVENTS_FILE\" <<'JSONL'\n"
                + "\n".join(events)
                + "\nJSONL\n",
                encoding="utf-8",
            )
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:fixturepw-7f3c9a@localhost:5432/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:fixturepw-7f3c9a@localhost:5432/fixture"

            valid = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "runtime-smoke"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(valid.returncode, 0, valid.stdout + valid.stderr)
            summary = json.loads(
                (fixture_root / ".ci-evidence/runtime-smoke/summary.json").read_text(encoding="utf-8")
            )
            self.assertEqual(summary["expected_cases"], 8)
            self.assertEqual(summary["observed_pass_cases"], 8)

            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
            for broken_cases in (required - {"cleanup-schema-absent"}, required | {"unknown-case"}):
                manifest["cases"] = [
                    {"case_id": case_id, "why": "fixture", "risk": "fixture", "contract": "ci-v1/rev3/runtime-smoke"}
                    for case_id in sorted(broken_cases)
                ]
                manifest_path.write_text(json.dumps(manifest), encoding="utf-8")
                rejected = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "runtime-smoke"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(rejected.returncode, 65, rejected.stdout + rejected.stderr)

            valid_manifest = json.loads(
                (ROOT / "scripts/ci/runtime-smoke-cases.json").read_text(encoding="utf-8")
            )
            for field in ("why", "risk", "contract", "case_id"):
                for invalid_value in (None, "   "):
                    malformed_manifest = json.loads(json.dumps(valid_manifest))
                    if invalid_value is None:
                        malformed_manifest["cases"][0].pop(field)
                    else:
                        malformed_manifest["cases"][0][field] = invalid_value
                    manifest_path.write_text(json.dumps(malformed_manifest), encoding="utf-8")
                    rejected = subprocess.run(
                        ["bash", str(fixture_root / "scripts/ci/check.sh"), "runtime-smoke"],
                        cwd=fixture_root,
                        env=env,
                        capture_output=True,
                        text=True,
                        check=False,
                    )
                    self.assertEqual(
                        rejected.returncode,
                        65,
                        f"manifest field {field}={invalid_value!r}: {rejected.stdout}{rejected.stderr}",
                    )

    def test_runtime_dispatcher_rejects_malformed_shell_event_streams(self) -> None:
        # Why: runtime-smoke evidence must contain only complete events for the adopted cases.
        # Risk: injected or reordered JSONL could make an incomplete smoke appear green.
        # Contract: ci-v1/rev3/runtime-smoke/events.
        required = {
            "postgres-ready",
            "postgres-version",
            "synthetic-write-read-cleanup",
            "missing-dsn-rejected",
            "zero-case-rejected",
            "runtime-role-verified",
            "privileged-dsn-rejected",
            "cleanup-schema-absent",
        }
        valid_events = [
            {"kind": "shell_case", "case_id": case_id, "action": action}
            for case_id in sorted(required)
            for action in ("run", "pass")
        ]
        unknown_case = [dict(event) for event in valid_events]
        unknown_case.append(
            {"kind": "shell_case", "case_id": "unknown-event", "action": "skip"}
        )
        unknown_action = [dict(event) for event in valid_events]
        unknown_action.append(
            {"kind": "shell_case", "case_id": "postgres-ready", "action": "skip"}
        )
        duplicate = [dict(event) for event in valid_events]
        duplicate[3] = dict(duplicate[2])
        missing = [dict(event) for event in valid_events[:-1]]
        reversed_pair = [dict(event) for event in valid_events]
        reversed_pair[0], reversed_pair[1] = reversed_pair[1], reversed_pair[0]
        unknown_kind = [dict(event) for event in valid_events]
        unknown_kind.append(
            {"kind": "future_kind", "case_id": "postgres-ready", "action": "skip"}
        )
        missing_field = [dict(event) for event in valid_events]
        missing_field.append({"kind": "shell_case", "case_id": "postgres-ready"})
        excessive = [dict(event) for event in valid_events]
        excessive.append(dict(valid_events[0]))
        credential = "shell-event-credential-sentinel"
        extra_credential_field = [dict(event) for event in valid_events]
        extra_credential_field[0]["password"] = credential
        malformed_streams = {
            "unknown case_id": (unknown_case, 0),
            "unknown action": (unknown_action, 0),
            "duplicate event": (duplicate, 0),
            "missing event": (missing, 0),
            "missing event with exit 1": (missing, 1),
            "pass before run": (reversed_pair, 0),
            "unknown kind": (unknown_kind, 0),
            "missing event field": (missing_field, 0),
            "excess event count": (excessive, 0),
            "unapproved credential field": (extra_credential_field, 0),
            "non-object event": ([*valid_events, None], 0),
        }

        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            shutil.copy(
                ROOT / "scripts/ci/runtime-smoke-cases.json",
                fixture_root / "scripts/ci/runtime-smoke-cases.json",
            )
            smoke = fixture_root / "scripts/ci/runtime-smoke.sh"
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@localhost:5432/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:***@localhost:5432/fixture"

            for label, (events, script_exit) in [
                ("valid stream", (valid_events, 0)), *malformed_streams.items()
            ]:
                jsonl = "\n".join(
                    json.dumps(event, separators=(",", ":")) for event in events
                )
                smoke.write_text(
                    "#!/usr/bin/env bash\nset -euo pipefail\n"
                    "cat > \"$PERSONAL_OS_SHELL_EVENTS_FILE\" <<'JSONL'\n"
                    + jsonl
                    + "\nJSONL\n"
                    + f"exit {script_exit}\n",
                    encoding="utf-8",
                )
                smoke.chmod(0o755)
                result = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "runtime-smoke"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                expected_exit = 0 if label == "valid stream" else 65
                self.assertEqual(
                    result.returncode,
                    expected_exit,
                    f"{label}: {result.stdout}{result.stderr}",
                )
                if label == "unapproved credential field":
                    events_path = fixture_root / ".ci-evidence/runtime-smoke/events.jsonl"
                    evidence_text = events_path.read_text(encoding="utf-8")
                    evidence_events = [json.loads(line) for line in evidence_text.splitlines()]
                    self.assertNotIn(credential, evidence_text)
                    self.assertIn({"kind": "invalid_stream"}, evidence_events)
                    self.assertFalse(any("password" in event for event in evidence_events))
                    evidence_dir = fixture_root / ".ci-evidence/runtime-smoke"
                    all_evidence = "\n".join(
                        path.read_text(encoding="utf-8")
                        for path in evidence_dir.iterdir()
                        if path.is_file()
                    )
                    self.assertNotIn(credential, all_evidence)
                    shell_events = [
                        json.loads(line)
                        for line in (evidence_dir / "shell-events.jsonl").read_text(encoding="utf-8").splitlines()
                    ]
                    self.assertEqual(shell_events, [{"kind": "invalid_stream"}])

    def test_runtime_role_fixtures_cover_connection_and_privilege_failures(self) -> None:
        # Why: CI must reject admin credentials and unexpected role privilege paths.
        # Risk: privileged CI sessions could make authorization checks meaningless.
        # Contract: ci-v1/rev3/runtime-role-boundary.
        fixture = json.loads((ROOT / "scripts/ci/dispatcher-fixtures.json").read_text(encoding="utf-8"))
        role_fixtures = json.loads((ROOT / "scripts/ci/runtime-role-fixtures.json").read_text(encoding="utf-8"))
        self.assertEqual(role_fixtures["kind"], "synthetic_classifier_only_not_db_observations")
        self.assertEqual(len(fixture["cases"]), 20)
        cases = {case["id"]: case for case in role_fixtures["cases"]}
        self.assertEqual(cases["admin-as-test-dsn"]["expected_exit"], 69)
        self.assertEqual(cases["privileged-role"]["expected_exit"], 69)
        self.assertEqual(cases["membership-forbidden"]["expected_exit"], 69)
        self.assertEqual(cases["role-already-exists"]["expected_exit"], 69)

    def test_dispatcher_queries_postgres_version_with_runtime_dsn(self) -> None:
        # Why: PostgreSQL version validation is a runtime health check, not an admin operation.
        # Risk: using the admin identity for routine checks can hide an invalid runtime connection.
        # Contract: ci-v1/rev3/runtime-smoke/postgres-version.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            log = fixture_root / "psql-users.log"
            psql = fake_go.parent / "psql"
            psql.write_text(
                "#!/bin/sh\n"
                "printf '%s|%s\\n' \"$PGUSER\" \"$*\" >> \"$CI_FAKE_PSQL_LOG\"\n"
                "printf '180007\\n'\n",
                encoding="utf-8",
            )
            psql.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = "postgresql://personal_os_ci_runtime:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://personal_os:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["CI_FAKE_PSQL_LOG"] = str(log)
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            env["CI_ARTIFACTS"] = str(fixture_root / ".ci-evidence")
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            records = log.read_text(encoding="utf-8").splitlines()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        version_queries = [record for record in records if "SHOW server_version_num" in record]
        self.assertEqual(len(version_queries), 1)
        self.assertTrue(version_queries[0].startswith("personal_os_ci_runtime|"))

    def test_privileged_dsn_rejection_runs_dispatcher_in_isolated_repo(self) -> None:
        # Why: the admin identity must be rejected through the same dispatcher path used in CI.
        # Risk: a direct script probe could bypass dispatcher validation and corrupt parent evidence.
        # Contract: ci-v1/rev3/runtime-smoke/privileged-dsn-rejected.
        role_fixtures = json.loads((ROOT / "scripts/ci/runtime-role-fixtures.json").read_text(encoding="utf-8"))
        admin_case = next(case for case in role_fixtures["cases"] if case["id"] == "admin-as-test-dsn")
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            scripts = fixture_root / "scripts/ci"
            for name in ("runtime-smoke.sh", "with-postgres-dsn.py", "runtime-smoke-cases.json"):
                shutil.copy(ROOT / "scripts/ci" / name, scripts / name)
            log = fixture_root / "psql.jsonl"
            psql = fake_go.parent / "psql"
            psql.write_text(
                "#!/usr/bin/env python3\n"
                "import json, os, sys\n"
                "args = sys.argv[1:]\n"
                "query = ' '.join(args)\n"
                "with open(os.environ['CI_FAKE_PSQL_LOG'], 'a', encoding='utf-8') as output:\n"
                "    output.write(json.dumps({'user': os.environ.get('PGUSER'), 'args': args}) + '\\n')\n"
                "if 'SHOW server_version_num' in query: print('180007')\n"
                "elif 'session_user' in query: print(os.environ.get('PGUSER') + '|' + os.environ.get('PGUSER'))\n"
                "elif 'FROM pg_roles' in query: print('true|false|false|false|false|false|false|0')\n"
                "elif 'SELECT value FROM ci_runtime_fixture.fixture' in query: print('ci-runtime-smoke')\n"
                "elif 'SELECT value FROM \\\"ci_fixture_' in query: print('ci-runtime-smoke')\n"
                "elif 'FROM pg_namespace' in query: print('0')\n",
                encoding="utf-8",
            )
            psql.chmod(0o755)
            go_log = fixture_root / "go-commands.log"
            env_log = fixture_root / "env-commands.jsonl"
            env_wrapper = fake_go.parent / "env"
            env_wrapper.write_text(
                "#!/usr/bin/env python3\n"
                "import json, os, sys\n"
                "with open(os.environ['CI_FAKE_ENV_LOG'], 'a', encoding='utf-8') as output:\n"
                "    output.write(json.dumps(sys.argv[1:]) + '\\n')\n"
                "os.execv('/usr/bin/env', ['/usr/bin/env', *sys.argv[1:]])\n",
                encoding="utf-8",
            )
            env_wrapper.chmod(0o755)
            probe_password = "synthetic-probe-value"
            admin_dsn = f"postgresql://personal_os:{probe_password}@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = f"postgresql://personal_os_ci_runtime:{probe_password}@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = admin_dsn
            env["CI_FAKE_PSQL_LOG"] = str(log)
            env["CI_FAKE_GO_LOG"] = str(go_log)
            env["CI_FAKE_ENV_LOG"] = str(env_log)
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            env["CI_ARTIFACTS"] = str(fixture_root / ".ci-evidence")
            result = subprocess.run(
                ["bash", str(scripts / "check.sh"), "runtime-smoke"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            summary = json.loads(
                (fixture_root / ".ci-evidence/runtime-smoke/summary.json").read_text(encoding="utf-8")
            )
            events = [
                json.loads(line)
                for line in (fixture_root / ".ci-evidence/runtime-smoke/events.jsonl").read_text(encoding="utf-8").splitlines()
            ]
            psql_records = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
            go_commands = go_log.read_text(encoding="utf-8").splitlines()
            env_arguments = [json.loads(line) for line in env_log.read_text(encoding="utf-8").splitlines()]
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr + json.dumps(summary) + json.dumps(events) + repr(go_commands))
        self.assertEqual(summary["status"], "pass")
        self.assertEqual(summary["observed_pass_cases"], 8)
        self.assertTrue(
            any(
                record["user"] == admin_case["patch"]["session_user"]
                and "session_user" in " ".join(record["args"])
                for record in psql_records
            ),
            "isolated dispatcher probe must receive ADMIN_DSN as TEST_DSN",
        )
        self.assertEqual(admin_case["expected_exit"], 69)
        self.assertFalse(any(admin_dsn in " ".join(args) for args in env_arguments), repr(env_arguments))
        self.assertFalse(any(probe_password in " ".join(args) for args in env_arguments), repr(env_arguments))
        self.assertEqual(
            go_commands.count("version"),
            4,
            "parent, isolated admin probe, missing-DSN probe, and zero-case probe must run the pinned dispatcher",
        )
        shell_events = [event for event in events if event.get("kind") == "shell_case"]
        self.assertEqual(sum(event.get("action") == "run" for event in shell_events), 8)
        self.assertEqual(sum(event.get("action") == "pass" for event in shell_events), 8)
        self.assertTrue(
            any(event.get("case_id") == "privileged-dsn-rejected" and event.get("action") == "pass" for event in shell_events)
        )

    def test_privileged_role_and_membership_fixtures_reach_runtime_smoke(self) -> None:
        # Why: role-negative fixtures must classify actual runtime-smoke observations, not just JSON fields.
        # Risk: privileged attributes or membership could silently bypass runtime-role checks.
        # Contract: ci-v1/rev3/runtime-role-boundary.
        fixture = json.loads((ROOT / "scripts/ci/runtime-role-fixtures.json").read_text(encoding="utf-8"))
        baseline = fixture["baseline"]
        for case in fixture["cases"]:
            if case["id"] not in {"privileged-role", "membership-forbidden"}:
                continue
            with self.subTest(case=case["id"]), tempfile.TemporaryDirectory() as directory:
                observed = dict(baseline)
                observed.update(case["patch"])
                attrs = [
                    observed["rolcanlogin"],
                    observed["rolsuper"],
                    observed["rolbypassrls"],
                    observed["rolcreatedb"],
                    observed["rolcreaterole"],
                    observed["rolreplication"],
                    observed["rolinherit"],
                    len(observed["memberships"]),
                ]
                attr_record = "|".join(str(value).lower() if isinstance(value, bool) else str(value) for value in attrs)
                fixture_root = Path(directory) / "repo"
                scripts = fixture_root / "scripts/ci"
                scripts.mkdir(parents=True)
                for name in ("runtime-smoke.sh", "evidence.py", "with-postgres-dsn.py", "runtime-smoke-cases.json"):
                    shutil.copy(ROOT / "scripts/ci" / name, scripts / name)
                (scripts / "check.sh").write_text(
                    "#!/usr/bin/env bash\n"
                    "if [[ ${PERSONAL_OS_SMOKE_PROBE:-} == 1 ]]; then exit 69; fi\n"
                    "if [[ $1 == runtime-smoke && -z ${PERSONAL_OS_TEST_DSN:-} ]]; then exit 69; fi\n"
                    "if [[ $1 == unit ]]; then exit 65; fi\n"
                    "exit 0\n",
                    encoding="utf-8",
                )
                (scripts / "check.sh").chmod(0o755)
                workflows = fixture_root / ".github/workflows"
                workflows.mkdir(parents=True)
                (workflows / "go.yaml").write_text("name: go\n", encoding="utf-8")
                (workflows / "ci.yaml").write_text("name: ci\njobs:\n  docs:\n", encoding="utf-8")
                fake_bin = fixture_root / "bin"
                fake_bin.mkdir()
                ready = fake_bin / "pg_isready"
                ready.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
                ready.chmod(0o755)
                log = fixture_root / "psql.jsonl"
                psql = fake_bin / "psql"
                psql.write_text(
                    "#!/usr/bin/env python3\n"
                    "import json, os, sys\n"
                    "args = sys.argv[1:]\n"
                    "query = ' '.join(args)\n"
                    "with open(os.environ['CI_FAKE_PSQL_LOG'], 'a', encoding='utf-8') as output:\n"
                    "    output.write(json.dumps({'user': os.environ.get('PGUSER'), 'args': args}) + '\\n')\n"
                    "if 'session_user' in query: print('personal_os_ci_runtime|personal_os_ci_runtime')\n"
                    "elif 'SHOW server_version_num' in query: print('180007')\n"
                    "elif 'FROM pg_roles' in query: print(os.environ['CI_FAKE_ROLE_ATTRS'])\n",
                    encoding="utf-8",
                )
                psql.chmod(0o755)
                env = os.environ.copy()
                env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
                env["PERSONAL_OS_TEST_DSN"] = "postgresql://personal_os_ci_runtime:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://personal_os:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
                env["CI_FAKE_PSQL_LOG"] = str(log)
                env["CI_FAKE_ROLE_ATTRS"] = attr_record
                capture_path = prepare_private_capture(fixture_root)
                env["PERSONAL_OS_SHELL_EVENTS_FILE"] = str(capture_path)
                result = subprocess.run(
                    ["bash", str(scripts / "runtime-smoke.sh")],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                events = [
                    json.loads(line)
                    for line in capture_path.read_text(encoding="utf-8").splitlines()
                ]
                psql_records = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
            self.assertEqual(result.returncode, case["expected_exit"], result.stdout + result.stderr)
            self.assertEqual(
                [event["action"] for event in events if event["case_id"] == "runtime-role-verified"],
                ["run", "fail"],
            )
            self.assertTrue(any("FROM pg_roles" in " ".join(row["args"]) for row in psql_records))
            self.assertTrue(all(row["user"] == "personal_os_ci_runtime" for row in psql_records))

    def test_postgres_ready_requires_runtime_login_identity(self) -> None:
        # Why: pg_isready only checks server availability, not whether TEST_DSN authenticates as runtime.
        # Risk: an admin-only or unusable runtime connection could be reported as ready.
        # Contract: ci-v1/rev3/runtime-smoke/postgres-ready.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            scripts = fixture_root / "scripts/ci"
            scripts.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/runtime-smoke.sh", scripts / "runtime-smoke.sh")
            shutil.copy(ROOT / "scripts/ci/evidence.py", scripts / "evidence.py")
            shutil.copy(ROOT / "scripts/ci/with-postgres-dsn.py", scripts / "with-postgres-dsn.py")
            (scripts / "check.sh").write_text("#!/bin/sh\nexit 69\n", encoding="utf-8")
            (scripts / "check.sh").chmod(0o755)
            fake_bin = fixture_root / "bin"
            fake_bin.mkdir()
            ready = fake_bin / "pg_isready"
            ready.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            ready.chmod(0o755)
            log = fixture_root / "psql.jsonl"
            psql = fake_bin / "psql"
            psql.write_text(
                "#!/usr/bin/env python3\n"
                "import json, os, sys\n"
                "args = sys.argv[1:]\n"
                "with open(os.environ['CI_FAKE_PSQL_LOG'], 'a', encoding='utf-8') as output:\n"
                "    output.write(json.dumps({'user': os.environ.get('PGUSER'), 'args': args}) + '\\n')\n"
                "if 'session_user' in ' '.join(args): print('personal_os|personal_os')\n",
                encoding="utf-8",
            )
            psql.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = "postgresql://personal_os_ci_runtime:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://personal_os:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env["CI_FAKE_PSQL_LOG"] = str(log)
            capture_path = prepare_private_capture(fixture_root)
            env["PERSONAL_OS_SHELL_EVENTS_FILE"] = str(capture_path)
            result = subprocess.run(
                ["bash", str(scripts / "runtime-smoke.sh")],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            events = [
                json.loads(line)
                for line in capture_path.read_text(encoding="utf-8").splitlines()
            ]
            psql_calls = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
        self.assertEqual(result.returncode, 69)
        self.assertEqual(
            [event["action"] for event in events if event["case_id"] == "postgres-ready"],
            ["run", "fail"],
        )
        self.assertTrue(any("session_user" in " ".join(call["args"]) for call in psql_calls))
        self.assertTrue(all(call["user"] == "personal_os_ci_runtime" for call in psql_calls))

    def test_synthetic_fixture_uses_runtime_dml_and_cleans_up_after_failure(self) -> None:
        # Why: runtime DML must be tested with the restricted identity and admin must only clean up.
        # Risk: admin DML could make the authorization boundary appear to pass.
        # Contract: ci-v1/rev3/runtime-smoke/synthetic-write-read-cleanup.
        for fail_runtime_insert in (False, True):
            with self.subTest(fail_runtime_insert=fail_runtime_insert), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                scripts = fixture_root / "scripts/ci"
                scripts.mkdir(parents=True)
                shutil.copy(ROOT / "scripts/ci/runtime-smoke.sh", scripts / "runtime-smoke.sh")
                shutil.copy(ROOT / "scripts/ci/evidence.py", scripts / "evidence.py")
                shutil.copy(ROOT / "scripts/ci/with-postgres-dsn.py", scripts / "with-postgres-dsn.py")
                shutil.copy(ROOT / "scripts/ci/runtime-smoke-cases.json", scripts / "runtime-smoke-cases.json")
                (scripts / "check.sh").write_text(
                    "#!/usr/bin/env bash\n"
                    "if [[ ${PERSONAL_OS_SMOKE_PROBE:-} == 1 ]]; then exit 69; fi\n"
                    "if [[ $1 == runtime-smoke && -z ${PERSONAL_OS_TEST_DSN:-} ]]; then exit 69; fi\n"
                    "if [[ $1 == unit ]]; then exit 65; fi\n"
                    "exit 0\n",
                    encoding="utf-8",
                )
                (scripts / "check.sh").chmod(0o755)
                (scripts / "dispatcher.py").write_text("", encoding="utf-8")
                (scripts / "tool-pins.json").write_text("{}\n", encoding="utf-8")
                workflows = fixture_root / ".github/workflows"
                workflows.mkdir(parents=True)
                (workflows / "go.yaml").write_text("name: go\n", encoding="utf-8")
                (workflows / "ci.yaml").write_text("name: ci\njobs:\n  docs:\n", encoding="utf-8")
                fake_bin = fixture_root / "bin"
                fake_bin.mkdir()
                pg_isready = fake_bin / "pg_isready"
                pg_isready.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
                pg_isready.chmod(0o755)
                log = fixture_root / "psql.jsonl"
                psql = fake_bin / "psql"
                psql.write_text(
                    "#!/usr/bin/env python3\n"
                    "import json, os, sys\n"
                    "args = sys.argv[1:]\n"
                    "query = ' '.join(args)\n"
                    "record = {'user': os.environ.get('PGUSER'), 'args': args}\n"
                    "with open(os.environ['CI_FAKE_PSQL_LOG'], 'a', encoding='utf-8') as output:\n"
                    "    output.write(json.dumps(record) + '\\n')\n"
                    "if 'SHOW server_version_num' in query: print('180007')\n"
                    "elif 'session_user' in query: print(os.environ.get('PGUSER') + '|' + os.environ.get('PGUSER'))\n"
                    "elif 'FROM pg_roles' in query: print('true|false|false|false|false|false|false|0')\n"
                    "elif 'SELECT value FROM ci_runtime_fixture.fixture' in query: print('ci-runtime-smoke')\n"
                    "elif 'SELECT value FROM \\\"ci_fixture_' in query: print('ci-runtime-smoke')\n"
                    "elif 'FROM pg_namespace' in query: print('0')\n"
                    "if os.environ.get('CI_FAKE_FAIL_SYNTHETIC_INSERT') == '1' and 'INSERT INTO \\\"ci_fixture_' in query: sys.exit(1)\n",
                    encoding="utf-8",
                )
                psql.chmod(0o755)
                env = os.environ.copy()
                env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
                env["PERSONAL_OS_TEST_DSN"] = "postgresql://personal_os_ci_runtime:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://personal_os:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
                env["CI_FAKE_PSQL_LOG"] = str(log)
                private_tmp = fixture_root / "private-tmp"
                private_tmp.mkdir()
                private_tmp.chmod(0o700)
                env["TMPDIR"] = str(private_tmp)
                if fail_runtime_insert:
                    env["CI_FAKE_FAIL_SYNTHETIC_INSERT"] = "1"
                result = subprocess.run(
                    ["bash", str(scripts / "runtime-smoke.sh")],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertTrue(log.exists(), f"exit={result.returncode} stderr={result.stderr!r}")
                records = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
                fixture_dml = [
                    record
                    for record in records
                    if any(
                        phrase in " ".join(record["args"])
                        for phrase in ('INSERT INTO "ci_fixture_', 'SELECT value FROM "ci_fixture_')
                    )
                ]
                self.assertEqual(
                    [record["user"] for record in fixture_dml],
                    ["personal_os_ci_runtime"] if fail_runtime_insert else ["personal_os_ci_runtime"] * 2,
                    json.dumps(records) + result.stdout + result.stderr,
                )
                admin_cleanup = [
                    record
                    for record in records
                    if 'DROP SCHEMA' in " ".join(record["args"]) and '"ci_fixture_' in " ".join(record["args"])
                ]
                self.assertTrue(admin_cleanup)
                self.assertTrue(all(record["user"] == "personal_os" for record in admin_cleanup))
                absent_checks = [record for record in records if "FROM pg_namespace" in " ".join(record["args"])]
                if fail_runtime_insert:
                    self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                    self.assertTrue(absent_checks)
                else:
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertTrue(absent_checks)

    def test_adopted_fixture_bytes_and_additive_role_reference_are_preserved(self) -> None:
        # Why: accepted classifier inputs must remain byte-identical while new role negatives are additive.
        # Risk: silently repinning a changed reference could hide lost baseline coverage.
        # Contract: ci-v1/validation_fixtures.reference_sha256 and role_reference.
        fixture_bytes = (ROOT / "scripts/ci/dispatcher-fixtures.json").read_bytes()
        self.assertEqual(hashlib.sha256(fixture_bytes).hexdigest(), ADOPTED_FIXTURE_SHA256)
        fixture = json.loads(fixture_bytes)
        self.assertEqual(len(fixture["cases"]), 20)
        self.assertEqual(len(fixture["runtime_role_fixtures"]["cases"]), 26)

        added = json.loads((ROOT / "scripts/ci/runtime-role-fixtures.json").read_text(encoding="utf-8"))
        self.assertEqual(
            added["reference"],
            {
                "file": "dispatcher-fixtures.json",
                "pointer": "/runtime_role_fixtures",
                "sha256": ADOPTED_FIXTURE_SHA256,
            },
        )
        referenced_ids = {case["id"] for case in fixture["runtime_role_fixtures"]["cases"]}
        added_ids = {case["id"] for case in added["cases"]}
        self.assertTrue({"admin-as-test-dsn", "membership-forbidden"} <= referenced_ids & added_ids)

    def test_contract_fixtures_match_real_dispatcher_subprocesses(self) -> None:
        # Why: reference classifications must also hold at the shell/Go process boundary.
        # Risk: a classifier-only test could pass while CI incorrectly accepts incomplete runs.
        # Contract: ci-v1/dispatcher-fixtures.
        fixtures_path = ROOT / "scripts/ci/dispatcher-fixtures.json"
        fixture_bytes = fixtures_path.read_bytes()
        self.assertEqual(hashlib.sha256(fixture_bytes).hexdigest(), FIXTURE_SHA256)
        fixtures = json.loads(fixture_bytes)
        self.assertEqual(len(fixtures["cases"]), 20)
        for case in fixtures["cases"]:
            with self.subTest(case=case["id"]), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fixture_root.mkdir()
                patch = case["patch"]
                expected_rows = None
                if "expected" in patch:
                    expected_rows = [
                        {
                            "package": item.split("::", 1)[0],
                            "test": item.split("::", 1)[1],
                            "why": "Prevent loss of persisted fixture values.",
                            "risk": "Durable workflows can lose state.",
                            "contract": "ci-v1/result-validation",
                        }
                        for item in patch["expected"]
                    ]
                fake_go = prepare_fixture_root(fixture_root, expected_rows)
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:fixturepw-7f3c9a@127.0.0.1/fixture"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:fixturepw-7f3c9a@127.0.0.1/fixture"
                env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
                env["CI_FAKE_GO_EXIT"] = str(patch.get("command_exit", 0))
                if "events" in patch:
                    events = patch["events"]
                    if not any(
                        isinstance(event, dict) and event.get("Action") == "start"
                        for event in events
                    ):
                        packages = {
                            item["package"]
                            for item in (expected_rows or [{"package": "fixture/persistence"}])
                        }
                        events = [
                            {"Action": "start", "Package": package}
                            for package in sorted(packages)
                        ] + events
                    events = [
                        {**event, "Time": event.get("Time", GO_JSON_TIMESTAMP)}
                        if isinstance(event, dict)
                        else event
                        for event in events
                    ]
                    (fixture_root / "fake-events.jsonl").write_text(
                        "".join(json.dumps(event) + "\n" for event in events),
                        encoding="utf-8",
                    )
                if patch.get("valid_jsonl") is False:
                    (fixture_root / "fake-events.jsonl").write_text('{"Action":\n', encoding="utf-8")
                if patch.get("dsn_present") is False:
                    env.pop("PERSONAL_OS_TEST_DSN", None)
                if patch.get("db_ready") is False:
                    env["CI_FAKE_DB_READY"] = "0"
                if patch.get("tool_verified") is False:
                    fake_go.write_text(fake_go.read_text(encoding="utf-8") + "# changed bytes\n", encoding="utf-8")
                if patch.get("timed_out") is True:
                    env["CI_FAKE_GO_EXIT"] = "124"
                suite = patch.get("suite", "storage")
                if case["id"] == "unknown-suite":
                    arguments = ["not-a-suite"]
                elif case["id"] == "invalid-poc-id":
                    arguments = ["poc", "not-allowed"]
                elif case["id"] == "missing-module":
                    (fixture_root / "experiments/data").mkdir(parents=True)
                    arguments = ["poc", "data"]
                elif suite == "strict-wave1":
                    if case["id"] == "missing-strict-suite":
                        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
                        manifest = {
                            "schema_version": 1,
                            "required_suites": dispatcher["STRICT_REQUIRED_SUITES"],
                            "required_pocs": dispatcher["POCS"],
                            "cases": [{"suite": "unit", "package": "fixture/internal/archtest", "test": "TestPlaceholder"}],
                            "producer_contract_sha256": {"fixture": "0" * 64},
                        }
                        wave1 = fixture_root / "tests/walking_skeleton/wave1.json"
                        wave1.parent.mkdir(parents=True, exist_ok=True)
                        wave1.write_text(json.dumps(manifest), encoding="utf-8")
                    arguments = ["strict-wave1"]
                else:
                    arguments = [suite]
                result = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), *arguments],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(
                    result.returncode,
                    case["expected_exit"],
                    result.stdout + result.stderr,
                )
                if case["id"] == "missing-strict-suite":
                    self.assertIn("E_STRICT_INPUTS_MISSING", result.stderr)

    def test_go_json_event_protocol_is_fail_closed(self) -> None:
        # Why: the accepted Go test transcript must be an ordered, complete protocol.
        # Risk: malformed or unrelated events could make CI report false-green results.
        # Contract: ci-v1/result-validation/go-test-jsonl.
        package = "fixture/persistence"
        test = "TestRoundTrip"
        valid_events = [
            {"Action": "start", "Package": package},
            {"Action": "run", "Package": package, "Test": test},
            {"Action": "output", "Package": package, "Test": test, "Output": "test output"},
            {"Action": "pause", "Package": package, "Test": test},
            {"Action": "cont", "Package": package, "Test": test},
            {"Action": "pass", "Package": package, "Test": test},
            {"Action": "output", "Package": package, "Output": "PASS"},
            {"Action": "pass", "Package": package},
        ]
        missing_continue = valid_events[:4] + valid_events[5:]
        continue_after_terminal = valid_events[:3] + [
            valid_events[5],
            valid_events[4],
        ] + valid_events[6:]
        duplicate_continue = valid_events[:5] + [valid_events[4]] + valid_events[5:]
        package_terminal_with_unresolved_pause = valid_events[:4] + [valid_events[-1]]

        def run_events(
            events: list[dict], include_time: bool = True
        ) -> subprocess.CompletedProcess[str]:
            if include_time:
                events = [
                    {
                        **event,
                        "Time": event.get("Time", GO_JSON_TIMESTAMP),
                    }
                    if isinstance(event, dict)
                    and event.get("Action") not in {"build-output", "build-fail"}
                    else event
                    for event in events
                ]
            with tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(fixture_root, None)
                event_path = fixture_root / "fake-events.jsonl"
                event_path.write_text(
                    "".join(json.dumps(event) + chr(10) for event in events),
                    encoding="utf-8",
                )
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
                env["CI_FAKE_EVENTS"] = str(event_path)
                return subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )

        self.assertEqual(run_events(valid_events).returncode, 0)
        invalid_streams = {
            "unknown action": valid_events[:2] + [
                {"Action": "mystery", "Package": package, "Test": test}
            ] + valid_events[2:],
            "build output without import path": valid_events[:1]
            + [{"Action": "build-output", "Output": "compiler output"}]
            + valid_events[1:],
            "test event with import path": valid_events[:2]
            + [
                {
                    "Action": "output",
                    "Package": package,
                    "Test": test,
                    "Output": "test output",
                    "ImportPath": package,
                }
            ]
            + valid_events[2:],
            "unreferenced build failure": valid_events[:1]
            + [{"Action": "build-fail", "ImportPath": "fixture/unrelated"}]
            + valid_events[1:],
            "package references unknown build failure": valid_events[:-1]
            + [
                {
                    "Action": "fail",
                    "Package": package,
                    "FailedBuild": "fixture/unrelated",
                }
            ],
            "unexpected test": valid_events[:2] + [
                {"Action": "output", "Package": package, "Test": "TestUnexpected", "Output": "x"}
            ] + valid_events[2:],
            "unexpected package": valid_events[:2] + [
                {"Action": "output", "Package": "fixture/other", "Output": "x"}
            ] + valid_events[2:],
            "duplicate run": valid_events[:2] + [valid_events[1]] + valid_events[2:],
            "duplicate test terminal": valid_events[:6] + [valid_events[5]] + valid_events[6:],
            "duplicate package terminal": valid_events + [valid_events[-1]],
            "missing package start": valid_events[1:],
            "package start after first event": valid_events[1:2] + valid_events[:1] + valid_events[2:],
            "malformed timestamp": [
                {**valid_events[0], "Time": "not-a-timestamp"},
                *valid_events[1:],
            ],
            "missing timestamp": valid_events,
            "non-finite elapsed": valid_events[:5]
            + [{**valid_events[5], "Elapsed": float("nan")}]
            + valid_events[6:],
            "negative elapsed": valid_events[:5]
            + [{**valid_events[5], "Elapsed": -0.1}]
            + valid_events[6:],
            "attribute with non-string key": valid_events[:2] + [
                {"Action": "attr", "Package": package, "Test": test, "Key": 7, "Value": "probe"}
            ] + valid_events[2:],
            "terminal before run": valid_events[:1] + [valid_events[5]] + valid_events[1:5] + valid_events[6:],
            "missing continue before test terminal": missing_continue,
            "continue after test terminal": continue_after_terminal,
            "duplicate continue": duplicate_continue,
            "package terminal with unresolved pause": package_terminal_with_unresolved_pause,
            "missing test terminal": valid_events[:5] + valid_events[6:],
            "missing package terminal": valid_events[:-1],
            "output without payload": valid_events[:2] + [
                {"Action": "output", "Package": package, "Test": test}
            ] + valid_events[3:],
            "event without package": valid_events[:2] + [
                {"Action": "output", "Test": test, "Output": "orphan"}
            ] + valid_events[3:],
        }
        for case, events in invalid_streams.items():
            with self.subTest(case=case):
                result = run_events(events, include_time=case != "missing timestamp")
                self.assertEqual(result.returncode, 65, result.stdout + result.stderr)

    def test_go_json_output_redacts_synthetic_password_in_returned_and_saved_events(self) -> None:
        # Why: Go output events and uploaded JSONL must not expose the CI password.
        # Risk: test logs can persist credentials even when the complete DSN is absent.
        # Contract: ci-v1/rev3/runtime-role-bootstrap credentials.
        package = "fixture/persistence"
        test = "TestRoundTrip"
        password = "ci-only-synthetic"
        encoded_password = "ci%2Donly%2Dsynthetic"
        output = f"password={password} encoded={encoded_password}"
        events = [
            {"Action": "start", "Package": package, "Time": GO_JSON_TIMESTAMP},
            {"Action": "run", "Package": package, "Test": test, "Time": GO_JSON_TIMESTAMP},
            {
                "Action": "output",
                "Package": package,
                "Test": test,
                "Output": output,
                "Time": GO_JSON_TIMESTAMP,
            },
            {
                "Action": "pass",
                "Package": package,
                "Test": test,
                "Elapsed": 0.1,
                "Time": GO_JSON_TIMESTAMP,
            },
            {"Action": "pass", "Package": package, "Elapsed": 0.1, "Time": GO_JSON_TIMESTAMP},
        ]
        env = os.environ.copy()
        env["PERSONAL_OS_CI_SYNTHETIC_PASSWORD"] = password
        env["PERSONAL_OS_TEST_DSN"] = f"postgresql://fixture:{encoded_password}@localhost/fixture"
        env["PERSONAL_OS_TEST_ADMIN_DSN"] = f"postgresql://admin:{encoded_password}@localhost/fixture"
        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        returned_events, _, _, problems = dispatcher["validate_events"](
            "".join(json.dumps(event) + "\n" for event in events),
            {(package, test)},
            env,
        )
        returned_output = next(event["Output"] for event in returned_events if event["Action"] == "output")
        self.assertEqual(problems, [])
        self.assertNotIn(password, returned_output)
        self.assertNotIn(encoded_password, returned_output)

        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            event_path = fixture_root / "fake-events.jsonl"
            event_path.write_text("".join(json.dumps(event) + "\n" for event in events), encoding="utf-8")
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_EVENTS"] = str(event_path)
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            evidence = (fixture_root / ".ci-evidence/storage/events.jsonl").read_text(encoding="utf-8")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        for value in (password, encoded_password):
            self.assertNotIn(value, evidence)
            self.assertNotIn(value, result.stdout + result.stderr)

    def test_go_bench_action_terminates_a_benchmark_not_a_package(self) -> None:
        # Why: Go 1.27.4 test2json defines bench as a benchmark report action.
        # Risk: treating it as a package terminal can hide a missing package result.
        # Contract: ci-v1/result-validation/go-test-jsonl.
        package = "fixture/persistence"
        benchmark = "BenchmarkSample-8"
        events = [
            {"Action": "start", "Package": package},
            {"Action": "output", "Package": package, "Output": "goos: linux"},
            {
                "Action": "output",
                "Package": package,
                "Test": benchmark,
                "Output": "--- BENCH: BenchmarkSample-8",
                "OutputType": "frame",
            },
            {
                "Action": "output",
                "Package": package,
                "Test": benchmark,
                "Output": "benchmark diagnostic",
            },
            {"Action": "bench", "Package": package, "Test": benchmark},
            {"Action": "output", "Package": package, "Output": "PASS", "OutputType": "frame"},
            {"Action": "pass", "Package": package},
        ]
        events = [{**event, "Time": GO_JSON_TIMESTAMP} for event in events]
        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        parsed, passed, package_passes, problems = dispatcher["validate_events"](
            "".join(json.dumps(event) + "\n" for event in events),
            {(package, benchmark)},
            {},
        )
        self.assertEqual([event["Action"] for event in parsed], [event["Action"] for event in events])
        self.assertEqual((passed, package_passes, problems), (0, 1, []))

    def test_real_go_json_build_failure_is_a_test_failure_not_invalid_jsonl(self) -> None:
        # Why: compiler failures are valid build events in the Go test JSON stream.
        # Risk: rejecting them as malformed JSONL hides the actual package failure.
        # Contract: ci-v1/result-validation/go-test-jsonl.
        go = shutil.which("go")
        if go is None:
            self.fail("Go must be on PATH for the CI JSONL compatibility test")
        package = "fixture/go-json-build-failure"
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory)
            (fixture_root / "go.mod").write_text(
                f"module {package}\n\ngo 1.27.4\n", encoding="utf-8"
            )
            (fixture_root / "build_test.go").write_text(
                "package probe\n\n"
                'import "testing"\n\n'
                "func TestBuildFailure(t *testing.T) { unresolvedName() }\n",
                encoding="utf-8",
            )
            result = subprocess.run(
                [go, "test", "-json", "-count=1", "./..."],
                cwd=fixture_root,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        events, passed, package_passes, problems = dispatcher["validate_events"](
            result.stdout, {(package, "TestBuildFailure")}, {}
        )
        self.assertTrue({"build-output", "build-fail"} <= {event["Action"] for event in events})
        package_failure = next(
            event
            for event in events
            if event["Action"] == "fail" and event.get("Package") == package
        )
        self.assertEqual(package_failure["FailedBuild"], f"{package} [{package}.test]")
        self.assertEqual((passed, package_passes, problems), (0, 0, ["failed test"]))

    def test_real_go_json_output_with_parallel_tests_is_accepted(self) -> None:
        # Why: protocol strictness must preserve actual Go 1.27.4 test2json output.
        # Risk: rejecting output or parallel pause/continue events breaks CI for valid tests.
        # Contract: ci-v1/result-validation/go-test-jsonl.
        go = shutil.which("go")
        if go is None:
            self.fail("Go must be on PATH for the CI JSONL compatibility test")
        package = "fixture/go-json-probe"
        sub_package = f"{package}/sub"
        expected = {
            (package, "TestOutput"),
            (package, "TestParallel"),
            (package, "TestSkipped"),
            (sub_package, "TestSub"),
        }
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory)
            (fixture_root / "go.mod").write_text(
                "module fixture/go-json-probe\n\ngo 1.27.4\n", encoding="utf-8"
            )
            (fixture_root / "probe_test.go").write_text(
                """package probe

import "testing"

// Why: emit regular test2json output.
// Risk: strict event validation could reject valid test streams.
// Contract: ci-v1/result-validation/go-test-jsonl.
func TestOutput(t *testing.T) {
	t.Attr("protocol", "probe")
	t.Log("output event")
}

// Why: exercise parallel pause and continue actions.
// Risk: strict ordering checks could reject valid concurrency.
// Contract: ci-v1/result-validation/go-test-jsonl.
func TestParallel(t *testing.T) { t.Parallel(); t.Log("parallel event") }

// Why: identify valid skip terminals with elapsed values.
// Risk: valid Go skip events could be misclassified as malformed.
// Contract: ci-v1/result-validation/go-test-jsonl.
func TestSkipped(t *testing.T) { t.Skip("synthetic skip") }
""",
                encoding="utf-8",
            )
            sub_dir = fixture_root / "sub"
            sub_dir.mkdir()
            (sub_dir / "probe_test.go").write_text(
                "package sub\n\n"
                "import \"testing\"\n\n"
                "// Why: emit a second package in the same JSON stream.\n"
                "// Risk: package start/terminal boundaries could be mis-associated.\n"
                "// Contract: ci-v1/result-validation/go-test-jsonl.\n"
                "func TestSub(t *testing.T) { t.Log(\"subpackage output\") }\n",
                encoding="utf-8",
            )
            result = subprocess.run(
                [
                    go,
                    "test",
                    "-json",
                    "-race",
                    "-shuffle=on",
                    "-count=1",
                    "-run",
                    "^(TestOutput|TestParallel|TestSkipped|TestSub)$",
                    "-parallel=2",
                    "./...",
                ],
                cwd=fixture_root,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        events, passed, package_passes, problems = dispatcher["validate_events"](
            result.stdout, expected, {}
        )
        self.assertEqual((passed, package_passes, problems), (3, 2, ["skipped test"]))
        self.assertEqual(
            {event["Package"] for event in events if event["Action"] == "start"},
            {package, sub_package},
        )
        self.assertTrue({"output", "pause", "cont", "skip", "attr"} <= {event["Action"] for event in events})

    def test_unit_runs_the_discovered_architecture_tests(self) -> None:
        # Why: root unit CI must execute tests rather than report an empty pass.
        # Risk: architecture and Test Intent regressions could reach the merge gate.
        # Contract: ci-v1/unit.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            (fixture_root / "scripts").mkdir(parents=True)
            shutil.copytree(ROOT / "scripts/ci", fixture_root / "scripts/ci")
            shutil.copytree(ROOT / ".github/workflows", fixture_root / ".github/workflows")
            (fixture_root / "go.mod").write_text(
                "module fixture/root\n\ngo 1.27.4\n", encoding="utf-8"
            )
            suite_dir = fixture_root / "tests/persistence"
            suite_dir.mkdir(parents=True)
            shutil.copytree(ROOT / "internal/archtest", fixture_root / "internal/archtest")
            (suite_dir / "persistence_test.go").write_text(
                "package persistence\n\n"
                "import \"testing\"\n\n"
                "// Why: round trips preserve persisted fixture values.\n"
                "// Risk: lost values break durable workflows.\n"
                "func TestRoundTrip(t *testing.T) {}\n",
                encoding="utf-8",
            )
            env = os.environ.copy()
            env["PATH"] = (
                "/opt/data/work/personal-os-notes/wave1/D-env/sources/go/bin"
                + os.pathsep
                + env["PATH"]
            )
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "unit"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_unpinned_workflow_action_is_rejected_before_running_unit(self) -> None:
        # Why: a workflow must execute only the accepted action revisions and runner contract.
        # Risk: an unreviewed action or mutable runner could bypass the adopted checks.
        # Contract: ci-v1/workflow-pins.
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            shutil.copytree(ROOT / "scripts/ci", fixture / "scripts/ci")
            shutil.copytree(ROOT / ".github/workflows", fixture / ".github/workflows")
            workflow = fixture / ".github/workflows/go.yaml"
            content = workflow.read_text(encoding="utf-8")
            workflow.write_text(
                content.replace(
                    "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
                    "actions/checkout@0000000000000000000000000000000000000000",
                ),
                encoding="utf-8",
            )
            env = os.environ.copy()
            result = subprocess.run(
                ["bash", str(fixture / "scripts/ci/check.sh"), "unit"],
                cwd=fixture,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 69, result.stdout + result.stderr)
        self.assertEqual(result.stderr.strip(), "E_PIN_UNAVAILABLE")

    def test_workflow_requires_the_pinned_syft_installer(self) -> None:
        # Why: the CI job must expose the verified tool before running the dispatcher.
        # Risk: a missing setup step leaves DA-008 unverified while the job continues.
        # Contract: ci-v1/workflow-pins.
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            shutil.copytree(ROOT / "scripts/ci", fixture / "scripts/ci")
            shutil.copytree(ROOT / ".github/workflows", fixture / ".github/workflows")
            workflow = fixture / ".github/workflows/go.yaml"
            content = workflow.read_text(encoding="utf-8")
            content = content.replace(
                "      - name: Install pinned Syft\n        run: bash scripts/ci/install-syft.sh\n",
                "",
            )
            workflow.write_text(content, encoding="utf-8")
            result = subprocess.run(
                ["bash", str(fixture / "scripts/ci/check.sh"), "unit"],
                cwd=fixture,
                env=os.environ.copy(),
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 69, result.stdout + result.stderr)
        self.assertEqual(result.stderr.strip(), "E_PIN_UNAVAILABLE")

    def test_workflow_requires_the_pinned_go_licenses_installer(self) -> None:
        # Why: license checks must not run without the reviewed detector in PATH.
        # Risk: a missing setup step could make the required check unavailable.
        # Contract: ci-v1/workflow-pins.
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            fake_go = prepare_fixture_root(fixture, None)
            workflow = fixture / ".github/workflows/go.yaml"
            content = workflow.read_text(encoding="utf-8")
            content = content.replace(
                "      - name: Install pinned go-licenses\n        run: bash tools/licensing/install.sh\n",
                "",
            )
            workflow.write_text(content, encoding="utf-8")
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            result = subprocess.run(
                ["bash", str(fixture / "scripts/ci/check.sh"), "unit"],
                cwd=fixture,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 69, result.stdout + result.stderr)
        self.assertEqual(result.stderr.strip(), "E_PIN_UNAVAILABLE")

    def test_syft_installer_verifies_both_hashes_before_exposing_the_binary(self) -> None:
        # Why: only the reviewed Syft archive and executable may enter the CI PATH.
        # Risk: an unverified download could execute during dependency inspection.
        # Contract: ci-v1/tool-pin; archive and executable hashes must match.
        with tempfile.TemporaryDirectory() as directory:
            temporary = Path(directory)
            fixture_root = temporary / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            fake_bin = fake_go.parent
            binary = b"#!/bin/sh\nprintf executed > \"$CI_SYFT_EXECUTED\"\n"
            license_text = b"Apache License\nVersion 2.0\n"
            archive_path = temporary / "syft.tar.gz"
            with tarfile.open(archive_path, "w:gz") as archive:
                for name, content, mode in (
                    ("syft", binary, 0o755),
                    ("LICENSE", license_text, 0o644),
                ):
                    member = tarfile.TarInfo(name)
                    member.size = len(content)
                    member.mode = mode
                    archive.addfile(member, io.BytesIO(content))

            pins_path = fixture_root / "scripts/ci/tool-pins.json"
            pins = json.loads(pins_path.read_text(encoding="utf-8"))
            pins["syft"]["archive_sha256"] = hashlib.sha256(archive_path.read_bytes()).hexdigest()
            pins["syft"]["binary_sha256"] = hashlib.sha256(binary).hexdigest()
            pins_path.write_text(json.dumps(pins), encoding="utf-8")

            curl = fake_bin / "curl"
            curl.write_text(
                "#!/usr/bin/env python3\n"
                "import os, shutil, sys\n"
                "shutil.copyfile(os.environ['CI_FAKE_SYFT_ARCHIVE'], sys.argv[sys.argv.index('--output') + 1])\n",
                encoding="utf-8",
            )
            curl.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            env["CI_FAKE_SYFT_ARCHIVE"] = str(archive_path)
            env["CI_SYFT_EXECUTED"] = str(temporary / "syft-executed")
            env["RUNNER_TEMP"] = str(temporary / "runner-temp")
            Path(env["RUNNER_TEMP"]).mkdir()
            env["GITHUB_PATH"] = str(temporary / "github-path")
            Path(env["GITHUB_PATH"]).write_text("", encoding="utf-8")
            installer = fixture_root / "scripts/ci/install-syft.sh"

            installed = subprocess.run(
                ["bash", str(installer)],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            install_dir = Path(env["RUNNER_TEMP"]) / "syft-v1.57.2"
            self.assertEqual(installed.returncode, 0, installed.stdout + installed.stderr)
            self.assertEqual((install_dir / "syft").read_bytes(), binary)
            self.assertEqual((install_dir / "LICENSE").read_bytes(), license_text)
            self.assertEqual(Path(env["GITHUB_PATH"]).read_text().strip(), str(install_dir))
            self.assertFalse(Path(env["CI_SYFT_EXECUTED"]).exists())

            pins["syft"]["binary_sha256"] = "0" * 64
            pins_path.write_text(json.dumps(pins), encoding="utf-8")
            env["RUNNER_TEMP"] = str(temporary / "runner-temp-bad-binary")
            Path(env["RUNNER_TEMP"]).mkdir()
            env["GITHUB_PATH"] = str(temporary / "github-path-bad-binary")
            Path(env["GITHUB_PATH"]).write_text("", encoding="utf-8")
            rejected = subprocess.run(
                ["bash", str(installer)],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(rejected.returncode, 69, rejected.stdout + rejected.stderr)
            self.assertEqual(rejected.stderr.strip(), "E_SYFT_BINARY_HASH")
            self.assertEqual(Path(env["GITHUB_PATH"]).read_text(), "")
            self.assertFalse((Path(env["RUNNER_TEMP"]) / "syft-v1.57.2" / "syft").exists())
            self.assertFalse(Path(env["CI_SYFT_EXECUTED"]).exists())

            pins["syft"]["archive_sha256"] = "0" * 64
            pins["syft"]["binary_sha256"] = hashlib.sha256(binary).hexdigest()
            pins_path.write_text(json.dumps(pins), encoding="utf-8")
            env["RUNNER_TEMP"] = str(temporary / "runner-temp-bad-archive")
            Path(env["RUNNER_TEMP"]).mkdir()
            env["GITHUB_PATH"] = str(temporary / "github-path-bad-archive")
            Path(env["GITHUB_PATH"]).write_text("", encoding="utf-8")
            rejected = subprocess.run(
                ["bash", str(installer)],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(rejected.returncode, 69, rejected.stdout + rejected.stderr)
            self.assertEqual(rejected.stderr.strip(), "E_SYFT_ARCHIVE_HASH")
            self.assertEqual(Path(env["GITHUB_PATH"]).read_text(), "")
            self.assertFalse(Path(env["CI_SYFT_EXECUTED"]).exists())

    def test_pin_manifest_exact_keys(self) -> None:
        # Why: pin input is a boundary and must not accept extension fields or malformed leaves.
        # Risk: unreviewed pin changes could alter tools or public inventory evidence.
        # Contract: ci-v1/pins_json; syntax/schema is 65, valid pin drift is 69.
        source_pin_path = ROOT / "scripts/ci/tool-pins.json"
        source_pin_sha256 = hashlib.sha256(source_pin_path.read_bytes()).hexdigest()
        cases: list[tuple[str, Callable[[dict[str, Any]], None], int]] = []
        cases.append(("top_unknown", lambda pins: pins.update({"unknown": "sentinel"}), 65))
        cases.append(("artifact_unknown", lambda pins: pins["verified_artifacts"][0].update({"unknown": "sentinel"}), 65))
        for section in ("go", "atlas", "sqlc", "dbos", "golangci_lint", "syft", "go_licenses", "postgres", "actions"):
            cases.append((f"{section}_unknown", lambda pins, key=section: pins[key].update({"unknown": "sentinel"}), 65))
        cases.extend(
            [
                ("schema_bool", lambda pins: pins.update({"schema_version": True}), 65),
                ("section_type", lambda pins: pins.update({"go": []}), 65),
                ("go_licenses_section_type", lambda pins: pins.update({"go_licenses": []}), 65),
                ("leaf_type", lambda pins: pins["go"].update({"version": 127}), 65),
                ("artifact_type", lambda pins: pins["verified_artifacts"][0].update({"sha256": 127}), 65),
                ("malformed_hash", lambda pins: pins["go"].update({"binary_sha256": "not-a-digest"}), 65),
                ("malformed_syft_hash", lambda pins: pins["syft"].update({"binary_sha256": "not-a-digest"}), 65),
                ("malformed_go_licenses_hash", lambda pins: pins["go_licenses"].update({"zip_sha256": "not-a-digest"}), 65),
                ("syft_archive_hash_drift", lambda pins: pins["syft"].update({"archive_sha256": "0" * 64}), 69),
                ("syft_binary_hash_drift", lambda pins: pins["syft"].update({"binary_sha256": "0" * 64}), 69),
                ("syft_version_drift", lambda pins: pins["syft"].update({"version": "v1.57.3"}), 69),
                ("known_pin_drift", lambda pins: pins["go"].update({"version": "1.27.5"}), 69),
            ]
        )
        duplicate_json = [
            ("duplicate_top", '"schema_version": 1,', '"schema_version": 1,"schema_version": 1,'),
            ("duplicate_section", '"version": "1.27.4"', '"version": "1.27.4","version": "1.27.4"'),
            ("duplicate_artifact", '"name": "go-official-linux-amd64"', '"name": "go-official-linux-amd64","name": "go-official-linux-amd64"'),
        ]

        for name, mutate, expected_exit in cases:
            with self.subTest(case=name), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(fixture_root, None)
                pin_path = fixture_root / "scripts/ci/tool-pins.json"
                pins = json.loads(pin_path.read_text(encoding="utf-8"))
                mutate(pins)
                pin_path.write_text(json.dumps(pins), encoding="utf-8")
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                result = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "unit"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(result.returncode, expected_exit, result.stdout + result.stderr)

        for name, old, replacement in duplicate_json:
            with self.subTest(case=name), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(fixture_root, None)
                pin_path = fixture_root / "scripts/ci/tool-pins.json"
                text = pin_path.read_text(encoding="utf-8")
                self.assertIn(old, text)
                pin_path.write_text(text.replace(old, replacement, 1), encoding="utf-8")
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                result = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "unit"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(result.returncode, 65, result.stdout + result.stderr)

        self.assertEqual(hashlib.sha256(source_pin_path.read_bytes()).hexdigest(), source_pin_sha256)

    def test_workflow_and_runtime_role_share_the_synthetic_password(self) -> None:
        # Why: PostgreSQL service, runtime role, and both DSNs need the same disposable credential.
        # Risk: placeholder or drifted credentials make CI fail or validate a different identity.
        # Contract: ci-v1/rev3/runtime-role-bootstrap credentials.
        workflow = (ROOT / ".github/workflows/go.yaml").read_text(encoding="utf-8")
        password_env = "PERSONAL_OS_CI_SYNTHETIC_PASSWORD"
        self.assertEqual(workflow.count("ci-only-synthetic"), 1)
        self.assertIn(f"{password_env}: ci-only-synthetic", workflow)
        self.assertIn(
            f"POSTGRES_PASSWORD: ${{{{ env.{password_env} }}}}", workflow
        )
        self.assertIn(
            f"PERSONAL_OS_TEST_DSN: postgresql://personal_os_ci_runtime:${{{{ env.{password_env} }}}}@127.0.0.1:5432/personal_os_ci?sslmode=disable",
            workflow,
        )
        self.assertIn(
            f"PERSONAL_OS_TEST_ADMIN_DSN: postgresql://personal_os:${{{{ env.{password_env} }}}}@127.0.0.1:5432/personal_os_ci?sslmode=disable",
            workflow,
        )
        bootstrap = (ROOT / "scripts/ci/bootstrap-postgres.sh").read_text(
            encoding="utf-8"
        )
        self.assertIn(f"\\getenv runtime_password {password_env}", bootstrap)
        self.assertIn("PASSWORD :'runtime_password'", bootstrap)

        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            command = fixture / "inspect-env"
            command.write_text(
                "#!/usr/bin/env python3\n"
                "import json, os, sys\n"
                "print(json.dumps({'password_matches': os.environ.get('PGPASSWORD') == os.environ.get('CI_EXPECTED_PASSWORD'), 'args': sys.argv[1:]}))\n",
                encoding="utf-8",
            )
            command.chmod(0o755)
            env = os.environ.copy()
            env["PERSONAL_OS_CI_SYNTHETIC_PASSWORD"] = "ci-only-synthetic"
            env["CI_EXPECTED_PASSWORD"] = "ci-only-synthetic"
            env["PERSONAL_OS_TEST_DSN"] = (
                "postgresql://personal_os_ci_runtime:ci-only-synthetic@"
                "127.0.0.1:5432/personal_os_ci?sslmode=disable"
            )
            result = subprocess.run(
                [
                    "python3",
                    str(ROOT / "scripts/ci/with-postgres-dsn.py"),
                    "PERSONAL_OS_TEST_DSN",
                    str(command),
                ],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(json.loads(result.stdout), {"password_matches": True, "args": []})
        self.assertNotIn("ci-only-synthetic", result.stdout + result.stderr)

    def test_workflow_rejects_a_postgres_dsn_that_does_not_match_its_service(self) -> None:
        # Why: CI must connect to the disposable database created by its pinned service.
        # Risk: a placeholder or mismatched password makes every DB-required suite fail or target the wrong service.
        # Contract: ci-v1/ordinary-ci.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            workflow = fixture_root / ".github/workflows/go.yaml"
            text = workflow.read_text(encoding="utf-8")
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:fixturepw-7f3c9a@localhost:5432/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:fixturepw-7f3c9a@localhost:5432/fixture"
            valid = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(valid.returncode, 0, valid.stdout + valid.stderr)
            text = text.replace(
                "PERSONAL_OS_TEST_DSN: postgresql://personal_os_ci_runtime:${{ env.PERSONAL_OS_CI_SYNTHETIC_PASSWORD }}@",
                "PERSONAL_OS_TEST_DSN: postgresql://personal_os_ci_runtime:${{ env.WRONG_PASSWORD }}@",
            )
            workflow.write_text(text, encoding="utf-8")
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 69, result.stdout + result.stderr)
        self.assertEqual(result.stderr.strip(), "E_PIN_UNAVAILABLE")

    def test_superseded_contract_digests_are_rejected_before_running_unit(self) -> None:
        # Why: only the currently adopted contract identity may authorize a pin manifest.
        # Risk: a superseded identity could silently authorize expanded CI pins.
        # Contract: ci-v1 rev4 exact digest; old identities must not invoke Go or Syft.
        for revision, digest in (
            ("rev3", "8df0c9f801a70b4a7933b38059d4a42cda26d5ff2e7372e072734e21176a9c2d"),
            ("rev2", "49a2de9a2f4bc976026c6ceea40deb9bd7b6b8d692704ed09bac18752c78907d"),
        ):
            with self.subTest(revision=revision):
                with tempfile.TemporaryDirectory() as directory:
                    fixture = Path(directory)
                    shutil.copytree(ROOT / "scripts/ci", fixture / "scripts/ci")
                    shutil.copytree(ROOT / ".github/workflows", fixture / ".github/workflows")
                    pins_path = fixture / "scripts/ci/tool-pins.json"
                    pins = json.loads(pins_path.read_text(encoding="utf-8"))
                    pins["contract_sha256"] = digest
                    pins_path.write_text(json.dumps(pins), encoding="utf-8")
                    sentinel_dir = fixture / "sentinel-bin"
                    sentinel_dir.mkdir()
                    go_sentinel = sentinel_dir / "go"
                    go_sentinel.write_text(
                        "#!/bin/sh\n"
                        "if [ -n \"${CI_FAKE_GO_LOG:-}\" ]; then printf '%s\\n' \"$*\" >> \"$CI_FAKE_GO_LOG\"; fi\n",
                        encoding="utf-8",
                    )
                    go_sentinel.chmod(0o755)
                    syft_sentinel = sentinel_dir / "syft"
                    syft_sentinel.write_text(
                        "#!/usr/bin/env bash\n: > \"$CI_SYFT_SENTINEL\"\n",
                        encoding="utf-8",
                    )
                    syft_sentinel.chmod(0o755)
                    env = os.environ.copy()
                    env["PATH"] = os.pathsep.join(
                        (
                            str(sentinel_dir),
                            "/opt/data/work/personal-os-notes/wave1/D-env/sources/go/bin",
                            env.get("PATH", ""),
                        )
                    )
                    go_log = fixture / "go-executed"
                    env["CI_FAKE_GO_LOG"] = str(go_log)
                    env["CI_SYFT_SENTINEL"] = str(fixture / "syft-executed")
                    result = subprocess.run(
                        ["bash", str(fixture / "scripts/ci/check.sh"), "unit"],
                        cwd=fixture,
                        env=env,
                        capture_output=True,
                        text=True,
                        check=False,
                    )
                    self.assertTrue(not go_log.exists() or go_log.stat().st_size == 0)
                    evidence = fixture / ".ci-evidence/unit"
                    summary = json.loads((evidence / "summary.json").read_text(encoding="utf-8"))
                    self.assertFalse((evidence / "tool-inventory.json").exists())
                    self.assertFalse((evidence / "cases-manifest.json").exists())
                    self.assertFalse(Path(env["CI_SYFT_SENTINEL"]).exists())
                    self.assertEqual(result.returncode, 69, result.stdout + result.stderr)
                    self.assertEqual(result.stderr.strip(), "E_PIN_UNAVAILABLE")
                    self.assertEqual(summary["status"], "fail")
                    self.assertEqual(summary["exit_code"], 69)
                    self.assertEqual(summary["observed_pass_cases"], 0)

    def test_unapproved_tool_version_is_rejected_before_running_unit(self) -> None:
        # Why: a declared tool version must remain bound to the adopted pin set.
        # Risk: CI could silently execute a different toolchain than reviewers approved.
        # Contract: ci-v1/tool-pin.
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            shutil.copytree(ROOT / "scripts/ci", fixture / "scripts/ci")
            shutil.copytree(ROOT / ".github/workflows", fixture / ".github/workflows")
            shutil.copy(ROOT / "go.mod", fixture / "go.mod")
            shutil.copytree(ROOT / "internal/archtest", fixture / "internal/archtest")
            pins_path = fixture / "scripts/ci/tool-pins.json"
            pins = json.loads(pins_path.read_text(encoding="utf-8"))
            pins["atlas"]["version"] = "v99.0.0"
            pins_path.write_text(json.dumps(pins), encoding="utf-8")
            env = os.environ.copy()
            env["PATH"] = (
                "/opt/data/work/personal-os-notes/wave1/D-env/sources/go/bin:"
                + env["PATH"]
            )
            result = subprocess.run(
                ["bash", str(fixture / "scripts/ci/check.sh"), "unit"],
                cwd=fixture,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 69, result.stdout + result.stderr)

    def test_tool_inventory_records_the_observed_linter_version(self) -> None:
        # Why: uploaded evidence must identify the linter that the workflow actually ran.
        # Risk: recording a local-only placeholder could hide a CI toolchain mismatch.
        # Contract: ci-v1/tool_inventory_schema.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            linter = fake_go.parent / "golangci-lint"
            linter.write_text("#!/bin/sh\nprintf 'golangci-lint has version v2.15.0\n'\n", encoding="utf-8")
            linter.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@localhost:5432/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:***@localhost:5432/fixture"
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            inventory = json.loads(
                (fixture_root / ".ci-evidence/storage/tool-inventory.json").read_text(encoding="utf-8")
            )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        observed = next(tool for tool in inventory["tools"] if tool["name"] == "golangci-lint")
        self.assertEqual(observed["observed_version"], "golangci-lint has version v2.15.0")

    def test_inventory_only_constructed_fields(self) -> None:
        # Why: uploaded inventory may contain only reviewed tool and artifact fields.
        # Risk: producer metadata or secret-bearing pins could leak into public evidence.
        # Contract: ci-v1/inventory, tool, artifact; canonical bytes are the hashed bytes.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            linter = fake_go.parent / "golangci-lint"
            linter.write_text("#!/bin/sh\nprintf 'golangci-lint has version v2.15.0\n'\n", encoding="utf-8")
            linter.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@localhost:5432/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:***@localhost:5432/fixture"
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            inventory_path = fixture_root / ".ci-evidence/storage/tool-inventory.json"
            summary_path = fixture_root / ".ci-evidence/storage/summary.json"
            inventory_bytes = inventory_path.read_bytes()
            inventory = json.loads(inventory_bytes)
            summary = json.loads(summary_path.read_text(encoding="utf-8"))
            evidence = runpy.run_path(str(fixture_root / "scripts/ci/dispatcher.py"))
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(set(inventory), {
                "schema_version", "tools", "verified_artifacts", "postgres_image",
                "runner_image_version", "runner_uname",
            })
            self.assertTrue(all(set(row) == {
                "name", "version", "download_url", "sha256", "license", "owner", "observed_version",
            } for row in inventory["tools"]))
            self.assertTrue(all(set(row) == {"name", "url", "sha256"} for row in inventory["verified_artifacts"]))
            self.assertEqual(inventory["verified_artifacts"], evidence["validate_pins"](fixture_root)["verified_artifacts"])
            self.assertEqual(inventory_bytes, evidence["canonical_json_bytes"](inventory))
            self.assertEqual(summary["tool_inventory_sha256"], hashlib.sha256(inventory_bytes).hexdigest())

            for section, key, secret_variant in (
                ("go", "license", "ci-only-synthetic"),
                ("go", "owner", "ci%2donly%2dsynthetic"),
                ("go", "version", "ci-only-synthetic"),
            ):
                pins = evidence["validate_pins"](fixture_root)
                pins[section][key] = secret_variant
                output = fixture_root / ".ci-evidence/secret-probe"
                output.mkdir(exist_ok=True)
                with self.assertRaises(ValueError) as caught:
                    evidence["write_inventory"](fixture_root, output, pins, "go1.27.4", env)
                self.assertEqual(caught.exception.code, "E_SECRET")
                self.assertFalse((output / "tool-inventory.json").exists())

            linter.write_text("#!/bin/sh\nprintf 'ci-only-synthetic\\n'\n", encoding="utf-8")
            failed = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(failed.returncode, 65, failed.stdout + failed.stderr)
            self.assertNotIn("ci-only-synthetic", failed.stdout + failed.stderr)
            self.assertFalse(inventory_path.exists())

    def test_missing_dsn_child_does_not_touch_parent_evidence(self) -> None:
        # Why: the negative missing-DSN probe must execute in a distinct synthetic repository.
        # Risk: same-root children can overwrite parent evidence and create a false-green.
        # Contract: ci-v1/missing_dsn; parent evidence is unchanged across the child.
        for injected_exit, expected_exit in ((None, 0), (0, 1), (65, 1)):
            with self.subTest(child_exit=injected_exit), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(fixture_root, None)
                scripts = fixture_root / "scripts/ci"
                shutil.copy(ROOT / "scripts/ci/runtime-smoke.sh", scripts / "runtime-smoke.sh")
                shutil.copy(ROOT / "scripts/ci/runtime-smoke-cases.json", scripts / "runtime-smoke-cases.json")
                if injected_exit is not None:
                    smoke_path = scripts / "runtime-smoke.sh"
                    smoke_text = smoke_path.read_text(encoding="utf-8")
                    anchor = 'parent_after="$(parent_evidence_snapshot)"'
                    self.assertIn(anchor, smoke_text)
                    smoke_path.write_text(
                        smoke_text.replace(
                            anchor,
                            'if [[ -n "${PERSONAL_OS_TEST_CHILD_EXIT:-}" ]]; then child_exit=$PERSONAL_OS_TEST_CHILD_EXIT; fi\n'
                            + anchor,
                            1,
                        ),
                        encoding="utf-8",
                    )
                psql = fake_go.parent / "psql"
                psql.write_text(
                    "#!/usr/bin/env python3\n"
                    "import os, sys\n"
                    "args = sys.argv[1:]\n"
                    "query = args[args.index('-c') + 1] if '-c' in args else ''\n"
                    "if 'session_user' in query: print(os.environ.get('PGUSER', '') + '|' + os.environ.get('PGUSER', ''))\n"
                    "elif 'SHOW server_version_num' in query: print('180007')\n"
                    "elif 'FROM pg_roles r' in query: print('true|false|false|false|false|false|false|0')\n"
                    "elif 'SELECT value FROM' in query: print('ci-runtime-smoke')\n"
                    "elif 'FROM pg_namespace' in query: print('0')\n",
                    encoding="utf-8",
                )
                psql.chmod(0o755)
                temp_root = fixture_root / "tmp"
                temp_root.mkdir()
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                env["TMPDIR"] = str(temp_root)
                env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
                env["PERSONAL_OS_TEST_DSN"] = "postgresql://personal_os_ci_runtime:fixture-only@127.0.0.1:5432/personal_os_ci?sslmode=disable"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://personal_os:fixture-only@127.0.0.1:5432/personal_os_ci?sslmode=disable"
                if injected_exit is not None:
                    env["PERSONAL_OS_TEST_CHILD_EXIT"] = str(injected_exit)
                result = subprocess.run(
                    ["bash", str(scripts / "check.sh"), "runtime-smoke"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                evidence_dir = fixture_root / ".ci-evidence/runtime-smoke"
                summary = json.loads((evidence_dir / "summary.json").read_text(encoding="utf-8"))
                events = [json.loads(line) for line in (evidence_dir / "events.jsonl").read_text(encoding="utf-8").splitlines()]
                inventory = (evidence_dir / "tool-inventory.json").read_bytes()
                self.assertEqual(result.returncode, expected_exit, f"{result.stdout}{result.stderr}; events={events!r}")
                self.assertEqual(summary["exit_code"], expected_exit)
                self.assertEqual(summary["status"], "pass" if expected_exit == 0 else "fail")
                self.assertEqual(summary["tool_inventory_sha256"], hashlib.sha256(inventory).hexdigest())
                shell_events = [event for event in events if event.get("kind") == "shell_case"]
                self.assertEqual(len(events), len(shell_events) + (0 if expected_exit == 0 else 1))
                if expected_exit != 0:
                    self.assertEqual(events[-1], {
                        "action": "fail", "exit_code": 1, "kind": "dispatcher_run", "suite": "runtime-smoke",
                    })
                missing_case = [event for event in shell_events if event.get("case_id") == "missing-dsn-rejected"]
                self.assertEqual([event["action"] for event in missing_case], ["run", "pass"] if expected_exit == 0 else ["run", "fail"])
                self.assertNotIn("fixture-only", result.stdout + result.stderr)
                self.assertEqual(list(temp_root.iterdir()), [])

    def test_runner_hook_projection_and_safe_errors(self) -> None:
        # Why: runner and hook records must be constructed only after boundary validation.
        # Risk: path or subprocess output can expose credentials in logs or evidence.
        # Contract: ci-v1/runner_step and hook; values travel through env, not argv.
        def run_fixture(hook_name: str):
            directory = tempfile.TemporaryDirectory()
            fixture_root = Path(directory.name) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            scripts = fixture_root / "scripts/ci"
            shutil.copy(ROOT / "scripts/ci/run.sh", scripts / "run.sh")
            (scripts / "check.sh").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            (scripts / "check.sh").chmod(0o755)
            (scripts / "bootstrap-postgres.sh").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            (scripts / "bootstrap-postgres.sh").chmod(0o755)
            fake_go.write_text(
                "#!/bin/sh\nprintf 'CI_TOOL_OUTPUT_SENTINEL\\n'\nprintf 'CI_TOOL_ERROR_SENTINEL\\n' >&2\nexit 0\n",
                encoding="utf-8",
            )
            fake_go.chmod(0o755)
            gofmt = fake_go.parent / "gofmt"
            gofmt.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            gofmt.chmod(0o755)
            linter = fake_go.parent / "golangci-lint"
            linter.write_text(
                "#!/bin/sh\n"
                "if [ \"$1\" = version ]; then printf 'golangci-lint has version v2.15.0\\n'; exit 0; fi\n"
                "printf 'CI_TOOL_OUTPUT_SENTINEL\\n'\nprintf 'CI_TOOL_ERROR_SENTINEL\\n' >&2\nexit 0\n",
                encoding="utf-8",
            )
            linter.chmod(0o755)
            checks = fixture_root / "scripts/checks"
            checks.mkdir(parents=True)
            hook = checks / hook_name
            hook.write_text(
                "#!/bin/sh\nprintf 'CI_HOOK_OUTPUT_SENTINEL\\n'\nprintf 'CI_HOOK_ERROR_SENTINEL\\n' >&2\n"
                "touch \"$CI_HOOK_MARKER\"\nexit 0\n",
                encoding="utf-8",
            )
            hook.chmod(0o755)
            real_python = shutil.which("python3")
            real_sha256sum = shutil.which("sha256sum")
            self.assertIsNotNone(real_python)
            self.assertIsNotNone(real_sha256sum)
            python_args = fixture_root / "python-args.log"
            hash_args = fixture_root / "hash-args.log"
            hook_marker = fixture_root / "hook.executed"
            python_wrapper = fake_go.parent / "python3"
            python_wrapper.write_text(
                "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$CI_FAKE_PYTHON_ARGS\"\n"
                f"exec {real_python} \"$@\"\n",
                encoding="utf-8",
            )
            python_wrapper.chmod(0o755)
            hash_wrapper = fake_go.parent / "sha256sum"
            hash_wrapper.write_text(
                "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$CI_FAKE_HASH_ARGS\"\n"
                f"exec {real_sha256sum} \"$@\"\n",
                encoding="utf-8",
            )
            hash_wrapper.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_PYTHON_ARGS"] = str(python_args)
            env["CI_FAKE_HASH_ARGS"] = str(hash_args)
            env["CI_HOOK_MARKER"] = str(hook_marker)
            result = subprocess.run(
                ["bash", str(scripts / "run.sh")],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            return directory, result, fixture_root, hook, hook_marker, python_args, hash_args

        normal_dir, normal, normal_root, normal_hook, normal_marker, normal_python_args, normal_hash_args = run_fixture("license check-日本.sh")
        self.addCleanup(normal_dir.cleanup)
        normal_bytes = (normal_root / ".ci-evidence/run/events.jsonl").read_bytes()
        normal_events = [json.loads(line) for line in normal_bytes.decode("utf-8").splitlines()]
        normal_digest = hashlib.sha256(normal_hook.read_bytes()).hexdigest()
        self.assertEqual(normal.returncode, 0, normal.stdout + normal.stderr)
        self.assertNotIn("CI_TOOL_OUTPUT_SENTINEL", normal.stdout + normal.stderr)
        self.assertNotIn("CI_TOOL_ERROR_SENTINEL", normal.stdout + normal.stderr)
        self.assertNotIn("CI_HOOK_OUTPUT_SENTINEL", normal.stdout + normal.stderr)
        self.assertNotIn("CI_HOOK_ERROR_SENTINEL", normal.stdout + normal.stderr)
        self.assertIn(
            {"kind": "hook", "path": "scripts/checks/license check-日本.sh", "action": "run", "sha256": normal_digest},
            normal_events,
        )
        self.assertIn(
            {"kind": "hook", "path": "scripts/checks/license check-日本.sh", "action": "pass", "sha256": normal_digest, "exit_code": 0},
            normal_events,
        )
        canonical_json_bytes = runpy.run_path(str(normal_root / "scripts/ci/dispatcher.py"))["canonical_json_bytes"]
        self.assertEqual(normal_bytes, b"".join(canonical_json_bytes(event) for event in normal_events))
        self.assertTrue(normal_marker.exists())
        self.assertNotIn("scripts/checks/license check-日本.sh", normal_python_args.read_text(encoding="utf-8"))
        self.assertNotIn("scripts/checks/license check-日本.sh", normal_hash_args.read_text(encoding="utf-8"))
        before_metadata_probe = (normal_root / ".ci-evidence/run/events.jsonl").read_bytes()
        metadata_env = os.environ.copy()
        for name in (
            "PERSONAL_OS_EVIDENCE_STEP", "PERSONAL_OS_EVIDENCE_ACTION", "PERSONAL_OS_EVIDENCE_EXIT",
            "PERSONAL_OS_EVIDENCE_HOOK_PATH", "PERSONAL_OS_EVIDENCE_HOOK_SHA256", "PERSONAL_OS_EVIDENCE_CASE_ID",
        ):
            metadata_env.pop(name, None)
        metadata_env["PERSONAL_OS_EVIDENCE_STEP"] = "ci-only-synthetic"
        metadata_env["PERSONAL_OS_EVIDENCE_ACTION"] = "run"
        metadata_probe = subprocess.run(
            [sys.executable, str(normal_root / "scripts/ci/evidence.py"), "runner-step"],
            cwd=normal_root,
            env=metadata_env,
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(metadata_probe.returncode, 65)
        self.assertEqual(metadata_probe.stderr.strip(), "E_SECRET")
        self.assertNotIn("ci-only-synthetic", metadata_probe.stdout + metadata_probe.stderr)
        self.assertEqual((normal_root / ".ci-evidence/run/events.jsonl").read_bytes(), before_metadata_probe)

        secret_dir, secret, secret_root, secret_hook, secret_marker, secret_python_args, secret_hash_args = run_fixture("ci-only-synthetic.sh")
        self.addCleanup(secret_dir.cleanup)
        secret_evidence = (secret_root / ".ci-evidence/run/events.jsonl").read_text(encoding="utf-8")
        self.assertEqual(secret.returncode, 65, secret.stdout + secret.stderr)
        self.assertNotIn("ci-only-synthetic", secret.stdout + secret.stderr)
        self.assertNotIn("ci-only-synthetic", secret_evidence)
        self.assertFalse(secret_marker.exists())
        self.assertNotIn("ci-only-synthetic", secret_python_args.read_text(encoding="utf-8"))
        self.assertNotIn("ci-only-synthetic", secret_hash_args.read_text(encoding="utf-8"))

    def test_all_evidence_paths_have_canonical_variants(self) -> None:
        # Why: every emitted artifact must have one deterministic public representation.
        # Risk: raw producer fields, partial writes, or stale digests can make evidence unsafe or misleading.
        # Contract: ci-v1/public-evidence-schema, output variants, and exit codes 1/65/69/124.
        def run_case(case_name: str):
            directory = tempfile.TemporaryDirectory()
            fixture_root = Path(directory.name) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            env["PERSONAL_OS_TEST_DSN"] = "postgresql://fixture:***@127.0.0.1:5432/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://fixture:***@127.0.0.1:5432/fixture"
            suite = "storage"
            if case_name == "65":
                (fixture_root / "fake-events.jsonl").write_text("{invalid-json\n", encoding="utf-8")
            elif case_name == "69":
                fake_go.write_text(fake_go.read_text(encoding="utf-8") + "# changed after pinning\n", encoding="utf-8")
            elif case_name == "1":
                env["CI_FAKE_GO_EXIT"] = "1"
            elif case_name == "124":
                suite = "runtime-smoke"
                shutil.copy(ROOT / "scripts/ci/runtime-smoke-cases.json", fixture_root / "scripts/ci/runtime-smoke-cases.json")
                (fixture_root / "scripts/ci/runtime-smoke.sh").write_text(
                    "#!/bin/sh\nprintf '%s\\n' '{\"kind\":\"shell_case\",\"case_id\":\"postgres-ready\",\"action\":\"run\"}' > \"$PERSONAL_OS_SHELL_EVENTS_FILE\"\n"
                    "exit 124\n",
                    encoding="utf-8",
                )
                (fixture_root / "scripts/ci/runtime-smoke.sh").chmod(0o755)
            else:
                event_path = fixture_root / "fake-events.jsonl"
                events = [json.loads(line) for line in event_path.read_text(encoding="utf-8").splitlines()]
                events.insert(2, {
                    "Action": "output", "Package": "fixture/persistence", "Test": "TestRoundTrip",
                    "Time": GO_JSON_TIMESTAMP, "Output": "CI_GO_OUTPUT_SENTINEL",
                })
                event_path.write_text(
                    "".join(json.dumps(event, ensure_ascii=False) + "\n" for event in events),
                    encoding="utf-8",
                )
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), suite],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            evidence_root = fixture_root / ".ci-evidence"
            files = {}
            if evidence_root.exists():
                for path in sorted(evidence_root.rglob("*")):
                    self.assertFalse(path.is_symlink(), str(path))
                    if path.is_file():
                        files[path.relative_to(evidence_root).as_posix()] = path.read_bytes()
            return directory, result, fixture_root, files, suite

        expected_exit_codes = {"success": 0, "65": 65, "69": 69, "1": 1, "124": 124}
        expected_files = {
            "success": {"storage/events.jsonl", "storage/summary.json", "storage/tool-inventory.json", "storage/cases-manifest.json"},
            "65": {"storage/events.jsonl", "storage/summary.json", "storage/tool-inventory.json", "storage/cases-manifest.json"},
            "69": {"storage/events.jsonl", "storage/summary.json"},
            "1": {"storage/events.jsonl", "storage/summary.json", "storage/tool-inventory.json", "storage/cases-manifest.json"},
            "124": {"runtime-smoke/events.jsonl", "runtime-smoke/summary.json", "runtime-smoke/tool-inventory.json", "runtime-smoke/cases-manifest.json", "runtime-smoke/shell-events.jsonl"},
        }
        for case_name in ("success", "65", "69", "1", "124"):
            with self.subTest(case=case_name):
                directory, result, fixture_root, files, suite = run_case(case_name)
                self.addCleanup(directory.cleanup)
                self.assertEqual(result.returncode, expected_exit_codes[case_name], result.stdout + result.stderr)
                self.assertEqual(set(files), expected_files[case_name])
                joined_public_bytes = b"".join(files[name] for name in sorted(files))
                self.assertNotIn(b"CI_GO_OUTPUT_SENTINEL", joined_public_bytes)
                canonical_json_bytes = runpy.run_path(str(fixture_root / "scripts/ci/dispatcher.py"))["canonical_json_bytes"]
                parsed_files: dict[str, Any] = {}
                for name, payload in files.items():
                    if name.endswith(".json"):
                        parsed = json.loads(payload.decode("utf-8"))
                        self.assertEqual(payload, canonical_json_bytes(parsed), name)
                        parsed_files[name] = parsed
                    elif name.endswith(".jsonl"):
                        records = []
                        lines = payload.splitlines(keepends=True)
                        self.assertTrue(lines, name)
                        for line in lines:
                            record = json.loads(line.decode("utf-8"))
                            self.assertEqual(line, canonical_json_bytes(record), name)
                            records.append(record)
                        parsed_files[name] = records

                relative = suite
                summary_name = f"{relative}/summary.json"
                summary = parsed_files[summary_name]
                self.assertEqual(set(summary), {
                    "schema_version", "suite", "scope", "status", "expected_cases", "observed_pass_cases",
                    "skipped_cases", "exit_code", "base_oid", "tool_inventory_sha256",
                    "cases_manifest_sha256", "events_sha256", "event_format", "runner_image_version",
                    "runner_uname", "run_id", "run_attempt",
                })
                self.assertEqual(summary["schema_version"], 1)
                self.assertEqual(summary["suite"], suite)
                self.assertEqual(summary["exit_code"], expected_exit_codes[case_name])
                self.assertIn(summary["scope"], {"bootstrap", "available", "strict-wave1"})
                self.assertIn(summary["status"], {"pass", "fail", "not_implemented"})
                self.assertIn(summary["event_format"], {"go-test2json", "shell-case", "aggregate"})
                for count_name in ("expected_cases", "observed_pass_cases", "skipped_cases"):
                    self.assertIs(type(summary[count_name]), int)
                    self.assertGreaterEqual(summary[count_name], 0)
                    self.assertLessEqual(summary[count_name], 1_000_000)
                self.assertIs(type(summary["exit_code"]), int)
                self.assertRegex(summary["base_oid"], r"^(?:[0-9a-f]{40}|[0-9a-f]{64})?$")
                for metadata_name in ("runner_image_version", "runner_uname", "run_id", "run_attempt"):
                    self.assertIsInstance(summary[metadata_name], str)
                    self.assertNotRegex(summary[metadata_name], r"[\x00\r\n]")
                events_name = f"{relative}/events.jsonl"
                self.assertEqual(summary["events_sha256"], hashlib.sha256(files[events_name]).hexdigest())
                inventory_name = f"{relative}/tool-inventory.json"
                manifest_name = f"{relative}/cases-manifest.json"
                self.assertEqual(
                    summary["tool_inventory_sha256"],
                    hashlib.sha256(files[inventory_name]).hexdigest() if inventory_name in files else None,
                )
                self.assertEqual(
                    summary["cases_manifest_sha256"],
                    hashlib.sha256(files[manifest_name]).hexdigest() if manifest_name in files else None,
                )
                for hash_name in ("events_sha256", "tool_inventory_sha256", "cases_manifest_sha256"):
                    digest = summary[hash_name]
                    self.assertTrue(
                        digest is None or (isinstance(digest, str) and len(digest) == 64 and all(char in "0123456789abcdef" for char in digest))
                    )
                if inventory_name in files:
                    inventory = parsed_files[inventory_name]
                    self.assertEqual(set(inventory), {
                        "schema_version", "tools", "verified_artifacts", "postgres_image",
                        "runner_image_version", "runner_uname",
                    })
                    self.assertEqual(inventory["schema_version"], 1)
                    for tool in inventory["tools"]:
                        self.assertEqual(set(tool), {"name", "version", "download_url", "sha256", "license", "owner", "observed_version"})
                        self.assertTrue(all(isinstance(value, str) for value in tool.values()))
                        self.assertEqual(len(tool["sha256"]), 64)
                    for artifact in inventory["verified_artifacts"]:
                        self.assertEqual(set(artifact), {"name", "url", "sha256"})
                        self.assertTrue(all(isinstance(value, str) for value in artifact.values()))
                        self.assertEqual(len(artifact["sha256"]), 64)
                if manifest_name in files:
                    manifest = parsed_files[manifest_name]
                    self.assertEqual(set(manifest), {"schema_version", "suite", "cases"})
                    self.assertEqual(manifest["schema_version"], 1)
                    self.assertEqual(manifest["suite"], suite)
                    case_keys = {"case_id", "why", "risk", "contract"} if suite == "runtime-smoke" else {"package", "test", "why", "risk", "contract"}
                    for case in manifest["cases"]:
                        self.assertEqual(set(case), case_keys)
                        self.assertTrue(all(isinstance(value, str) for value in case.values()))
                for record in parsed_files[events_name]:
                    if record.get("kind") == "dispatcher_run":
                        expected_record_keys = {"kind", "suite", "action"}
                        if record["action"] == "fail":
                            expected_record_keys.add("exit_code")
                        self.assertEqual(set(record), expected_record_keys)
                        self.assertIn(record["action"], {"run", "fail"})
                        self.assertEqual(record["suite"], suite)
                        if "exit_code" in record:
                            self.assertIs(type(record["exit_code"]), int)
                    elif record.get("kind") in {"invalid_jsonl", "invalid_stream"}:
                        self.assertEqual(set(record), {"kind"})
                    elif "Action" in record:
                        self.assertTrue({"Time", "Action", "Package"}.issubset(record))
                        self.assertLessEqual(set(record), {
                            "Time", "Action", "Package", "Test", "Elapsed", "OutputType", "FailedBuild",
                            "Output", "Key", "Value",
                        })
                        self.assertIsInstance(record["Time"], str)
                        self.assertIsInstance(record["Package"], str)
                        for body_key in ("Output", "Key", "Value"):
                            if body_key in record:
                                self.assertEqual(record[body_key], "<omitted>")
                    if record.get("Action") == "output":
                        self.assertEqual(record["Output"], "<omitted>")
                if case_name == "124":
                    shell_records = parsed_files[f"{relative}/shell-events.jsonl"]
                    self.assertEqual(shell_records, [{"kind": "shell_case", "case_id": "postgres-ready", "action": "run"}])
                    self.assertEqual(summary["event_format"], "aggregate")

    def test_runtime_smoke_rejects_admin_login_supplied_as_test_dsn(self) -> None:
        # Why: runtime checks must authenticate as the dedicated non-privileged role.
        # Risk: admin DML could make the CI authorization boundary meaningless.
        # Contract: ci-v1/rev3/runtime-role-boundary.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            scripts = fixture_root / "scripts/ci"
            scripts.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/runtime-smoke.sh", scripts / "runtime-smoke.sh")
            shutil.copy(ROOT / "scripts/ci/evidence.py", scripts / "evidence.py")
            shutil.copy(ROOT / "scripts/ci/with-postgres-dsn.py", scripts / "with-postgres-dsn.py")
            (scripts / "check.sh").write_text(
                "#!/usr/bin/env bash\n"
                "if [[ $1 == runtime-smoke && -z ${PERSONAL_OS_TEST_DSN:-} ]]; then exit 69; fi\n"
                "if [[ $1 == unit ]]; then exit 65; fi\n"
                "exit 0\n",
                encoding="utf-8",
            )
            (scripts / "check.sh").chmod(0o755)
            for name, content in {"dispatcher.py": "", "tool-pins.json": "{}\n"}.items():
                (scripts / name).write_text(content, encoding="utf-8")
            workflows = fixture_root / ".github/workflows"
            workflows.mkdir(parents=True)
            (workflows / "go.yaml").write_text("name: go\n", encoding="utf-8")
            (workflows / "ci.yaml").write_text("name: ci\njobs:\n  docs:\n", encoding="utf-8")
            fake_bin = fixture_root / "bin"
            fake_bin.mkdir()
            (fake_bin / "pg_isready").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            (fake_bin / "psql").write_text(
                "#!/bin/sh\n"
                "case \"$*\" in\n"
                "  *'SHOW server_version_num'*) printf '180007\\n' ;;\n"
                "  *'SELECT value FROM'*) printf 'ci-runtime-smoke\\n' ;;\n"
                "  *'session_user'*) printf '%s|%s\\n' \"$PGUSER\" \"$PGUSER\" ;;\n"
                "  *'FROM pg_namespace'*) printf '0\\n' ;;\n"
                "esac\n",
                encoding="utf-8",
            )
            (fake_bin / "pg_isready").chmod(0o755)
            (fake_bin / "psql").chmod(0o755)
            admin_dsn = "postgresql://personal_os:fixturepw-7f3c9a@127.0.0.1:5432/personal_os_ci?sslmode=disable"
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = admin_dsn
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = admin_dsn
            capture_path = prepare_private_capture(fixture_root)
            env["PERSONAL_OS_SHELL_EVENTS_FILE"] = str(capture_path)
            result = subprocess.run(
                ["bash", str(scripts / "runtime-smoke.sh")],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 69, result.stdout + result.stderr)

    def test_runtime_smoke_preserves_database_unavailable_exit_code(self) -> None:
        # Why: missing service readiness is an unavailable prerequisite, not malformed evidence.
        # Risk: CI diagnostics could hide infrastructure outages as test-case errors.
        # Contract: ci-v1/exit-codes.
        result, summary, events = run_runtime_failure_fixture(69)
        self.assertEqual(result.returncode, 69, result.stdout + result.stderr)
        self.assertEqual(summary["exit_code"], 69)
        self.assertEqual(summary["event_format"], "aggregate")
        self.assertIn(
            {"kind": "dispatcher_run", "suite": "runtime-smoke", "action": "fail", "exit_code": 69},
            events,
        )

    def test_runtime_smoke_preserves_fixture_failure_exit_code(self) -> None:
        # Why: runtime fixture failures must retain their test-failure classification.
        # Risk: a data or cleanup regression could be misreported as missing cases.
        # Contract: ci-v1/exit-codes.
        result, summary, events = run_runtime_failure_fixture(1)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertEqual(summary["exit_code"], 1)
        self.assertEqual(summary["event_format"], "aggregate")
        self.assertIn(
            {"kind": "dispatcher_run", "suite": "runtime-smoke", "action": "fail", "exit_code": 1},
            events,
        )

    def test_runtime_smoke_rejects_a_missing_database_dsn(self) -> None:
        # Why: DB-required validation must not skip when its service is absent.
        # Risk: a green smoke could conceal that no database behavior ran.
        # Contract: ci-v1/db-required.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            scripts = fixture_root / "scripts/ci"
            shutil.copy(ROOT / "scripts/ci/runtime-smoke.sh", scripts / "runtime-smoke.sh")
            shutil.copy(ROOT / "scripts/ci/runtime-smoke-cases.json", scripts / "runtime-smoke-cases.json")
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env.pop("PERSONAL_OS_TEST_DSN", None)
            env.pop("PERSONAL_OS_TEST_ADMIN_DSN", None)
            result = subprocess.run(
                ["bash", str(scripts / "check.sh"), "runtime-smoke"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            evidence_dir = fixture_root / ".ci-evidence/runtime-smoke"
            self.assertEqual(result.returncode, 69, result.stdout + result.stderr)
            self.assertEqual(result.stderr.strip(), "E_RUNTIME")
            events = [
                json.loads(line)
                for line in (evidence_dir / "events.jsonl").read_text(encoding="utf-8").splitlines()
            ]
            self.assertEqual(
                events,
                [
                    {"kind": "dispatcher_run", "suite": "runtime-smoke", "action": "run"},
                    {"kind": "dispatcher_run", "suite": "runtime-smoke", "action": "fail", "exit_code": 69},
                ],
            )

    def test_strict_wave1_rejects_a_malformed_manifest(self) -> None:
        # Why: strict mode must bind to the exact adopted suite and PoC set.
        # Risk: a shortened manifest could make an incomplete Wave 1 appear complete.
        # Contract: ci-v1/strict-wave1.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fixture_root.mkdir()
            fake_go = prepare_fixture_root(fixture_root, None)
            wave1 = fixture_root / "tests/walking_skeleton/wave1.json"
            wave1.parent.mkdir(parents=True)
            wave1.write_text("{}\n", encoding="utf-8")
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "strict-wave1"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 65, result.stdout + result.stderr)
        self.assertEqual(result.stderr.strip(), "E_SCHEMA")

    def test_strict_input_projection_preserves_existing_guards(self) -> None:
        # Why: strict metadata is a syntax-only producer map until M-integration defines its meaning.
        # Risk: invented producer semantics could silently narrow accepted downstream obligations.
        # Contract: ci-v1/strict_manifest; preserve exact suites, PoCs, union rows, and digest shape.
        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        manifest = {
            "schema_version": 1,
            "required_suites": list(dispatcher["STRICT_REQUIRED_SUITES"]),
            "required_pocs": list(dispatcher["POCS"]),
            "cases": [{"suite": "unit", "package": "fixture/persistence", "test": "TestRoundTrip"}],
            "producer_contract_sha256": {"unrelated-syntactic-producer": "a" * 64},
        }
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "wave1.json"
            path.write_text(json.dumps(manifest), encoding="utf-8")
            projected = dispatcher["validate_strict_manifest"](path)
            self.assertEqual(projected["producer_contract_sha256"], manifest["producer_contract_sha256"])
            self.assertEqual(projected["cases"], manifest["cases"])

            malformed = {**manifest, "unknown": "sentinel"}
            path.write_text(json.dumps(malformed), encoding="utf-8")
            with self.assertRaises(ValueError) as unknown_error:
                dispatcher["validate_strict_manifest"](path)
            self.assertEqual(unknown_error.exception.code, "E_SCHEMA")

            malformed = {**manifest, "producer_contract_sha256": {"producer": "not-a-digest"}}
            path.write_text(json.dumps(malformed), encoding="utf-8")
            with self.assertRaises(ValueError) as digest_error:
                dispatcher["validate_strict_manifest"](path)
            self.assertEqual(digest_error.exception.code, "E_SCHEMA")

            duplicate = json.dumps(manifest).replace('"schema_version": 1', '"schema_version": 1, "schema_version": 1', 1)
            path.write_text(duplicate, encoding="utf-8")
            with self.assertRaises(ValueError) as duplicate_error:
                dispatcher["validate_strict_manifest"](path)
            self.assertEqual(duplicate_error.exception.code, "E_JSON_DUPLICATE")

    def test_strict_wave1_requires_its_adopted_manifest(self) -> None:
        # Why: a missing strict manifest must never be reported as a Wave 1 pass.
        # Risk: an incomplete suite could satisfy the final integration gate.
        # Contract: ci-v1/strict-wave1.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "strict-wave1"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(result.returncode, 66, result.stdout + result.stderr)
            self.assertEqual(result.stderr.strip(), "E_MANIFEST_MISSING")

    def test_runner_activates_strict_wave1_for_a_walking_skeleton_directory(self) -> None:
        # Why: the first integration-test directory must switch CI to the full accepted suite.
        # Risk: bootstrap tests alone could be mistaken for completed Wave 1 validation.
        # Contract: ci-v1/strict-activation.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            scripts = fixture_root / "scripts/ci"
            scripts.mkdir(parents=True)
            runner_source = ROOT / "scripts/ci/run.sh"
            if runner_source.is_file():
                shutil.copy(runner_source, scripts / "run.sh")
                shutil.copy(ROOT / "scripts/ci/evidence.py", scripts / "evidence.py")
            (scripts / "bootstrap-postgres.sh").write_text("exit 0\n", encoding="utf-8")
            (scripts / "check.sh").write_text(
                "#!/usr/bin/env bash\nprintf '%s\n' \"$*\" >> \"$RUNNER_CALLS\"\n",
                encoding="utf-8",
            )
            (scripts / "check.sh").chmod(0o755)
            (fixture_root / "tests/walking_skeleton").mkdir(parents=True)
            fake_bin = fixture_root / "bin"
            fake_bin.mkdir()
            for name, contents in {
                "go": "#!/bin/sh\nprintf 'go:%s\n' \"$*\" >> \"$RUNNER_CALLS\"\nexit 0\n",
                "gofmt": "#!/bin/sh\nprintf 'gofmt\n' >> \"$RUNNER_CALLS\"\nexit 0\n",
                "golangci-lint": "#!/bin/sh\nprintf 'lint:%s\n' \"$*\" >> \"$RUNNER_CALLS\"\nif [ \"$1\" = version ]; then echo 'golangci-lint v2.15.0'; fi\nexit 0\n",
            }.items():
                executable = fake_bin / name
                executable.write_text(contents, encoding="utf-8")
                executable.chmod(0o755)
            calls = fixture_root / "runner.calls"
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            env["RUNNER_CALLS"] = str(calls)
            result = subprocess.run(
                ["bash", str(scripts / "run.sh")],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            recorded = calls.read_text(encoding="utf-8") if calls.exists() else ""
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("strict-wave1", recorded)
        self.assertNotIn("unit\n", recorded)
        self.assertNotIn("runtime-smoke\n", recorded)

    def test_runner_records_license_hook_digest_without_counting_it_as_test_case(self) -> None:
        # Why: bootstrap CI must retain evidence for hooks even before the license suite exists.
        # Risk: an executed hook could be omitted from evidence or misreported as a Go test.
        # Contract: ci-v1/check_scripts and ci-v1/shell_case_protocol.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            scripts = fixture_root / "scripts/ci"
            scripts.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/run.sh", scripts / "run.sh")
            shutil.copy(ROOT / "scripts/ci/evidence.py", scripts / "evidence.py")
            (scripts / "bootstrap-postgres.sh").write_text("exit 0\n", encoding="utf-8")
            (scripts / "check.sh").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            hook = fixture_root / "scripts/checks/01-license.sh"
            hook.parent.mkdir(parents=True)
            hook.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            hook_digest = hashlib.sha256(hook.read_bytes()).hexdigest()
            fake_bin = fixture_root / "bin"
            fake_bin.mkdir()
            for name, contents in {
                "go": "#!/bin/sh\nexit 0\n",
                "gofmt": "#!/bin/sh\nexit 0\n",
                "golangci-lint": "#!/bin/sh\necho 'golangci-lint v2.15.0'\nexit 0\n",
            }.items():
                executable = fake_bin / name
                executable.write_text(contents, encoding="utf-8")
                executable.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            result = subprocess.run(
                ["bash", str(scripts / "run.sh")],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            events = [
                json.loads(line)
                for line in (fixture_root / ".ci-evidence/run/events.jsonl").read_text(encoding="utf-8").splitlines()
            ]
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(
            {"kind": "hook", "path": "scripts/checks/01-license.sh", "action": "run", "sha256": hook_digest},
            events,
        )
        self.assertIn(
            {"kind": "hook", "path": "scripts/checks/01-license.sh", "action": "pass", "exit_code": 0, "sha256": hook_digest},
            events,
        )

    def test_runner_rejects_symlink_license_hooks(self) -> None:
        # Why: repository checks must execute only declared regular files under scripts/checks.
        # Risk: a symlink can redirect CI to an unreviewed file outside the repository.
        # Contract: ci-v1/check_scripts.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            scripts = fixture_root / "scripts/ci"
            scripts.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/run.sh", scripts / "run.sh")
            shutil.copy(ROOT / "scripts/ci/evidence.py", scripts / "evidence.py")
            (scripts / "bootstrap-postgres.sh").write_text("exit 0\n", encoding="utf-8")
            (scripts / "check.sh").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            checks = fixture_root / "scripts/checks"
            checks.mkdir(parents=True)
            outside_hook = Path(directory) / "outside.sh"
            outside_hook.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            (checks / "01-license.sh").symlink_to(outside_hook)
            fake_bin = fixture_root / "bin"
            fake_bin.mkdir()
            for name, contents in {
                "go": "#!/bin/sh\nexit 0\n",
                "gofmt": "#!/bin/sh\nexit 0\n",
                "golangci-lint": "#!/bin/sh\necho 'golangci-lint v2.15.0'\nexit 0\n",
            }.items():
                executable = fake_bin / name
                executable.write_text(contents, encoding="utf-8")
                executable.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_bin) + os.pathsep + env["PATH"]
            result = subprocess.run(
                ["bash", str(scripts / "run.sh")],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 66, result.stdout + result.stderr)
        self.assertEqual(result.stderr.strip(), "E_LICENSE_PATH")

    def test_postgres_wrapper_parses_dsn_without_exposing_it_in_arguments(self) -> None:
        # Why: PostgreSQL tools need connection fields without receiving a secret DSN argument.
        # Risk: process listings or command logs could expose the disposable service credential.
        # Contract: ci-v1/db-required.
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            command = fixture / "inspect-env"
            command.write_text(
                """#!/usr/bin/env python3
import json, os, sys
print(json.dumps({'args': sys.argv[1:], 'host': os.environ.get('PGHOST'), 'port': os.environ.get('PGPORT'), 'user': os.environ.get('PGUSER'), 'database': os.environ.get('PGDATABASE'), 'sslmode': os.environ.get('PGSSLMODE'), 'password_set': bool(os.environ.get('PGPASSWORD'))}))
""",
                encoding="utf-8",
            )
            command.chmod(0o755)
            env = os.environ.copy()
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:fixture-secret@localhost:5432/testdb?sslmode=disable"
            result = subprocess.run(
                ["python3", str(ROOT / "scripts/ci/with-postgres-dsn.py"), "PERSONAL_OS_TEST_DSN", str(command)],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(
            json.loads(result.stdout),
            {"args": [], "host": "localhost", "port": "5432", "user": "fixture", "database": "testdb", "sslmode": "disable", "password_set": True},
        )
        self.assertNotIn("fixture-secret", result.stdout + result.stderr)

    def test_license_hook_digest_is_recorded_outside_go_case_counts(self) -> None:
        # Why: an executed licensing hook needs verifiable evidence without becoming a Go test case.
        # Risk: CI could omit a hook or misreport hook success as test coverage.
        # Contract: ci-v1/evidence-rules.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fixture_root.mkdir()
            fake_go = prepare_fixture_root(fixture_root, None)
            suite_dir = fixture_root / "tests/licensing"
            suite_dir.mkdir(parents=True)
            case = {
                "package": "fixture/persistence",
                "test": "TestRoundTrip",
                "why": "Prevent loss of persisted fixture values.",
                "risk": "Durable workflows can lose state.",
                "contract": "ci-v1/result-validation",
            }
            (suite_dir / "cases.json").write_text(
                json.dumps({"schema_version": 1, "suite": "license", "cases": [case]}),
                encoding="utf-8",
            )
            hook = fixture_root / "scripts/checks/01-license.sh"
            hook.parent.mkdir(parents=True)
            hook.write_text("""#!/bin/sh
exit 0
""", encoding="utf-8")
            hook.chmod(0o755)
            hook_digest = hashlib.sha256(hook.read_bytes()).hexdigest()
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "license"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            summary = json.loads((fixture_root / ".ci-evidence/license/summary.json").read_text(encoding="utf-8"))
            events = [
                json.loads(line)
                for line in (fixture_root / ".ci-evidence/license/events.jsonl").read_text(encoding="utf-8").splitlines()
            ]
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(summary["expected_cases"], 1)
        self.assertEqual(summary["observed_pass_cases"], 1)
        self.assertIn(
            {"kind": "hook", "path": "scripts/checks/01-license.sh", "action": "pass", "exit_code": 0, "sha256": hook_digest},
            events,
        )

    def test_license_hook_secret_named_path_is_refused_before_evidence(self) -> None:
        # Why: the license suite writes hook paths directly, so a hook filename is dynamic metadata.
        # Risk: a known secret literal in a hook filename would survive in public events.jsonl.
        # Contract: C-platform evidence rev2 P7, T03 and review rev7 F-101.
        secret = "ci-only-synthetic"
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fixture_root.mkdir()
            fake_go = prepare_fixture_root(fixture_root, None)
            suite_dir = fixture_root / "tests/licensing"
            suite_dir.mkdir(parents=True)
            case = {
                "package": "fixture/persistence",
                "test": "TestRoundTrip",
                "why": "Prevent loss of persisted fixture values.",
                "risk": "Durable workflows can lose state.",
                "contract": "ci-v1/result-validation",
            }
            (suite_dir / "cases.json").write_text(
                json.dumps({"schema_version": 1, "suite": "license", "cases": [case]}),
                encoding="utf-8",
            )
            hook = fixture_root / "scripts/checks" / (secret + ".sh")
            hook.parent.mkdir(parents=True)
            hook.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            hook.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
            env["PERSONAL_OS_CI_SYNTHETIC_PASSWORD"] = secret
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "license"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            evidence_bytes = b"".join(
                path.read_bytes() for path in sorted((fixture_root / ".ci-evidence").rglob("*")) if path.is_file()
            )
        self.assertEqual(result.returncode, 65, result.stdout + result.stderr)
        self.assertNotIn(secret.encode(), evidence_bytes)
        self.assertNotIn(secret, result.stdout + result.stderr)

    def test_shell_capture_path_requires_strict_private_modes(self) -> None:
        # Why: raw shell JSONL may hold producer output, so only a private 0700/0600 path outside public evidence is safe.
        # Risk: a relaxed mode or public-evidence path check would expose raw capture bytes without any test failing.
        # Contract: C-platform evidence rev2 P5 and review rev7 F-102.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fixture_root.mkdir()
            prepare_fixture_root(fixture_root, None)
            evidence_script = fixture_root / "scripts/ci/evidence.py"
            cases = (
                ("private", 0o700, 0o600, False, 0),
                ("dir 0755", 0o755, 0o600, False, 65),
                ("dir setgid 02700", 0o2700, 0o600, False, 65),
                ("file 0644", 0o700, 0o644, False, 65),
                ("inside public evidence", 0o700, 0o600, True, 65),
                ("symlinked parent into public evidence", 0o700, 0o600, "symlink", 65),
            )
            for name, dir_mode, file_mode, in_public, expected in cases:
                with self.subTest(name=name):
                    base = fixture_root / ".ci-evidence" if in_public else Path(directory) / name.replace(" ", "-")
                    base.mkdir(parents=True, exist_ok=True)
                    capture = base / "shell-events.jsonl"
                    capture.write_bytes(b"")
                    capture.chmod(file_mode)
                    base.chmod(dir_mode)
                    if in_public == "symlink":
                        link = Path(directory) / "link-into-public"
                        link.symlink_to(base, target_is_directory=True)
                        capture = link / "shell-events.jsonl"
                    env = os.environ.copy()
                    env["PERSONAL_OS_SHELL_EVENTS_FILE"] = str(capture)
                    result = subprocess.run(
                        [sys.executable, str(evidence_script), "shell-capture-check"],
                        cwd=fixture_root,
                        env=env,
                        capture_output=True,
                        text=True,
                        check=False,
                    )
                    base.chmod(0o700)
                    self.assertEqual(result.returncode, expected, result.stdout + result.stderr)
                    if expected:
                        self.assertIn("E_CAPTURE_PATH", result.stderr)

    def test_unknown_suite_returns_usage_exit(self) -> None:
        # Why: misspelled suite names must not turn into an empty green run.
        # Risk: required validation could silently stop running.
        # Contract: ci-v1/arguments.
        result = subprocess.run(
            ["bash", str(ROOT / "scripts/ci/check.sh"), "not-a-suite"],
            cwd=ROOT,
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(result.returncode, 64, result.stderr)

    def test_go_body_projection_is_allowlisted(self) -> None:
        # Why: Go Output and attr values can contain arbitrary producer text.
        # Risk: copying event dictionaries into evidence can publish credentials.
        # Contract: C-platform evidence rev2 P1/P4 and T01.
        package = "fixture/persistence"
        test = "TestRoundTrip"
        events = [
            {"Action": "start", "Package": package},
            {"Action": "run", "Package": package, "Test": test},
            {"Action": "output", "Package": package, "Test": test, "Output": "raw-output-sentinel"},
            {"Action": "attr", "Package": package, "Test": test, "Value": "raw-value-sentinel"},
            {"Action": "attr", "Package": package, "Test": test, "Key": "raw-key-sentinel"},
            {"Action": "attr", "Package": package, "Test": test},
            {"Action": "pass", "Package": package, "Test": test},
            {"Action": "pass", "Package": package},
        ]
        events = [{**event, "Time": GO_JSON_TIMESTAMP} for event in events]
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            event_path = fixture_root / "fake-events.jsonl"
            event_path.write_text(
                "".join(json.dumps(event) + "\n" for event in events), encoding="utf-8"
            )
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
            env["CI_FAKE_EVENTS"] = str(event_path)
            result = subprocess.run(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                cwd=fixture_root,
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            evidence = (fixture_root / ".ci-evidence/storage/events.jsonl").read_text(
                encoding="utf-8"
            )
            persisted = [json.loads(line) for line in evidence.splitlines()]
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        projected = [event for event in persisted if event.get("Action") in {"output", "attr"}]
        self.assertEqual(projected[0]["Output"], "<omitted>")
        self.assertTrue(all(event["Key"] == "<omitted>" for event in projected if event["Action"] == "attr"))
        self.assertTrue(all(event["Value"] == "<omitted>" for event in projected if event["Action"] == "attr"))
        for sentinel in ("raw-output-sentinel", "raw-key-sentinel", "raw-value-sentinel"):
            self.assertNotIn(sentinel, evidence + result.stdout + result.stderr)

    def test_go_body_secret_encoding_never_persists(self) -> None:
        # Why: percent and JSON encodings must not bypass body omission.
        # Risk: transformed credentials can survive ordinary exact-string redaction.
        # Contract: C-platform evidence rev2 P4 and T02.
        secret = "ci-only-synthetic"
        body_values = [
            secret,
            "ci%2Donly%2Dsynthetic",
            "ci%2donly%2dsynthetic",
            "ci%2donly%2Dsynthetic",
            "%63%69%2D%6F%6E%6C%79%2D%73%79%6E%74%68%65%74%69%63",
            "ci%252Donly%252Dsynthetic",
            "postgresql://user:ci-only-synthetic@db.invalid/test",
        ]
        package = "fixture/persistence"
        test = "TestRoundTrip"
        for command_exit, terminal_action, expected_exit in ((0, "pass", 0), (1, "fail", 1)):
            with self.subTest(expected_exit=expected_exit), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(fixture_root, None)
                events = [
                    {"Action": "start", "Package": package},
                    {"Action": "run", "Package": package, "Test": test},
                ]
                for body in body_values:
                    events.append({"Action": "output", "Package": package, "Test": test, "Output": body})
                    events.append({"Action": "attr", "Package": package, "Test": test, "Key": body, "Value": body})
                events.extend(
                    [
                        {"Action": terminal_action, "Package": package, "Test": test},
                        {"Action": terminal_action, "Package": package},
                    ]
                )
                event_lines = []
                for event in events:
                    event["Time"] = GO_JSON_TIMESTAMP
                    line = json.dumps(event)
                    if event.get("Output") == secret:
                        line = line.replace(secret, r"\u0063i-only-synthetic")
                    event_lines.append(line + "\n")
                event_path = fixture_root / "fake-events.jsonl"
                event_path.write_text("".join(event_lines), encoding="utf-8")
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                env["PERSONAL_OS_CI_SYNTHETIC_PASSWORD"] = secret
                env["PERSONAL_OS_TEST_DSN"] = "postgresql://fixture:***@127.0.0.1/fixture"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgresql://admin:***@127.0.0.1/fixture"
                env["CI_FAKE_EVENTS"] = str(event_path)
                env["CI_FAKE_GO_EXIT"] = str(command_exit)
                result = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                evidence_dir = fixture_root / ".ci-evidence/storage"
                evidence = "\n".join(
                    path.read_text(encoding="utf-8")
                    for path in evidence_dir.iterdir()
                    if path.is_file()
                )
                summary = json.loads((evidence_dir / "summary.json").read_text(encoding="utf-8"))
            self.assertEqual(result.returncode, expected_exit, result.stdout + result.stderr)
            for body in body_values:
                self.assertNotIn(body, evidence + result.stdout + result.stderr)
            self.assertEqual(summary["exit_code"], expected_exit)

    def test_dynamic_metadata_secret_refused(self) -> None:
        # Why: runner and hook metadata is published as meaningful evidence.
        # Risk: credentials in dynamic fields survive body-only projection.
        # Contract: C-platform evidence rev2 P7 and T03.
        secret = "ci-only-synthetic"
        for image_version, expected_exit in ((secret, 65), ("ubuntu/2026.12", 0)):
            with self.subTest(expected_exit=expected_exit), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(fixture_root, None)
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://admin:***@127.0.0.1/fixture"
                env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
                env["PERSONAL_OS_CI_SYNTHETIC_PASSWORD"] = secret
                env["ImageOS"] = "ubuntu"
                env["ImageVersion"] = image_version
                env["GITHUB_RUN_ID"] = "safe-run-id"
                env["GITHUB_RUN_ATTEMPT"] = "1"
                result = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                evidence_dir = fixture_root / ".ci-evidence/storage"
                evidence = "\n".join(
                    path.read_text(encoding="utf-8")
                    for path in evidence_dir.rglob("*")
                    if path.is_file()
                )
                summary = json.loads((evidence_dir / "summary.json").read_text(encoding="utf-8"))
            self.assertEqual(result.returncode, expected_exit, result.stdout + result.stderr)
            self.assertEqual(summary["exit_code"], expected_exit)
            self.assertNotIn(secret, evidence + result.stdout + result.stderr)
            if expected_exit == 65:
                self.assertEqual(summary["status"], "fail")
                self.assertIn("E_SECRET", result.stderr)

    def test_duplicate_json_members_fail_closed(self) -> None:
        # Why: duplicate members create parser-dependent meaning at every depth.
        # Risk: a later duplicate can turn a producer failure into a pass.
        # Contract: C-platform evidence rev2 P2/P3 and T04.
        package = "fixture/persistence"
        test = "TestRoundTrip"
        for source in ("go-action", "go-attr-key", "manifest-row", "pins-section"):
            with self.subTest(source=source), tempfile.TemporaryDirectory() as directory:
                fixture_root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(fixture_root, None)
                if source.startswith("go-"):
                    events = [
                        {"Action": "start", "Package": package, "Time": GO_JSON_TIMESTAMP},
                        {"Action": "run", "Package": package, "Test": test, "Time": GO_JSON_TIMESTAMP},
                    ]
                    lines = [json.dumps(event) for event in events]
                    if source == "go-action":
                        lines.append(
                            '{"Time":"' + GO_JSON_TIMESTAMP + '","Action":"fail","Action":"pass",'
                            '"Package":"' + package + '","Test":"' + test + '"}'
                        )
                    else:
                        lines.append(
                            '{"Time":"' + GO_JSON_TIMESTAMP + '","Action":"attr","Package":"'
                            + package + '","Test":"' + test + '","Key":"safe","Key":"ci-only-synthetic"}'
                        )
                        lines.append(json.dumps({
                            "Time": GO_JSON_TIMESTAMP,
                            "Action": "pass",
                            "Package": package,
                            "Test": test,
                        }))
                    lines.append(json.dumps({"Time": GO_JSON_TIMESTAMP, "Action": "pass", "Package": package}))
                    (fixture_root / "fake-events.jsonl").write_text("\n".join(lines) + "\n", encoding="utf-8")
                elif source == "manifest-row":
                    (fixture_root / "tests/persistence/cases.json").write_text(
                        '{"schema_version":1,"suite":"storage","cases":[{"package":"'
                        + package + '","test":"' + test + '","why":"A","why":"B",'
                        '"risk":"Durable workflows can lose state.","contract":"ci-v1/result-validation"}]}',
                        encoding="utf-8",
                    )
                else:
                    pin_path = fixture_root / "scripts/ci/tool-pins.json"
                    pin_text = pin_path.read_text(encoding="utf-8")
                    pin_path.write_text(
                        pin_text.replace('"version": "1.27.4",', '"version": "wrong", "version": "1.27.4",', 1),
                        encoding="utf-8",
                    )
                env = os.environ.copy()
                env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
                env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
                env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://admin:***@127.0.0.1/fixture"
                env["CI_FAKE_EVENTS"] = str(fixture_root / "fake-events.jsonl")
                result = subprocess.run(
                    ["bash", str(fixture_root / "scripts/ci/check.sh"), "storage"],
                    cwd=fixture_root,
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                public = "\n".join(
                    path.read_text(encoding="utf-8")
                    for path in (fixture_root / ".ci-evidence").rglob("*")
                    if path.is_file()
                )
            self.assertEqual(result.returncode, 65, result.stdout + result.stderr)
            self.assertNotIn("ci-only-synthetic", public + result.stdout + result.stderr)

    def test_raw_shell_capture_is_never_public(self) -> None:
        # Why: shell producers can emit credential-bearing raw JSONL.
        # Risk: public evidence upload can expose a partial stream before validation.
        # Contract: C-platform evidence rev2 P5/P7 and T05.
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(fixture_root, None)
            shutil.copy(
                ROOT / "scripts/ci/runtime-smoke-cases.json",
                fixture_root / "scripts/ci/runtime-smoke-cases.json",
            )
            evidence_dir = fixture_root / ".ci-evidence/runtime-smoke"
            evidence_dir.mkdir(parents=True)
            public_sidecar = evidence_dir / "shell-events.jsonl"
            public_sidecar.write_text("original-public-bytes\n", encoding="utf-8")
            (evidence_dir / "summary.json").write_text('{"status":"pass"}\n', encoding="utf-8")

            runtime_smoke = fixture_root / "scripts/ci/runtime-smoke.sh"
            runtime_smoke.write_text(
                "#!/bin/bash\nset -euo pipefail\n"
                "target=\"${PERSONAL_OS_SHELL_EVENTS_FILE:-.ci-evidence/runtime-smoke/shell-events.jsonl}\"\n"
                "printf '%s\\n' '{\"kind\":\"shell_case\",\"case_id\":\"ci-only-synthetic\",\"action\":\"run\"}' > \"$target\"\n"
                "touch \"$CI_PAUSE_MARKER\"\n"
                "while [[ ! -e \"$CI_PAUSE_GATE\" ]]; do sleep 0.02; done\n",
                encoding="utf-8",
            )
            runtime_smoke.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = str(fake_go.parent) + os.pathsep + env["PATH"]
            env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
            env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://admin:***@127.0.0.1/fixture"
            marker = Path(directory) / "producer-paused"
            gate = Path(directory) / "release-producer"
            env["CI_PAUSE_MARKER"] = str(marker)
            env["CI_PAUSE_GATE"] = str(gate)
            process = subprocess.Popen(
                ["bash", str(fixture_root / "scripts/ci/check.sh"), "runtime-smoke"],
                cwd=fixture_root,
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            try:
                deadline = time.monotonic() + 20
                while not marker.exists() and process.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.02)
                public_bytes = "\n".join(
                    path.read_text(encoding="utf-8")
                    for path in (fixture_root / ".ci-evidence").rglob("*")
                    if path.is_file()
                )
                stale_summary_exists = (evidence_dir / "summary.json").exists()
                paused_sidecar_exists = public_sidecar.exists()
            finally:
                gate.touch()
                stdout, stderr = process.communicate(timeout=30)
            self.assertTrue(marker.exists(), stdout + stderr)
            self.assertNotIn("ci-only-synthetic", public_bytes + stdout + stderr)
            self.assertFalse(stale_summary_exists)
            self.assertFalse(paused_sidecar_exists)
            self.assertEqual(process.returncode, 65, stdout + stderr)

            public_sidecar.write_text("guard-target-original\n", encoding="utf-8")
            direct_env = os.environ.copy()
            direct_env["PERSONAL_OS_SHELL_EVENTS_FILE"] = str(public_sidecar)
            direct_guard = subprocess.run(
                ["python3", str(fixture_root / "scripts/ci/evidence.py"), "shell-capture-check"],
                cwd=fixture_root,
                env=direct_env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(direct_guard.returncode, 65, direct_guard.stderr)
            self.assertEqual(public_sidecar.read_text(encoding="utf-8"), "guard-target-original\n")

            private_dir = Path(directory) / "private"
            private_dir.mkdir(mode=0o700)
            symlink_capture = private_dir / "events.jsonl"
            symlink_capture.symlink_to(public_sidecar)
            direct_env["PERSONAL_OS_SHELL_EVENTS_FILE"] = str(symlink_capture)
            symlink_guard = subprocess.run(
                ["python3", str(fixture_root / "scripts/ci/evidence.py"), "shell-capture-check"],
                cwd=fixture_root,
                env=direct_env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(symlink_guard.returncode, 65, symlink_guard.stderr)
            self.assertEqual(public_sidecar.read_text(encoding="utf-8"), "guard-target-original\n")

            valid_root = Path(directory) / "valid-repo"
            valid_go = prepare_fixture_root(valid_root, None)
            shutil.copy(
                ROOT / "scripts/ci/runtime-smoke-cases.json",
                valid_root / "scripts/ci/runtime-smoke-cases.json",
            )
            valid_script = valid_root / "scripts/ci/runtime-smoke.sh"
            valid_script.write_text(
                "#!/bin/bash\nexec python3 \"$(dirname -- \"${BASH_SOURCE[0]}\")/emit.py\"\n",
                encoding="utf-8",
            )
            valid_script.chmod(0o755)
            (valid_root / "scripts/ci/emit.py").write_text(
                "import json, os\n"
                "from pathlib import Path\n"
                "rows = json.loads(Path('scripts/ci/runtime-smoke-cases.json').read_text())['cases']\n"
                "with open(os.environ['PERSONAL_OS_SHELL_EVENTS_FILE'], 'a', encoding='utf-8') as stream:\n"
                "    for row in rows:\n"
                "        for action in ('run', 'pass'):\n"
                "            stream.write(json.dumps({'action': action, 'case_id': row['case_id'], 'kind': 'shell_case'}, separators=(',', ':')) + '\\n')\n",
                encoding="utf-8",
            )
            valid_env = os.environ.copy()
            valid_env["PATH"] = str(valid_go.parent) + os.pathsep + valid_env["PATH"]
            valid_env["PERSONAL_OS_TEST_DSN"] = "postgres://fixture:***@127.0.0.1/fixture"
            valid_env["PERSONAL_OS_TEST_ADMIN_DSN"] = "postgres://admin:***@127.0.0.1/fixture"
            valid_result = subprocess.run(
                ["bash", str(valid_root / "scripts/ci/check.sh"), "runtime-smoke"],
                cwd=valid_root,
                env=valid_env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(valid_result.returncode, 0, valid_result.stdout + valid_result.stderr)
            valid_output = valid_root / ".ci-evidence/runtime-smoke"
            sidecar_bytes = (valid_output / "shell-events.jsonl").read_bytes()
            events_bytes = (valid_output / "events.jsonl").read_bytes()
            expected_bytes = b"".join(
                (
                    json.dumps(
                        {"kind": "shell_case", "case_id": row["case_id"], "action": action},
                        ensure_ascii=False,
                        sort_keys=True,
                        allow_nan=False,
                        separators=(",", ":"),
                    )
                    + "\n"
                ).encode("utf-8")
                for row in json.loads(
                    (valid_root / "scripts/ci/runtime-smoke-cases.json").read_text(encoding="utf-8")
                )["cases"]
                for action in ("run", "pass")
            )
            self.assertEqual(sidecar_bytes, expected_bytes)
            self.assertEqual(events_bytes, expected_bytes)

    def test_schema_limits_and_nonfinite_rejected(self) -> None:
        # Why: bounded strict parsing prevents ambiguous or oversized evidence.
        # Risk: malformed inputs can bypass schema checks or exhaust the runner.
        # Contract: C-platform evidence rev2 P2/P3 and T06.
        evidence_module = runpy.run_path(str(ROOT / "scripts/ci/evidence.py"))
        load_json = evidence_module["strict_json_loads"]
        self.assertEqual(load_json(b'"123456"', max_bytes=8), "123456")
        with self.assertRaisesRegex(ValueError, "E_LIMIT"):
            load_json(b'"1234567"', max_bytes=8)
        self.assertEqual(load_json(("[" * 16) + "0" + ("]" * 16)), [[[[[[[[[[[[[[[[0]]]]]]]]]]]]]]]])
        with self.assertRaisesRegex(ValueError, "E_LIMIT"):
            load_json(("[" * 17) + "0" + ("]" * 17))
        for nonfinite in ("NaN", "Infinity", "-Infinity"):
            with self.subTest(nonfinite=nonfinite), self.assertRaisesRegex(ValueError, "E_JSON_NONFINITE"):
                load_json(nonfinite)
        with self.assertRaisesRegex(ValueError, "E_JSON_UTF8"):
            load_json(b'"\xff"')

        go = shutil.which("go")
        if go is None:
            self.fail("pinned Go must be on PATH for the DR-001 build-output checks")
        package = "fixture/go-json-large-build-failure"
        identifier = "undefinedIdentifier" + ("x" * 70_000)
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory)
            (fixture_root / "go.mod").write_text(
                f"module {package}\n\ngo 1.27.4\n", encoding="utf-8"
            )
            (fixture_root / "build_test.go").write_text(
                "package probe\n\nimport \"testing\"\n\n"
                "func TestBuildFailure(t *testing.T) { " + identifier + "() }\n",
                encoding="utf-8",
            )
            result = subprocess.run(
                [go, "test", "-json", "-count=1", "./..."],
                cwd=fixture_root,
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        raw_events = [json.loads(line) for line in result.stdout.splitlines() if line.strip()]
        build_outputs = [event for event in raw_events if event.get("Action") == "build-output"]
        self.assertTrue(build_outputs, "pinned Go must emit a build-output event")
        self.assertGreater(max(len(event["Output"].encode("utf-8")) for event in build_outputs), 65_536)
        self.assertTrue(all(len(line.encode("utf-8")) + 1 <= 1_048_576 for line in result.stdout.splitlines()))

        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        validate_events = dispatcher["validate_events"]
        expected = {(package, "TestBuildFailure")}

        def replace_build_body(body: str, ensure_ascii: bool = True) -> str:
            changed = []
            replaced = False
            for event in raw_events:
                if event.get("Action") == "build-output":
                    event = {**event, "Output": body if not replaced else "short diagnostic"}
                    replaced = True
                changed.append(event)
            return "".join(json.dumps(event, ensure_ascii=ensure_ascii, separators=(",", ":")) + "\n" for event in changed)

        max_events, passed, package_passes, problems = validate_events(
            replace_build_body("x" * 983_040), expected, {}
        )
        self.assertEqual((passed, package_passes, problems), (0, 0, ["failed test"]))
        self.assertTrue(all(
            event.get("Output") == "<omitted>"
            for event in max_events
            if event["Action"] == "build-output"
        ))
        with self.assertRaisesRegex(ValueError, "E_LIMIT"):
            validate_events(replace_build_body("x" * 983_041), expected, {})

        build_event = next(event for event in raw_events if event.get("Action") == "build-output")
        escaped_template = {**build_event, "Output": ""}
        overhead = len(json.dumps(escaped_template, separators=(",", ":")).encode("utf-8")) + 1
        for physical_size in (1_048_576, 1_048_577):
            expansion = physical_size - overhead
            escaped_body = ('"' * (expansion // 2)) + ("x" if expansion % 2 else "")
            with self.subTest(physical_size=physical_size):
                stream = replace_build_body(escaped_body)
                first_line = stream.splitlines(keepends=True)[
                    next(index for index, event in enumerate(raw_events) if event.get("Action") == "build-output")
                ]
                self.assertEqual(len(first_line.encode("utf-8")), physical_size)
                if physical_size == 1_048_576:
                    parsed, parsed_passes, parsed_packages, parsed_problems = validate_events(stream, expected, {})
                    self.assertEqual((parsed_passes, parsed_packages, parsed_problems), (0, 0, ["failed test"]))
                else:
                    with self.assertRaisesRegex(ValueError, "E_LIMIT"):
                        validate_events(stream, expected, {})

        utf8_max_body = "é" * 491_520
        utf8_max_stream = replace_build_body(utf8_max_body, ensure_ascii=False)
        utf8_build_line = utf8_max_stream.splitlines(keepends=True)[
            next(index for index, event in enumerate(raw_events) if event.get("Action") == "build-output")
        ]
        self.assertEqual(len(utf8_max_body.encode("utf-8")), 983_040)
        self.assertLessEqual(len(utf8_build_line.encode("utf-8")), 1_048_576)
        utf8_events, utf8_passed, utf8_packages, utf8_problems = validate_events(utf8_max_stream, expected, {})
        self.assertEqual((utf8_passed, utf8_packages, utf8_problems), (0, 0, ["failed test"]))
        self.assertTrue(all(
            event.get("Output") == "<omitted>"
            for event in utf8_events
            if event["Action"] == "build-output"
        ))
        utf8_over_body = utf8_max_body + "x"
        utf8_over_stream = replace_build_body(utf8_over_body, ensure_ascii=False)
        utf8_over_line = utf8_over_stream.splitlines(keepends=True)[
            next(index for index, event in enumerate(raw_events) if event.get("Action") == "build-output")
        ]
        self.assertLessEqual(len(utf8_over_line.encode("utf-8")), 1_048_576)
        with self.assertRaisesRegex(ValueError, "E_LIMIT"):
            validate_events(utf8_over_stream, expected, {})

        normal_events = [
            {"Time": GO_JSON_TIMESTAMP, "Action": "start", "Package": "fixture/persistence"},
            {"Time": GO_JSON_TIMESTAMP, "Action": "run", "Package": "fixture/persistence", "Test": "TestRoundTrip"},
            {"Time": GO_JSON_TIMESTAMP, "Action": "output", "Package": "fixture/persistence", "Test": "TestRoundTrip", "Output": "x" * 65_536},
            {"Time": GO_JSON_TIMESTAMP, "Action": "attr", "Package": "fixture/persistence", "Test": "TestRoundTrip", "Key": "", "Value": ""},
            {"Time": GO_JSON_TIMESTAMP, "Action": "pass", "Package": "fixture/persistence", "Test": "TestRoundTrip"},
            {"Time": GO_JSON_TIMESTAMP, "Action": "pass", "Package": "fixture/persistence"},
        ]
        normal_stream = "".join(json.dumps(event) + "\n" for event in normal_events)
        normal_parsed, _, _, _ = validate_events(normal_stream, {("fixture/persistence", "TestRoundTrip")}, {})
        self.assertTrue(any(event.get("Key") == "<omitted>" and event.get("Value") == "<omitted>" for event in normal_parsed))
        for changed_field, value in (("Output", "x" * 65_537), ("Key", "x" * 65_537), ("Value", "x" * 65_537), ("Key", 7), ("Value", 7)):
            invalid: list[dict[str, object]] = json.loads(json.dumps(normal_events))
            target = next(event for event in invalid if event["Action"] == ("output" if changed_field == "Output" else "attr"))
            target[changed_field] = value
            with self.subTest(field=changed_field, bad_type=not isinstance(value, str)), self.assertRaises(ValueError):
                validate_events("".join(json.dumps(event) + "\n" for event in invalid), {("fixture/persistence", "TestRoundTrip")}, {})

    def test_case_manifest_unknown_and_duplicate_keys_rejected(self) -> None:
        # Why: manifests are untrusted inputs to public evidence construction.
        # Risk: ignored fields or duplicate keys can change interpretation across consumers.
        # Contract: C-platform evidence rev2 P2/P3 and T07.
        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        manifest_cases = dispatcher["manifest_cases"]
        valid = {
            "schema_version": 1,
            "suite": "storage",
            "cases": [{
                "package": "fixture/persistence",
                "test": "TestRoundTrip",
                "why": "Preserve the case fixture.",
                "risk": "State loss breaks workflows.",
                "contract": "ci-v1/result-validation",
            }],
        }
        invalid_inputs = []
        extra_top = dict(valid, unexpected="field")
        invalid_inputs.append(("extra-top", json.dumps(extra_top)))
        extra_row = json.loads(json.dumps(valid))
        extra_row["cases"][0]["unexpected"] = "field"
        invalid_inputs.append(("extra-row", json.dumps(extra_row)))
        invalid_inputs.extend((
            ("duplicate-top", '{"schema_version":1,"schema_version":1,"suite":"storage","cases":[]}'),
            ("duplicate-row", '{"schema_version":1,"suite":"storage","cases":[{"package":"fixture/persistence","test":"TestRoundTrip","test":"TestRoundTrip","why":"x","risk":"y","contract":"z"}]}'),
            ("boolean-version", json.dumps(dict(valid, schema_version=True))),
        ))
        for label, manifest_text in invalid_inputs:
            with self.subTest(manifest=label), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                suite_dir, packages, tests_by_package, output = prepare_manifest_inputs(root, manifest_text)
                with self.assertRaises(ValueError):
                    manifest_cases(root, "storage", suite_dir, packages, tests_by_package, output)

        for label in ("poc-extra-top", "poc-extra-row"):
            with self.subTest(poc_manifest=label), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                changed = json.loads(json.dumps(valid))
                changed["suite"] = "poc:data"
                if label == "poc-extra-top":
                    changed["unexpected"] = "field"
                else:
                    changed["cases"][0]["unexpected"] = "field"
                suite_dir, packages, tests_by_package, output = prepare_manifest_inputs(root, json.dumps(changed))
                with self.assertRaises(ValueError):
                    manifest_cases(root, "poc:data", suite_dir, packages, tests_by_package, output)

        valid_strict = {
            "schema_version": 1,
            "required_suites": list(dispatcher["STRICT_REQUIRED_SUITES"]),
            "required_pocs": list(dispatcher["POCS"]),
            "cases": [{"suite": "unit", "package": "fixture/persistence", "test": "TestRoundTrip"}],
            "producer_contract_sha256": {"fixture": "a" * 64},
        }
        validate_strict = dispatcher["validate_strict_manifest"]
        strict_inputs = []
        strict_extra_top = dict(valid_strict, unexpected="field")
        strict_inputs.append(("extra-top", strict_extra_top))
        strict_extra_case = json.loads(json.dumps(valid_strict))
        strict_extra_case["cases"][0]["unexpected"] = "field"
        strict_inputs.append(("extra-case", strict_extra_case))
        for label, data in strict_inputs:
            with self.subTest(strict_manifest=label), tempfile.TemporaryDirectory() as directory:
                path = Path(directory) / "wave1.json"
                path.write_text(json.dumps(data), encoding="utf-8")
                with self.assertRaises(ValueError):
                    validate_strict(path)

        with tempfile.TemporaryDirectory() as directory:
            strict_suites = dispatcher["STRICT_REQUIRED_SUITES"]
            suite_dirs = dispatcher["SUITE_DIRS"]
            pocs = dispatcher["POCS"]
            for invalid_union in ("suite-row", "poc-top"):
                root = Path(directory) / invalid_union
                for suite in strict_suites:
                    if suite in {"unit", "runtime-smoke"}:
                        continue
                    manifest_dir = root / "tests" / suite_dirs[suite]
                    manifest_dir.mkdir(parents=True, exist_ok=True)
                    data = {
                        "schema_version": 1,
                        "suite": suite,
                        "cases": [{"package": "fixture/persistence", "test": "TestRoundTrip", "why": "why", "risk": "risk", "contract": "contract"}],
                    }
                    if invalid_union == "suite-row" and suite == next(item for item in strict_suites if item not in {"unit", "runtime-smoke"}):
                        data["cases"][0]["unexpected"] = "field"
                    (manifest_dir / "cases.json").write_text(json.dumps(data), encoding="utf-8")
                for poc in pocs:
                    manifest_dir = root / "experiments" / poc
                    manifest_dir.mkdir(parents=True, exist_ok=True)
                    data = {
                        "schema_version": 1,
                        "suite": "poc:" + poc,
                        "cases": [{"package": "fixture/persistence", "test": "TestRoundTrip", "why": "why", "risk": "risk", "contract": "contract"}],
                    }
                    if invalid_union == "poc-top" and poc == pocs[0]:
                        data["unexpected"] = "field"
                    (manifest_dir / "cases.json").write_text(json.dumps(data), encoding="utf-8")
                with self.subTest(union_manifest=invalid_union), self.assertRaises(ValueError):
                    dispatcher["strict_case_union"](root)

        for label in ("extra-top", "extra-row", "duplicate-top", "duplicate-row"):
            with self.subTest(runtime_manifest=label), tempfile.TemporaryDirectory() as directory:
                root = Path(directory) / "repo"
                fake_go = prepare_fixture_root(root, None)
                runtime_manifest = json.loads((ROOT / "scripts/ci/runtime-smoke-cases.json").read_text(encoding="utf-8"))
                if label == "extra-top":
                    runtime_manifest["unexpected"] = "field"
                else:
                    if label == "extra-row":
                        runtime_manifest["cases"][0]["unexpected"] = "field"
                runtime_text = json.dumps(runtime_manifest)
                if label == "duplicate-top":
                    runtime_text = runtime_text.replace('"schema_version": 1', '"schema_version": 1, "schema_version": 1', 1)
                elif label == "duplicate-row":
                    runtime_text = runtime_text.replace('"case_id": "postgres-ready"', '"case_id": "postgres-ready", "case_id": "postgres-ready"', 1)
                (root / "scripts/ci/runtime-smoke-cases.json").write_text(runtime_text, encoding="utf-8")
                environment = os.environ.copy()
                environment["PATH"] = str(fake_go.parent) + os.pathsep + environment["PATH"]
                result = subprocess.run(
                    ["bash", str(root / "scripts/ci/check.sh"), "runtime-smoke"],
                    cwd=root,
                    env=environment,
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(result.returncode, 65, result.stdout + result.stderr)
                self.assertIn("E_JSON_DUPLICATE" if label.startswith("duplicate-") else "E_SCHEMA", result.stderr)

    def test_case_manifest_secret_and_canonical_hash(self) -> None:
        # Why: case intent and identifiers are copied into public evidence manifests.
        # Risk: credentials in source annotations or fixtures would persist outside raw logs.
        # Contract: C-platform evidence rev2 P3/P6/P7 and T08.
        dispatcher = runpy.run_path(str(ROOT / "scripts/ci/dispatcher.py"))
        manifest_cases = dispatcher["manifest_cases"]
        evidence = runpy.run_path(str(ROOT / "scripts/ci/evidence.py"))
        canonical_json = evidence["canonical_json_bytes"]
        valid = {
            "schema_version": 1,
            "suite": "storage",
            "cases": [{
                "package": "fixture/persistence",
                "test": "TestRoundTrip",
                "why": "Preserve the case fixture.",
                "risk": "State loss breaks workflows.",
                "contract": "ci-v1/result-validation",
            }],
        }
        secret_variants = (
            ("plain", "ci-only-synthetic", False),
            ("percent-mixed", "ci%2Donly%2dsynthetic", False),
            ("nested-percent", "ci%252donly%252Dsynthetic", False),
            ("json-escaped", "ci-only-synthetic", True),
        )
        for field in ("why", "risk", "contract", "package", "test"):
            for variant, secret, escape_json in secret_variants:
                with self.subTest(field=field, variant=variant), tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    changed = json.loads(json.dumps(valid))
                    changed["cases"][0][field] = secret
                    manifest_text = json.dumps(changed)
                    if escape_json:
                        manifest_text = manifest_text.replace(secret, r"\u0063i-only-synthetic", 1)
                    suite_dir, packages, tests_by_package, output = prepare_manifest_inputs(root, manifest_text)
                    if field == "package":
                        packages[0]["ImportPath"] = secret
                        tests_by_package = {secret: ["TestRoundTrip"]}
                    elif field == "test":
                        tests_by_package = {"fixture/persistence": [secret]}
                    with self.assertRaisesRegex(ValueError, "E_SECRET"):
                        manifest_cases(root, "storage", suite_dir, packages, tests_by_package, output)
                    self.assertFalse((output / "cases-manifest.json").exists())

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            packages, tests_by_package, output = prepare_unit_intent(root, "ci-only-synthetic")
            output.mkdir(parents=True)
            with self.assertRaisesRegex(ValueError, "E_SECRET"):
                manifest_cases(root, "unit", None, packages, tests_by_package, output)
            self.assertFalse((output / "cases-manifest.json").exists())

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            packages, tests_by_package, output = prepare_unit_intent(root, "Keep the repository boundary explicit.")
            output.mkdir(parents=True)
            _, digest = manifest_cases(root, "unit", None, packages, tests_by_package, output)
            saved = (output / "cases-manifest.json").read_bytes()
            self.assertEqual(saved, canonical_json(json.loads(saved)))
            self.assertEqual(digest, hashlib.sha256(saved).hexdigest())
            self.assertEqual(set(json.loads(saved)), {"schema_version", "suite", "cases"})
            self.assertTrue(all(set(row) == {"package", "test", "why", "risk", "contract"} for row in json.loads(saved)["cases"]))

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            suite_dir, packages, tests_by_package, output = prepare_manifest_inputs(root, json.dumps(valid))
            cases, digest = manifest_cases(root, "storage", suite_dir, packages, tests_by_package, output)
            saved = (output / "cases-manifest.json").read_bytes()
            self.assertEqual(saved, canonical_json(json.loads(saved)))
            self.assertEqual(digest, hashlib.sha256(saved).hexdigest())
            self.assertEqual(set(json.loads(saved)), {"schema_version", "suite", "cases"})
            self.assertEqual(set(json.loads(saved)["cases"][0]), {"package", "test", "why", "risk", "contract"})
            self.assertEqual(cases[0]["test"], "TestRoundTrip")

        runtime_manifest = json.loads((ROOT / "scripts/ci/runtime-smoke-cases.json").read_text(encoding="utf-8"))
        runtime_projected = dispatcher["validate_runtime_manifest"](runtime_manifest, os.environ.copy())
        runtime_saved = canonical_json(runtime_projected)
        self.assertEqual(set(json.loads(runtime_saved)), {"schema_version", "suite", "cases"})
        self.assertTrue(all(set(row) == {"case_id", "why", "risk", "contract"} for row in json.loads(runtime_saved)["cases"]))

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(root, None)
            shutil.copy(ROOT / "scripts/ci/runtime-smoke-cases.json", root / "scripts/ci/runtime-smoke-cases.json")
            (root / "scripts/ci/runtime-smoke.sh").write_text("#!/bin/sh\nexit 1\n", encoding="utf-8")
            (root / "scripts/ci/runtime-smoke.sh").chmod(0o755)
            environment = os.environ.copy()
            environment["PATH"] = str(fake_go.parent) + os.pathsep + environment["PATH"]
            result = subprocess.run(
                ["bash", str(root / "scripts/ci/check.sh"), "runtime-smoke"],
                cwd=root,
                env=environment,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
            output = root / ".ci-evidence/runtime-smoke"
            saved = (output / "cases-manifest.json").read_bytes()
            summary = json.loads((output / "summary.json").read_text(encoding="utf-8"))
            self.assertEqual(saved, runtime_saved)
            self.assertEqual(summary["cases_manifest_sha256"], hashlib.sha256(saved).hexdigest())

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "repo"
            fake_go = prepare_fixture_root(root, None)
            path = Path(directory) / "wave1.json"
            strict_input = {
                "schema_version": 1,
                "required_suites": list(dispatcher["STRICT_REQUIRED_SUITES"]),
                "required_pocs": list(dispatcher["POCS"]),
                "cases": [{"suite": "unit", "package": "fixture/persistence", "test": "TestRoundTrip"}],
                "producer_contract_sha256": {"fixture": "a" * 64},
            }
            strict_manifest = root / "tests/walking_skeleton/wave1.json"
            strict_manifest.parent.mkdir(parents=True, exist_ok=True)
            strict_manifest.write_text(json.dumps(strict_input), encoding="utf-8")
            strict_projected = dispatcher["validate_strict_manifest"](strict_manifest)
            strict_saved = canonical_json(strict_projected)
            self.assertEqual(set(json.loads(strict_saved)), {
                "schema_version", "required_suites", "required_pocs", "cases", "producer_contract_sha256"
            })
            self.assertEqual(set(json.loads(strict_saved)["cases"][0]), {"suite", "package", "test"})
            environment = os.environ.copy()
            environment["PATH"] = str(fake_go.parent) + os.pathsep + environment["PATH"]
            result = subprocess.run(
                ["bash", str(root / "scripts/ci/check.sh"), "strict-wave1"],
                cwd=root,
                env=environment,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(result.returncode, 66, result.stdout + result.stderr)
            output = root / ".ci-evidence/strict-wave1"
            saved = (output / "cases-manifest.json").read_bytes()
            summary = json.loads((output / "summary.json").read_text(encoding="utf-8"))
            self.assertEqual(saved, strict_saved)
            self.assertEqual(summary["cases_manifest_sha256"], hashlib.sha256(saved).hexdigest())


if __name__ == "__main__":
    unittest.main()
