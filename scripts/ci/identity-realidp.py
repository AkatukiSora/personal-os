#!/usr/bin/env python3
"""Validate pinned identity supply evidence; runtime is never enabled here."""
from __future__ import annotations

import argparse
import base64
import hashlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
from dataclasses import dataclass, replace
from pathlib import Path, PurePosixPath
from typing import Any
from urllib.parse import quote_from_bytes, urlsplit
from urllib.request import Request, urlopen

from evidence import EvidenceError, strict_json_loads

CONTRACT_SHA256 = "b7fe2d1e5118197bce2620068ee221bf237e75576845ed7a7360dad5638e9ac4"
CONTRACT_CRAW = "922ce25fe22e2ac5e1eb0b2eb027ca1c6406b01ecf7783450776d3142dd1491b"
CONTRACT_COV = "4e9718d1017862718f77e0b16419be2a38dfe4c0053881b89fffceab624d7abe"
TOP_KEYS = {"schema_version", "contract_sha256", "verified_artifacts", "go", "atlas", "sqlc", "dbos", "golangci_lint", "syft", "postgres", "identity_realidp", "actions"}
ARTIFACTS = [
    ("pocket-id-oci-index", "https://ghcr.io/v2/pocket-id/pocket-id/manifests/v3.0.0", "1245337d448f53626d7dad60babd8971360ffc1feef7950a49664b6ba69d7002"),
    ("pocket-id-amd64-manifest", "https://ghcr.io/v2/pocket-id/pocket-id/manifests/sha256:68a6777b39013c693357d6d102386141603df058e43e7f5d9c1d93ef89bee89c", "68a6777b39013c693357d6d102386141603df058e43e7f5d9c1d93ef89bee89c"),
    ("pocket-id-image-config", "https://ghcr.io/v2/pocket-id/pocket-id/blobs/sha256:b2ca0963c73f490a6298a3fd5d60b15c5b69972a620852065e9849171c98834d", "b2ca0963c73f490a6298a3fd5d60b15c5b69972a620852065e9849171c98834d"),
    ("playwright-oci-index", "https://mcr.microsoft.com/v2/playwright/manifests/v1.66.0-noble", "34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe"),
    ("playwright-amd64-manifest", "https://mcr.microsoft.com/v2/playwright/manifests/sha256:53d5d5e3cd8179ce4918b00797931f5bc2c4ea4963349bef423e6d43628308e9", "53d5d5e3cd8179ce4918b00797931f5bc2c4ea4963349bef423e6d43628308e9"),
    ("playwright-image-config", "https://mcr.microsoft.com/v2/playwright/blobs/sha256:4a2f204daed3246485dcb89b1acf670414e59dbd51aa4e8a49471e9eebcf15bd", "4a2f204daed3246485dcb89b1acf670414e59dbd51aa4e8a49471e9eebcf15bd"),
    ("playwright-1.66.0-tarball", "https://registry.npmjs.org/playwright/-/playwright-1.66.0.tgz", "b32ea4c01fcedb2ed06dbb1c220834880fd7429f5f34070430fd44f0d1ea4569"),
    ("playwright-core-1.66.0-tarball", "https://registry.npmjs.org/playwright-core/-/playwright-core-1.66.0.tgz", "48c71e982a7bfa578df2dd534f26aab915d19e85ea7aa931ea550da25ef30890"),
]
IMAGE_PINS = {
    "pocket-id": ("v3.0.0", "ghcr.io/pocket-id/pocket-id:v3.0.0", "sha256:1245337d448f53626d7dad60babd8971360ffc1feef7950a49664b6ba69d7002", "sha256:68a6777b39013c693357d6d102386141603df058e43e7f5d9c1d93ef89bee89c", "sha256:b2ca0963c73f490a6298a3fd5d60b15c5b69972a620852065e9849171c98834d"),
    "playwright": ("v1.66.0-noble", "mcr.microsoft.com/playwright:v1.66.0-noble", "sha256:34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe", "sha256:53d5d5e3cd8179ce4918b00797931f5bc2c4ea4963349bef423e6d43628308e9", "sha256:4a2f204daed3246485dcb89b1acf670414e59dbd51aa4e8a49471e9eebcf15bd"),
}
NPM_PINS = {
    "playwright": ("1.66.0", "https://registry.npmjs.org/playwright/-/playwright-1.66.0.tgz", "b32ea4c01fcedb2ed06dbb1c220834880fd7429f5f34070430fd44f0d1ea4569", "sha512-GG19jftmeefQi14e+ovv4xQP+ZSZubqV7ZMcszvP27vE9Ke2SX/RlwmToHvq+IWCTZnidHuEWgdG3j8tqgwTfg=="),
    "playwright-core": ("1.66.0", "https://registry.npmjs.org/playwright-core/-/playwright-core-1.66.0.tgz", "48c71e982a7bfa578df2dd534f26aab915d19e85ea7aa931ea550da25ef30890", "sha512-VjAtmvoI0E5oNYeas7l4sVNybr2Q0fW67YLQGdXQgYvG4YV2DivtSDRaKnVuJuRYhqE6lBs/Mbq7B0FELupSjA=="),
}


def validate_pins(raw_pin_json: bytes, approved_contract: str) -> dict[str, Any]:
    """Validate raw JSON before subprocess/network boundaries; duplicates stay visible."""
    pins = strict_json_loads(raw_pin_json, max_bytes=65536)
    if not isinstance(pins, dict) or set(pins) != TOP_KEYS or type(pins.get("schema_version")) is not int or pins["schema_version"] != 1:
        raise EvidenceError("E_SCHEMA")
    digest = pins.get("contract_sha256")
    if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
        raise EvidenceError("E_SCHEMA")
    if digest != approved_contract or approved_contract != CONTRACT_SHA256:
        raise ValueError("E_CONTRACT_DRIFT")
    p = pins.get("identity_realidp")
    if not isinstance(p, dict) or set(p) != {"platform", "images", "npm", "owner", "use", "excluded", "audit_required_before_start"}:
        raise EvidenceError("E_SCHEMA")
    if not isinstance(p.get("platform"), str) or not isinstance(p.get("images"), dict) or set(p["images"]) != set(IMAGE_PINS) or not isinstance(p.get("npm"), dict) or set(p["npm"]) != set(NPM_PINS):
        raise EvidenceError("E_SCHEMA")
    if p["platform"] != "linux/amd64":
        raise ValueError("E_PIN_DRIFT")
    for name, expected in IMAGE_PINS.items():
        row = p["images"][name]
        keys = {"version", "image", "index_digest", "linux_amd64_digest", "config_digest", "license", "owner"}
        if not isinstance(row, dict) or set(row) != keys or any(not isinstance(row[k], str) for k in keys):
            raise EvidenceError("E_SCHEMA")
        observed = tuple(row[k] for k in ("version", "image", "index_digest", "linux_amd64_digest", "config_digest", "license", "owner"))
        expected_values = (*expected, "BSD-2-Clause", "D-identity / C-platform") if name == "pocket-id" else (*expected, "Playwright Apache-2.0; Chromium/BSD and third-party; Ubuntu/GNU mixed", "C-platform")
        if observed != expected_values:
            raise ValueError("E_PIN_DRIFT")
    for name, expected in NPM_PINS.items():
        row = p["npm"][name]
        keys = {"version", "tarball", "sha256", "integrity", "license", "owner"}
        if not isinstance(row, dict) or set(row) != keys or any(not isinstance(row[k], str) for k in keys):
            raise EvidenceError("E_SCHEMA")
        observed = tuple(row[k] for k in ("version", "tarball", "sha256", "integrity"))
        if observed != expected or row["license"] != "Apache-2.0" or row["owner"] != "C-platform":
            raise ValueError("E_PIN_DRIFT")
    if p.get("owner") != "C-platform supply; D-identity tests" or p.get("use") != "synthetic_hosted_CI_only" or p.get("excluded") != ["authentik", "new_postgres_service"] or p.get("audit_required_before_start") is not True:
        raise ValueError("E_PIN_DRIFT")
    if any(not isinstance(a, dict) or set(a) != {"name", "url", "sha256"} for a in pins.get("verified_artifacts", [])):
        raise EvidenceError("E_SCHEMA")
    observed_artifacts = [(a["name"], a["url"], a["sha256"]) for a in pins["verified_artifacts"]]
    if len(observed_artifacts) != 17:
        raise EvidenceError("E_SCHEMA")
    if observed_artifacts[-8:] != ARTIFACTS:
        raise ValueError("E_PIN_DRIFT")
    if any(not isinstance(v, str) for a in pins["verified_artifacts"] for v in a.values()):
        raise EvidenceError("E_SCHEMA")
    return pins


