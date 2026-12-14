#!/usr/bin/env python3
"""Run one contract-defined Go or runtime validation scope."""

from __future__ import annotations

import hashlib
import importlib.util
import json
import math
import os
import platform
import re
import shutil
import subprocess
import sys
import tempfile
import time
from datetime import datetime
from pathlib import Path
from typing import Any
from urllib.parse import unquote, urlsplit

from evidence import (
    EvidenceError,
    MAX_MANIFEST_BYTES,
    MAX_JSONL_LINE_BYTES,
    MAX_JSONL_RECORDS,
    MAX_JSONL_STREAM_BYTES,
    MAX_PINS_BYTES,
    atomic_write_bytes,
    canonical_json_bytes,
    check_json_depth,
    contains_known_secret,
    project_go_event,
    require_identifier,
    require_secret_free,
    validate_shell_capture,
    strict_json_decoder,
    strict_json_loads,
)


CONTRACT_SHA256 = "b7fe2d1e5118197bce2620068ee221bf237e75576845ed7a7360dad5638e9ac4"
MAX_GO_CASES = 10_000
MAX_GO_PACKAGES = 1_000
MAX_STRICT_CASES = 100_000
MAX_PRODUCER_MAP_ENTRIES = 256
SUITES = (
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
    "strict-wave1",
)
POCS = ("dependency-audit", "data", "delivery", "wire", "identity")
STRICT_REQUIRED_SUITES = (
    "unit",
    "runtime-smoke",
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
    "integration",
)
DB_REQUIRED = {
    "runtime-smoke",
    "integration",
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
    "strict-wave1",
}
RUNTIME_SMOKE_CASES = frozenset(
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
SUITE_DIRS = {
    "integration": "walking_skeleton",
    "contracts": "contracts",
    "storage": "persistence",
    "oidc": "oidc",
    "credentials": "credentials",
    "authorization": "authorization",
    "registration": "registration",
    "messaging": "messaging",
    "commands": "commands",
    "ingestion": "ingestion",
    "scheduling": "scheduling",
    "execution": "execution",
    "notification": "notification",
    "license": "licensing",
}
EXIT_USAGE = 64
EXIT_CASES = 65
EXIT_NOT_IMPLEMENTED = 66
EXIT_UNAVAILABLE = 69
EXIT_TIMEOUT = 124


def sha256_bytes(value: bytes) -> str:
    return hashlib.sha256(value).hexdigest()


def read_json(path: Path) -> Any:
    limit = MAX_PINS_BYTES if path.name == "tool-pins.json" else MAX_MANIFEST_BYTES
    if path.stat().st_size > limit:
        raise EvidenceError("E_LIMIT")
    data = path.read_bytes()
    if len(data) > limit:
        raise EvidenceError("E_LIMIT")
    return strict_json_loads(data, limit)


def parse_json_stream(text: str) -> list[dict[str, Any]]:
    try:
        encoded = text.encode("utf-8", errors="strict")
    except UnicodeEncodeError as error:
        raise EvidenceError("E_JSON_UTF8") from error
    if len(encoded) > MAX_JSONL_STREAM_BYTES:
        raise EvidenceError("E_LIMIT")
    check_json_depth(text)
    decoder = strict_json_decoder()
    objects: list[dict[str, Any]] = []
    offset = 0
    while offset < len(text):
        while offset < len(text) and text[offset].isspace():
            offset += 1
        if offset == len(text):
            break
        if len(objects) >= MAX_JSONL_RECORDS:
            raise EvidenceError("E_LIMIT")
        try:
            value, offset = decoder.raw_decode(text, offset)
        except json.JSONDecodeError as error:
            raise EvidenceError("E_SCHEMA") from error
        if not isinstance(value, dict):
            raise EvidenceError("E_SCHEMA")
        objects.append(value)
    return objects


def redact(value: str, env: dict[str, str]) -> str:
    secrets = []
    password = env.get("PERSONAL_OS_CI_SYNTHETIC_PASSWORD")
    if password:
        secrets.append(password)
    for name in ("PERSONAL_OS_TEST_DSN", "PERSONAL_OS_TEST_ADMIN_DSN"):
        dsn = env.get(name)
        if dsn:
            secrets.append(dsn)
            dsn_password = urlsplit(dsn).password
            if dsn_password:
                secrets.extend((dsn_password, unquote(dsn_password)))
    for secret in sorted(set(secrets), key=len, reverse=True):
        value = value.replace(secret, "<redacted>")
    return value


def go_environment() -> dict[str, str]:
    env = os.environ.copy()
    env.update(
        {
            "GOTOOLCHAIN": "local",
            "GOWORK": "off",
            "GOFLAGS": "-mod=readonly",
            "CGO_ENABLED": "1",
            "GOMAXPROCS": "2",
        }
    )
    return env


def package_test_files(package: dict[str, Any]) -> list[str]:
    return list(package.get("TestGoFiles", [])) + list(package.get("XTestGoFiles", []))


def source_intent(package_dir: Path, files: list[str], test_name: str) -> tuple[str, str, str]:
    markers = {"Why": "", "Risk": "", "Contract": ""}
    declaration = re.compile(r"(?m)^func\s+" + re.escape(test_name) + r"\s*\(")
    for filename in files:
        lines = (package_dir / filename).read_text(encoding="utf-8").splitlines()
        for index, line in enumerate(lines):
            if not declaration.search(line):
                continue
            comment_lines: list[str] = []
            cursor = index - 1
            while cursor >= 0 and lines[cursor].lstrip().startswith("//"):
                comment_lines.append(lines[cursor].strip())
                cursor -= 1
            comment = "\n".join(reversed(comment_lines))
            for marker in markers:
                match = re.search(r"(?m)^//\s*" + marker + r":\s*(.+?)\s*$", comment)
                if match:
                    markers[marker] = match.group(1)
            return markers["Why"], markers["Risk"], markers["Contract"]
    return "", "", ""


def runner_metadata(root: Path) -> tuple[str, str]:
    image_version = "/".join(
        part
        for part in (
            os.environ.get("ImageOS"),
            os.environ.get("ImageVersion"),
            os.environ.get("RUNNER_ARCH") or platform.machine(),
        )
        if part
    )
    uname = run_process(["uname", "-a"], root, os.environ.copy(), 5)
    return image_version, uname.stdout.strip() if uname and uname.returncode == 0 else "not_verified"


def write_inventory(
    root: Path, output: Path, pins: dict[str, Any], go_version: str | None, env: dict[str, str]
) -> str:
    lint_path = shutil.which("golangci-lint", path=env.get("PATH"))
    lint_version = "not_installed_in_environment"
    if lint_path:
        lint_result = run_process([lint_path, "version"], root, env, 10)
        if lint_result is None or lint_result.returncode != 0:
            lint_version = "not_verified"
        else:
            lint_version = lint_result.stdout.strip() or lint_result.stderr.strip() or "not_verified"
    require_identifier(lint_version, env, 1024)
    require_identifier(go_version or "not_verified", env, 1024)
    tools = [
        {
            "name": "go",
            "version": pins["go"]["version"],
            "download_url": pins["go"]["source_url"],
            "sha256": pins["go"]["binary_sha256"],
            "license": pins["go"]["license"],
            "owner": pins["go"]["owner"],
            "observed_version": go_version or "not_verified",
        },
        {
            "name": "atlas-community",
            "version": pins["atlas"]["version"],
            "download_url": pins["atlas"]["url"],
            "sha256": pins["atlas"]["binary_sha256"],
            "license": pins["atlas"]["license"],
            "owner": pins["atlas"]["owner"],
            "observed_version": "not_installed_in_C-platform_bootstrap",
        },
        {
            "name": "sqlc",
            "version": pins["sqlc"]["version"],
            "download_url": pins["sqlc"]["url"],
            "sha256": pins["sqlc"]["binary_sha256"],
            "license": pins["sqlc"]["license"],
            "owner": pins["sqlc"]["owner"],
            "observed_version": "not_installed_in_C-platform_bootstrap",
        },
        {
            "name": pins["dbos"]["module"],
            "version": pins["dbos"]["version"],
            "download_url": "https://proxy.golang.org/" + pins["dbos"]["module"] + "/@v/" + pins["dbos"]["version"] + ".zip",
            "sha256": pins["dbos"]["zip_sha256"],
            "license": pins["dbos"]["license"],
            "owner": pins["dbos"]["owner"],
            "observed_version": "not_installed_in_C-platform_bootstrap",
        },
        {
            "name": "golangci-lint",
            "version": pins["golangci_lint"]["version"],
            "download_url": pins["golangci_lint"]["url"],
            "sha256": pins["golangci_lint"]["archive_sha256"],
            "license": pins["golangci_lint"]["license"],
            "owner": pins["golangci_lint"]["owner"],
            "observed_version": lint_version,
        },
    ]
    artifacts = [
        {"name": item["name"], "url": item["url"], "sha256": item["sha256"]}
        for item in pins["verified_artifacts"]
    ]
    for tool in tools:
        for key, value in tool.items():
            if not isinstance(value, str):
                raise EvidenceError("E_SCHEMA")
            require_secret_free(value, env, 1024 if key == "observed_version" else 4096)
    for artifact in artifacts:
        for value in artifact.values():
            require_secret_free(value, env, 4096)
    require_secret_free(pins["postgres"]["image"], env, 4096)
    runner, runner_uname = runner_metadata(root)
    for value in (runner, runner_uname):
        require_secret_free(value, env, 4096)
        if any(character in value for character in "\x00\r\n"):
            raise EvidenceError("E_SCHEMA")
    inventory = {
        "schema_version": 1,
        "tools": tools,
        "verified_artifacts": artifacts,
        "postgres_image": pins["postgres"]["image"],
        "runner_image_version": runner,
        "runner_uname": runner_uname,
    }
    target = output / "tool-inventory.json"
    payload = canonical_json_bytes(inventory)
    atomic_write_bytes(target, payload)
    return sha256_bytes(payload)


def validate_workflow(root: Path, pins: dict[str, Any]) -> None:
    path = root / ".github/workflows/go.yaml"
    text = path.read_text(encoding="utf-8")
    expected_uses = [
        pins["actions"]["checkout"],
        pins["actions"]["setup_go"],
        pins["actions"]["golangci_lint"],
        pins["actions"]["upload_artifact"],
    ]
    observed_uses = re.findall(r"(?m)^\s*(?:-\s*)?uses:\s*([^\s#]+)", text)
    required = [
        "name: go",
        "  pull_request:",
        "    branches: [main]",
        "permissions:\n  contents: read",
        "runs-on: ubuntu-24.04",
        "timeout-minutes: 75",
        "env:\n  PERSONAL_OS_CI_SYNTHETIC_PASSWORD: ci-only-synthetic",
        "image: " + pins["postgres"]["image"],
        "POSTGRES_PASSWORD: ${{ env.PERSONAL_OS_CI_SYNTHETIC_PASSWORD }}",
        '--health-cmd "pg_isready -U personal_os -d personal_os_ci"',
        "--health-interval 5s",
        "--health-timeout 5s",
        "--health-retries 12",
        "persist-credentials: false",
        "go-version-file: go.mod",
        "check-latest: false",
        "cache: false",
        "version: v2.15.0",
        "PERSONAL_OS_TEST_DSN:",
        "PERSONAL_OS_TEST_ADMIN_DSN:",
        "timeout --signal=TERM --kill-after=30s 3600s bash scripts/ci/run.sh",
        "if: always()",
        "path: .ci-evidence/**",
        "if-no-files-found: error",
        "retention-days: 7",
        "include-hidden-files: true",
        "- name: Install pinned Syft",
        "run: bash scripts/ci/install-syft.sh",
    ]
    missing = [fragment for fragment in required if fragment not in text]
    if observed_uses != expected_uses:
        raise ValueError("GitHub Actions workflow action refs differ from the adopted pin set")
    if missing:
        raise ValueError("GitHub Actions workflow is missing adopted settings: " + ", ".join(missing))
    expected_dsns = {
        "PERSONAL_OS_TEST_DSN": "postgresql://personal_os_ci_runtime:${{ env.PERSONAL_OS_CI_SYNTHETIC_PASSWORD }}@127.0.0.1:5432/personal_os_ci?sslmode=disable",
        "PERSONAL_OS_TEST_ADMIN_DSN": "postgresql://personal_os:${{ env.PERSONAL_OS_CI_SYNTHETIC_PASSWORD }}@127.0.0.1:5432/personal_os_ci?sslmode=disable",
    }
    for name, expected_dsn in expected_dsns.items():
        observed = [line.strip() for line in text.splitlines() if line.strip().startswith(f"{name}:")]
        if observed != [f"{name}: {expected_dsn}"]:
            raise ValueError("GitHub Actions PostgreSQL service DSN does not match the disposable service")
    if text.count("ci-only-synthetic") != 1:
        raise ValueError("GitHub Actions must define the synthetic PostgreSQL password exactly once")
    if "secrets." in text or "paths:" in text or "paths-ignore:" in text or "workflow_dispatch:" in text:
        raise ValueError("GitHub Actions workflow violates the adopted event/secret boundary")
    ci_path = root / ".github/workflows/ci.yaml"
    ci_text = ci_path.read_text(encoding="utf-8")
    if "name: ci" not in ci_text or "jobs:\n  docs:" not in ci_text:
        raise ValueError("existing docs workflow context is missing")


def validate_pins(root: Path) -> dict[str, Any]:
    pin_path = root / "scripts/ci/tool-pins.json"
    identity_path = pin_path.with_name("identity-realidp.py")
    identity_spec = importlib.util.spec_from_file_location("identity_realidp", identity_path)
    if identity_spec is None or identity_spec.loader is None:
        raise EvidenceError("E_INPUT_MISSING")
    identity_module = importlib.util.module_from_spec(identity_spec)
    sys.modules[identity_spec.name] = identity_module
    identity_spec.loader.exec_module(identity_module)
    identity_module.validate_pins(pin_path.read_bytes(), CONTRACT_SHA256)
    pins = read_json(pin_path)
    required_top_keys = {
        "schema_version", "contract_sha256", "verified_artifacts", "go", "atlas",
        "sqlc", "dbos", "golangci_lint", "syft", "postgres", "identity_realidp", "actions",
    }
    if (
        not isinstance(pins, dict)
        or set(pins) != required_top_keys
        or type(pins.get("schema_version")) is not int
        or pins.get("schema_version") != 1
    ):
        raise EvidenceError("E_SCHEMA")
    env = os.environ.copy()
    contract = pins.get("contract_sha256")
    if not isinstance(contract, str) or not re.fullmatch(r"[0-9a-f]{64}", contract):
        raise EvidenceError("E_SCHEMA")
    require_secret_free(contract, env, 4096)
    if contract != CONTRACT_SHA256:
        raise ValueError("tool pin manifest is not bound to the adopted contract")
    identity_pins = pins
    section_keys = {
        "go": {"version", "binary_sha256", "setup_go_release", "setup_go_archive_sha256", "archive_sha256", "source_url", "setup_go_archive_url", "license", "owner"},
        "atlas": {"version", "edition", "url", "binary_sha256", "source_archive_sha256", "license", "owner"},
        "sqlc": {"version", "url", "archive_sha256", "binary_sha256", "license", "owner"},
        "dbos": {"module", "version", "source_commit", "module_sum", "go_mod_sum", "zip_sha256", "license", "owner"},
        "golangci_lint": {"version", "url", "archive_sha256", "license", "owner"},
        "syft": {"version", "url", "archive_sha256", "binary_sha256", "license", "owner"},
        "postgres": {"image", "index_digest", "linux_amd64_digest", "config_digest", "server_version_num", "license", "owner"},
        "identity_realidp": {"platform", "images", "npm", "owner", "use", "excluded", "audit_required_before_start"},
        "actions": {"checkout", "setup_go", "golangci_lint", "upload_artifact"},
    }
    for section, keys in section_keys.items():
        value = pins.get(section)
        if not isinstance(value, dict) or set(value) != keys:
            raise EvidenceError("E_SCHEMA")
        if section == "identity_realidp":
            continue
        for field, item in value.items():
            if not isinstance(item, str):
                raise EvidenceError("E_SCHEMA")
            require_secret_free(item, env, 4096)
            if field.endswith("_sha256") or field in {"binary_sha256", "archive_sha256", "zip_sha256"}:
                if not re.fullmatch(r"[0-9a-f]{64}", item):
                    raise EvidenceError("E_SCHEMA")
            if field.endswith("_digest") and not re.fullmatch(r"sha256:[0-9a-f]{64}", item):
                raise EvidenceError("E_SCHEMA")
            if field == "source_commit" and not re.fullmatch(r"[0-9a-f]{40}", item):
                raise EvidenceError("E_SCHEMA")
    artifacts = pins.get("verified_artifacts")
    expected_artifacts = [
        ("go-official-linux-amd64", "https://dl.google.com/go/go1.27.4.linux-amd64.tar.gz", "7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840"),
        ("setup-go-linux-x64", "https://github.com/actions/go-versions/releases/download/1.27.4-42945153609/go-1.27.4-linux-x64.tar.gz", "dae9897ae6fceda276fdf32b0502125925a621af33044ef75074ded751c5a0b6"),
        ("atlas-community-executable", "https://atlasbinaries.com/atlas/atlas-community-linux-amd64-v1.4.0", "5f964b94afdb069661fb180fb07c2a536b8bccc6262296e3268411dfea3b95cc"),
        ("atlas-source-archive", "https://github.com/ariga/atlas/archive/refs/tags/v1.4.0.tar.gz", "572e85b029682e628475b4b8dfc330e10644810a4d7cba3daaa0cd7d7bdc8f34"),
        ("sqlc-linux-amd64-archive", "https://github.com/sqlc-dev/sqlc/releases/download/v1.31.1/sqlc_1.31.1_linux_amd64.tar.gz", "497ae4fcdfa64c5b0c311ffe4c2bd991e43991e82e5367792ed78bc2dca27354"),
        ("dbos-go-module-zip", "https://proxy.golang.org/github.com/dbos-inc/dbos-transact-golang/@v/v1.10.0.zip", "89cc78f0996e23d9f60c35ab97478d2e618d35c6a3c573c59c828445b360dd7a"),
        ("golangci-lint-linux-amd64-archive", "https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-amd64.tar.gz", "9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea"),
        ("syft-linux-amd64-archive", "https://github.com/anchore/syft/releases/download/v1.57.2/syft_1.57.2_linux_amd64.tar.gz", "ad92bd3ec1b94a3df01d4d0aec199afa9c42b72e86da436ff5f837914d32706b"),
        ("postgres-18.7-bookworm-oci-index", "docker.io/library/postgres:18.7-bookworm", "e742a2668255221388004f3a42b6150a2103f5054ab3a4a93ae9e4f01e551c35"),
        ("pocket-id-oci-index", "https://ghcr.io/v2/pocket-id/pocket-id/manifests/v3.0.0", "1245337d448f53626d7dad60babd8971360ffc1feef7950a49664b6ba69d7002"),
        ("pocket-id-amd64-manifest", "https://ghcr.io/v2/pocket-id/pocket-id/manifests/sha256:68a6777b39013c693357d6d102386141603df058e43e7f5d9c1d93ef89bee89c", "68a6777b39013c693357d6d102386141603df058e43e7f5d9c1d93ef89bee89c"),
        ("pocket-id-image-config", "https://ghcr.io/v2/pocket-id/pocket-id/blobs/sha256:b2ca0963c73f490a6298a3fd5d60b15c5b69972a620852065e9849171c98834d", "b2ca0963c73f490a6298a3fd5d60b15c5b69972a620852065e9849171c98834d"),
        ("playwright-oci-index", "https://mcr.microsoft.com/v2/playwright/manifests/v1.66.0-noble", "34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe"),
        ("playwright-amd64-manifest", "https://mcr.microsoft.com/v2/playwright/manifests/sha256:53d5d5e3cd8179ce4918b00797931f5bc2c4ea4963349bef423e6d43628308e9", "53d5d5e3cd8179ce4918b00797931f5bc2c4ea4963349bef423e6d43628308e9"),
        ("playwright-image-config", "https://mcr.microsoft.com/v2/playwright/blobs/sha256:4a2f204daed3246485dcb89b1acf670414e59dbd51aa4e8a49471e9eebcf15bd", "4a2f204daed3246485dcb89b1acf670414e59dbd51aa4e8a49471e9eebcf15bd"),
        ("playwright-1.66.0-tarball", "https://registry.npmjs.org/playwright/-/playwright-1.66.0.tgz", "b32ea4c01fcedb2ed06dbb1c220834880fd7429f5f34070430fd44f0d1ea4569"),
        ("playwright-core-1.66.0-tarball", "https://registry.npmjs.org/playwright-core/-/playwright-core-1.66.0.tgz", "48c71e982a7bfa578df2dd534f26aab915d19e85ea7aa931ea550da25ef30890"),
    ]
    if not isinstance(artifacts, list) or len(artifacts) != len(expected_artifacts):
        raise EvidenceError("E_SCHEMA")
    observed_artifacts = []
    for item in artifacts:
        if not isinstance(item, dict) or set(item) != {"name", "url", "sha256"}:
            raise EvidenceError("E_SCHEMA")
        if any(not isinstance(item.get(key), str) for key in ("name", "url", "sha256")):
            raise EvidenceError("E_SCHEMA")
        for value in item.values():
            require_secret_free(value, env, 4096)
        if not re.fullmatch(r"[0-9a-f]{64}", item["sha256"]):
            raise EvidenceError("E_SCHEMA")
        observed_artifacts.append((item["name"], item["url"], item["sha256"]))
    if observed_artifacts != expected_artifacts:
        raise ValueError("verified artifact pins differ from the adopted contract")
    expected_fields = {
        "go": {
            "version": "1.27.4",
            "binary_sha256": "de0ae3e082ce7599eae4fb69fa2ef1e43b8f31ffd3fce62cdf81930aa9005050",
            "setup_go_release": "1.27.4-42945153609",
            "setup_go_archive_sha256": "dae9897ae6fceda276fdf32b0502125925a621af33044ef75074ded751c5a0b6",
            "archive_sha256": "7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840",
            "source_url": "https://dl.google.com/go/go1.27.4.linux-amd64.tar.gz",
            "setup_go_archive_url": "https://github.com/actions/go-versions/releases/download/1.27.4-42945153609/go-1.27.4-linux-x64.tar.gz",
            "license": "BSD-3-Clause",
            "owner": "C-platform",
        },
        "atlas": {
            "version": "v1.4.0",
            "edition": "community",
            "url": "https://atlasbinaries.com/atlas/atlas-community-linux-amd64-v1.4.0",
            "binary_sha256": "5f964b94afdb069661fb180fb07c2a536b8bccc6262296e3268411dfea3b95cc",
            "source_archive_sha256": "572e85b029682e628475b4b8dfc330e10644810a4d7cba3daaa0cd7d7bdc8f34",
            "license": "Apache-2.0",
            "owner": "C-platform",
        },
        "sqlc": {
            "version": "v1.31.1",
            "url": "https://github.com/sqlc-dev/sqlc/releases/download/v1.31.1/sqlc_1.31.1_linux_amd64.tar.gz",
            "archive_sha256": "497ae4fcdfa64c5b0c311ffe4c2bd991e43991e82e5367792ed78bc2dca27354",
            "binary_sha256": "0496fbc18f603e2fbd10c752942d1389a1fa9bc3d18de7243ec00cccd611575f",
            "license": "MIT",
            "owner": "C-platform",
        },
        "dbos": {
            "module": "github.com/dbos-inc/dbos-transact-golang",
            "version": "v1.10.0",
            "source_commit": "9f5de5dcc6f7c31532933a12e29266e224dcb676",
            "module_sum": "h1:Aa9kWC6taHHsu1dpGRC1+/RxAyyzLnN1bqf/OORUpTk=",
            "go_mod_sum": "h1:Khazi13ysVF4Y7zfsERKk1u99Pu0RIawAoRC5OusAP8=",
            "zip_sha256": "89cc78f0996e23d9f60c35ab97478d2e618d35c6a3c573c59c828445b360dd7a",
            "license": "MIT",
            "owner": "P-delivery",
        },
        "golangci_lint": {
            "version": "v2.15.0",
            "url": "https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-amd64.tar.gz",
            "archive_sha256": "9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea",
            "license": "GPL-3.0-only (standalone CI development executable; not linked or redistributed in Core)",
            "owner": "C-platform",
        },
        "syft": {
            "version": "v1.57.2",
            "url": "https://github.com/anchore/syft/releases/download/v1.57.2/syft_1.57.2_linux_amd64.tar.gz",
            "archive_sha256": "ad92bd3ec1b94a3df01d4d0aec199afa9c42b72e86da436ff5f837914d32706b",
            "binary_sha256": "17cc40c1e40dbfdeb8c84b6d9928909bceb793f22e8a8023ef408625f1d96ec5",
            "license": "Apache-2.0",
            "owner": "C-platform",
        },
        "postgres": {
            "image": "docker.io/library/postgres:18.7-bookworm@sha256:e742a2668255221388004f3a42b6150a2103f5054ab3a4a93ae9e4f01e551c35",
            "index_digest": "sha256:e742a2668255221388004f3a42b6150a2103f5054ab3a4a93ae9e4f01e551c35",
            "linux_amd64_digest": "sha256:e7213419f07ddec4185ba84d357ab644cf19c52e7ef95ac59ff37cb6c8e1c763",
            "config_digest": "sha256:b13c09fd6715320d084ad6f6f91373d07129f4678d3776b63291f1354a838be3",
            "server_version_num": "180007",
            "license": "PostgreSQL (database); Debian/GNU components remain separate",
            "owner": "C-platform",
        },
        "identity_realidp": {
            "platform": "linux/amd64",
            "images": {
                "pocket-id": {"version": "v3.0.0", "image": "ghcr.io/pocket-id/pocket-id:v3.0.0", "index_digest": "sha256:1245337d448f53626d7dad60babd8971360ffc1feef7950a49664b6ba69d7002", "linux_amd64_digest": "sha256:68a6777b39013c693357d6d102386141603df058e43e7f5d9c1d93ef89bee89c", "config_digest": "sha256:b2ca0963c73f490a6298a3fd5d60b15c5b69972a620852065e9849171c98834d", "license": "BSD-2-Clause", "owner": "D-identity / C-platform"},
                "playwright": {"version": "v1.66.0-noble", "image": "mcr.microsoft.com/playwright:v1.66.0-noble", "index_digest": "sha256:34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe", "linux_amd64_digest": "sha256:53d5d5e3cd8179ce4918b00797931f5bc2c4ea4963349bef423e6d43628308e9", "config_digest": "sha256:4a2f204daed3246485dcb89b1acf670414e59dbd51aa4e8a49471e9eebcf15bd", "license": "Playwright Apache-2.0; Chromium/BSD and third-party; Ubuntu/GNU mixed", "owner": "C-platform"},
            },
            "npm": {
                "playwright": {"version": "1.66.0", "tarball": "https://registry.npmjs.org/playwright/-/playwright-1.66.0.tgz", "sha256": "b32ea4c01fcedb2ed06dbb1c220834880fd7429f5f34070430fd44f0d1ea4569", "integrity": "sha512-GG19jftmeefQi14e+ovv4xQP+ZSZubqV7ZMcszvP27vE9Ke2SX/RlwmToHvq+IWCTZnidHuEWgdG3j8tqgwTfg==", "license": "Apache-2.0", "owner": "C-platform"},
                "playwright-core": {"version": "1.66.0", "tarball": "https://registry.npmjs.org/playwright-core/-/playwright-core-1.66.0.tgz", "sha256": "48c71e982a7bfa578df2dd534f26aab915d19e85ea7aa931ea550da25ef30890", "integrity": "sha512-VjAtmvoI0E5oNYeas7l4sVNybr2Q0fW67YLQGdXQgYvG4YV2DivtSDRaKnVuJuRYhqE6lBs/Mbq7B0FELupSjA==", "license": "Apache-2.0", "owner": "C-platform"},
            },
            "owner": "C-platform supply; D-identity tests",
            "use": "synthetic_hosted_CI_only",
            "excluded": ["authentik", "new_postgres_service"],
            "audit_required_before_start": True,
        },
        "actions": {
            "checkout": "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
            "setup_go": "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5",
            "golangci_lint": "golangci/golangci-lint-action@ba0d7d2ec06a0ea1cb5fa41b2e4a3ab91d21278a",
            "upload_artifact": "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9",
        },
    }
    for section, fields in expected_fields.items():
        actual = pins.get(section)
        if not isinstance(actual, dict) or (actual != fields if section == "identity_realidp" else any(actual[key] != value for key, value in fields.items())):
            raise ValueError(section + " pins differ from the adopted contract")
    validate_workflow(root, pins)
    return {
        "schema_version": 1,
        "contract_sha256": contract,
        "verified_artifacts": [
            {"name": item["name"], "url": item["url"], "sha256": item["sha256"]}
            for item in artifacts
        ],
        "go": {key: pins["go"][key] for key in section_keys["go"]},
        "atlas": {key: pins["atlas"][key] for key in section_keys["atlas"]},
        "sqlc": {key: pins["sqlc"][key] for key in section_keys["sqlc"]},
        "dbos": {key: pins["dbos"][key] for key in section_keys["dbos"]},
        "golangci_lint": {key: pins["golangci_lint"][key] for key in section_keys["golangci_lint"]},
        "syft": {key: pins["syft"][key] for key in section_keys["syft"]},
        "postgres": {key: pins["postgres"][key] for key in section_keys["postgres"]},
        "identity_realidp": identity_pins["identity_realidp"],
        "actions": {key: pins["actions"][key] for key in section_keys["actions"]},
    }


def run_process(
    command: list[str], cwd: Path, env: dict[str, str], timeout: int
) -> subprocess.CompletedProcess[str] | None:
    try:
        return subprocess.run(
            command,
            cwd=cwd,
            env=env,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
    except FileNotFoundError:
        return None
    except subprocess.TimeoutExpired:
        return subprocess.CompletedProcess(command, EXIT_TIMEOUT, "", "timed out")


def discover_packages(
    go: str, cwd: Path, pattern: str, tags: str | None, env: dict[str, str], timeout: int
) -> list[dict[str, Any]]:
    command = [go, "list", "-json"]
    if tags:
        command.append("-tags=" + tags)
    command.append(pattern)
    result = run_process(command, cwd, env, timeout)
    if result is None:
        raise RuntimeError("required Go executable is unavailable")
    if result.returncode == EXIT_TIMEOUT:
        raise TimeoutError("Go package discovery timed out")
    if result.returncode != 0:
        raise RuntimeError("Go package discovery failed")
    try:
        packages = parse_json_stream(result.stdout)
    except (json.JSONDecodeError, ValueError) as error:
        raise ValueError("Go package discovery returned malformed JSON") from error
    return [package for package in packages if package_test_files(package)]


def list_tests(
    go: str, package: dict[str, Any], cwd: Path, tags: str | None, env: dict[str, str], timeout: int
) -> list[str]:
    command = [go, "test", "-list", "^Test"]
    if tags:
        command.extend(("-tags", tags))
    command.append(package["ImportPath"])
    result = run_process(command, cwd, env, timeout)
    if result is None:
        raise RuntimeError("required Go executable is unavailable")
    if result.returncode == EXIT_TIMEOUT:
        raise TimeoutError("Go test discovery timed out")
    if result.returncode != 0:
        raise RuntimeError("Go test discovery failed")
    return [line.strip() for line in result.stdout.splitlines() if re.fullmatch(r"Test[A-Za-z0-9_]+", line.strip())]


def check_database(root: Path, env: dict[str, str], pins: dict[str, Any]) -> None:
    if not env.get("PERSONAL_OS_TEST_DSN") or not env.get("PERSONAL_OS_TEST_ADMIN_DSN"):
        raise RuntimeError("required PostgreSQL DSN is unavailable")
    pg_isready = shutil.which("pg_isready")
    psql = shutil.which("psql")
    if not pg_isready or not psql:
        raise RuntimeError("required PostgreSQL client tool is unavailable")
    wrapper = root / "scripts/ci/with-postgres-dsn.py"
    ready = run_process(
        [sys.executable, str(wrapper), "PERSONAL_OS_TEST_DSN", pg_isready],
        root,
        env,
        10,
    )
    if ready is None or ready.returncode != 0:
        raise RuntimeError("PostgreSQL service is not ready")
    query = run_process(
        [sys.executable, str(wrapper), "PERSONAL_OS_TEST_DSN", psql, "-X", "-v", "ON_ERROR_STOP=1", "-At", "-c", "SHOW server_version_num"],
        root,
        env,
        10,
    )
    if query is None or query.returncode != 0:
        raise RuntimeError("PostgreSQL version query failed")
    if query.stdout.strip() != pins["postgres"]["server_version_num"]:
        raise RuntimeError("PostgreSQL server version does not match the pin")


def manifest_cases(
    root: Path,
    suite: str,
    suite_dir: Path | None,
    packages: list[dict[str, Any]],
    tests_by_package: dict[str, list[str]],
    output: Path,
) -> tuple[list[dict[str, str]], str]:
    env = os.environ.copy()
    if suite == "unit":
        cases: list[dict[str, str]] = []
        if (
            len(packages) > MAX_GO_PACKAGES
            or len(tests_by_package) > MAX_GO_PACKAGES
            or sum(map(len, tests_by_package.values())) > MAX_GO_CASES
        ):
            raise EvidenceError("E_LIMIT")
        package_by_path = {package["ImportPath"]: package for package in packages}
        for import_path, names in tests_by_package.items():
            package = package_by_path[import_path]
            package_dir = Path(package["Dir"])
            files = package_test_files(package)
            for name in names:
                why, risk, _ = source_intent(package_dir, files, name)
                if not why or not risk:
                    raise EvidenceError("E_SCHEMA")
                require_identifier(import_path, env)
                require_identifier(name, env)
                for value in (why, risk, "ci-v1/unit"):
                    require_secret_free(value, env, 16_384)
                cases.append(
                    {
                        "package": import_path,
                        "test": name,
                        "why": why,
                        "risk": risk,
                        "contract": "ci-v1/unit",
                    }
                )
        archtest = next((path for path in tests_by_package if path.endswith("/internal/archtest")), None)
        if not archtest or not {"TestRepositoryTestIntent", "TestTestIntentBoundaries"}.issubset(tests_by_package[archtest]):
            raise ValueError("unit discovery did not include the required architecture tests")
        manifest = {"schema_version": 1, "suite": "unit", "cases": cases}
    else:
        assert suite_dir is not None
        path = suite_dir / "cases.json"
        data = read_json(path)
        if (
            not isinstance(data, dict)
            or set(data) != {"schema_version", "suite", "cases"}
            or type(data.get("schema_version")) is not int
            or data.get("schema_version") != 1
        ):
            raise EvidenceError("E_SCHEMA")
        expected_suite = "poc:" + suite.removeprefix("poc:") if suite.startswith("poc:") else suite
        if (
            data.get("suite") != expected_suite
            or not isinstance(data.get("cases"), list)
            or not data["cases"]
        ):
            raise EvidenceError("E_SCHEMA")
        if len(data["cases"]) > MAX_GO_CASES:
            raise EvidenceError("E_LIMIT")
        cases = []
        seen: set[tuple[str, str]] = set()
        discovered = set(tests_by_package)
        for source_case in data["cases"]:
            fields = ("package", "test", "why", "risk", "contract")
            if (
                not isinstance(source_case, dict)
                or set(source_case) != set(fields)
                or any(
                    not isinstance(source_case.get(key), str)
                    or not source_case[key].strip()
                    or len(source_case[key].encode("utf-8", errors="strict")) > 16_384
                    for key in fields
                )
            ):
                raise EvidenceError("E_SCHEMA")
            case = {key: source_case[key] for key in fields}
            require_identifier(case["package"], env)
            require_identifier(case["test"], env)
            for value in (case["why"], case["risk"], case["contract"]):
                require_secret_free(value, env, 16_384)
            key = (case["package"], case["test"])
            if key in seen:
                raise EvidenceError("E_SCHEMA")
            seen.add(key)
            if case["package"] not in discovered or case["test"] not in tests_by_package[case["package"]]:
                raise EvidenceError("E_SCHEMA")
            package = next(item for item in packages if item["ImportPath"] == case["package"])
            why, risk, contract = source_intent(
                Path(package["Dir"]), package_test_files(package), case["test"]
            )
            if not why or not risk or not contract:
                raise EvidenceError("E_SCHEMA")
            cases.append(case)
        discovered_cases = {
            (package, name)
            for package, names in tests_by_package.items()
            for name in names
        }
        if seen != discovered_cases:
            raise EvidenceError("E_SCHEMA")
        manifest = {"schema_version": 1, "suite": expected_suite, "cases": cases}
    if not cases:
        raise EvidenceError("E_SCHEMA")
    by_package: dict[str, set[str]] = {}
    for case in cases:
        by_package.setdefault(case["package"], set()).add(case["test"])
    if set(by_package) != set(tests_by_package):
        raise EvidenceError("E_SCHEMA")
    manifest_bytes = canonical_json_bytes(manifest)
    atomic_write_bytes(output / "cases-manifest.json", manifest_bytes)
    return cases, sha256_bytes(manifest_bytes)


def validate_events(
    text: str, expected: set[tuple[str, str]], env: dict[str, str]
) -> tuple[list[dict[str, Any]], int, int, list[str]]:
    try:
        encoded_stream = text.encode("utf-8", errors="strict")
    except UnicodeEncodeError as error:
        raise EvidenceError("E_JSON_UTF8") from error
    if len(encoded_stream) > MAX_JSONL_STREAM_BYTES or len(expected) > MAX_GO_CASES:
        raise EvidenceError("E_LIMIT")
    allowed_actions = {
        "start",
        "run",
        "pause",
        "cont",
        "pass",
        "bench",
        "fail",
        "output",
        "skip",
        "attr",
        "build-output",
        "build-fail",
    }
    output_types = {"", "frame", "error", "error-continue"}
    events: list[dict[str, Any]] = []
    expected_by_package: dict[str, set[str]] = {}
    for package, test in expected:
        expected_by_package.setdefault(package, set()).add(test)
    expected_packages = set(expected_by_package)
    if len(expected_packages) > MAX_GO_PACKAGES:
        raise EvidenceError("E_LIMIT")
    build_failures: set[str] = set()
    referenced_builds: set[str] = set()
    build_failed_packages: set[str] = set()
    try:
        physical_lines = text.split("\n")
        for index, line in enumerate(physical_lines):
            physical_line = line + ("\n" if index < len(physical_lines) - 1 else "")
            if len(physical_line.encode("utf-8")) > MAX_JSONL_LINE_BYTES:
                raise EvidenceError("E_LIMIT")
            if not line.strip():
                continue
            if len(events) >= MAX_JSONL_RECORDS:
                raise EvidenceError("E_LIMIT")
            event = strict_json_loads(line, MAX_JSONL_LINE_BYTES)
            if not isinstance(event, dict):
                raise EvidenceError("E_SCHEMA")
            action = event.get("Action")
            package = event.get("Package")
            test = event.get("Test")
            if not isinstance(action, str) or action not in allowed_actions:
                raise EvidenceError("E_SCHEMA")
            if action in {"build-output", "build-fail"}:
                import_path = event.get("ImportPath")
                expected_shape = {"Action", "ImportPath"}
                if action == "build-output":
                    expected_shape.add("Output")
                if (
                    set(event) != expected_shape
                    or not isinstance(import_path, str)
                    or not import_path.strip()
                ):
                    raise EvidenceError("E_SCHEMA")
                require_identifier(import_path, env)
                if action == "build-output":
                    if not isinstance(event["Output"], str) or not event["Output"]:
                        raise EvidenceError("E_SCHEMA")
                    body_bytes = len(event["Output"].encode("utf-8", errors="strict"))
                    if body_bytes > 983_040:
                        raise EvidenceError("E_LIMIT")
                    contains_known_secret(event["Output"], env)
                    if import_path in build_failures:
                        raise EvidenceError("E_SCHEMA")
                else:
                    if import_path in build_failures:
                        raise EvidenceError("E_SCHEMA")
                    build_failures.add(import_path)
                events.append(project_go_event(event))
                continue
            required = {"Time", "Action", "Package"}
            optional = {"Test"}
            if action in {"run", "pause", "cont", "bench"}:
                required.add("Test")
            if action in {"pass", "bench", "fail", "skip"}:
                optional.add("Elapsed")
            if action == "fail":
                optional.add("FailedBuild")
            if action == "output":
                required.add("Output")
                optional.add("OutputType")
            if action == "attr":
                required.add("Test")
                optional.update(("Key", "Value"))
            if not required.issubset(event) or not set(event).issubset(required | optional):
                raise EvidenceError("E_SCHEMA")
            if action == "start" and "Test" in event:
                raise EvidenceError("E_SCHEMA")
            if "ImportPath" in event:
                raise EvidenceError("E_SCHEMA")
            if not isinstance(package, str) or not package:
                raise EvidenceError("E_SCHEMA")
            require_identifier(package, env)
            if "Test" in event and (not isinstance(test, str) or not test):
                raise EvidenceError("E_SCHEMA")
            if test is not None:
                require_identifier(test, env)
            timestamp = event["Time"]
            if not isinstance(timestamp, str) or not re.fullmatch(
                r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})",
                timestamp,
            ):
                raise EvidenceError("E_SCHEMA")
            if len(timestamp.encode("utf-8")) > 64:
                raise EvidenceError("E_LIMIT")
            try:
                datetime.fromisoformat(timestamp.replace("Z", "+00:00"))
            except ValueError as error:
                raise EvidenceError("E_SCHEMA") from error
            if "Elapsed" in event:
                elapsed = event["Elapsed"]
                if (
                    action not in {"pass", "bench", "fail", "skip"}
                    or isinstance(elapsed, bool)
                    or not isinstance(elapsed, (int, float))
                ):
                    raise EvidenceError("E_SCHEMA")
                if elapsed < 0 or elapsed > 86_400 or (isinstance(elapsed, float) and not math.isfinite(elapsed)):
                    raise EvidenceError("E_SCHEMA")
            if action == "output":
                if not isinstance(event.get("Output"), str):
                    raise EvidenceError("E_SCHEMA")
                body_bytes = len(event["Output"].encode("utf-8", errors="strict"))
                if body_bytes > 65_536:
                    raise EvidenceError("E_LIMIT")
                contains_known_secret(event["Output"], env)
                output_type = event.get("OutputType", "")
                if not isinstance(output_type, str) or output_type not in output_types:
                    raise EvidenceError("E_SCHEMA")
            elif "Output" in event or "OutputType" in event:
                raise EvidenceError("E_SCHEMA")
            if "FailedBuild" in event and (
                action != "fail"
                or test is not None
                or not isinstance(event["FailedBuild"], str)
                or not event["FailedBuild"].strip()
            ):
                raise EvidenceError("E_SCHEMA")
            if "FailedBuild" in event:
                require_identifier(event["FailedBuild"], env)
            if action == "attr":
                if test is None or any(
                    key in event and not isinstance(event[key], str)
                    for key in ("Key", "Value")
                ):
                    raise EvidenceError("E_SCHEMA")
                key = event.get("Key", "")
                value = event.get("Value", "")
                if len(key.encode("utf-8", errors="strict")) > 65_536 or len(value.encode("utf-8", errors="strict")) > 65_536:
                    raise EvidenceError("E_LIMIT")
                if any(character.isspace() for character in key) or "\r" in value or "\n" in value:
                    raise EvidenceError("E_SCHEMA")
                contains_known_secret(key, env)
                contains_known_secret(value, env)
                event["Key"] = key
                event["Value"] = value
            elif "Key" in event or "Value" in event:
                raise EvidenceError("E_SCHEMA")
            if action in {"run", "pause", "cont", "bench"} and test is None:
                raise EvidenceError("E_SCHEMA")
            if action == "start" and test is not None:
                raise EvidenceError("E_SCHEMA")
            if action == "bench" and not test.startswith("Benchmark"):
                raise EvidenceError("E_SCHEMA")
            events.append(project_go_event(event))
    except EvidenceError:
        raise
    except (json.JSONDecodeError, ValueError, UnicodeEncodeError) as error:
        raise EvidenceError("E_SCHEMA") from error
    if not events:
        raise ValueError("Go test produced no JSONL events")

    runs: set[tuple[str, str]] = set()
    terminals: dict[tuple[str, str], str] = {}
    paused: set[tuple[str, str]] = set()
    package_starts: set[str] = set()
    package_terminals: dict[str, str] = {}
    problems: list[str] = []
    for event in events:
        action = event["Action"]
        if action in {"build-output", "build-fail"}:
            continue
        package = event["Package"]
        test = event.get("Test")
        if package not in expected_packages:
            raise ValueError("Go test JSON contains an unexpected package")
        if package in package_terminals:
            raise ValueError("Go test JSON contains events after a package terminal")
        if action == "start":
            if package in package_starts:
                raise ValueError("Go test JSON contains a duplicate package start")
            package_starts.add(package)
            continue
        if package not in package_starts:
            raise ValueError("Go test JSON event precedes its package start")
        if test is None:
            if action == "output":
                continue
            if action not in {"pass", "fail", "skip"}:
                raise ValueError("Go test action is invalid at package scope")
            failed_build = event.get("FailedBuild")
            if any(event_package == package for event_package, _ in paused):
                raise ValueError("Go package terminated while a test remained paused")
            if failed_build is not None:
                if failed_build not in build_failures:
                    raise ValueError("Go test package references an unknown build failure")
                if any(
                    event_package == package
                    for event_package, _ in runs | set(terminals)
                ):
                    raise ValueError("Go test package has test events despite a build failure")
                referenced_builds.add(failed_build)
                build_failed_packages.add(package)
            missing = [
                case
                for case in expected_by_package[package]
                if (package, case) not in terminals
                or (
                    (package, case) not in runs
                    and not (
                        case.startswith("Benchmark")
                        and terminals[(package, case)] in {"bench", "fail"}
                    )
                )
            ]
            unfinished = [
                name
                for event_package, name in runs
                if event_package == package and (event_package, name) not in terminals
            ]
            if (missing or unfinished) and package not in build_failed_packages:
                raise ValueError("Go test package terminated before all cases")
            package_terminals[package] = action
            if action == "skip":
                problems.append("skipped test")
            elif action == "fail":
                problems.append("failed test")
            continue

        root_test = next(
            (
                case
                for case in expected_by_package[package]
                if test == case or test.startswith(case + "/")
            ),
            None,
        )
        if root_test is None:
            raise ValueError("Go test JSON contains an unexpected test")
        key = (package, test)
        if action == "run":
            if key in runs or key in terminals:
                raise ValueError("Go test JSON contains a duplicate test run")
            runs.add(key)
        elif action == "pause":
            if key not in runs or key in terminals or key in paused or test.startswith("Benchmark"):
                raise ValueError("Go test pause event is out of sequence")
            paused.add(key)
        elif action == "cont":
            if key not in paused or key in terminals:
                raise ValueError("Go test continue event is out of sequence")
            paused.remove(key)
        elif action == "output":
            if (key not in runs and not test.startswith("Benchmark")) or key in terminals:
                raise ValueError("Go test output event is out of sequence")
        elif action == "attr":
            if key not in runs or key in terminals:
                raise ValueError("Go test attribute event is out of sequence")
        elif action in {"pass", "bench", "fail", "skip"}:
            if key not in runs and not (
                test.startswith("Benchmark") and action in {"bench", "fail"}
            ):
                raise ValueError("Go test terminal event precedes its run")
            if key in terminals:
                raise ValueError("Go test JSON contains a duplicate test terminal")
            if key in paused:
                raise ValueError("Go test terminal event precedes continue")
            terminals[key] = action
            if action == "fail" and "failed test" not in problems:
                problems.append("failed test")
            elif action == "skip" and "skipped test" not in problems:
                problems.append("skipped test")

    if referenced_builds != build_failures:
        raise ValueError("Go build failure lacks a matching package terminal")
    missing_cases = [
        (package, test)
        for package, tests in expected_by_package.items()
        for test in tests
        if package not in build_failed_packages
        and (
            (package, test) not in terminals
            or (
                (package, test) not in runs
                and not (
                    test.startswith("Benchmark")
                    and terminals[(package, test)] in {"bench", "fail"}
                )
            )
        )
    ]
    if missing_cases:
        raise ValueError("Go test JSON lacks a test run or terminal event")
    missing_packages = expected_packages - package_terminals.keys()
    if missing_packages:
        raise ValueError("Go test JSON lacks a package terminal event")
    passed = sum(
        1
        for package, test in expected
        if terminals.get((package, test)) == "pass"
    )
    package_passes = sum(action == "pass" for action in package_terminals.values())
    return events, passed, package_passes, problems