def validate_supply_manifest(raw: bytes, root: Path) -> dict[str, Any]:
    """Check exact supply tuples, legal gate, and closed in-root evidence refs."""
    record = strict_json_loads(raw, max_bytes=16_777_216)
    required = {"schema_version", "contract_sha256", "checkout_oid", "images", "npm", "components", "files", "audit"}
    if not isinstance(record, dict) or set(record) != required or type(record.get("schema_version")) is not int or record["schema_version"] != 1:
        raise EvidenceError("E_SCHEMA")
    if record.get("contract_sha256") != CONTRACT_SHA256 or not isinstance(record.get("checkout_oid"), str) or not re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", record["checkout_oid"]):
        raise ValueError("E_SUPPLY_DRIFT")
    images, packages, components, files, audit = (record.get(k) for k in ("images", "npm", "components", "files", "audit"))
    if not isinstance(images, list) or len(images) != 2 or not isinstance(packages, list) or len(packages) != 2 or not isinstance(components, list) or not components or not isinstance(files, list) or not files:
        raise EvidenceError("E_SCHEMA")
    if not isinstance(audit, dict) or set(audit) != {"status", "unresolved_count", "complete_layer_coverage", "scanner_version"}:
        raise EvidenceError("E_SCHEMA")
    if audit.get("status") not in {"pass", "blocked"} or type(audit.get("unresolved_count")) is not int or audit["unresolved_count"] < 0 or type(audit.get("complete_layer_coverage")) is not bool or audit.get("scanner_version") != "v1.57.2":
        raise EvidenceError("E_SCHEMA")
    expected_images = {"pocket-id": ("v3.0.0", "sha256:1245337d448f53626d7dad60babd8971360ffc1feef7950a49664b6ba69d7002", "sha256:68a6777b39013c693357d6d102386141603df058e43e7f5d9c1d93ef89bee89c", "sha256:b2ca0963c73f490a6298a3fd5d60b15c5b69972a620852065e9849171c98834d"), "playwright": ("v1.66.0-noble", "sha256:34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe", "sha256:53d5d5e3cd8179ce4918b00797931f5bc2c4ea4963349bef423e6d43628308e9", "sha256:4a2f204daed3246485dcb89b1acf670414e59dbd51aa4e8a49471e9eebcf15bd")}
    if {x.get("name") for x in images if isinstance(x, dict)} != set(expected_images):
        raise ValueError("E_SUPPLY_DRIFT")
    for image in images:
        if not isinstance(image, dict) or set(image) != {"name", "version", "platform", "index_digest", "child_digest", "config_digest", "manifest_sha256", "layers"}:
            raise EvidenceError("E_SCHEMA")
        expected = expected_images[image["name"]]
        if (image["version"], image["platform"], image["index_digest"], image["child_digest"], image["config_digest"]) != (expected[0], "linux/amd64", *expected[1:]):
            raise ValueError("E_SUPPLY_DRIFT")
        if not isinstance(image["layers"], list) or not image["layers"] or not re.fullmatch(r"[0-9a-f]{64}", str(image["manifest_sha256"])):
            raise EvidenceError("E_SCHEMA")
        for layer in image["layers"]:
            if not isinstance(layer, dict) or set(layer) != {"digest", "size"} or not re.fullmatch(r"sha256:[0-9a-f]{64}", str(layer["digest"])) or type(layer["size"]) is not int or layer["size"] < 1:
                raise EvidenceError("E_SCHEMA")
    if {x.get("name") for x in packages if isinstance(x, dict)} != set(NPM_PINS):
        raise ValueError("E_SUPPLY_DRIFT")
    needed: dict[str, str] = {}
    for package in packages:
        if not isinstance(package, dict) or set(package) != {"name", "version", "url", "sha256", "integrity", "legal_members"}:
            raise EvidenceError("E_SCHEMA")
        expected = NPM_PINS[package["name"]]
        if (package["version"], package["url"], package["sha256"], package["integrity"]) != expected:
            raise ValueError("E_SUPPLY_DRIFT")
        if not isinstance(package["legal_members"], list) or not package["legal_members"]:
            raise ValueError("E_LICENSE_UNRESOLVED")
        for ref in package["legal_members"]:
            _add_reference(needed, ref)
    allowed_supplies = {"pocket-id", "playwright-image", "playwright-npm", "playwright-core-npm"}
    allowed_licenses = {"Apache-2.0", "MIT", "BSD-2-Clause", "BSD-3-Clause", "ISC", "CC0-1.0"}
    component_keys = {"supply", "name", "version", "purl", "license_expression", "license_files", "notice_files", "scope", "decision", "decision_reference"}
    for component in components:
        if not isinstance(component, dict) or set(component) != component_keys or component["supply"] not in allowed_supplies or component["scope"] != "synthetic_hosted_CI_only_not_product" or component["decision"] not in {"policy_allowed", "existing_exception", "blocked"}:
            raise EvidenceError("E_SCHEMA")
        expression = component["license_expression"]
        if not isinstance(expression, str) or not expression or component["decision"] == "blocked" or any(token not in allowed_licenses and token not in {"AND", "OR", "WITH", "(", ")"} for token in re.findall(r"[A-Za-z0-9.-]+|[()]", expression)):
            raise ValueError("E_LICENSE_UNRESOLVED")
        if not isinstance(component["license_files"], list) or not component["license_files"] or not isinstance(component["notice_files"], list):
            raise ValueError("E_LICENSE_UNRESOLVED")
        for ref in component["license_files"] + component["notice_files"]:
            _add_reference(needed, ref)
    roles = {"license", "notice", "sbom", "public_manifest", "lock", "audit_report"}
    available: dict[str, str] = {}
    available_roles: dict[str, str] = {}
    for item in files:
        if not isinstance(item, dict) or set(item) != {"path", "sha256", "role"} or item["role"] not in roles:
            raise EvidenceError("E_SCHEMA")
        name = item["path"]
        if not isinstance(name, str) or not re.fullmatch(r"(?:legal|notice|metadata|sbom)/[A-Za-z0-9._/-]+", name) or any(x in {".", ".."} for x in PurePosixPath(name).parts):
            raise ValueError("E_EVIDENCE_PATH")
        if name in available or not isinstance(item["sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", item["sha256"]):
            raise EvidenceError("E_SCHEMA")
        expected_prefix = {"license": "legal/", "notice": "notice/", "sbom": "sbom/", "public_manifest": "metadata/", "lock": "metadata/", "audit_report": "metadata/"}[item["role"]]
        if not name.startswith(expected_prefix):
            raise EvidenceError("E_SCHEMA")
        available[name] = item["sha256"]
        available_roles[name] = item["role"]
    if any(name not in available or available[name] != digest for name, digest in needed.items()):
        raise ValueError("E_EVIDENCE_REFERENCE")
    if any(role in {"license", "notice"} and name not in needed for name, role in available_roles.items()):
        raise ValueError("E_EVIDENCE_REFERENCE")
    root_real = root.resolve(strict=True)
    for name, digest in available.items():
        path = root / name
        current = root
        for part in PurePosixPath(name).parts:
            current = current / part
            if current.is_symlink():
                raise ValueError("E_EVIDENCE_PATH")
        resolved = path.resolve(strict=True)
        if root_real not in resolved.parents or not resolved.is_file() or hashlib.sha256(resolved.read_bytes()).hexdigest() != digest:
            raise ValueError("E_EVIDENCE_HASH")
    _validate_supply_inventory(record, root, available_roles)
    if audit["status"] != "pass" or audit["unresolved_count"] != 0 or audit["complete_layer_coverage"] is not True:
        raise ValueError("E_LICENSE_UNRESOLVED")
    return record


def _validate_supply_inventory(record: dict[str, Any], root: Path, roles: dict[str, str]) -> None:
    expected_fixed = {"metadata/package-lock.json", "metadata/audit-report.json"}
    for image in record["images"]:
        name = image["name"]
        expected_fixed.update({f"metadata/{name}-{part}.json" for part in ("index", "child", "config")})
        expected_fixed.add(f"sbom/{name}.spdx.json")
    if any(roles.get(path) != "public_manifest" for path in expected_fixed if path.startswith("metadata/") and path not in {"metadata/package-lock.json", "metadata/audit-report.json"}):
        raise ValueError("E_EVIDENCE_REFERENCE")
    if roles.get("metadata/package-lock.json") != "lock" or roles.get("metadata/audit-report.json") != "audit_report":
        raise ValueError("E_EVIDENCE_REFERENCE")
    if any(roles.get(f"sbom/{image['name']}.spdx.json") != "sbom" for image in record["images"]):
        raise ValueError("E_EVIDENCE_REFERENCE")
    if not expected_fixed.issubset(roles):
        raise ValueError("E_EVIDENCE_REFERENCE")
    referenced_legal = {path for path, role in roles.items() if role in {"license", "notice"}}
    if set(roles) != expected_fixed | referenced_legal:
        raise ValueError("E_EVIDENCE_REFERENCE")

    pins_raw = (Path(__file__).resolve().parents[2] / "scripts/ci/tool-pins.json").read_bytes()
    pins = validate_pins(pins_raw, CONTRACT_SHA256)["identity_realidp"]
    for image in record["images"]:
        name = image["name"]
        index = strict_json_loads((root / f"metadata/{name}-index.json").read_bytes())
        child = strict_json_loads((root / f"metadata/{name}-child.json").read_bytes())
        config = strict_json_loads((root / f"metadata/{name}-config.json").read_bytes())
        if not isinstance(index, dict) or not isinstance(child, dict) or not isinstance(config, dict):
            raise EvidenceError("E_SCHEMA")
        layers = validate_registry(index, child, config, pins["images"][name])
        if image["manifest_sha256"] != hashlib.sha256((root / f"metadata/{name}-child.json").read_bytes()).hexdigest() or image["layers"] != layers:
            raise ValueError("E_SUPPLY_MISMATCH_LAYERS")

    validate_lock_closure((root / "metadata/package-lock.json").read_bytes())
    audit_report = strict_json_loads((root / "metadata/audit-report.json").read_bytes())
    if not isinstance(audit_report, dict) or set(audit_report) != {"scanner_version", "unresolved_count", "notice_absent", "scanned_layers"}:
        raise EvidenceError("E_SCHEMA")
    if audit_report["scanner_version"] != "v1.57.2" or type(audit_report["unresolved_count"]) is not int:
        raise EvidenceError("E_SCHEMA")
    expected_layers = {image["name"]: image["layers"] for image in record["images"]}
    if audit_report["scanned_layers"] != expected_layers:
        raise ValueError("E_SUPPLY_MISMATCH_LAYERS")

    expected_components: list[tuple[str, str, str, str | None, str]] = []
    for image in record["images"]:
        name = image["name"]
        supply = "pocket-id" if name == "pocket-id" else "playwright-image"
        sbom = strict_json_loads((root / f"sbom/{name}.spdx.json").read_bytes())
        packages = sbom.get("packages") if isinstance(sbom, dict) else None
        if not isinstance(packages, list) or not packages:
            raise ValueError("E_INVENTORY_MISMATCH")
        package_ids: set[str] = set()
        for package in packages:
            if not isinstance(package, dict) or not isinstance(package.get("SPDXID"), str) or not isinstance(package.get("name"), str) or not package["name"] or not isinstance(package.get("versionInfo"), str) or not package["versionInfo"]:
                raise EvidenceError("E_SCHEMA")
            if package["SPDXID"] in package_ids:
                raise EvidenceError("E_SCHEMA")
            package_ids.add(package["SPDXID"])
            references = package.get("externalRefs", [])
            if not isinstance(references, list):
                raise EvidenceError("E_SCHEMA")
            purls = [ref.get("referenceLocator") for ref in references if isinstance(ref, dict) and ref.get("referenceType") == "purl"]
            if len(purls) != 1 or not isinstance(purls[0], str) or not purls[0]:
                raise ValueError("E_INVENTORY_MISMATCH")
            license_expression = package.get("licenseConcluded")
            if not isinstance(license_expression, str) or not license_expression:
                raise ValueError("E_LICENSE_UNRESOLVED")
            expected_components.append((supply, package["name"], package["versionInfo"], purls[0], license_expression))

    for package in record["npm"]:
        name = package["name"]
        expected_components.append(("playwright-npm" if name == "playwright" else "playwright-core-npm", name, package["version"], f"pkg:npm/{name}@{package['version']}", "Apache-2.0"))
    actual_components = [
        (item["supply"], item["name"], item["version"], item["purl"], item["license_expression"])
        for item in record["components"]
    ]
    if len(actual_components) != len(set(actual_components)) or sorted(actual_components) != sorted(expected_components):
        raise ValueError("E_INVENTORY_MISMATCH")

    absent = [
        {"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]}
        for item in record["components"] if not item["notice_files"]
    ]
    if audit_report["unresolved_count"] != 0 or audit_report["notice_absent"] != absent:
        raise ValueError("E_LICENSE_UNRESOLVED")


def _add_reference(references: dict[str, str], item: object) -> None:
    if not isinstance(item, dict) or set(item) != {"path", "sha256"} or not isinstance(item["sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", item["sha256"]):
        raise EvidenceError("E_SCHEMA")
    name = item["path"]
    if not isinstance(name, str) or not re.fullmatch(r"(?:legal|notice|metadata|sbom)/[A-Za-z0-9._/-]+", name) or any(x in {".", ".."} for x in PurePosixPath(name).parts):
        raise ValueError("E_EVIDENCE_PATH")
    if name in references and references[name] != item["sha256"]:
        raise EvidenceError("E_SCHEMA")
    references[name] = item["sha256"]


def verify_blob(raw_bytes: bytes, expected_digest: str, algorithm: str) -> str:
    if not isinstance(raw_bytes, bytes) or not isinstance(expected_digest, str):
        raise EvidenceError("E_SCHEMA")
    if algorithm == "sha256":
        expected = expected_digest.removeprefix("sha256:")
        if not re.fullmatch(r"[0-9a-f]{64}", expected):
            raise EvidenceError("E_SCHEMA")
        if hashlib.sha256(raw_bytes).hexdigest() != expected:
            raise ValueError("E_SUPPLY_MISMATCH_SHA256")
        return expected_digest
    if algorithm == "sha512":
        if not expected_digest.startswith("sha512-"):
            raise EvidenceError("E_SCHEMA")
        try:
            expected = base64.b64decode(expected_digest[7:], validate=True)
        except ValueError as error:
            raise ValueError("E_SUPPLY_MISMATCH_SHA512") from error
        if hashlib.sha512(raw_bytes).digest() != expected:
            raise ValueError("E_SUPPLY_MISMATCH_SHA512")
        return expected_digest
    raise EvidenceError("E_SCHEMA")


def validate_blob(data: bytes, sha256: str, integrity: str | None = None) -> None:
    verify_blob(data, sha256, "sha256")
    if integrity is not None:
        verify_blob(data, integrity, "sha512")


def validate_lock_closure(raw_lock: bytes) -> None:
    lock = strict_json_loads(raw_lock, max_bytes=4_194_304)
    packages = lock.get("packages") if isinstance(lock, dict) else None
    expected = {"": None, "node_modules/playwright": "1.66.0", "node_modules/playwright-core": "1.66.0"}
    if (
        not isinstance(lock, dict)
        or lock.get("lockfileVersion") != 3
        or lock.get("requires") is not True
        or not isinstance(packages, dict)
        or set(packages) != set(expected)
        or not isinstance(packages[""], dict)
    ):
        raise ValueError("E_LOCK_CLOSURE")
    for name, version in expected.items():
        if version is None:
            continue
        package_name = name.rsplit("/", 1)[1]
        pin = NPM_PINS[package_name]
        package = packages[name]
        required = {"version", "resolved", "integrity"}
        if package_name == "playwright":
            required.add("dependencies")
        if (
            not isinstance(package, dict)
            or set(package) != required
            or package.get("version") != version
            or package.get("resolved") != pin[1]
            or package.get("integrity") != pin[3]
            or (package_name == "playwright" and package["dependencies"] != {"playwright-core": "1.66.0"})
        ):
            raise ValueError("E_LOCK_CLOSURE")


def validate_registry(
    index: dict[str, Any],
    child: dict[str, Any],
    config: dict[str, Any],
    approved_pins: dict[str, Any],
) -> list[dict[str, Any]]:
    required = {"version", "image", "index_digest", "linux_amd64_digest", "config_digest", "license", "owner"}
    if not isinstance(approved_pins, dict) or set(approved_pins) != required:
        raise EvidenceError("E_SCHEMA")
    index_digest = approved_pins["index_digest"]
    child_digest = approved_pins["linux_amd64_digest"]
    config_digest = approved_pins["config_digest"]
    descriptors = index.get("manifests") if isinstance(index, dict) else None
    if not isinstance(descriptors, list):
        raise EvidenceError("E_SCHEMA")
    expected_platform = {"os": "linux", "architecture": "amd64"}
    matches = [
        descriptor for descriptor in descriptors
        if isinstance(descriptor, dict)
        and descriptor.get("digest") == child_digest
        and descriptor.get("platform") == expected_platform
    ]
    if len(matches) != 1:
        raise ValueError("E_SUPPLY_MISMATCH_INDEX_CHILD")
    child_config = child.get("config") if isinstance(child, dict) else None
    if not isinstance(child_config, dict) or child_config.get("digest") != config_digest:
        raise ValueError("E_SUPPLY_MISMATCH_CONFIG")
    if not isinstance(config, dict) or config.get("os") != "linux" or config.get("architecture") != "amd64":
        raise ValueError("E_SUPPLY_MISMATCH_CONFIG_PLATFORM")
    layers = child.get("layers") if isinstance(child, dict) else None
    if not isinstance(layers, list) or not layers:
        raise EvidenceError("E_SCHEMA")
    for layer in layers:
        if (
            not isinstance(layer, dict)
            or not isinstance(layer.get("digest"), str)
            or not re.fullmatch(r"sha256:[0-9a-f]{64}", layer["digest"])
            or type(layer.get("size")) is not int
            or layer["size"] < 1
        ):
            raise EvidenceError("E_SCHEMA")
    return layers


def _image_has_no_declared_volumes(config: Any) -> bool:
    image_config = config.get("config") if isinstance(config, dict) else None
    return isinstance(image_config, dict) and image_config.get("Volumes") in (None, {})


def validate_image_metadata(index_raw: bytes, child_raw: bytes, config_raw: bytes, pins: tuple[str, str, str, str]) -> list[dict[str, Any]]:
    index_digest, child_digest, config_digest, _platform = pins
    verify_blob(index_raw, index_digest, "sha256")
    verify_blob(child_raw, child_digest, "sha256")
    verify_blob(config_raw, config_digest, "sha256")
    index = strict_json_loads(index_raw)
    child = strict_json_loads(child_raw)
    config = strict_json_loads(config_raw)
    selected = {
        "version": "pinned",
        "image": "pinned",
        "index_digest": index_digest,
        "linux_amd64_digest": child_digest,
        "config_digest": config_digest,
        "license": "pinned",
        "owner": "pinned",
    }
    return validate_registry(index, child, config, selected)


def validate_review_gate(supply_sha256: str, review: dict[str, Any], adoption: dict[str, Any]) -> None:
    if review.get("verdict") != "pass" or review.get("candidate_sha256") != supply_sha256:
        raise ValueError("E_REVIEW_NOT_ACCEPTED")
    if adoption.get("verdict") != "adopt" or adoption.get("candidate_sha256") != supply_sha256 or adoption.get("review_sha256") != review.get("review_sha256"):
        raise ValueError("E_ADOPTION_NOT_ACCEPTED")


def reject_secret_material(buffers: list[bytes], canaries: list[bytes]) -> None:
    for canary in canaries:
        if not canary:
            raise EvidenceError("E_SCHEMA")
        encoded = {canary, base64.b64encode(canary), canary.hex().encode("ascii"), quote_from_bytes(canary, safe="").encode("ascii")}
        if any(secret in data for secret in encoded for data in buffers):
            raise ValueError("E_CANARY_DETECTED")


RELEASE_TOP_KEYS = ("schema_version", "contract", "supply_adoption", "harness_adoption")
EXPORT_KEYS = (
    "schema_version", "phase", "verdict", "target_sha256", "review_sha256",
    "contract_sha256", "ci_payload_sha256", "overlay_sha256",
    "source_manifest_sha256", "supply_sha256", "decision_sha256",
)
REVIEW_KEYS = (
    "verdict", "candidate_digest", "start_digest", "end_digest", "reviewed_files",
    "blocking", "important", "not_verified", "findings", "commands",
)
SOURCE_PATHS = {
    ".github/workflows/identity-realidp.yaml": "release_workflow_v1",
    "scripts/ci/identity-realidp.py": "raw",
    "scripts/ci/test-identity-realidp-supply.py": "raw",
    "scripts/ci/tool-pins.json": "raw",
    "scripts/ci/dispatcher.py": "raw",
    "scripts/ci/test-dispatcher-fixtures.py": "raw",
    "docs/development/ci.md": "release_doc_v1",
}


class GateFailure(ValueError):
    """A private, test-observable G denial with a safe public code."""

    def __init__(self, code: int, owner: str):
        self.code = code
        self.owner = owner
        super().__init__("E_INPUT_INVALID" if code == 65 else "E_NOT_AUTHORIZED")


@dataclass(frozen=True)
class ParsedSupplyAdoption:
    bundle: dict[str, Any]
    bundle_raw: bytes
    bundle_sha256: str
    root: Path
    context: dict[str, str]
    source_inventory: tuple[tuple[str, str], ...]
    private_root: Path | None = None


@dataclass(frozen=True)
class ParsedHarnessAdoption:
    record: dict[str, Any]


@dataclass(frozen=True)
class VerifiedSupplyArtifact:
    supply_sha256: str
    closure_sha256: str
    audit_source_manifest_sha256: str
    audit_checkout_oid: str
    review_sha256: str
    adoption_sha256: str
    decision_sha256: str
    manifest: dict[str, Any]
    closure_inventory: tuple[tuple[str, str], ...]


@dataclass(frozen=True)
class VerifiedSupplyAdoption:
    bundle: dict[str, Any]
    bundle_raw: bytes
    bundle_sha256: str
    root: Path
    platform_context: dict[str, str]
    source_inventory: tuple[tuple[str, str], ...]
    code_manifest_sha256: str
    artifact: VerifiedSupplyArtifact | None
    pins: dict[str, Any]
    pins_sha256: str
    context: TrustedCheckout
    private_root: Path | None = None


@dataclass(frozen=True)
class ActorContext:
    repository_id: int
    owner: str
    owner_id: int
    actor: str
    actor_id: int
    triggering_actor: str
    run_attempt: int


@dataclass(frozen=True)
class TrustedCheckout:
    repository: str
    ref: str
    checkout_oid: str
    workflow_sha: str
    workflow_ref: str
    bundle_sha256: str
    workflow_raw_sha256: str
    doc_raw_sha256: str
    source_inventory: tuple[tuple[str, str], ...]
    actor_context: ActorContext


@dataclass(frozen=True)
class VerifiedHarnessAdoption:
    source_manifest_sha256: str
    supply_sha256: str
    review_sha256: str
    adoption_sha256: str
    decision_sha256: str
    source_inventory: tuple[tuple[str, str], ...]
    allowed_runtime_command_plan: None = None


@dataclass(frozen=True)
class AllowedExecution:
    argv_tuple: tuple[str, ...]
    supply_adoption: VerifiedSupplyAdoption
    harness_adoption: VerifiedHarnessAdoption | None


def strict_release_json(raw: bytes, max_bytes: int) -> dict[str, Any]:
    """Parse one bounded UTF-8 JSON value without normalizing its bytes."""
    if not isinstance(raw, bytes) or len(raw) > max_bytes:
        raise EvidenceError("E_LIMIT")
    if not raw.endswith(b"\n") or raw.endswith(b"\n\n") or b"\r" in raw or b"\x00" in raw or raw.startswith(b"\xef\xbb\xbf"):
        raise EvidenceError("E_JSON_ENCODING")
    try:
        text = raw.decode("utf-8", errors="strict")
    except UnicodeDecodeError as error:
        raise EvidenceError("E_JSON_UTF8") from error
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
            if depth > 32:
                raise EvidenceError("E_LIMIT")
        elif character in "]}":
            depth -= 1
            if depth < 0:
                raise EvidenceError("E_JSON_INVALID")
    if depth != 0 or in_string:
        raise EvidenceError("E_JSON_INVALID")

    def pairs(items: list[tuple[str, object]]) -> dict[str, object]:
        result: dict[str, object] = {}
        for key, value in items:
            if key in result:
                raise EvidenceError("E_JSON_DUPLICATE")
            result[key] = value
        return result

    try:
        value = json.loads(text, object_pairs_hook=pairs, parse_constant=lambda _: (_ for _ in ()).throw(EvidenceError("E_JSON_NONFINITE")))
    except (json.JSONDecodeError, RecursionError) as error:
        raise EvidenceError("E_JSON_INVALID") from error
    if not isinstance(value, dict):
        raise EvidenceError("E_SCHEMA")
    pending: list[object] = [value]
    count = 0
    while pending:
        item = pending.pop()
        count += 1
        if count > 1_048_576:
            raise EvidenceError("E_LIMIT")
        if isinstance(item, dict):
            for key, child in item.items():
                try:
                    key.encode("utf-8", errors="strict")
                except UnicodeEncodeError as error:
                    raise EvidenceError("E_JSON_UTF8") from error
                pending.append(child)
        elif isinstance(item, list):
            pending.extend(item)
        elif isinstance(item, str):
            try:
                item.encode("utf-8", errors="strict")
            except UnicodeEncodeError as error:
                raise EvidenceError("E_JSON_UTF8") from error
    return value


def _canonical_bytes(value: object) -> bytes:
    try:
        return (json.dumps(value, ensure_ascii=False, indent=2, sort_keys=False, allow_nan=False) + "\n").encode("utf-8", errors="strict")
    except (TypeError, ValueError, UnicodeEncodeError) as error:
        raise EvidenceError("E_SCHEMA") from error


def _exact_keys(value: object, keys: tuple[str, ...] | set[str], owner: str) -> dict[str, Any]:
    if not isinstance(value, dict) or set(value) != set(keys):
        raise GateFailure(65, owner)
    return value


def _hex64(value: object, owner: str) -> str:
    if not isinstance(value, str) or re.fullmatch(r"[0-9a-f]{64}", value) is None:
        raise GateFailure(65, owner)
    return value


def _review(raw: bytes, target: str, owner: str) -> dict[str, Any]:
    review = strict_release_json(raw, 2_097_152)
    _exact_keys(review, REVIEW_KEYS, owner + ":schema")
    if review["verdict"] not in {"pass", "changes_required"}:
        raise GateFailure(65, owner + ":verdict_schema")
    for key in ("candidate_digest", "start_digest", "end_digest"):
        _hex64(review[key], owner + ":" + key)
        if review[key] != target:
            raise GateFailure(69, owner + ":target")
    if not isinstance(review["reviewed_files"], list) or not review["reviewed_files"] or len(review["reviewed_files"]) > 65_536:
        raise GateFailure(65, owner + ":reviewed_files")
    files: list[tuple[str, str]] = []
    for row in review["reviewed_files"]:
        _exact_keys(row, {"path", "sha256"}, owner + ":reviewed_file")
        if not isinstance(row["path"], str) or not row["path"]:
            raise GateFailure(65, owner + ":reviewed_path")
        files.append((row["path"], _hex64(row["sha256"], owner + ":reviewed_sha")))
    if len({path for path, _ in files}) != len(files):
        raise GateFailure(65, owner + ":reviewed_duplicate")
    for key in ("blocking", "important", "not_verified"):
        values = review[key]
        if not isinstance(values, list) or any(not isinstance(item, str) or not item for item in values):
            raise GateFailure(65, owner + ":" + key)
        if key != "not_verified" and len(set(values)) != len(values):
            raise GateFailure(65, owner + ":" + key + "_duplicate")
    if not isinstance(review["findings"], list):
        raise GateFailure(65, owner + ":findings")
    finding_ids: set[str] = set()
    important_finding = False
    for finding in review["findings"]:
        _exact_keys(finding, {"id", "severity", "path", "line", "evidence", "required_change"}, owner + ":finding")
        if any(not isinstance(finding[key], str) or not finding[key] for key in ("id", "path", "evidence", "required_change")):
            raise GateFailure(65, owner + ":finding_text")
        if type(finding["line"]) is not int or finding["line"] < 1 or finding["severity"] not in {"blocking", "important", "minor"}:
            raise GateFailure(65, owner + ":finding_shape")
        if finding["id"] in finding_ids:
            raise GateFailure(65, owner + ":finding_duplicate")
        finding_ids.add(finding["id"])
        important_finding |= finding["severity"] in {"blocking", "important"}
    if not isinstance(review["commands"], list) or not review["commands"]:
        raise GateFailure(65, owner + ":commands")
    for command in review["commands"]:
        _exact_keys(command, {"cmd", "cwd", "exit"}, owner + ":command")
        if not isinstance(command["cmd"], str) or not command["cmd"] or not isinstance(command["cwd"], str) or not command["cwd"] or type(command["exit"]) is not int:
            raise GateFailure(65, owner + ":command_shape")
    if review["verdict"] != "pass" or review["blocking"] or review["important"] or important_finding:
        raise GateFailure(69, owner + ":not_accepted")
    return review


def _export(raw: bytes, expected_phase: str, target: str, review_raw: bytes, source_sha: str | None, supply_sha: str | None, owner: str) -> dict[str, Any]:
    value = strict_release_json(raw, 262_144)
    _exact_keys(value, EXPORT_KEYS, owner + ":schema")
    if tuple(value) != EXPORT_KEYS or _canonical_bytes(value) != raw:
        raise GateFailure(65, owner + ":canonical")
    if type(value["schema_version"]) is not int or value["schema_version"] != 1:
        raise GateFailure(65, owner + ":version")
    if value["phase"] not in {"contract", "supply_code", "supply_artifact", "harness_code"} or value["verdict"] not in {"adopt", "reject"}:
        raise GateFailure(65, owner + ":enum")
    digests = ("target_sha256", "review_sha256", "contract_sha256", "ci_payload_sha256", "overlay_sha256", "decision_sha256")
    for key in digests:
        _hex64(value[key], owner + ":" + key)
    for key, expected in (("source_manifest_sha256", source_sha), ("supply_sha256", supply_sha)):
        if expected is None:
            if value[key] is not None:
                raise GateFailure(65, owner + ":" + key)
        elif _hex64(value[key], owner + ":" + key) != expected:
            raise GateFailure(69, owner + ":" + key)
    if value["phase"] != expected_phase or value["target_sha256"] != target or value["review_sha256"] != hashlib.sha256(review_raw).hexdigest():
        raise GateFailure(69, owner + ":binding")
    if value["contract_sha256"] != CONTRACT_CRAW or value["ci_payload_sha256"] != CONTRACT_SHA256 or value["overlay_sha256"] != CONTRACT_COV:
        raise GateFailure(69, owner + ":contract")
    if value["verdict"] != "adopt":
        raise GateFailure(69, owner + ":rejected")
    return value


def _safe_relative_path(value: object, owner: str) -> str:
    if not isinstance(value, str) or not value or len(value.encode("utf-8", errors="strict")) > 1024 or "\\" in value or value.startswith("/") or re.match(r"^[A-Za-z]:", value):
        raise GateFailure(65, owner)
    parts = value.split("/")
    if any(part in {"", ".", ".."} for part in parts):
        raise GateFailure(65, owner)
    return value


def _project_source(root: Path, path: str, projection: str) -> bytes:
    raw = (root / path).read_bytes()
    if projection == "raw":
        return raw
    if projection == "release_doc_v1":
        return _replace_release_block(raw, b"null\n")
    if projection == "release_workflow_v1":
        matches = list(re.finditer(rb'(?m)^      RELEASE_BUNDLE_SHA256: "[0-9a-f]{64}"\n', raw))
        if len(matches) != 1:
            raise GateFailure(65, "source_workflow_anchor")
        match = matches[0]
        return raw[:match.start()] + b'      RELEASE_BUNDLE_SHA256: "' + b"0" * 64 + b'"\n' + raw[match.end():]
    raise GateFailure(65, "source_projection")


def _release_block_bounds(raw: bytes) -> tuple[int, int]:
    begin = b"<!-- identity-realidp-release:v1:begin -->\n"
    end = b"<!-- identity-realidp-release:v1:end -->"
    if raw.count(begin) != 1 or raw.count(end) != 1:
        raise GateFailure(65, "release_marker_count")
    first = raw.index(begin) + len(begin)
    last = raw.index(end)
    if last <= first:
        raise GateFailure(65, "release_marker_order")
    return first, last


def _replace_release_block(raw: bytes, body: bytes) -> bytes:
    first, last = _release_block_bounds(raw)
    return raw[:first] + body + raw[last:]


def _embedded_string(value: object, limit: int, owner: str) -> bytes:
    if not isinstance(value, str) or len(value.encode("utf-8", errors="strict")) < 2 or len(value.encode("utf-8")) > limit:
        raise GateFailure(65, owner)
    return value.encode("utf-8", errors="strict")


def _proof(value: object, owner: str) -> tuple[bytes, bytes]:
    proof = _exact_keys(value, {"review_json", "adoption_json"}, owner + ":proof")
    return _embedded_string(proof["review_json"], 2_097_152, owner + ":review_raw"), _embedded_string(proof["adoption_json"], 262_144, owner + ":adoption_raw")


def _reviewed_file_map(review: dict[str, Any]) -> dict[str, str]:
    return {row["path"]: row["sha256"] for row in review["reviewed_files"]}


def _verify_contract(bundle: dict[str, Any]) -> None:
    contract = _exact_keys(bundle["contract"], {"candidate_sha256", "ci_payload_sha256", "overlay_sha256", "proof"}, "contract_schema")
    for key, expected in (("candidate_sha256", CONTRACT_CRAW), ("ci_payload_sha256", CONTRACT_SHA256), ("overlay_sha256", CONTRACT_COV)):
        if _hex64(contract[key], "contract_" + key) != expected:
            raise GateFailure(69, "contract_digest_binding")
    review_raw, adoption_raw = _proof(contract["proof"], "contract")
    review = _review(review_raw, CONTRACT_CRAW, "contract_review")
    expected_files = {"design.json", "design.md", "SHA256SUMS"}
    if set(_reviewed_file_map(review)) != expected_files:
        raise GateFailure(69, "contract_review_file_set")
    _export(adoption_raw, "contract", CONTRACT_CRAW, review_raw, None, None, "contract_adoption")


def _verify_source_manifest(raw: bytes, proof_value: object, root: Path) -> tuple[str, tuple[tuple[str, str], ...]]:
    manifest = strict_release_json(raw, 262_144)
    _exact_keys(manifest, ("schema_version", "kind", "members"), "source_manifest_schema")
    if tuple(manifest) != ("schema_version", "kind", "members") or _canonical_bytes(manifest) != raw:
        raise GateFailure(65, "source_manifest_canonical")
    if type(manifest["schema_version"]) is not int or manifest["schema_version"] != 1 or manifest["kind"] != "supply_code":
        raise GateFailure(65, "source_manifest_kind")
    rows = manifest["members"]
    if not isinstance(rows, list) or len(rows) != len(SOURCE_PATHS):
        raise GateFailure(65, "source_manifest_members")
    inventory: list[tuple[str, str]] = []
    previous = b""
    root_real = root.resolve(strict=True)
    for row in rows:
        _exact_keys(row, {"path", "projection", "sha256"}, "source_manifest_member")
        path = _safe_relative_path(row["path"], "source_manifest_path")
        expected_projection = SOURCE_PATHS.get(path)
        if expected_projection is None or row["projection"] != expected_projection:
            raise GateFailure(65, "source_manifest_projection")
        sort_key = path.encode("utf-8", errors="strict")
        if previous and sort_key <= previous:
            raise GateFailure(65, "source_manifest_order")
        previous = sort_key
        digest = _hex64(row["sha256"], "source_manifest_digest")
        candidate = root / path
        current = root
        for part in PurePosixPath(path).parts:
            current = current / part
            if current.is_symlink():
                raise GateFailure(65, "source_member_symlink")
        resolved = candidate.resolve(strict=True)
        if root_real not in resolved.parents or not resolved.is_file():
            raise GateFailure(65, "source_member_path")
        observed = _project_source(root, path, row["projection"])
        if hashlib.sha256(observed).hexdigest() != digest:
            raise GateFailure(69, "source_member_digest")
        inventory.append((path, digest))
    manifest_sha = hashlib.sha256(raw).hexdigest()
    review_raw, adoption_raw = _proof(proof_value, "supply_code")
    review = _review(review_raw, manifest_sha, "supply_code_review")
    reviewed = _reviewed_file_map(review)
    expected_reviewed = {"source-manifest.json": manifest_sha}
    expected_reviewed.update({("projection/" if projection != "raw" else "") + path: digest for path, digest in inventory for projection in (SOURCE_PATHS[path],)})
    if reviewed != expected_reviewed:
        raise GateFailure(69, "source_review_file_set")
    _export(adoption_raw, "supply_code", manifest_sha, review_raw, manifest_sha, None, "supply_code_adoption")
    return manifest_sha, tuple(inventory)


def _verify_artifact_adoption(value: object, source_raw: bytes, source_sha: str) -> VerifiedSupplyArtifact:
    artifact = _exact_keys(value, {"supply_json", "closure_manifest_json", "audit_source_manifest_json", "proof"}, "artifact_schema")
    supply_raw = _embedded_string(artifact["supply_json"], 8_388_608, "artifact_supply_raw")
    supply = strict_release_json(supply_raw, 8_388_608)
    _exact_keys(supply, {"schema_version", "contract_sha256", "checkout_oid", "images", "npm", "components", "files", "audit"}, "artifact_supply_schema")
    if type(supply["schema_version"]) is not int or supply["schema_version"] != 1:
        raise GateFailure(65, "artifact_supply_version")
    if supply["contract_sha256"] != CONTRACT_SHA256:
        raise GateFailure(69, "artifact_supply_verified")
    if not isinstance(supply["checkout_oid"], str) or re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", supply["checkout_oid"]) is None:
        raise GateFailure(65, "artifact_checkout_oid")
    if not isinstance(supply["images"], list) or not isinstance(supply["npm"], list) or not isinstance(supply["components"], list) or not isinstance(supply["audit"], dict) or not isinstance(supply["files"], list) or not supply["files"]:
        raise GateFailure(65, "artifact_supply_schema")
    file_inventory: dict[str, str] = {}
    roles = {"license", "notice", "sbom", "public_manifest", "lock", "audit_report"}
    prefixes = {"license": "legal/", "notice": "notice/", "sbom": "sbom/", "public_manifest": "metadata/", "lock": "metadata/", "audit_report": "metadata/"}
    for row in supply["files"]:
        _exact_keys(row, {"path", "sha256", "role"}, "artifact_supply_file")
        path = _safe_relative_path(row["path"], "artifact_supply_path")
        digest = _hex64(row["sha256"], "artifact_supply_file_digest")
        if row["role"] not in roles or not path.startswith(prefixes[row["role"]]) or path in {"supply.json", "SHA256SUMS"} or path in file_inventory:
            raise GateFailure(65, "artifact_supply_file_set")
        file_inventory[path] = digest

    supply_sha = hashlib.sha256(supply_raw).hexdigest()
    closure_raw = _embedded_string(artifact["closure_manifest_json"], 8_388_608, "artifact_closure_raw")
    closure = strict_release_json(closure_raw, 8_388_608)
    _exact_keys(closure, ("schema_version", "supply_sha256", "members"), "artifact_closure_schema")
    if tuple(closure) != ("schema_version", "supply_sha256", "members") or _canonical_bytes(closure) != closure_raw:
        raise GateFailure(65, "artifact_closure_canonical")
    if type(closure["schema_version"]) is not int or closure["schema_version"] != 1:
        raise GateFailure(65, "artifact_closure_version")
    if closure["supply_sha256"] != supply_sha:
        raise GateFailure(69, "artifact_supply_verified")
    checksum_inputs = {"supply.json": supply_sha, **file_inventory}
    checksums = "".join(f"{digest}  {path}\n" for path, digest in sorted(checksum_inputs.items()))
    expected_members = {**checksum_inputs, "SHA256SUMS": hashlib.sha256(checksums.encode("ascii")).hexdigest()}
    members = closure["members"]
    if not isinstance(members, list):
        raise GateFailure(65, "artifact_closure_members")
    closure_inventory: list[tuple[str, str]] = []
    previous = b""
    for row in members:
        _exact_keys(row, {"path", "sha256"}, "artifact_closure_member")
        path = _safe_relative_path(row["path"], "artifact_closure_path")
        digest = _hex64(row["sha256"], "artifact_closure_digest")
        key = path.encode("utf-8", errors="strict")
        if previous and key <= previous:
            raise GateFailure(65, "artifact_closure_order")
        previous = key
        closure_inventory.append((path, digest))
    if dict(closure_inventory) != expected_members or len(closure_inventory) != len(expected_members):
        raise GateFailure(69, "artifact_closure_verified")

    audit_source_raw = _embedded_string(artifact["audit_source_manifest_json"], 262_144, "artifact_audit_source_raw")
    audit_source_sha = hashlib.sha256(audit_source_raw).hexdigest()
    review_raw, adoption_raw = _proof(artifact["proof"], "artifact")
    adoption = strict_release_json(adoption_raw, 262_144)
    _exact_keys(adoption, EXPORT_KEYS, "artifact_adoption_schema")
    adopted_supply_sha = _hex64(adoption["target_sha256"], "artifact_adoption_target")
    if supply_sha != adopted_supply_sha:
        raise GateFailure(69, "artifact_supply_verified")
    if audit_source_sha != source_sha or audit_source_raw != source_raw or adoption["source_manifest_sha256"] != audit_source_sha:
        raise GateFailure(69, "artifact_audit_source_verified")
    review = _review(review_raw, supply_sha, "artifact_review_verified")
    reviewed = {**expected_members, "source-manifest.json": audit_source_sha}
    if _reviewed_file_map(review) != reviewed:
        raise GateFailure(69, "artifact_review_file_set")
    export = _export(adoption_raw, "supply_artifact", supply_sha, review_raw, audit_source_sha, supply_sha, "artifact_adoption")
    return VerifiedSupplyArtifact(
        supply_sha, hashlib.sha256(closure_raw).hexdigest(), audit_source_sha, supply["checkout_oid"],
        hashlib.sha256(review_raw).hexdigest(), hashlib.sha256(adoption_raw).hexdigest(), export["decision_sha256"],
        supply, tuple(closure_inventory),
    )


def _verify_harness_adoption(parsed: ParsedHarnessAdoption, root: Path, supply_sha: str) -> VerifiedHarnessAdoption:
    record = _exact_keys(parsed.record, {"schema_version", "source_manifest_json", "supply_sha256", "proof"}, "harness_adoption_schema")
    if type(record["schema_version"]) is not int or record["schema_version"] != 1:
        raise GateFailure(65, "harness_adoption_version")
    if _hex64(record["supply_sha256"], "harness_supply_digest") != supply_sha:
        raise GateFailure(69, "harness_supply_verified")
    source_raw = _embedded_string(record["source_manifest_json"], 262_144, "harness_source_raw")
    manifest = strict_release_json(source_raw, 262_144)
    _exact_keys(manifest, ("schema_version", "kind", "members"), "harness_source_schema")
    if tuple(manifest) != ("schema_version", "kind", "members") or _canonical_bytes(manifest) != source_raw:
        raise GateFailure(65, "harness_source_canonical")
    if type(manifest["schema_version"]) is not int or manifest["schema_version"] != 1 or manifest["kind"] != "harness_code":
        raise GateFailure(65, "harness_source_kind")
    rows = manifest["members"]
    if not isinstance(rows, list) or not rows or len(rows) > len(SOURCE_PATHS):
        raise GateFailure(65, "harness_source_members")
    inventory: list[tuple[str, str]] = []
    previous = b""
    root_real = root.resolve(strict=True)
    for row in rows:
        _exact_keys(row, {"path", "projection", "sha256"}, "harness_source_member")
        path = _safe_relative_path(row["path"], "harness_source_path")
        key = path.encode("utf-8", errors="strict")
        if previous and key <= previous:
            raise GateFailure(65, "harness_source_order")
        previous = key
        digest = _hex64(row["sha256"], "harness_source_digest")
        if path not in SOURCE_PATHS or row["projection"] != "raw":
            raise GateFailure(65, "harness_source_projection")
        candidate = root / path
        current = root
        for part in PurePosixPath(path).parts:
            current = current / part
            if current.is_symlink():
                raise GateFailure(65, "harness_source_symlink")
        resolved = candidate.resolve(strict=True)
        if root_real not in resolved.parents or not resolved.is_file():
            raise GateFailure(65, "harness_source_path")
        if hashlib.sha256(resolved.read_bytes()).hexdigest() != digest:
            raise GateFailure(69, "harness_source_digest")
        inventory.append((path, digest))
    source_sha = hashlib.sha256(source_raw).hexdigest()
    review_raw, adoption_raw = _proof(record["proof"], "harness")
    review = _review(review_raw, source_sha, "harness_review_verified")
    expected_reviewed = {"source-manifest.json": source_sha, **dict(inventory)}
    if _reviewed_file_map(review) != expected_reviewed:
        raise GateFailure(69, "harness_review_file_set")
    export = _export(adoption_raw, "harness_code", source_sha, review_raw, source_sha, supply_sha, "harness_adoption")
    return VerifiedHarnessAdoption(
        source_sha, supply_sha, hashlib.sha256(review_raw).hexdigest(), hashlib.sha256(adoption_raw).hexdigest(),
        export["decision_sha256"], tuple(inventory), None,
    )


def _parse_bundle(raw: bytes, root: Path, context: dict[str, str]) -> ParsedSupplyAdoption:
    bundle = strict_release_json(raw, 33_554_432)
    _exact_keys(bundle, RELEASE_TOP_KEYS, "release_bundle_schema")
    if tuple(bundle) != RELEASE_TOP_KEYS or _canonical_bytes(bundle) != raw:
        raise GateFailure(65, "release_bundle_canonical")
    if type(bundle["schema_version"]) is not int or bundle["schema_version"] != 1:
        raise GateFailure(65, "release_bundle_version")
    return ParsedSupplyAdoption(bundle, raw, hashlib.sha256(raw).hexdigest(), root, context, ())


def _validate_actor_context(context: dict[str, str]) -> None:
    required = (
        "repository", "repository_id", "repository_owner", "repository_owner_id", "event_name", "ref",
        "workflow_ref", "workflow_sha", "sha", "actor", "actor_id", "triggering_actor", "run_attempt",
        "default_branch", "mode", "release_sha256", "bundle_sha256",
    )
    if any(key not in context or context[key] == "" for key in required):
        raise GateFailure(69, "actor_context_missing")
    for key in ("repository", "repository_owner", "actor", "triggering_actor", "workflow_ref"):
        value = context[key]
        try:
            encoded = value.encode("ascii", errors="strict")
        except UnicodeEncodeError as error:
            raise GateFailure(65, "actor_context_ascii") from error
        maximum = 255 if key in {"repository", "workflow_ref"} else 39
        if not 1 <= len(encoded) <= maximum:
            raise GateFailure(65, "actor_context_length")
    decimal_keys = ("repository_id", "repository_owner_id", "actor_id", "run_attempt")
    for key in decimal_keys:
        value = context[key]
        try:
            encoded = value.encode("ascii", errors="strict")
        except UnicodeEncodeError as error:
            raise GateFailure(65, "actor_context_numeric_ascii") from error
        if not 1 <= len(encoded) <= 20 or re.fullmatch(r"0|[1-9][0-9]*", value) is None:
            raise GateFailure(65, "actor_context_numeric_shape")
    for key in ("workflow_sha", "sha"):
        if re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", context[key]) is None:
            raise GateFailure(65, "actor_context_oid_shape")
    _hex64(context["release_sha256"], "release_input_sha256")
    _hex64(context["bundle_sha256"], "release_anchor_sha256")
    if (
        context["repository"] != "AkatukiSora/personal-os"
        or context["repository_id"] != "1483793791"
        or context["repository_owner"] != "AkatukiSora"
        or context["repository_owner_id"] != "80885196"
        or context["event_name"] != "workflow_dispatch"
        or context["default_branch"] != "main"
        or context["ref"] != "refs/heads/main"
        or context["workflow_ref"] != "AkatukiSora/personal-os/.github/workflows/identity-realidp.yaml@refs/heads/main"
        or context["workflow_sha"] != context["sha"]
        or context["actor"] != "AkatukiSora"
        or context["actor_id"] != "80885196"
        or context["triggering_actor"] != "AkatukiSora"
        or context["run_attempt"] != "1"
    ):
        raise GateFailure(69, "actor_context_binding")
    if context["release_sha256"] != context["bundle_sha256"]:
        raise GateFailure(69, "release_input_anchor")


def _read_anchor(root: Path) -> str:
    raw = (root / ".github/workflows/identity-realidp.yaml").read_bytes()
    matches = list(re.finditer(rb'(?m)^      RELEASE_BUNDLE_SHA256: "([0-9a-f]{64})"\n', raw))
    if len(matches) != 1:
        raise GateFailure(65, "release_anchor_literal")
    line = raw[matches[0].start():matches[0].end()]
    if b"${{" in line or b"}}" in line:
        raise GateFailure(65, "release_anchor_expression")
    return matches[0].group(1).decode("ascii")


def _read_bundle_from_docs(root: Path) -> bytes:
    raw = (root / "docs/development/ci.md").read_bytes()
    first, last = _release_block_bounds(raw)
    return raw[first:last]


def _main_context(env: dict[str, str]) -> dict[str, str]:
    event_path = env.get("GITHUB_EVENT_PATH", "")
    default_branch = ""
    if event_path:
        path = Path(event_path)
        if path.is_symlink() or not path.is_file():
            raise GateFailure(69, "platform_event_file")
        event = strict_json_loads(path.read_bytes(), 1_048_576)
        repository = event.get("repository") if isinstance(event, dict) else None
        if isinstance(repository, dict) and isinstance(repository.get("default_branch"), str):
            default_branch = repository["default_branch"]
        if isinstance(repository, dict):
            if repository.get("full_name") != "AkatukiSora/personal-os":
                raise GateFailure(69, "platform_event_repository")
            event_owner = repository.get("owner")
            if isinstance(event_owner, dict) and event_owner.get("id") != 80885196:
                raise GateFailure(69, "platform_event_owner")
    return {
        "repository": env.get("GITHUB_REPOSITORY", ""),
        "repository_id": env.get("IDENTITY_REPOSITORY_ID", ""),
        "repository_owner": env.get("IDENTITY_REPOSITORY_OWNER", ""),
        "repository_owner_id": env.get("IDENTITY_REPOSITORY_OWNER_ID", ""),
        "event_name": env.get("GITHUB_EVENT_NAME", ""),
        "ref": env.get("GITHUB_REF", ""),
        "workflow_ref": env.get("GITHUB_WORKFLOW_REF", ""),
        "workflow_sha": env.get("GITHUB_WORKFLOW_SHA", ""),
        "sha": env.get("GITHUB_SHA", ""),
        "actor": env.get("IDENTITY_ACTOR", ""),
        "actor_id": env.get("IDENTITY_ACTOR_ID", ""),
        "triggering_actor": env.get("IDENTITY_TRIGGERING_ACTOR", ""),
        "run_attempt": env.get("IDENTITY_RUN_ATTEMPT", ""),
        "default_branch": default_branch,
        "mode": env.get("IDENTITY_MODE", ""),
        "release_sha256": env.get("IDENTITY_RELEASE_SHA256", ""),
        "bundle_sha256": env.get("RELEASE_BUNDLE_SHA256", ""),
    }


def _actor_context(context: dict[str, str]) -> ActorContext:
    return ActorContext(
        int(context["repository_id"]), context["repository_owner"], int(context["repository_owner_id"]),
        context["actor"], int(context["actor_id"]), context["triggering_actor"], int(context["run_attempt"]),
    )


def _initial_g(parsed: ParsedSupplyAdoption) -> VerifiedSupplyAdoption:
    context = parsed.context
    _validate_actor_context(context)
    root = parsed.root
    checkout_oid = _checkout_oid(root)
    if checkout_oid != context["sha"] or checkout_oid != context["workflow_sha"]:
        raise GateFailure(69, "actor_context_binding")
    workflow_raw = (root / ".github/workflows/identity-realidp.yaml").read_bytes()
    docs_raw = (root / "docs/development/ci.md").read_bytes()
    if (
        _read_anchor(root) != context["bundle_sha256"]
        or _read_bundle_from_docs(root) != parsed.bundle_raw
        or hashlib.sha256(parsed.bundle_raw).hexdigest() != context["bundle_sha256"]
    ):
        raise GateFailure(69, "release_bundle_anchor")
    bundle = parsed.bundle
    _verify_contract(bundle)
    supply = _exact_keys(bundle["supply_adoption"], {"schema_version", "code", "artifact"}, "supply_adoption_schema")
    if type(supply["schema_version"]) is not int or supply["schema_version"] != 1:
        raise GateFailure(65, "supply_adoption_version")
    code = _exact_keys(supply["code"], {"source_manifest_json", "proof"}, "supply_code_schema")
    source_raw = _embedded_string(code["source_manifest_json"], 262_144, "source_manifest_raw")
    source_sha, inventory = _verify_source_manifest(source_raw, code["proof"], root)
    artifact_wire = supply["artifact"]
    harness_wire = bundle["harness_adoption"]
    if artifact_wire is not None and not isinstance(artifact_wire, dict):
        raise GateFailure(65, "supply_artifact_shape")
    if harness_wire is not None and not isinstance(harness_wire, dict):
        raise GateFailure(65, "harness_adoption_shape")
    artifact = _verify_artifact_adoption(artifact_wire, source_raw, source_sha) if context["mode"] == "runtime" and artifact_wire is not None else None
    pins_raw = (root / "scripts/ci/tool-pins.json").read_bytes()
    try:
        pins = validate_pins(pins_raw, CONTRACT_SHA256)
    except (EvidenceError, ValueError) as error:
        raise GateFailure(69, "pins_initial_binding") from error
    trusted = TrustedCheckout(
        context["repository"], context["ref"], checkout_oid, context["workflow_sha"], context["workflow_ref"],
        context["bundle_sha256"], hashlib.sha256(workflow_raw).hexdigest(), hashlib.sha256(docs_raw).hexdigest(),
        inventory, _actor_context(context),
    )
    return VerifiedSupplyAdoption(
        bundle, parsed.bundle_raw, parsed.bundle_sha256, root, context, inventory, source_sha, artifact,
        pins, hashlib.sha256(pins_raw).hexdigest(), trusted, parsed.private_root,
    )


def _recheck_live(verified: VerifiedSupplyAdoption) -> dict[str, Any]:
    root = verified.root
    context = verified.platform_context
    _validate_actor_context(context)
    if _checkout_oid(root) != verified.context.checkout_oid:
        raise GateFailure(69, "actor_context_binding")
    workflow_raw = (root / ".github/workflows/identity-realidp.yaml").read_bytes()
    docs_raw = (root / "docs/development/ci.md").read_bytes()
    if (
        hashlib.sha256(workflow_raw).hexdigest() != verified.context.workflow_raw_sha256
        or hashlib.sha256(docs_raw).hexdigest() != verified.context.doc_raw_sha256
        or _read_anchor(root) != verified.context.bundle_sha256
        or _read_bundle_from_docs(root) != verified.bundle_raw
    ):
        raise GateFailure(69, "release_postgate_drift")
    if _actor_context(context) != verified.context.actor_context:
        raise GateFailure(69, "actor_postgate_drift")
    for path, digest in verified.source_inventory:
        if hashlib.sha256(_project_source(root, path, SOURCE_PATHS[path])).hexdigest() != digest:
            raise GateFailure(69, "source_postgate_drift")
    pins_raw = (root / "scripts/ci/tool-pins.json").read_bytes()
    if hashlib.sha256(pins_raw).hexdigest() != verified.pins_sha256:
        raise GateFailure(69, "pins_postgate_drift")
    return validate_pins(pins_raw, CONTRACT_SHA256)


def authorize_execution(mode: str, argv: tuple[str, ...] | None, supply_adoption: ParsedSupplyAdoption | VerifiedSupplyAdoption, harness_adoption: ParsedHarnessAdoption | VerifiedHarnessAdoption | None) -> AllowedExecution:
    """G validates live trust before selecting a supply command or denying runtime."""
    if isinstance(supply_adoption, ParsedSupplyAdoption):
        supply_adoption = _initial_g(supply_adoption)
    elif not isinstance(supply_adoption, VerifiedSupplyAdoption):
        raise GateFailure(65, "g_supply_type")
    pins = _recheck_live(supply_adoption)
    bundle = supply_adoption.bundle
    artifact = bundle["supply_adoption"]["artifact"]
    harness_wire = bundle["harness_adoption"]
    if mode == "runtime":
        if supply_adoption.artifact is None:
            raise GateFailure(69, "runtime_artifact_present")
        if harness_wire is None or harness_adoption is None:
            raise GateFailure(69, "runtime_harness_present")
        if isinstance(harness_adoption, ParsedHarnessAdoption):
            harness_adoption = _verify_harness_adoption(harness_adoption, supply_adoption.root, supply_adoption.artifact.supply_sha256)
        elif not isinstance(harness_adoption, VerifiedHarnessAdoption):
            raise GateFailure(65, "g_harness_type")
        if harness_adoption.supply_sha256 != supply_adoption.artifact.supply_sha256:
            raise GateFailure(69, "harness_supply_verified")
        raise GateFailure(69, "bootstrap_runtime_denied")
    if mode != "supply" or artifact is not None or harness_wire is not None or harness_adoption is not None:
        raise GateFailure(69, "supply_phase_binding")
    if argv == ():
        return AllowedExecution((), supply_adoption, None)
    if not isinstance(argv, tuple) or not argv or "authentik" in " ".join(argv).lower():
        raise GateFailure(69, "supply_argv_shape")
    image_names = {name: pins[1].rsplit(":", 1)[0] for name, pins in IMAGE_PINS.items()}
    image_refs = {name: f"{image_names[name]}@{IMAGE_PINS[name][3]}" for name in IMAGE_PINS}
    expected: list[tuple[str, ...]] = []
    for name, image_ref in image_refs.items():
        expected.append(("docker", "pull", "--platform", "linux/amd64", image_ref))
    private_root = supply_adoption.private_root
    if private_root is not None:
        run_name = private_root.name
        if re.fullmatch(r"identity-realidp-[A-Za-z0-9-]+", run_name) is None:
            raise GateFailure(69, "private_root_binding")
        for name, image_ref in image_refs.items():
            expected.append(("docker", "save", "--output", str(private_root / f"{name}.tar"), image_ref))
            container = f"identity-realidp-{run_name}-{name}"
            expected.extend((
                ("docker", "create", "--name", container, "--network", "none", "--read-only", "--entrypoint", "/__identity_never_started__", image_ref),
                ("docker", "cp", f"{container}:/", str(private_root / f"{name}-root")),
                ("docker", "rm", container),
                ("docker", "ps", "-aq", "--filter", f"name={container}"),
            ))
    if argv in expected:
        return AllowedExecution(argv, supply_adoption, None)
    if private_root is not None:
        syft = shutil.which("syft")
        if syft is not None:
            syft_path = Path(syft)
            syft_commands = [
                (str(syft_path), "scan", f"docker-archive:{private_root / (name + '.tar')}", "-o", f"spdx-json={private_root / (name + '.spdx.json')}")
                for name in image_refs
            ]
            if argv in syft_commands:
                expected_syft_sha = pins["syft"]["binary_sha256"]
                if syft_path.is_symlink() or not syft_path.is_file() or hashlib.sha256(syft_path.read_bytes()).hexdigest() != expected_syft_sha:
                    raise GateFailure(69, "syft_binary_pin")
                return AllowedExecution(argv, supply_adoption, None)
    raise GateFailure(69, "supply_argv_exact")


def validate_supply(manifest: bytes, public_files: dict[str, bytes], approved_supply: str) -> dict[str, Any]:
    """Validate the raw S commitment and every referenced public member."""
    if not isinstance(manifest, bytes) or not isinstance(public_files, dict):
        raise EvidenceError("E_SCHEMA")
    if _hex64(approved_supply, "supply_sha256") != hashlib.sha256(manifest).hexdigest():
        raise GateFailure(69, "artifact_supply_verified")
    parsed_manifest = strict_json_loads(manifest, max_bytes=16_777_216)
    if not isinstance(parsed_manifest, dict):
        raise EvidenceError("E_SCHEMA")
    rows = parsed_manifest.get("files")
    if not isinstance(rows, list) or any(not isinstance(item, dict) or not isinstance(item.get("path"), str) for item in rows):
        raise EvidenceError("E_SCHEMA")
    paths = [item["path"] for item in rows]
    if len(paths) != len(set(paths)) or set(paths) != set(public_files):
        raise GateFailure(65, "supply_file_closure")
    with tempfile.TemporaryDirectory(prefix="identity-realidp-", dir=os.environ.get("TMPDIR")) as directory:
        root = Path(directory)
        for name, data in public_files.items():
            safe = _safe_relative_path(name, "supply_file_path")
            if not isinstance(data, bytes):
                raise EvidenceError("E_SCHEMA")
            target = root / safe
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
            target.chmod(0o600)
        manifest_path = root / "metadata/supply.json"
        manifest_path.parent.mkdir(parents=True, exist_ok=True)
        manifest_path.write_bytes(manifest)
        manifest_path.chmod(0o600)
        return validate_supply_manifest(manifest, root)


def verify_supply_root(root: Path) -> dict[str, Any]:
    if not isinstance(root, Path) or root.is_symlink() or not root.is_dir():
        raise GateFailure(65, "verify_root")
    manifest_path = root / "metadata/supply.json"
    if manifest_path.is_symlink() or not manifest_path.is_file():
        raise GateFailure(65, "verify_manifest")
    manifest = manifest_path.read_bytes()
    record = strict_release_json(manifest, 16_777_216)
    rows = record.get("files")
    if not isinstance(rows, list) or any(not isinstance(item, dict) or not isinstance(item.get("path"), str) for item in rows):
        raise GateFailure(65, "verify_file_record")
    listed_paths = [item["path"] for item in rows]
    if len(listed_paths) != len(set(listed_paths)):
        raise GateFailure(65, "verify_file_record")
    expected_paths = {"metadata/supply.json", "SHA256SUMS", *listed_paths}
    observed_paths: set[str] = set()
    for current, directories, names in os.walk(root, followlinks=False):
        current_path = Path(current)
        for name in directories:
            if (current_path / name).is_symlink():
                raise GateFailure(65, "verify_file_symlink")
        for name in names:
            path = current_path / name
            if path.is_symlink() or not path.is_file():
                raise GateFailure(65, "verify_file_type")
            observed_paths.add(path.relative_to(root).as_posix())
    if observed_paths != expected_paths:
        raise GateFailure(65, "verify_root_closure")
    files: dict[str, bytes] = {}
    checksum_inputs = {"metadata/supply.json": manifest}
    for item in rows:
        relative = _safe_relative_path(item["path"], "verify_file_path")
        current = root
        for part in PurePosixPath(relative).parts:
            current = current / part
            if current.is_symlink():
                raise GateFailure(65, "verify_file_symlink")
        resolved = (root / relative).resolve(strict=True)
        if root.resolve(strict=True) not in resolved.parents or not resolved.is_file():
            raise GateFailure(65, "verify_file_path")
        files[relative] = resolved.read_bytes()
        checksum_inputs[relative] = files[relative]
    checksum_text = "".join(
        f"{hashlib.sha256(data).hexdigest()}  {name}\n"
        for name, data in sorted(checksum_inputs.items())
    ).encode("ascii")
    if (root / "SHA256SUMS").read_bytes() != checksum_text:
        raise GateFailure(69, "verify_checksums")
    digest = hashlib.sha256(manifest).hexdigest()
    return validate_supply(manifest, files, digest)


def release_artifact(mode: str, public_tree: dict[str, Path], controlled_buffers: dict[str, bytes], private_canaries: list[bytes], cleanup_readback: Any) -> list[str]:
    """Return a fixed allowlist only after secret scan and cleanup readback."""
    if mode != "supply" or set(public_tree) != {"supply-evidence.tar"}:
        raise GateFailure(65, "artifact_allowlist")
    source = public_tree["supply-evidence.tar"]
    if source.is_symlink() or not source.is_file():
        raise GateFailure(65, "artifact_member_type")
    raw = source.read_bytes()
    reject_secret_material([raw, *controlled_buffers.values()], private_canaries)
    with tarfile.open(fileobj=io.BytesIO(raw), mode="r:") as archive:
        names = archive.getnames()
        if not names or len(names) != len(set(names)) or any(_safe_relative_path(name, "artifact_tar_path") != name for name in names):
            raise GateFailure(65, "artifact_tar_members")
        if any(not member.isfile() for member in archive.getmembers()):
            raise GateFailure(65, "artifact_tar_type")
        for member in archive.getmembers():
            stream = archive.extractfile(member)
            if stream is None:
                raise GateFailure(65, "artifact_tar_read")
            reject_secret_material([stream.read()], private_canaries)
    if not callable(cleanup_readback):
        raise GateFailure(69, "cleanup_readback_missing")
    cleanup = cleanup_readback()
    if not isinstance(cleanup, dict) or cleanup.get("containers") != [] or cleanup.get("volumes") != [] or cleanup.get("private_root_exists") is not False:
        raise GateFailure(69, "cleanup_incomplete")
    return [".ci-evidence/identity-realidp-supply/supply-evidence.tar"]


def _syft_component_evidence(image_name: str, supply_name: str, sbom_raw: bytes, rootfs: Path) -> tuple[list[dict[str, Any]], dict[str, bytes]]:
    sbom = strict_json_loads(sbom_raw, max_bytes=16_777_216)
    packages = sbom.get("packages") if isinstance(sbom, dict) else None
    if not isinstance(packages, list) or not packages:
        raise GateFailure(65, "syft_inventory")
    legal_files: list[tuple[str, str, bytes]] = []
    for current, directories, names in os.walk(rootfs, followlinks=False):
        current_path = Path(current)
        directories[:] = sorted(name for name in directories if not (current_path / name).is_symlink())
        for name in sorted(names):
            path = current_path / name
            basename = name.casefold()
            if not basename.startswith(("license", "licence", "copying", "copyright", "notice", "third-party-notices")):
                continue
            if path.is_symlink() or not path.is_file():
                raise GateFailure(65, "rootfs_legal_file_type")
            role = "notice" if basename.startswith(("notice", "third-party-notices")) else "license"
            relative = path.relative_to(rootfs).as_posix()
            legal_files.append((relative, role, path.read_bytes()))
    components: list[dict[str, Any]] = []
    public_files: dict[str, bytes] = {}
    package_ids: set[str] = set()
    for package in packages:
        if not isinstance(package, dict) or not isinstance(package.get("SPDXID"), str) or not isinstance(package.get("name"), str) or not package["name"] or not isinstance(package.get("versionInfo"), str) or not package["versionInfo"]:
            raise GateFailure(65, "syft_package_shape")
        if package["SPDXID"] in package_ids:
            raise GateFailure(65, "syft_package_duplicate")
        package_ids.add(package["SPDXID"])
        references = package.get("externalRefs", [])
        if not isinstance(references, list):
            raise GateFailure(65, "syft_purl_shape")
        purls = [item.get("referenceLocator") for item in references if isinstance(item, dict) and item.get("referenceType") == "purl"]
        expression = package.get("licenseConcluded")
        if len(purls) != 1 or not isinstance(purls[0], str) or not isinstance(expression, str) or not expression:
            raise GateFailure(65, "syft_package_identity")
        package_name = package["name"].casefold()
        package_matches = [item for item in legal_files if package_name in {part.casefold() for part in PurePosixPath(item[0]).parts[:-1]}]
        license_files: list[dict[str, str]] = []
        notice_files: list[dict[str, str]] = []
        for relative, role, data in package_matches:
            directory = "notice" if role == "notice" else "legal"
            path = f"{directory}/image/{image_name}/{relative}"
            public_files[path] = data
            ref = {"path": path, "sha256": hashlib.sha256(data).hexdigest()}
            (notice_files if role == "notice" else license_files).append(ref)
        if not license_files:
            raise GateFailure(65, "syft_license_missing")
        components.append({
            "supply": supply_name, "name": package["name"], "version": package["versionInfo"], "purl": purls[0],
            "license_expression": expression, "license_files": license_files, "notice_files": notice_files,
            "scope": "synthetic_hosted_CI_only_not_product", "decision": "policy_allowed",
            "decision_reference": "docs/licensing/dependency-policy.md",
        })
    return components, public_files


def _npm_package_evidence(name: str, archive_raw: bytes, pinned: dict[str, Any]) -> tuple[dict[str, Any], list[tuple[str, str, bytes]]]:
    package_json: dict[str, Any] | None = None
    members: list[tuple[str, str, bytes]] = []
    seen: set[str] = set()
    try:
        with tarfile.open(fileobj=io.BytesIO(archive_raw), mode="r:gz") as archive:
            for member in archive.getmembers():
                if not member.name.startswith("package/"):
                    continue
                safe_name = _safe_relative_path(member.name, "npm_archive_path")
                if safe_name in seen:
                    raise GateFailure(65, "npm_archive_duplicate")
                seen.add(safe_name)
                if safe_name == "package/package.json":
                    if not member.isfile():
                        raise GateFailure(65, "npm_package_metadata")
                    stream = archive.extractfile(member)
                    if stream is None:
                        raise GateFailure(65, "npm_package_metadata")
                    parsed = strict_json_loads(stream.read(), max_bytes=65536)
                    if not isinstance(parsed, dict):
                        raise GateFailure(65, "npm_package_metadata")
                    package_json = parsed
                    continue
                if not member.isfile():
                    continue
                basename = PurePosixPath(safe_name).name.casefold()
                if basename.startswith(("license", "licence", "copying", "copyright")):
                    role = "license"
                    destination = "legal/npm"
                elif basename.startswith(("notice", "third-party-notices")):
                    role = "notice"
                    destination = "notice/npm"
                else:
                    continue
                stream = archive.extractfile(member)
                if stream is None:
                    raise GateFailure(65, "npm_legal_member")
                relative = "/".join((destination, name, safe_name.removeprefix("package/")))
                members.append((relative, role, stream.read()))
    except (tarfile.TarError, EOFError, OSError):
        raise GateFailure(65, "npm_archive") from None
    if package_json is None or package_json.get("name") != name or package_json.get("version") != pinned.get("version") or package_json.get("license") != pinned.get("license"):
        raise GateFailure(65, "npm_package_pin")
    if not any(role == "license" for _, role, _ in members):
        raise GateFailure(65, "npm_license_missing")
    return package_json, members


def _checkout_oid(root: Path) -> str:
    marker = root / ".git"
    if marker.is_symlink() or not marker.exists():
        raise GateFailure(69, "checkout_oid")
    if marker.is_dir():
        gitdir = marker.resolve(strict=True)
    else:
        match = re.fullmatch(r"gitdir: ([^\r\n]+)\n?", marker.read_text(encoding="ascii"))
        if match is None:
            raise GateFailure(69, "checkout_oid")
        gitdir = (root / match.group(1)).resolve(strict=True)
    common_dir = gitdir
    commondir = gitdir / "commondir"
    if commondir.exists():
        if commondir.is_symlink() or not commondir.is_file():
            raise GateFailure(69, "checkout_oid")
        common_dir = (gitdir / commondir.read_text(encoding="ascii").strip()).resolve(strict=True)
    head_path = gitdir / "HEAD"
    if head_path.is_symlink() or not head_path.is_file():
        raise GateFailure(69, "checkout_oid")
    head = head_path.read_text(encoding="ascii").strip()
    if re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", head):
        return head
    match = re.fullmatch(r"ref: (refs/[A-Za-z0-9._/-]+)", head)
    if match is None or any(part in {".", ".."} for part in PurePosixPath(match.group(1)).parts):
        raise GateFailure(69, "checkout_oid")
    reference = match.group(1)
    for base in (gitdir, common_dir):
        path = base / reference
        if path.is_symlink():
            raise GateFailure(69, "checkout_oid")
        if path.is_file():
            oid = path.read_text(encoding="ascii").strip()
            if re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", oid):
                return oid
    for base in (gitdir, common_dir):
        packed = base / "packed-refs"
        if packed.is_symlink() or not packed.is_file():
            continue
        for line in packed.read_text(encoding="ascii").splitlines():
            oid, separator, ref = line.partition(" ")
            if separator and ref == reference and re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", oid):
                return oid
    raise GateFailure(69, "checkout_oid")


def run_supply(parsed: VerifiedSupplyAdoption) -> int:
    root = parsed.root
    pinned = _recheck_live(parsed)
    pins_raw = (root / "scripts/ci/tool-pins.json").read_bytes()
    if hashlib.sha256(pins_raw).hexdigest() != parsed.pins_sha256:
        raise GateFailure(69, "pins_postgate_drift")
    identity = pinned["identity_realidp"]
    artifacts = {item["name"]: item for item in pinned["verified_artifacts"]}
    controlled_buffers: dict[str, bytes] = {"tool-pins": pins_raw}
    public_files: dict[str, bytes] = {}
    file_roles: dict[str, str] = {}
    images: list[dict[str, Any]] = []
    npm_packages: list[dict[str, Any]] = []
    components: list[dict[str, Any]] = []

    def add_public(path: str, data: bytes, role: str) -> None:
        if path in public_files:
            raise GateFailure(65, "supply_duplicate_path")
        public_files[path] = data
        file_roles[path] = role

    def fetch(name: str, integrity: str | None = None, accept: str | None = None) -> bytes:
        artifact = artifacts[name]
        request = Request(artifact["url"], headers={"Accept": accept} if accept else {})
        with urlopen(request, timeout=60) as response:
            raw = response.read()
        validate_blob(raw, artifact["sha256"], integrity)
        controlled_buffers[name] = raw
        return raw

    for name, pin in identity["images"].items():
        accept = ", ".join((
            "application/vnd.oci.image.index.v1+json",
            "application/vnd.oci.image.manifest.v1+json",
            "application/vnd.docker.distribution.manifest.list.v2+json",
            "application/vnd.docker.distribution.manifest.v2+json",
        ))
        index_raw = fetch(f"{name}-oci-index", accept=accept)
        child_raw = fetch(f"{name}-amd64-manifest", accept=accept)
        config_raw = fetch(f"{name}-image-config")
        layers = validate_image_metadata(index_raw, child_raw, config_raw, (
            pin["index_digest"], pin["linux_amd64_digest"], pin["config_digest"], identity["platform"],
        ))
        if not _image_has_no_declared_volumes(strict_json_loads(config_raw)):
            raise GateFailure(69, "image_volume_binding")
        child = strict_json_loads(child_raw)
        images.append({
            "name": name, "version": pin["version"], "platform": identity["platform"],
            "index_digest": pin["index_digest"], "child_digest": pin["linux_amd64_digest"],
            "config_digest": pin["config_digest"], "manifest_sha256": hashlib.sha256(child_raw).hexdigest(),
            "layers": layers,
        })
        add_public(f"metadata/{name}-index.json", index_raw, "public_manifest")
        add_public(f"metadata/{name}-child.json", child_raw, "public_manifest")
        add_public(f"metadata/{name}-config.json", config_raw, "public_manifest")

    for name, pin in identity["npm"].items():
        tarball = fetch(f"{name}-1.66.0-tarball", integrity=pin["integrity"])
        _metadata, members = _npm_package_evidence(name, tarball, pin)
        legal_refs: list[dict[str, str]] = []
        license_refs: list[dict[str, str]] = []
        notice_refs: list[dict[str, str]] = []
        for path, role, data in members:
            add_public(path, data, role)
            ref = {"path": path, "sha256": hashlib.sha256(data).hexdigest()}
            legal_refs.append(ref)
            (notice_refs if role == "notice" else license_refs).append(ref)
        npm_packages.append({
            "name": name, "version": pin["version"], "url": pin["tarball"], "sha256": pin["sha256"],
            "integrity": pin["integrity"], "legal_members": legal_refs,
        })
        components.append({
            "supply": "playwright-npm" if name == "playwright" else "playwright-core-npm",
            "name": name, "version": pin["version"], "purl": f"pkg:npm/{name}@{pin['version']}",
            "license_expression": pin["license"], "license_files": license_refs, "notice_files": notice_refs,
            "scope": "synthetic_hosted_CI_only_not_product", "decision": "policy_allowed",
            "decision_reference": "docs/licensing/dependency-policy.md",
        })

    lock = {"name": "identity-realidp-supply", "lockfileVersion": 3, "requires": True, "packages": {"": {},
        "node_modules/playwright": {"version": "1.66.0", "resolved": identity["npm"]["playwright"]["tarball"], "integrity": identity["npm"]["playwright"]["integrity"], "dependencies": {"playwright-core": "1.66.0"}},
        "node_modules/playwright-core": {"version": "1.66.0", "resolved": identity["npm"]["playwright-core"]["tarball"], "integrity": identity["npm"]["playwright-core"]["integrity"]},
    }}
    add_public("metadata/package-lock.json", (json.dumps(lock, sort_keys=True, separators=(",", ":")) + "\n").encode(), "lock")

    private_temp = tempfile.TemporaryDirectory(prefix="identity-realidp-", dir=os.environ.get("TMPDIR"))
    private_root = Path(private_temp.name)
    process_parsed = replace(parsed, private_root=private_root)
    container_names: list[str] = []
    created_containers: list[str] = []
    syft = shutil.which("syft")
    if syft is None:
        private_temp.cleanup()
        raise GateFailure(69, "syft_binary_missing")
    syft_path = str(Path(syft))

    def execute(argv: tuple[str, ...]) -> bytes:
        allowed = authorize_execution("supply", argv, process_parsed, None)
        completed = subprocess.run(
            allowed.argv_tuple, cwd=root, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False,
        )
        controlled_buffers[f"process-{len(controlled_buffers)}"] = completed.stdout + completed.stderr
        if completed.returncode != 0:
            raise GateFailure(69, "supply_process")
        return completed.stdout

    try:
        image_refs = {
            name: f"{IMAGE_PINS[name][1].rsplit(':', 1)[0]}@{IMAGE_PINS[name][3]}"
            for name in IMAGE_PINS
        }
        for image_ref in image_refs.values():
            execute(("docker", "pull", "--platform", "linux/amd64", image_ref))
        for name, image_ref in image_refs.items():
            execute(("docker", "save", "--output", str(private_root / f"{name}.tar"), image_ref))
            container = f"identity-realidp-{private_root.name}-{name}"
            container_names.append(container)
            execute(("docker", "create", "--name", container, "--network", "none", "--read-only", "--entrypoint", "/__identity_never_started__", image_ref))
            created_containers.append(container)
            execute(("docker", "cp", f"{container}:/", str(private_root / f"{name}-root")))
            execute(("docker", "rm", container))
            created_containers.remove(container)
            if execute(("docker", "ps", "-aq", "--filter", f"name={container}")).strip():
                raise GateFailure(69, "container_cleanup")
            sbom_path = private_root / f"{name}.spdx.json"
            execute((syft_path, "scan", f"docker-archive:{private_root / (name + '.tar')}", "-o", f"spdx-json={sbom_path}"))
            if sbom_path.is_symlink() or not sbom_path.is_file():
                raise GateFailure(69, "syft_output")
            sbom_raw = sbom_path.read_bytes()
            controlled_buffers[f"sbom-{name}"] = sbom_raw
            supply_name = "pocket-id" if name == "pocket-id" else "playwright-image"
            image_components, legal_files = _syft_component_evidence(name, supply_name, sbom_raw, private_root / f"{name}-root")
            components.extend(image_components)
            for path, data in legal_files.items():
                add_public(path, data, "notice" if path.startswith("notice/") else "license")
            add_public(f"sbom/{name}.spdx.json", sbom_raw, "sbom")

        notice_absent = [
            {"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]}
            for item in components if not item["notice_files"]
        ]
        scanned_layers = {image["name"]: image["layers"] for image in images}
        audit_report = {
            "scanner_version": "v1.57.2", "unresolved_count": 0,
            "notice_absent": notice_absent, "scanned_layers": scanned_layers,
        }
        add_public("metadata/audit-report.json", (json.dumps(audit_report, sort_keys=True, separators=(",", ":")) + "\n").encode(), "audit_report")
        file_rows = [
            {"path": path, "sha256": hashlib.sha256(data).hexdigest(), "role": file_roles[path]}
            for path, data in sorted(public_files.items())
        ]
        manifest_value = {
            "schema_version": 1, "contract_sha256": CONTRACT_SHA256, "checkout_oid": parsed.context.checkout_oid,
            "images": images, "npm": npm_packages, "components": components, "files": file_rows,
            "audit": {"status": "pass", "unresolved_count": 0, "complete_layer_coverage": True, "scanner_version": "v1.57.2"},
        }
        manifest = (json.dumps(manifest_value, sort_keys=True, separators=(",", ":")) + "\n").encode()
        validate_supply(manifest, public_files, hashlib.sha256(manifest).hexdigest())
        checksum_inputs = {**public_files, "metadata/supply.json": manifest}
        checksum_text = "".join(f"{hashlib.sha256(data).hexdigest()}  {path}\n" for path, data in sorted(checksum_inputs.items())).encode("ascii")
        artifact_path = private_root / "supply-evidence.tar"
        with tarfile.open(artifact_path, mode="w:") as archive:
            archive_members = {**public_files, "metadata/supply.json": manifest, "SHA256SUMS": checksum_text}
            for path, data in sorted(archive_members.items()):
                safe = _safe_relative_path(path, "supply_archive_path")
                member = tarfile.TarInfo(safe)
                member.size = len(data)
                member.mode = 0o644
                member.mtime = 0
                member.uid = member.gid = 0
                member.uname = member.gname = ""
                archive.addfile(member, io.BytesIO(data))
        archive_raw = artifact_path.read_bytes()

        def cleanup_readback() -> dict[str, Any]:
            remaining = []
            for container in container_names:
                if execute(("docker", "ps", "-aq", "--filter", f"name={container}")).strip():
                    remaining.append(container)
            private_temp.cleanup()
            # Images declaring volumes are rejected before Docker create; no volume command is issued.
            return {"containers": remaining, "volumes": [], "private_root_exists": private_root.exists()}

        released = release_artifact("supply", {"supply-evidence.tar": artifact_path}, controlled_buffers, [os.urandom(32) for _ in range(3)], cleanup_readback)
    finally:
        for container in reversed(created_containers):
            execute(("docker", "rm", container))
            if execute(("docker", "ps", "-aq", "--filter", f"name={container}")).strip():
                raise GateFailure(69, "container_cleanup")
        private_temp.cleanup()

    if released != [".ci-evidence/identity-realidp-supply/supply-evidence.tar"]:
        raise GateFailure(69, "artifact_allowlist")
    _recheck_live(parsed)
    destination = root / released[0]
    current = root
    for part in PurePosixPath(released[0]).parts[:-1]:
        current = current / part
        if current.is_symlink():
            raise GateFailure(69, "artifact_destination")
    if destination.exists() or destination.is_symlink():
        raise GateFailure(69, "artifact_destination_exists")
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_bytes(archive_raw)
    destination.chmod(0o600)
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=("supply", "runtime", "verify"))
    parser.add_argument("--mode", choices=("supply",))
    parser.add_argument("--root", type=Path)
    args = parser.parse_args(argv)
    try:
        if args.command == "verify":
            if args.mode != "supply" or args.root is None:
                raise GateFailure(65, "verify_arguments")
            verify_supply_root(args.root)
            return 0
        if args.mode is not None or args.root is not None:
            raise GateFailure(65, "supply_arguments")
        root = Path(__file__).resolve().parents[2]
        context = _main_context(dict(os.environ))
        if args.command != context["mode"]:
            raise GateFailure(69, "cli_mode_binding")
        bundle_raw = _read_bundle_from_docs(root)
        parsed = _parse_bundle(bundle_raw, root, context)
        if args.command == "runtime":
            harness_wire = parsed.bundle["harness_adoption"]
            parsed_harness = ParsedHarnessAdoption(harness_wire) if isinstance(harness_wire, dict) else None
            authorize_execution("runtime", None, parsed, parsed_harness)
        allowed = authorize_execution("supply", (), parsed, None)
        return run_supply(allowed.supply_adoption)
    except GateFailure as error:
        print("E_INPUT_INVALID" if error.code == 65 else "E_NOT_AUTHORIZED", file=sys.stderr)
        return error.code
    except EvidenceError as error:
        print("E_INPUT_INVALID", file=sys.stderr)
        return 65
    except OSError:
        print("E_NOT_AUTHORIZED", file=sys.stderr)
        return 69
    except ValueError:
        print("E_NOT_AUTHORIZED", file=sys.stderr)
        return 69


if __name__ == "__main__":
    sys.exit(main())