def validate_runtime_manifest(data: Any, env: dict[str, str]) -> dict[str, Any]:
    if (
        not isinstance(data, dict)
        or set(data) != {"schema_version", "suite", "cases"}
        or type(data.get("schema_version")) is not int
        or data.get("schema_version") != 1
        or data.get("suite") != "runtime-smoke"
        or not isinstance(data.get("cases"), list)
        or len(data["cases"]) != len(RUNTIME_SMOKE_CASES)
    ):
        raise EvidenceError("E_SCHEMA")
    rows: list[dict[str, str]] = []
    seen: set[str] = set()
    fields = ("case_id", "why", "risk", "contract")
    for source_row in data["cases"]:
        if (
            not isinstance(source_row, dict)
            or set(source_row) != set(fields)
            or any(
                not isinstance(source_row.get(field), str)
                or not source_row[field].strip()
                or len(source_row[field].encode("utf-8", errors="strict")) > 16_384
                or any(ord(character) < 32 for character in source_row[field])
                for field in fields
            )
        ):
            raise EvidenceError("E_SCHEMA")
        row = {field: source_row[field] for field in fields}
        require_identifier(row["case_id"], env, 32)
        for field in ("why", "risk", "contract"):
            require_secret_free(row[field], env, 16_384)
        if row["case_id"] in seen:
            raise EvidenceError("E_SCHEMA")
        seen.add(row["case_id"])
        rows.append(row)
    if seen != RUNTIME_SMOKE_CASES:
        raise EvidenceError("E_SCHEMA")
    return {"schema_version": 1, "suite": "runtime-smoke", "cases": rows}


def validate_strict_manifest(path: Path) -> dict[str, Any]:
    env = os.environ.copy()
    data = read_json(path)
    fields = {"schema_version", "required_suites", "required_pocs", "cases", "producer_contract_sha256"}
    if (
        not isinstance(data, dict)
        or set(data) != fields
        or type(data.get("schema_version")) is not int
        or data.get("schema_version") != 1
    ):
        raise EvidenceError("E_SCHEMA")
    if data.get("required_suites") != list(STRICT_REQUIRED_SUITES) or data.get("required_pocs") != list(POCS):
        raise EvidenceError("E_SCHEMA")
    cases = data.get("cases")
    if not isinstance(cases, list) or not cases:
        raise EvidenceError("E_SCHEMA")
    if len(cases) > MAX_STRICT_CASES:
        raise EvidenceError("E_LIMIT")
    seen: set[tuple[str, str, str]] = set()
    projected_cases: list[dict[str, str]] = []
    for case in cases:
        case_fields = {"suite", "package", "test"}
        if (
            not isinstance(case, dict)
            or set(case) != case_fields
            or any(
                not isinstance(case.get(key), str)
                or not case[key].strip()
                or len(case[key].encode("utf-8", errors="strict")) > 4096
                for key in case_fields
            )
        ):
            raise EvidenceError("E_SCHEMA")
        if case["suite"] not in STRICT_REQUIRED_SUITES and case["suite"] not in {
            "poc:" + poc for poc in POCS
        }:
            raise EvidenceError("E_SCHEMA")
        for value in (case["suite"], case["package"], case["test"]):
            require_identifier(value, env)
        key = (case["suite"], case["package"], case["test"])
        if key in seen:
            raise EvidenceError("E_SCHEMA")
        seen.add(key)
        projected_cases.append({field: case[field] for field in ("suite", "package", "test")})
    digests = data.get("producer_contract_sha256")
    if not isinstance(digests, dict) or not digests:
        raise EvidenceError("E_SCHEMA")
    if len(digests) > MAX_PRODUCER_MAP_ENTRIES:
        raise EvidenceError("E_LIMIT")
    projected_digests: dict[str, str] = {}
    for producer, digest in digests.items():
        if (
            not isinstance(producer, str)
            or not producer.strip()
            or not isinstance(digest, str)
            or not re.fullmatch(r"[0-9a-f]{64}", digest)
        ):
            raise EvidenceError("E_SCHEMA")
        require_identifier(producer, env)
        require_secret_free(digest, env, 64)
        projected_digests[producer] = digest
    return {
        "schema_version": 1,
        "required_suites": list(STRICT_REQUIRED_SUITES),
        "required_pocs": list(POCS),
        "cases": projected_cases,
        "producer_contract_sha256": projected_digests,
    }


def strict_required_inputs(root: Path) -> list[str]:
    missing: list[str] = []
    for suite in STRICT_REQUIRED_SUITES:
        if suite in {"unit", "runtime-smoke"}:
            continue
        suite_dir = root / "tests" / SUITE_DIRS[suite]
        if not suite_dir.is_dir():
            missing.append(str(suite_dir))
        elif not (suite_dir / "cases.json").is_file():
            missing.append(str(suite_dir / "cases.json"))
    checks = sorted((root / "scripts/checks").glob("*.sh"), key=lambda path: path.name.encode())
    if not checks:
        missing.append(str(root / "scripts/checks/*.sh"))
    elif any(path.is_symlink() or not path.is_file() for path in checks):
        missing.append("scripts/checks contains a non-regular shell hook")
    for poc in POCS:
        module = root / "experiments" / poc
        required = ("go.mod", "cases.json", "README.md")
        if not module.is_dir() or any(not (module / name).is_file() for name in required) or not list(module.rglob("*_test.go")):
            missing.append(str(module) + " (module, cases, README, and tests required)")
    return missing


def strict_case_union(root: Path) -> set[tuple[str, str, str]]:
    env = os.environ.copy()
    cases: set[tuple[str, str, str]] = set()
    for suite in STRICT_REQUIRED_SUITES:
        if suite in {"unit", "runtime-smoke"}:
            continue
        path = root / "tests" / SUITE_DIRS[suite] / "cases.json"
        data = read_json(path)
        if (
            not isinstance(data, dict)
            or set(data) != {"schema_version", "suite", "cases"}
            or type(data.get("schema_version")) is not int
            or data.get("schema_version") != 1
            or data.get("suite") != suite
            or not isinstance(data.get("cases"), list)
            or not data["cases"]
        ):
            raise EvidenceError("E_SCHEMA")
        if len(data["cases"]) > MAX_GO_CASES:
            raise EvidenceError("E_LIMIT")
        for case in data["cases"]:
            fields = {"package", "test", "why", "risk", "contract"}
            if (
                not isinstance(case, dict)
                or set(case) != fields
                or any(
                    not isinstance(case.get(key), str)
                    or not case[key].strip()
                    or len(case[key].encode("utf-8", errors="strict")) > 16_384
                    for key in fields
                )
            ):
                raise EvidenceError("E_SCHEMA")
            require_identifier(case["package"], env)
            require_identifier(case["test"], env)
            for value in (case["why"], case["risk"], case["contract"]):
                require_secret_free(value, env, 16_384)
            cases.add((suite, case["package"], case["test"]))
            if len(cases) > MAX_STRICT_CASES:
                raise EvidenceError("E_LIMIT")
    for poc in POCS:
        path = root / "experiments" / poc / "cases.json"
        data = read_json(path)
        if (
            not isinstance(data, dict)
            or set(data) != {"schema_version", "suite", "cases"}
            or type(data.get("schema_version")) is not int
            or data.get("schema_version") != 1
            or data.get("suite") != "poc:" + poc
            or not isinstance(data.get("cases"), list)
            or not data["cases"]
        ):
            raise EvidenceError("E_SCHEMA")
        if len(data["cases"]) > MAX_GO_CASES:
            raise EvidenceError("E_LIMIT")
        for case in data["cases"]:
            fields = {"package", "test", "why", "risk", "contract"}
            if (
                not isinstance(case, dict)
                or set(case) != fields
                or any(
                    not isinstance(case.get(key), str)
                    or not case[key].strip()
                    or len(case[key].encode("utf-8", errors="strict")) > 16_384
                    for key in fields
                )
            ):
                raise EvidenceError("E_SCHEMA")
            require_identifier(case["package"], env)
            require_identifier(case["test"], env)
            for value in (case["why"], case["risk"], case["contract"]):
                require_secret_free(value, env, 16_384)
            cases.add(("poc:" + poc, case["package"], case["test"]))
            if len(cases) > MAX_STRICT_CASES:
                raise EvidenceError("E_LIMIT")
    return cases


def main() -> int:
    if len(sys.argv) < 2:
        print("E_USAGE", file=sys.stderr)
        return EXIT_USAGE
    suite = sys.argv[1]
    if suite == "poc":
        if len(sys.argv) != 3 or sys.argv[2] not in POCS:
            print("E_USAGE", file=sys.stderr)
            return EXIT_USAGE
        suite = "poc:" + sys.argv[2]
    elif suite not in SUITES or len(sys.argv) != 2:
        print("E_USAGE", file=sys.stderr)
        return EXIT_USAGE

    script_root = Path(__file__).resolve().parents[2]
    root = script_root
    suite_name = suite.replace(":", "-")
    output = root / ".ci-evidence" / suite_name
    output.mkdir(parents=True, exist_ok=True)
    events_path = output / "events.jsonl"
    summary_path = output / "summary.json"
    for name in ("summary.json", "tool-inventory.json", "cases-manifest.json", "shell-events.jsonl"):
        stale = output / name
        if stale.is_file() and not stale.is_symlink():
            stale.unlink()
    atomic_write_bytes(events_path, canonical_json_bytes({"kind": "dispatcher_run", "suite": suite, "action": "run"}))
    pins: dict[str, Any] | None = None
    inventory_sha: str | None = None
    manifest_sha: str | None = None
    expected_count = 0
    observed_pass_count = 0
    skipped_count = 0
    status = "fail"
    event_format = "go-test2json"
    code = 1

    def finish(message: str | None = None) -> int:
        nonlocal code, event_format, status
        runner, runner_uname = runner_metadata(root)
        run_id = os.environ.get("GITHUB_RUN_ID", "local-" + str(time.time_ns()))
        run_attempt = os.environ.get("GITHUB_RUN_ATTEMPT", "1")
        metadata = (runner, runner_uname, run_id, run_attempt)
        if any(
            len(value.encode("utf-8", errors="strict")) > 4096
            or contains_known_secret(value, os.environ)
            or any(character in value for character in "\x00\r\n")
            for value in metadata
        ):
            runner = runner_uname = run_id = run_attempt = "unavailable"
            code = EXIT_CASES
            status = "fail"
        if code != 0:
            with events_path.open("a", encoding="utf-8") as events_file:
                events_file.write(canonical_json_bytes({
                    "kind": "dispatcher_run", "suite": suite, "action": "fail", "exit_code": code
                }).decode("utf-8"))
            event_format = "aggregate"
        if message:
            print(message, file=sys.stderr)
        summary = {
            "schema_version": 1,
            "suite": suite,
            "scope": "strict-wave1" if suite == "strict-wave1" else "bootstrap" if suite in {"unit", "runtime-smoke"} else "available",
            "status": status,
            "expected_cases": expected_count,
            "observed_pass_cases": observed_pass_count,
            "skipped_cases": skipped_count,
            "exit_code": code,
            "base_oid": "",
            "tool_inventory_sha256": inventory_sha,
            "cases_manifest_sha256": manifest_sha,
            "events_sha256": sha256_bytes(events_path.read_bytes()),
            "event_format": event_format,
            "runner_image_version": runner,
            "runner_uname": runner_uname,
            "run_id": run_id,
            "run_attempt": run_attempt,
        }
        git = shutil.which("git")
        if git:
            result = run_process([git, "rev-parse", "HEAD"], root, os.environ.copy(), 5)
            if result and result.returncode == 0:
                summary["base_oid"] = result.stdout.strip()
        atomic_write_bytes(summary_path, canonical_json_bytes(summary))
        return code

    try:
        pins = validate_pins(root)
    except EvidenceError as error:
        code = EXIT_CASES
        return finish(error.code)
    except (OSError, ValueError, KeyError, TypeError):
        code = EXIT_UNAVAILABLE
        return finish("E_PIN_UNAVAILABLE")
    go = shutil.which("go")
    if not go:
        code = EXIT_UNAVAILABLE
        return finish("E_GO_UNAVAILABLE")
    go_path = Path(go).resolve()
    try:
        observed_hash = sha256_bytes(go_path.read_bytes())
    except OSError:
        code = EXIT_UNAVAILABLE
        return finish("E_GO_UNAVAILABLE")
    if observed_hash != pins["go"]["binary_sha256"]:
        code = EXIT_UNAVAILABLE
        return finish("E_PIN_UNAVAILABLE")
    go_env = go_environment()
    version = run_process([go, "version"], root, go_env, 10)
    if version is None or version.returncode != 0 or not re.search(
        r"\bgo" + re.escape(pins["go"]["version"]) + r"\b", version.stdout
    ):
        code = EXIT_UNAVAILABLE
        return finish("E_PIN_UNAVAILABLE")
    observed_version = version.stdout.strip()
    try:
        inventory_sha = write_inventory(root, output, pins, observed_version, go_env)
    except EvidenceError as error:
        code = EXIT_CASES
        return finish(error.code)

    if suite == "runtime-smoke":
        event_format = "shell-case"
        try:
            runtime_manifest = validate_runtime_manifest(
                read_json(root / "scripts/ci/runtime-smoke-cases.json"), os.environ.copy()
            )
            manifest_rows = runtime_manifest["cases"]
            manifest_case_ids = [row["case_id"] for row in manifest_rows]
            manifest_bytes = canonical_json_bytes(runtime_manifest)
            atomic_write_bytes(output / "cases-manifest.json", manifest_bytes)
            manifest_sha = sha256_bytes(manifest_bytes)
        except (OSError, ValueError, KeyError, TypeError) as error:
            code = EXIT_CASES
            return finish(error.code if isinstance(error, EvidenceError) else "E_SCHEMA")
        capture_dir = Path(tempfile.mkdtemp(prefix="personal-os-shell-"))
        capture_path = capture_dir / "events.jsonl"
        capture_fd = os.open(capture_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        os.close(capture_fd)
        os.chmod(capture_dir, 0o700)
        os.chmod(capture_path, 0o600)
        smoke_env = go_env.copy()
        smoke_env["PERSONAL_OS_SHELL_EVENTS_FILE"] = str(capture_path)
        capture_error = None
        result: subprocess.CompletedProcess[str] | None = None
        try:
            result = run_process(["bash", str(root / "scripts/ci/runtime-smoke.sh")], root, smoke_env, 600)
            capture_bytes = capture_path.read_bytes()
            parsed = validate_shell_capture(capture_bytes)
        except EvidenceError as error:
            capture_error = error
            parsed = []
            if result is None or result.returncode == 0:
                result = subprocess.CompletedProcess([], EXIT_CASES, "", error.code)
        finally:
            shutil.rmtree(capture_dir)
        if result is None:
            code = EXIT_UNAVAILABLE
            return finish("E_RUNTIME_UNAVAILABLE")
        shell_events = output / "shell-events.jsonl"
        if capture_error is not None:
            invalid_stream_marker = canonical_json_bytes({"kind": "invalid_stream"})
            atomic_write_bytes(shell_events, invalid_stream_marker)
            with events_path.open("ab") as event_file:
                event_file.write(invalid_stream_marker)
            code = EXIT_CASES
            return finish(capture_error.code)
        if parsed:
            expected = RUNTIME_SMOKE_CASES
            if parsed:
                actions_by_case = {case_id: [] for case_id in expected}
                failure_exit_codes = {1, EXIT_UNAVAILABLE, EXIT_TIMEOUT, 127, 137}
                interrupted_exit_codes = {EXIT_UNAVAILABLE, EXIT_TIMEOUT, 127, 137}
                invalid_stream = any(
                    not isinstance(event, dict)
                    or set(event) != {"kind", "case_id", "action"}
                    or event.get("kind") != "shell_case"
                    or not isinstance(event.get("case_id"), str)
                    or event["case_id"] not in expected
                    or not isinstance(event.get("action"), str)
                    or event["action"] not in {"run", "pass", "fail"}
                    for event in parsed
                )
                if not invalid_stream:
                    for event in parsed:
                        actions_by_case[event["case_id"]].append(event["action"])
                    invalid_stream = any(
                        actions
                        and actions not in (["run", "pass"], ["run", "fail"])
                        and not (
                            result.returncode in interrupted_exit_codes
                            and actions == ["run"]
                        )
                        for actions in actions_by_case.values()
                    )
                failed_cases = [
                    case_id
                    for case_id, actions in actions_by_case.items()
                    if actions == ["run", "fail"]
                ]
                partial_cases = [
                    case_id
                    for case_id, actions in actions_by_case.items()
                    if actions == ["run"]
                ]
                if not invalid_stream and failed_cases:
                    invalid_stream = (
                        result.returncode not in failure_exit_codes
                        or len(failed_cases) != 1
                        or partial_cases
                        or parsed[-1]["action"] != "fail"
                    )
                elif not invalid_stream and partial_cases:
                    invalid_stream = (
                        result.returncode not in interrupted_exit_codes
                        or len(partial_cases) != 1
                        or parsed[-1]["action"] != "run"
                    )
                elif not invalid_stream:
                    invalid_stream = (
                        len(parsed) != 16
                        or any(
                            actions_by_case[case_id] != ["run", "pass"]
                            for case_id in expected
                        )
                    )
                if invalid_stream:
                    invalid_stream_marker = canonical_json_bytes({"kind": "invalid_stream"})
                    atomic_write_bytes(shell_events, invalid_stream_marker)
                    with events_path.open("a", encoding="utf-8") as event_file:
                        event_file.write(invalid_stream_marker.decode("utf-8"))
                    code = EXIT_CASES
                    return finish("E_RUNTIME_STREAM")
                shell_bytes = b"".join(canonical_json_bytes(event) for event in parsed)
                atomic_write_bytes(shell_events, shell_bytes)
                atomic_write_bytes(events_path, shell_bytes)
                if failed_cases:
                    if result.returncode in {1, EXIT_UNAVAILABLE, EXIT_TIMEOUT, 137}:
                        code = result.returncode
                    elif result.returncode == 127:
                        code = EXIT_UNAVAILABLE
                    else:
                        code = EXIT_CASES
                    return finish("E_RUNTIME_CASE")
                pass_events = [event for event in parsed if event["action"] == "pass"]
                pass_cases = {event["case_id"] for event in pass_events}
                expected_count = len(expected)
                observed_pass_count = len(pass_cases)
        elif result.returncode == 0:
            invalid_stream_marker = canonical_json_bytes({"kind": "invalid_stream"})
            atomic_write_bytes(shell_events, invalid_stream_marker)
            with events_path.open("ab") as event_file:
                event_file.write(invalid_stream_marker)
            code = EXIT_CASES
            return finish("E_RUNTIME_STREAM")
        code = result.returncode
        if code == 127:
            code = EXIT_UNAVAILABLE
        if code == 0 and observed_pass_count != len(RUNTIME_SMOKE_CASES):
            code = EXIT_CASES
        status = "pass" if code == 0 else "fail"
        return finish(None if code == 0 else "E_RUNTIME")

    if suite == "strict-wave1":
        strict_manifest = root / "tests/walking_skeleton/wave1.json"
        if not strict_manifest.is_file():
            code = EXIT_NOT_IMPLEMENTED
            status = "not_implemented"
            return finish("E_MANIFEST_MISSING")
        try:
            strict_data = validate_strict_manifest(strict_manifest)
            manifest_bytes = canonical_json_bytes(strict_data)
            atomic_write_bytes(output / "cases-manifest.json", manifest_bytes)
            manifest_sha = sha256_bytes(manifest_bytes)
            expected_count = len(strict_data["cases"])
        except (OSError, ValueError, KeyError, TypeError) as error:
            code = EXIT_CASES
            return finish(error.code if isinstance(error, EvidenceError) else "E_SCHEMA")
        missing = strict_required_inputs(root)
        if missing:
            code = EXIT_NOT_IMPLEMENTED
            status = "not_implemented"
            return finish("E_STRICT_INPUTS_MISSING")
        check_script = root / "scripts/ci/check.sh"
        strict_cases = {
            (case["suite"], case["package"], case["test"])
            for case in strict_data["cases"]
        }
        aggregate_events: list[dict[str, Any]] = []
        deadline = time.monotonic() + 1800
        event_format = "aggregate"
        expected_count += 5

        def run_strict_child(arguments: list[str], label: str) -> bool:
            nonlocal code, status, observed_pass_count
            remaining = int(deadline - time.monotonic())
            if remaining <= 0:
                result_code = EXIT_TIMEOUT
            else:
                result = run_process(
                    ["bash", str(check_script), *arguments],
                    root,
                    go_env,
                    min(600, remaining),
                )
                result_code = EXIT_UNAVAILABLE if result is None else result.returncode
            aggregate_events.append(
                {"kind": "aggregate", "suite": label, "exit_code": result_code}
            )
            atomic_write_bytes(events_path, b"".join(canonical_json_bytes(event) for event in aggregate_events))
            if result_code != 0:
                code = result_code if result_code in {64, 65, 66, 69, 124, 137} else 1
                status = "not_implemented" if code == EXIT_NOT_IMPLEMENTED else "fail"
                return False
            key = label.replace(":", "-")
            child_output = root / ".ci-evidence" / key
            try:
                child_summary = read_json(child_output / "summary.json")
                if not isinstance(child_summary, dict) or child_summary.get("status") != "pass":
                    raise ValueError("child summary is not a pass")
                observed_pass_count += int(child_summary["observed_pass_cases"])
                if label == "unit":
                    unit_manifest = read_json(child_output / "cases-manifest.json")
                    for case in unit_manifest["cases"]:
                        strict_cases_from_unit.add(("unit", case["package"], case["test"]))
            except (OSError, ValueError, KeyError, TypeError) as error:
                code = EXIT_CASES
                status = "fail"
                print("E_STRICT_CHILD_SCHEMA", file=sys.stderr)
                return False
            return True

        strict_cases_from_unit: set[tuple[str, str, str]] = set()
        if not run_strict_child(["unit"], "unit"):
            return finish("E_STRICT_CHILD")
        try:
            cases_from_manifests = strict_case_union(root) | strict_cases_from_unit
        except (OSError, ValueError, KeyError, TypeError) as error:
            code = EXIT_CASES
            return finish("E_STRICT_UNION")
        if cases_from_manifests != strict_cases:
            code = EXIT_CASES
            return finish("E_STRICT_UNION")
        for child_suite in STRICT_REQUIRED_SUITES[1:]:
            if not run_strict_child([child_suite], child_suite):
                return finish("E_STRICT_CHILD")
        for poc in POCS:
            label = "poc:" + poc
            if not run_strict_child(["poc", poc], label):
                return finish("E_STRICT_CHILD")
        if observed_pass_count != expected_count:
            code = EXIT_CASES
            return finish("E_STRICT_CASE_COUNT")
        code = 0
        status = "pass"
        return finish()

    module_dir: Path | None = None
    tags: str | None = None
    pattern = "./..."
    suite_dir: Path | None = None
    if suite == "unit":
        cwd = root
        manifest_suite = "unit"
        pattern = "./..."
    elif suite.startswith("poc:"):
        poc_id = suite.split(":", 1)[1]
        module_dir = root / "experiments" / poc_id
        required = ("go.mod", "cases.json", "README.md")
        if not module_dir.is_dir() or any(not (module_dir / item).is_file() for item in required) or not list(module_dir.rglob("*_test.go")):
            code = EXIT_NOT_IMPLEMENTED
            status = "not_implemented"
            return finish("E_NOT_IMPLEMENTED")
        if poc_id in {"data", "delivery", "identity"}:
            try:
                check_database(root, go_env, pins)
            except RuntimeError as error:
                code = EXIT_UNAVAILABLE
                return finish("E_DATABASE_UNAVAILABLE")
        if poc_id == "delivery":
            docker = shutil.which("docker")
            if not docker:
                code = EXIT_UNAVAILABLE
                return finish("E_DOCKER_UNAVAILABLE")
            result = run_process([docker, "info", "--format", "{{.ServerVersion}}"], root, go_env, 10)
            if result is None or result.returncode != 0 or not result.stdout.strip():
                code = EXIT_UNAVAILABLE
                return finish("E_DOCKER_UNAVAILABLE")
        suite_dir = module_dir
        pattern = "./..."
        cwd = module_dir
        manifest_suite = "poc:" + poc_id
    else:
        cwd = root
        manifest_suite = suite
        if suite in SUITE_DIRS:
            suite_dir = root / "tests" / SUITE_DIRS[suite]
            if not suite_dir.is_dir():
                code = EXIT_NOT_IMPLEMENTED
                status = "not_implemented"
                return finish("E_NOT_IMPLEMENTED")
            tags = "integration"
            if suite == "integration":
                pattern = "./tests/walking_skeleton/..."
            elif suite == "license":
                pattern = "./tests/licensing/..."
            else:
                pattern = "./tests/" + SUITE_DIRS[suite] + "/..."
        else:
            code = EXIT_NOT_IMPLEMENTED
            status = "not_implemented"
            return finish("E_NOT_IMPLEMENTED")
        if suite in DB_REQUIRED:
            try:
                check_database(root, go_env, pins)
            except RuntimeError as error:
                code = EXIT_UNAVAILABLE
                return finish("E_DATABASE_UNAVAILABLE")

    if suite == "license":
        checks = sorted((root / "scripts/checks").glob("*.sh"), key=lambda path: path.name.encode())
        if not checks:
            code = EXIT_NOT_IMPLEMENTED
            status = "not_implemented"
            return finish("E_LICENSE_UNAVAILABLE")
        event_format = "aggregate"
        for check_script in checks:
            if check_script.is_symlink() or not check_script.is_file():
                code = EXIT_NOT_IMPLEMENTED
                status = "not_implemented"
                return finish("E_LICENSE_PATH")
            relative_path = check_script.relative_to(root).as_posix()
            try:
                require_identifier(relative_path, go_env, 4096)
            except EvidenceError as error:
                code = EXIT_CASES
                return finish(error.code)
            digest = sha256_bytes(check_script.read_bytes())
            started = {"kind": "hook", "path": relative_path, "action": "run", "sha256": digest}
            with events_path.open("a", encoding="utf-8") as event_file:
                event_file.write(canonical_json_bytes(started).decode("utf-8"))
            result = run_process(["bash", str(check_script)], root, go_env, 600)
            result_code = EXIT_UNAVAILABLE if result is None else result.returncode
            action = "pass" if result_code == 0 else "fail"
            completed = {
                "kind": "hook",
                "path": relative_path,
                "action": action,
                "exit_code": result_code,
                "sha256": digest,
            }
            with events_path.open("a", encoding="utf-8") as event_file:
                event_file.write(canonical_json_bytes(completed).decode("utf-8"))
            if result_code != 0:
                code = EXIT_TIMEOUT if result_code == EXIT_TIMEOUT else 1
                return finish("E_LICENSE_FAILED")

    try:
        packages = discover_packages(go, cwd, pattern, tags, go_env, 600)
        if not packages:
            raise ValueError("suite discovered zero test-bearing packages")
        tests_by_package = {
            package["ImportPath"]: list_tests(go, package, cwd, tags, go_env, 600)
            for package in packages
        }
        tests_by_package = {path: names for path, names in tests_by_package.items() if names}
        if not tests_by_package:
            raise ValueError("suite discovered zero top-level tests")
        cases, manifest_sha = manifest_cases(
            root,
            manifest_suite,
            suite_dir,
            packages,
            tests_by_package,
            output,
        )
    except FileNotFoundError as error:
        code = EXIT_NOT_IMPLEMENTED
        status = "not_implemented"
        return finish("E_INPUT_MISSING")
    except RuntimeError as error:
        code = 1
        return finish("E_RUNTIME")
    except TimeoutError as error:
        code = EXIT_TIMEOUT
        return finish("E_TIMEOUT")
    except (OSError, ValueError, KeyError, TypeError) as error:
        code = EXIT_CASES
        return finish("E_SCHEMA")

    expected = {(case["package"], case["test"]) for case in cases}
    expected_count = len(expected)
    test_command = [
        go,
        "test",
        "-mod=readonly",
        "-race",
        "-count=1",
        "-parallel=1",
        "-p=1",
        "-timeout=5m",
        "-json",
    ]
    if tags:
        test_command.extend(("-tags", tags))
    test_command.extend(sorted({package for package, _ in expected}))
    test_result = run_process(test_command, cwd, go_env, 600)
    if test_result is None:
        code = EXIT_UNAVAILABLE
        return finish("E_GO_UNAVAILABLE")
    if test_result.returncode == EXIT_TIMEOUT:
        code = EXIT_TIMEOUT
        return finish("E_TIMEOUT")
    try:
        events, observed_pass_count, _, problems = validate_events(test_result.stdout, expected, go_env)
    except ValueError as error:
        with events_path.open("a", encoding="utf-8") as event_file:
            event_file.write(canonical_json_bytes({"kind": "invalid_jsonl"}).decode("utf-8"))
        code = EXIT_CASES
        return finish("E_JSONL_INVALID")
    with events_path.open("a", encoding="utf-8") as event_file:
        event_file.write("".join(canonical_json_bytes(event).decode("utf-8") for event in events))
    skipped_count = sum(
        1
        for event in events
        if event["Action"] == "skip" and isinstance(event.get("Test"), str) and "/" not in event["Test"]
    )
    if "failed test" in problems or test_result.returncode != 0:
        code = 1
        return finish("E_TEST_FAILED")
    if problems:
        code = EXIT_CASES
        return finish("E_TEST_INCOMPLETE")
    code = 0
    status = "pass"
    return finish()


if __name__ == "__main__":
    sys.exit(main())
