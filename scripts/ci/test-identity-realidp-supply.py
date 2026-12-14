"""Security regressions for the non-starting identity supply boundary."""
from __future__ import annotations

import ast
import base64
import hashlib
import importlib.util
import io
import json
import os
import runpy
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from collections import Counter
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/ci/identity-realidp.py"
CONTRACT = "b7fe2d1e5118197bce2620068ee221bf237e75576845ed7a7360dad5638e9ac4"
EXPECTED_S2_SELECTORS = (
    ("SUP-001_exact_pins_accept", "single"),
    ("SUP-002_old_contract_reject_before_subprocess", "single"),
    ("SUP-003_other_valid_child_digest_reject", "single"),
    ("SUP-004_wrong_version_reject", "single"),
    ("SUP-005_wrong_platform_reject", "single"),
    ("SUP-006_unknown_image_reject", "single"),
    ("SUP-007_authentik_reject_before_fetch", "single"),
    ("SUP-008_unknown_npm_reject", "single"),
    ("SUP-009_tarball_sha256_mismatch", "single"),
    ("SUP-010_integrity_mismatch", "single"),
    ("SUP-011_lock_extra_or_missing_package", "add extra node x"),
    ("SUP-011_lock_extra_or_missing_package", "remove playwright-core node"),
    ("SUP-012_unknown_key_or_duplicate", "unknown top-level key"),
    ("SUP-012_unknown_key_or_duplicate", "raw duplicate identity_realidp key"),
    ("SUP-013_index_child_mismatch", "single"),
    ("SUP-014_config_platform_mismatch", "single"),
    ("SUP-015_layer_blob_hash_mismatch", "single"),
    ("SUP-016_missing_license_or_notice", "remove referenced LICENSE"),
    ("SUP-016_missing_license_or_notice", "remove referenced NOTICE"),
    ("SUP-017_unknown_or_unapproved_license_block", "NOASSERTION"),
    ("SUP-017_unknown_or_unapproved_license_block", "unapproved weak-copyleft"),
    ("SUP-018_SBOM_incomplete_coverage_block", "single"),
    ("SUP-019_pending_or_negative_review_no_start", "pending review"),
    ("SUP-019_pending_or_negative_review_no_start", "negative review"),
    ("SUP-019_pending_or_negative_review_no_start", "review candidate drift"),
    ("SUP-020_outside_or_symlink_artifact_reject", "absolute outside path"),
    ("SUP-020_outside_or_symlink_artifact_reject", "symlink"),
    ("SUP-021_no_start_audit_entrypoint_guard", "docker start"),
    ("SUP-021_no_start_audit_entrypoint_guard", "docker run"),
    ("SUP-021_no_start_audit_entrypoint_guard", "docker exec"),
    ("SUP-021_no_start_audit_entrypoint_guard", "node entrypoint"),
    ("SUP-021_no_start_audit_entrypoint_guard", "browser entrypoint"),
    ("SUP-022_no_new_ordinary_scope_prerequisite", "unit"),
    ("SUP-022_no_new_ordinary_scope_prerequisite", "poc identity"),
    ("SUP-023_existing_artifact_prefix_unchanged", "single"),
    ("SUP-024_no_raw_env_or_inspect", "raw env buffer"),
    ("SUP-024_no_raw_env_or_inspect", "full inspect document"),
)
EXPECTED_S3A_REL_SELECTORS = (
    ("REL-01_wire_schema", "unknown embedded review key"),
    ("REL-01_wire_schema", "duplicate embedded review key"),
    ("REL-01_wire_schema", "schema_version string"),
    ("REL-01_wire_schema", "schema_version bool"),
    ("REL-01_wire_schema", "schema_version float"),
    ("REL-01_wire_schema", "schema_version unsupported"),
    ("REL-01_wire_schema", "missing nullable key"),
    ("REL-01_wire_schema", "unknown wire key"),
    ("REL-01_wire_schema", "duplicate wire key"),
    ("REL-01_wire_schema", "oversize embedded record"),
    ("REL-01_wire_schema", "oversize outer bundle"),
    ("REL-01_wire_schema", "noncanonical digest"),
    ("REL-01_wire_schema", "invalid encoding or normalization"),
    ("REL-01_wire_schema", "source traversal path"),
    ("REL-01_wire_schema", "source duplicate member"),
    ("REL-02_phase_digest_binding", "contract raw vs CI payload"),
    ("REL-02_phase_digest_binding", "overlay mismatch"),
    ("REL-02_phase_digest_binding", "adoption reject despite review pass"),
    ("REL-02_phase_digest_binding", "review raw binding drift"),
)
EXPECTED_S3A_SELECTORS = EXPECTED_S2_SELECTORS + EXPECTED_S3A_REL_SELECTORS
EXPECTED_S3_REL_SELECTORS = (
    ("REL-03_checkout_transport", "selected release mismatch"),
    ("REL-03_checkout_transport", "block replacement"),
    ("REL-03_checkout_transport", "paired input forgery"),
    ("REL-03_checkout_transport", "nondefault ref"),
    ("REL-03_checkout_transport", "workflow checkout mismatch"),
    ("REL-03_checkout_transport", "literal expression injection"),
    ("REL-03_checkout_transport", "multiple record blocks"),
    ("REL-03_checkout_transport", "stale code source"),
    ("REL-03_checkout_transport", "postgate source replacement"),
    ("REL-03_checkout_transport", "postgate record replacement"),
    ("REL-03_checkout_transport", "argv argument injection"),
    ("REL-03_checkout_transport", "actor login mismatch"),
    ("REL-03_checkout_transport", "actor numeric id mismatch"),
    ("REL-03_checkout_transport", "triggering actor mismatch"),
    ("REL-03_checkout_transport", "rerun attempt"),
    ("REL-03_checkout_transport", "actor context absent"),
    ("REL-03_checkout_transport", "fork repository identity"),
    ("REL-03_checkout_transport", "owner numeric id mismatch"),
    ("REL-03_checkout_transport", "workflow path mismatch"),
    ("REL-03_checkout_transport", "schedule event"),
    ("REL-03_checkout_transport", "push event"),
    ("REL-03_checkout_transport", "pull request event"),
    ("REL-03_checkout_transport", "pull request target event"),
    ("REL-03_checkout_transport", "reusable workflow event"),
    ("REL-03_checkout_transport", "repository dispatch event"),
    ("REL-03_checkout_transport", "workflow run event"),
    ("REL-03_checkout_transport", "merge group event"),
    ("REL-03_checkout_transport", "environment approval substitution"),
)
EXPECTED_S3_SELECTORS = EXPECTED_S3A_SELECTORS + EXPECTED_S3_REL_SELECTORS
EXPECTED_S4_RUNTIME_SELECTORS = (
    ("REL-01_wire_schema", "pending harness review"),
    ("REL-02_phase_digest_binding", "supply final bytes drift"),
    ("REL-02_phase_digest_binding", "supply closure member drift"),
    ("REL-02_phase_digest_binding", "audit source drift"),
    ("REL-02_phase_digest_binding", "runtime missing artifact"),
    ("REL-02_phase_digest_binding", "runtime missing harness"),
    ("REL-02_phase_digest_binding", "harness wrong supply"),
    ("REL-02_phase_digest_binding", "harness negative review"),
    ("REL-02_phase_digest_binding", "supply negative review"),
    ("REL-03_checkout_transport", "bootstrap CLI runtime"),
)
EXPECTED_S4_SELECTORS = EXPECTED_S3_SELECTORS + EXPECTED_S4_RUNTIME_SELECTORS
_S3A_OWNER_OUTCOMES = (
    (65, "contract_review:schema", "G"),
    (65, "E_JSON_DUPLICATE", "G"),
    (65, "contract_adoption:version", "G"),
    (65, "contract_adoption:version", "G"),
    (65, "contract_adoption:version", "G"),
    (65, "contract_adoption:version", "G"),
    (65, "supply_adoption_schema", "G"),
    (65, "release_bundle_schema", "main_pre_g"),
    (65, "E_JSON_DUPLICATE", "main_pre_g"),
    (65, "contract:review_raw", "G"),
    (65, "E_LIMIT", "main_pre_g"),
    (65, "contract_candidate_sha256", "G"),
    (65, "E_JSON_ENCODING", "main_pre_g"),
    (65, "source_manifest_path", "G"),
    (65, "source_manifest_order", "G"),
    (69, "contract_digest_binding", "G"),
    (69, "contract_digest_binding", "G"),
    (69, "contract_adoption:rejected", "G"),
    (69, "contract_adoption:binding", "G"),
)
_S3A_OMISSION_OUTCOMES = (
    (65, "contract_review:schema", "G"),
    (65, "contract_review:schema", "G"),
    *((65, "contract_adoption:schema", "G") for _ in range(4)),
    (65, "supply_adoption_schema", "G"),
    (65, "release_bundle_schema", "main_pre_g"),
    (65, "release_bundle_schema", "main_pre_g"),
    (65, "contract:proof", "G"),
    (65, "release_bundle_schema", "main_pre_g"),
    (65, "contract_schema", "G"),
    (65, "E_JSON_ENCODING", "main_pre_g"),
    (65, "source_manifest_member", "G"),
    (65, "source_manifest_member", "G"),
    (65, "contract_schema", "G"),
    (65, "contract_schema", "G"),
    (65, "contract_adoption:schema", "G"),
    (65, "contract_adoption:schema", "G"),
)

S3A_REL_CASES = tuple(
    {
        "selector": selector,
        "test_method": f"test_s3a_rel_{index:02d}",
        "omission_method": f"test_s3a_rel_omission_{index:02d}",
        "expected": {"code": code, "owner": owner, "stage": stage, "main_code": code, "effects": 0},
        "omission_expected": {"code": omission_code, "owner": omission_owner, "stage": omission_stage, "main_code": omission_code, "effects": 0},
    }
    for index, (selector, (code, owner, stage), (omission_code, omission_owner, omission_stage)) in enumerate(
        zip(EXPECTED_S3A_REL_SELECTORS, _S3A_OWNER_OUTCOMES, _S3A_OMISSION_OUTCOMES, strict=True)
    )
)

_S3_EXPECTED_OUTCOMES = (
    (69, "release_input_anchor", "G", 69, 0),
    (69, "release_bundle_anchor", "G", 69, 0),
    (69, "release_bundle_anchor", "G", 69, 0),
    (69, "actor_context_binding", "G", 69, 0),
    (69, "actor_context_binding", "G", 69, 0),
    (65, "release_anchor_literal", "G", 65, 0),
    (65, "release_marker_count", "G", 65, 0),
    (69, "source_member_digest", "G", 69, 0),
    (0, "AllowedExecution", "G", 69, 0),
    (0, "AllowedExecution", "G", 69, 0),
    (69, "supply_argv_exact", "G", 69, 0),
    *((69, "actor_context_binding", "G", 69, 0) for _ in range(4)),
    (69, "actor_context_missing", "G", 69, 0),
    *((69, "actor_context_binding", "G", 69, 0) for _ in range(3)),
    *((69, "actor_context_binding", "G", 69, 0) for _ in range(8)),
    (69, "actor_context_binding", "G", 69, 0),
)
_S3_PLAN_INDICES = tuple(range(66, 77)) + tuple(range(78, 95))
S3_REL_CASES = tuple(
    {
        "selector": selector,
        "test_method": f"test_s3_rel_{plan_index}",
        "omission_method": f"test_s3_rel_omission_{plan_index}",
        "expected": {"code": code, "owner": owner, "stage": stage, "main_code": main_code, "effects": effects},
        "omission_expected": {"code": 69, "owner": "actor_context_missing", "stage": "G", "main_code": 69, "effects": 0},
        "stage": "S3",
        "plan_index": plan_index,
    }
    for plan_index, selector, (code, owner, stage, main_code, effects) in zip(
        _S3_PLAN_INDICES, EXPECTED_S3_REL_SELECTORS, _S3_EXPECTED_OUTCOMES, strict=True
    )
)

_S4_EXPECTED_OUTCOMES = (
    (65, "harness_review_verified:verdict_schema", True, False),
    (69, "artifact_supply_verified", False, False),
    (69, "artifact_closure_verified", False, False),
    (69, "artifact_audit_source_verified", False, False),
    (69, "runtime_artifact_present", False, False),
    (69, "runtime_harness_present", True, False),
    (69, "harness_supply_verified", True, False),
    (69, "harness_review_verified:not_accepted", True, False),
    (69, "artifact_review_verified:not_accepted", False, False),
    (69, "bootstrap_runtime_denied", True, True),
)
_S4_OMISSION_OUTCOMES = (
    (65, "harness_review_verified:schema", True, False),
    (65, "artifact_schema", False, False),
    (65, "artifact_closure_member", False, False),
    (65, "artifact_schema", False, False),
    (69, "runtime_artifact_present", False, False),
    (69, "runtime_harness_present", True, False),
    (65, "harness_adoption_schema", True, False),
    (65, "harness_review_verified:schema", True, False),
    (65, "artifact:proof", False, False),
    (69, "actor_context_missing", False, False),
)
S4_REL_CASES = tuple(
    {
        "selector": selector,
        "test_method": f"test_s4_rel_{index:02d}",
        "omission_method": f"test_s4_rel_omission_{index:02d}",
        "expected": {"code": code, "owner": owner, "stage": "G", "main_code": code, "runtime_allowed": False, "effects": 0, "artifact_verified": artifact_verified, "harness_verified": harness_verified},
        "omission_expected": {"code": missing_code, "owner": missing_owner, "stage": "G", "main_code": missing_code, "runtime_allowed": False, "effects": 0, "artifact_verified": missing_artifact, "harness_verified": missing_harness},
        "stage": "S4",
        "plan_index": index,
    }
    for index, (selector, (code, owner, artifact_verified, harness_verified), (missing_code, missing_owner, missing_artifact, missing_harness)) in enumerate(
        zip(EXPECTED_S4_RUNTIME_SELECTORS, _S4_EXPECTED_OUTCOMES, _S4_OMISSION_OUTCOMES, strict=True)
    )
)
S3A_EXECUTED: list[tuple[str, str]] = []
S3_EXECUTED: list[tuple[str, str]] = []
S4_EXECUTED: list[tuple[str, str]] = []
S3A_LAST_RESULT: dict | None = None

S2_SELECTORS: tuple[tuple[str, str], ...] = EXPECTED_S2_SELECTORS
S2_EXECUTED: list[tuple[str, str]] = []


def mark_selector(selector: tuple[str, str]) -> None:
    S2_EXECUTED.append(selector)


def _selector_coverage_error(expected, observed) -> str:
    expected_counts = Counter(expected)
    observed_counts = Counter(observed)
    missing = sorted(expected_counts.keys() - observed_counts.keys())
    duplicate = sorted(key for key, count in observed_counts.items() if count != 1)
    unexpected = sorted(observed_counts.keys() - expected_counts.keys())
    if not observed:
        return "zero selector executions"
    errors = []
    if missing:
        errors.append(f"missing: {missing}")
    if duplicate:
        errors.append(f"duplicate: {duplicate}")
    if unexpected:
        errors.append(f"unexpected: {unexpected}")
    if any(count != 1 for count in expected_counts.values()):
        errors.append("expected registry contains duplicate selectors")
    return "; ".join(errors)


def load_supply_module(path: Path = SCRIPT):
    sys.path.insert(0, str(path.parent))
    spec = importlib.util.spec_from_file_location("identity_realidp_fixture", path)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


def canonical(module, value) -> bytes:
    return module._canonical_bytes(value)


def refresh_supply_fixture(root: Path, record: dict) -> bytes:
    raw = json.dumps(record, ensure_ascii=False, indent=2).encode() + b"\n"
    (root / "metadata/supply.json").write_bytes(raw)
    inputs = {"metadata/supply.json": raw}
    inputs.update({item["path"]: (root / item["path"]).read_bytes() for item in record["files"]})
    checksums = "".join(f"{hashlib.sha256(data).hexdigest()}  {path}\n" for path, data in sorted(inputs.items()))
    (root / "SHA256SUMS").write_text(checksums, encoding="ascii")
    return raw


def make_review(module, target: str, files: dict[str, str]) -> bytes:
    return canonical(module, {
        "verdict": "pass",
        "candidate_digest": target,
        "start_digest": target,
        "end_digest": target,
        "reviewed_files": [{"path": path, "sha256": digest} for path, digest in sorted(files.items())],
        "blocking": [],
        "important": [],
        "not_verified": ["synthetic fixture; not hosted or production evidence"],
        "findings": [],
        "commands": [{"cmd": "synthetic fixture validation", "cwd": ".", "exit": 0}],
    })


def make_export(module, phase: str, target: str, review_raw: bytes, source_sha=None, supply_sha=None) -> bytes:
    return canonical(module, {
        "schema_version": 1,
        "phase": phase,
        "verdict": "adopt",
        "target_sha256": target,
        "review_sha256": hashlib.sha256(review_raw).hexdigest(),
        "contract_sha256": module.CONTRACT_CRAW,
        "ci_payload_sha256": module.CONTRACT_SHA256,
        "overlay_sha256": module.CONTRACT_COV,
        "source_manifest_sha256": source_sha,
        "supply_sha256": supply_sha,
        "decision_sha256": "d" * 64,
    })


def create_release_fixture(module, workspace: Path):
    root = workspace / "repo"
    root.mkdir()
    git_dir = root / ".git"
    git_dir.mkdir()
    (git_dir / "HEAD").write_text("a" * 40 + "\n", encoding="ascii")
    for relative in module.SOURCE_PATHS:
        target = root / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes((ROOT / relative).read_bytes())
    source_rows = []
    reviewed = {"source-manifest.json": "0" * 64}
    for relative, projection in sorted(module.SOURCE_PATHS.items()):
        content = module._project_source(root, relative, projection)
        digest = hashlib.sha256(content).hexdigest()
        source_rows.append({"path": relative, "projection": projection, "sha256": digest})
        path_in_review = ("projection/" if projection != "raw" else "") + relative
        reviewed[path_in_review] = digest
    source_manifest = canonical(module, {"schema_version": 1, "kind": "supply_code", "members": source_rows})
    source_sha = hashlib.sha256(source_manifest).hexdigest()
    reviewed["source-manifest.json"] = source_sha
    code_review = make_review(module, source_sha, reviewed)
    code_export = make_export(module, "supply_code", source_sha, code_review, source_sha, None)
    contract_review = make_review(module, module.CONTRACT_CRAW, {
        "design.json": "1" * 64,
        "design.md": "2" * 64,
        "SHA256SUMS": "3" * 64,
    })
    contract_export = make_export(module, "contract", module.CONTRACT_CRAW, contract_review)
    bundle = {
        "schema_version": 1,
        "contract": {
            "candidate_sha256": module.CONTRACT_CRAW,
            "ci_payload_sha256": module.CONTRACT_SHA256,
            "overlay_sha256": module.CONTRACT_COV,
            "proof": {"review_json": contract_review.decode(), "adoption_json": contract_export.decode()},
        },
        "supply_adoption": {
            "schema_version": 1,
            "code": {"source_manifest_json": source_manifest.decode(), "proof": {"review_json": code_review.decode(), "adoption_json": code_export.decode()}},
            "artifact": None,
        },
        "harness_adoption": None,
    }
    bundle_raw = canonical(module, bundle)
    bundle_sha = hashlib.sha256(bundle_raw).hexdigest()
    docs = root / "docs/development/ci.md"
    docs.write_bytes(module._replace_release_block(docs.read_bytes(), bundle_raw))
    workflow = root / ".github/workflows/identity-realidp.yaml"
    workflow.write_bytes(workflow.read_bytes().replace(b"0" * 64, bundle_sha.encode("ascii"), 1))
    context = {
        "repository": "AkatukiSora/personal-os",
        "repository_id": "1483793791",
        "repository_owner": "AkatukiSora",
        "repository_owner_id": "80885196",
        "event_name": "workflow_dispatch",
        "ref": "refs/heads/main",
        "workflow_ref": "AkatukiSora/personal-os/.github/workflows/identity-realidp.yaml@refs/heads/main",
        "workflow_sha": "a" * 40,
        "sha": "a" * 40,
        "actor": "AkatukiSora",
        "actor_id": "80885196",
        "triggering_actor": "AkatukiSora",
        "run_attempt": "1",
        "default_branch": "main",
        "mode": "supply",
        "release_sha256": bundle_sha,
        "bundle_sha256": bundle_sha,
    }
    return root, bundle_raw, context


def runtime_release_fixture(module, workspace: Path):
    root, _, context = create_release_fixture(module, workspace)
    supply_root = workspace / "supply-fixture"
    supply_root.mkdir()
    record, files, supply_raw = valid_supply_fixture(module, supply_root)
    supply_sha = hashlib.sha256(supply_raw).hexdigest()
    sums_raw = "".join(
        f"{hashlib.sha256(data).hexdigest()}  {path}\n"
        for path, data in sorted({"supply.json": supply_raw, **files}.items())
    ).encode("ascii")
    closure_members = [
        {"path": "supply.json", "sha256": supply_sha},
        {"path": "SHA256SUMS", "sha256": hashlib.sha256(sums_raw).hexdigest()},
        *({"path": row["path"], "sha256": row["sha256"]} for row in record["files"]),
    ]
    closure_members.sort(key=lambda row: row["path"].encode("utf-8"))
    closure_raw = canonical(module, {
        "schema_version": 1,
        "supply_sha256": supply_sha,
        "members": closure_members,
    })
    bundle = json.loads((root / "docs/development/ci.md").read_bytes().split(b"<!-- identity-realidp-release:v1:begin -->\n", 1)[1].split(b"<!-- identity-realidp-release:v1:end -->", 1)[0])
    source_raw = bundle["supply_adoption"]["code"]["source_manifest_json"].encode()
    source_sha = hashlib.sha256(source_raw).hexdigest()
    artifact_reviewed = {row["path"]: row["sha256"] for row in closure_members}
    artifact_reviewed["source-manifest.json"] = source_sha
    artifact_review = make_review(module, supply_sha, artifact_reviewed)
    artifact_export = make_export(module, "supply_artifact", supply_sha, artifact_review, source_sha, supply_sha)
    bundle["supply_adoption"]["artifact"] = {
        "supply_json": supply_raw.decode(),
        "closure_manifest_json": closure_raw.decode(),
        "audit_source_manifest_json": source_raw.decode(),
        "proof": {"review_json": artifact_review.decode(), "adoption_json": artifact_export.decode()},
    }
    harness_path = "scripts/ci/test-identity-realidp-supply.py"
    harness_digest = hashlib.sha256((root / harness_path).read_bytes()).hexdigest()
    harness_raw = canonical(module, {
        "schema_version": 1,
        "kind": "harness_code",
        "members": [{"path": harness_path, "projection": "raw", "sha256": harness_digest}],
    })
    harness_sha = hashlib.sha256(harness_raw).hexdigest()
    harness_review = make_review(module, harness_sha, {"source-manifest.json": harness_sha, harness_path: harness_digest})
    harness_export = make_export(module, "harness_code", harness_sha, harness_review, harness_sha, supply_sha)
    bundle["harness_adoption"] = {
        "schema_version": 1,
        "source_manifest_json": harness_raw.decode(),
        "supply_sha256": supply_sha,
        "proof": {"review_json": harness_review.decode(), "adoption_json": harness_export.decode()},
    }
    raw = canonical(module, bundle)
    return root, raw, _s3a_release_context(module, root, raw, context)


def _s3a_variant_raw(module, raw: bytes, index: int) -> bytes:
    bundle = json.loads(raw)
    if index == 0:
        review = json.loads(bundle["contract"]["proof"]["review_json"])
        review["unknown"] = "synthetic"
        review_raw = canonical(module, review)
        bundle["contract"]["proof"]["review_json"] = review_raw.decode()
        adoption = json.loads(bundle["contract"]["proof"]["adoption_json"])
        adoption["review_sha256"] = hashlib.sha256(review_raw).hexdigest()
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, adoption).decode()
    elif index == 1:
        review_raw = bundle["contract"]["proof"]["review_json"].encode()
        duplicate = review_raw.replace(b'"verdict": "pass"', b'"verdict": "pass", "verdict": "pass"', 1)
        bundle["contract"]["proof"]["review_json"] = duplicate.decode()
        adoption = json.loads(bundle["contract"]["proof"]["adoption_json"])
        adoption["review_sha256"] = hashlib.sha256(duplicate).hexdigest()
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, adoption).decode()
    elif 2 <= index <= 5:
        export = json.loads(bundle["contract"]["proof"]["adoption_json"])
        export["schema_version"] = ("1", True, 1.0, 2)[index - 2]
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, export).decode()
    elif index == 6:
        del bundle["supply_adoption"]["artifact"]
    elif index == 7:
        bundle["unknown"] = "synthetic"
    elif index == 8:
        return canonical(module, bundle).replace(b'"schema_version": 1,', b'"schema_version": 1, "schema_version": 1,', 1)
    elif index == 9:
        review = bundle["contract"]["proof"]["review_json"]
        bundle["contract"]["proof"]["review_json"] = review + " " * (2_097_153 - len(review.encode()))
    elif index == 10:
        bundle["supply_adoption"]["artifact"] = {"padding": ""}
        initial = canonical(module, bundle)
        bundle["supply_adoption"]["artifact"]["padding"] = "x" * (33_554_433 - len(initial))
    elif index == 11:
        bundle["contract"]["candidate_sha256"] = bundle["contract"]["candidate_sha256"].upper()
    elif index == 12:
        return b"\xef\xbb\xbf" + raw
    elif index == 13:
        manifest = json.loads(bundle["supply_adoption"]["code"]["source_manifest_json"])
        manifest["members"][0]["path"] = "../outside"
        bundle["supply_adoption"]["code"]["source_manifest_json"] = canonical(module, manifest).decode()
    elif index == 14:
        code = bundle["supply_adoption"]["code"]
        manifest = json.loads(code["source_manifest_json"])
        manifest["members"][1]["path"] = manifest["members"][0]["path"]
        manifest["members"][1]["projection"] = manifest["members"][0]["projection"]
        manifest["members"][1]["sha256"] = manifest["members"][0]["sha256"]
        manifest_raw = canonical(module, manifest)
        manifest_sha = hashlib.sha256(manifest_raw).hexdigest()
        reviewed = {"source-manifest.json": manifest_sha}
        for member in manifest["members"]:
            path = ("projection/" if member["projection"] != "raw" else "") + member["path"]
            reviewed[path] = member["sha256"]
        review_raw = make_review(module, manifest_sha, reviewed)
        code["source_manifest_json"] = manifest_raw.decode()
        code["proof"]["review_json"] = review_raw.decode()
        code["proof"]["adoption_json"] = make_export(module, "supply_code", manifest_sha, review_raw, manifest_sha, None).decode()
    elif index == 15:
        bundle["contract"]["candidate_sha256"], bundle["contract"]["ci_payload_sha256"] = bundle["contract"]["ci_payload_sha256"], bundle["contract"]["candidate_sha256"]
    elif index == 16:
        bundle["contract"]["overlay_sha256"] = "0" * 64
    elif index == 17:
        export = json.loads(bundle["contract"]["proof"]["adoption_json"])
        export["verdict"] = "reject"
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, export).decode()
    elif index == 18:
        export = json.loads(bundle["contract"]["proof"]["adoption_json"])
        export["review_sha256"] = "0" * 64
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, export).decode()
    else:
        raise ValueError(f"unknown S3A selector index: {index}")
    return canonical(module, bundle)


def _s3a_omission_raw(module, raw: bytes, index: int) -> bytes:
    bundle = json.loads(raw)
    if index in (0, 1):
        review = json.loads(bundle["contract"]["proof"]["review_json"])
        del review["verdict"]
        bundle["contract"]["proof"]["review_json"] = canonical(module, review).decode()
    elif 2 <= index <= 5:
        export = json.loads(bundle["contract"]["proof"]["adoption_json"])
        del export["schema_version"]
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, export).decode()
    elif index == 6:
        del bundle["supply_adoption"]["schema_version"]
    elif index in (7, 8, 10):
        del bundle["schema_version"]
    elif index == 9:
        del bundle["contract"]["proof"]["review_json"]
    elif index == 11:
        del bundle["contract"]["candidate_sha256"]
    elif index == 12:
        return raw[:-1]
    elif index in (13, 14):
        code = bundle["supply_adoption"]["code"]
        manifest = json.loads(code["source_manifest_json"])
        del manifest["members"][0]["path"]
        code["source_manifest_json"] = canonical(module, manifest).decode()
    elif index == 15:
        del bundle["contract"]["ci_payload_sha256"]
    elif index == 16:
        del bundle["contract"]["overlay_sha256"]
    elif index in (17, 18):
        export = json.loads(bundle["contract"]["proof"]["adoption_json"])
        del export["verdict" if index == 17 else "review_sha256"]
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, export).decode()
    else:
        raise ValueError(f"unknown S3A omission index: {index}")
    return canonical(module, bundle)


def _s3a_release_context(module, root: Path, raw: bytes, context: dict[str, str]) -> dict[str, str]:
    docs = root / "docs/development/ci.md"
    docs.write_bytes(module._replace_release_block(docs.read_bytes(), raw))
    workflow = root / ".github/workflows/identity-realidp.yaml"
    workflow_raw = workflow.read_bytes()
    old_anchor = module._read_anchor(root).encode("ascii")
    if workflow_raw.count(old_anchor) != 1:
        raise AssertionError("synthetic workflow anchor is not unique")
    workflow.write_bytes(workflow_raw.replace(old_anchor, hashlib.sha256(raw).hexdigest().encode("ascii"), 1))
    updated = dict(context)
    updated["release_sha256"] = hashlib.sha256(raw).hexdigest()
    updated["bundle_sha256"] = updated["release_sha256"]
    return updated


def _s3a_environment(root: Path, context: dict[str, str]) -> dict[str, str]:
    event_path = root / "event.json"
    event = {"repository": {
        "full_name": "AkatukiSora/personal-os",
        "owner": {"id": 80885196},
        "default_branch": "main",
    }}
    if "environment_approval_claim" in context:
        event["environment_approval_claim"] = context["environment_approval_claim"]
    event_path.write_text(json.dumps(event), encoding="utf-8")
    if "environment_approval_claim" in context:
        event = json.loads(event_path.read_bytes())
        if event.get("environment_approval_claim") != context["environment_approval_claim"]:
            raise AssertionError("synthetic environment approval claim did not reach the main event input")
    return {
        "GITHUB_REPOSITORY": context["repository"],
        "IDENTITY_REPOSITORY_ID": context["repository_id"],
        "IDENTITY_REPOSITORY_OWNER": context["repository_owner"],
        "IDENTITY_REPOSITORY_OWNER_ID": context["repository_owner_id"],
        "GITHUB_EVENT_NAME": context["event_name"],
        "GITHUB_REF": context["ref"],
        "GITHUB_WORKFLOW_REF": context["workflow_ref"],
        "GITHUB_WORKFLOW_SHA": context["workflow_sha"],
        "GITHUB_SHA": context["sha"],
        "IDENTITY_ACTOR": context["actor"],
        "IDENTITY_ACTOR_ID": context["actor_id"],
        "IDENTITY_TRIGGERING_ACTOR": context["triggering_actor"],
        "IDENTITY_RUN_ATTEMPT": context["run_attempt"],
        "IDENTITY_MODE": context["mode"],
        "IDENTITY_RELEASE_SHA256": context["release_sha256"],
        "RELEASE_BUNDLE_SHA256": context["bundle_sha256"],
        "GITHUB_EVENT_PATH": str(event_path),
    }


def _s3a_observe(module, root: Path, raw: bytes, context: dict[str, str]) -> dict:
    try:
        parsed = module._parse_bundle(raw, root, context)
    except module.GateFailure as error:
        direct = {"code": error.code, "owner": error.owner, "stage": "main_pre_g"}
    except module.EvidenceError as error:
        direct = {"code": 65, "owner": error.code, "stage": "main_pre_g"}
    except KeyError:
        direct = {"code": "uncaught:KeyError", "owner": "uncaught:KeyError", "stage": "main_pre_g"}
    else:
        try:
            module.authorize_execution("supply", (), parsed, None)
        except module.GateFailure as error:
            direct = {"code": error.code, "owner": error.owner, "stage": "G"}
        except module.EvidenceError as error:
            direct = {"code": 65, "owner": error.code, "stage": "G"}
        except KeyError:
            direct = {"code": "uncaught:KeyError", "owner": "uncaught:KeyError", "stage": "G"}
        else:
            direct = {"code": 0, "owner": "AllowedExecution", "stage": "G"}
    environment = _s3a_environment(root, context)
    calls = []
    try:
        with patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")), \
             patch.dict(module.os.environ, environment, clear=True), \
             patch.object(module, "run_supply", side_effect=lambda _parsed: calls.append("run_supply") or 0), \
             patch("sys.stderr", new=io.StringIO()):
            main_code = module.main(["supply"])
    except KeyError:
        main_code = "uncaught:KeyError"
    return {**direct, "main_code": main_code, "effects": len(calls)}


def _s3a_case(row, omission: bool):
    global S3A_LAST_RESULT
    selector = row["selector"]
    module = load_supply_module()
    index = EXPECTED_S3A_REL_SELECTORS.index(row["selector"])
    with tempfile.TemporaryDirectory(prefix="identity-s3a-case-") as directory:
        root, valid_raw, base_context = create_release_fixture(module, Path(directory))
        valid_context = _s3a_release_context(module, root, valid_raw, base_context)
        valid_observed = _s3a_observe(module, root, valid_raw, valid_context)
        valid_expected = {"code": 0, "owner": "AllowedExecution", "stage": "G", "main_code": 0, "effects": 1}
        if valid_observed != valid_expected:
            raise AssertionError(f"S3A valid-first main→G fixture failed: {valid_observed}")
        raw = _s3a_omission_raw(module, valid_raw, index) if omission else _s3a_variant_raw(module, valid_raw, index)
        context = _s3a_release_context(module, root, raw, base_context)
        observed = _s3a_observe(module, root, raw, context)
        expected = row["omission_expected"] if omission else row["expected"]
        S3A_LAST_RESULT = {
            "valid_first": {"input_sha256": hashlib.sha256(valid_raw).hexdigest(), "observed": valid_observed},
            "case": {"input_sha256": hashlib.sha256(raw).hexdigest(), "input_bytes": len(raw), "expected": expected, "observed": observed},
            "contract_hashes": {"Craw": module.CONTRACT_CRAW, "Cci": module.CONTRACT_SHA256, "Cov": module.CONTRACT_COV},
        }
        return observed, expected


def _make_s3a_test(row, omission: bool):
    method_name = row["omission_method"] if omission else row["test_method"]
    selector = row["selector"]
    is_s3 = row.get("stage") == "S3"
    def test(self):
        observed, expected = _s3_case(row, omission) if is_s3 else _s3a_case(row, omission)
        label = "S3" if is_s3 else "S3A"
        self.assertEqual(observed, expected, f"{label} selected outcome {selector}")
        if not omission:
            (S3_EXECUTED if is_s3 else S3A_EXECUTED).append(row["selector"])
    test.__name__ = method_name
    test.__code__ = test.__code__.replace(co_name=method_name)
    return test


def _s3_variant(module, root: Path, valid_raw: bytes, context: dict[str, str], index: int, omission: bool):
    raw = valid_raw
    if omission:
        context["actor_id"] = ""
        return raw, context, "missing_actor"
    if index in (1, 2):
        bundle = json.loads(valid_raw)
        adoption = json.loads(bundle["contract"]["proof"]["adoption_json"])
        adoption["decision_sha256"] = "e" * 64
        bundle["contract"]["proof"]["adoption_json"] = canonical(module, adoption).decode()
        raw = canonical(module, bundle)
        docs = root / "docs/development/ci.md"
        docs.write_bytes(module._replace_release_block(docs.read_bytes(), raw))
        if index == 2:
            digest = hashlib.sha256(raw).hexdigest()
            context["release_sha256"] = digest
            context["bundle_sha256"] = digest
    elif index == 0:
        context["release_sha256"] = "f" * 64
    elif index == 3:
        context["ref"] = "refs/heads/feature"
    elif index == 4:
        (root / ".git" / "HEAD").write_text("b" * 40 + "\n", encoding="ascii")
    elif index == 5:
        workflow = root / ".github/workflows/identity-realidp.yaml"
        data = workflow.read_bytes()
        old = f'      RELEASE_BUNDLE_SHA256: "{context["bundle_sha256"]}"\n'.encode()
        new = b'      RELEASE_BUNDLE_SHA256: "${{ inputs.release_bundle_sha256 }}"\n'
        if data.count(old) != 1:
            raise AssertionError("literal workflow anchor is not unique")
        workflow.write_bytes(data.replace(old, new, 1))
    elif index == 6:
        docs = root / "docs/development/ci.md"
        docs.write_bytes(docs.read_bytes() + b"\n<!-- identity-realidp-release:v1:begin -->\n" + valid_raw + b"<!-- identity-realidp-release:v1:end -->")
    elif index == 7:
        source = root / "scripts/ci/identity-realidp.py"
        source.write_bytes(source.read_bytes() + b"# stale checkout\n")
    elif index in (8, 9, 10):
        pass
    elif index == 11:
        context["actor"] = "OtherActor"
    elif index == 12:
        context["actor_id"] = "1"
    elif index == 13:
        context["triggering_actor"] = "OtherActor"
    elif index == 14:
        context["run_attempt"] = "2"
    elif index == 15:
        context["actor_id"] = ""
    elif index == 16:
        context["repository_id"] = "1"
    elif index == 17:
        context["repository_owner_id"] = "1"
    elif index == 18:
        context["workflow_ref"] = "AkatukiSora/personal-os/.github/workflows/other.yaml@refs/heads/main"
    elif 19 <= index <= 26:
        context["event_name"] = (
            "schedule", "push", "pull_request", "pull_request_target", "workflow_call",
            "repository_dispatch", "workflow_run", "merge_group",
        )[index - 19]
    elif index == 27:
        context["actor"] = "OtherActor"
    else:
        raise ValueError(f"unknown S3 REL-03 variant: {index}")
    return raw, context, "variant"


def _s3_observe(module, root: Path, raw: bytes, context: dict[str, str], index: int, omission: bool) -> dict:
    try:
        parsed = module._parse_bundle(raw, root, context)
    except module.GateFailure as error:
        direct = {"code": error.code, "owner": error.owner, "stage": "main_pre_g"}
    except module.EvidenceError as error:
        direct = {"code": 65, "owner": error.code, "stage": "main_pre_g"}
    else:
        try:
            argv = ("docker", "create", "--privileged") if index == 10 and not omission else ()
            module.authorize_execution("supply", argv, parsed, None)
        except module.GateFailure as error:
            direct = {"code": error.code, "owner": error.owner, "stage": "G"}
        except module.EvidenceError as error:
            direct = {"code": 65, "owner": error.code, "stage": "G"}
        else:
            direct = {"code": 0, "owner": "AllowedExecution", "stage": "G"}
    environment = _s3a_environment(root, context)
    run_calls = []
    external_effects = []
    io_effects = {"fetch": 0, "subprocess": 0, "upload": 0}
    run_supply = module.run_supply

    class FetchAttempted(Exception):
        pass

    def reject_fetch(*args, **kwargs):
        external_effects.append("fetch")
        raise FetchAttempted

    def observed_fetch(*_args, **_kwargs):
        io_effects["fetch"] += 1
        raise FetchAttempted

    def controlled_run(verified):
        run_calls.append("run_supply")
        if index in (8, 9) and not omission:
            if index == 8:
                path = root / "scripts/ci/identity-realidp.py"
                path.write_bytes(path.read_bytes() + b"# postgate replacement\n")
            else:
                path = root / "docs/development/ci.md"
                path.write_bytes(path.read_bytes() + b"postgate replacement\n")
            with patch.object(module, "urlopen", side_effect=reject_fetch):
                return run_supply(verified)
        if index == 10 and not omission:
            module.authorize_execution("supply", ("docker", "create", "--privileged"), verified, None)
        return 0

    try:
        with patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")), \
             patch.dict(module.os.environ, environment, clear=True), \
             patch.object(module, "run_supply", side_effect=controlled_run), \
             patch.object(module, "urlopen", side_effect=observed_fetch), \
             patch.object(module.subprocess, "run", side_effect=lambda *args, **kwargs: io_effects.__setitem__("subprocess", io_effects["subprocess"] + 1)), \
             patch.object(module, "release_artifact", side_effect=lambda *args, **kwargs: io_effects.__setitem__("upload", io_effects["upload"] + 1)), \
             patch("sys.stderr", new=io.StringIO()):
            main_code = module.main(["supply"])
    except KeyError:
        main_code = "uncaught:KeyError"
    except FetchAttempted:
        main_code = "fetch_attempted"
    effects = len(external_effects) if index in (8, 9) else len(run_calls) if main_code == 0 else 0
    observed = {**direct, "main_code": main_code, "effects": effects}
    if index == 4:
        observed["io"] = io_effects
    return observed


def _s3_case(row, omission: bool):
    global S3A_LAST_RESULT
    module = load_supply_module()
    plan_index = row["plan_index"]
    index = plan_index - 66 if plan_index < 77 else plan_index - 67
    with tempfile.TemporaryDirectory(prefix="identity-s3-case-") as directory:
        root, valid_raw, base_context = create_release_fixture(module, Path(directory))
        valid_context = _s3a_release_context(module, root, valid_raw, base_context)
        if plan_index == 94:
            valid_context["environment_approval_claim"] = "production"
        valid_observed = _s3a_observe(module, root, valid_raw, valid_context)
        valid_expected = {"code": 0, "owner": "AllowedExecution", "stage": "G", "main_code": 0, "effects": 1}
        if valid_observed != valid_expected:
            raise AssertionError(f"S3 valid-first main→G fixture failed: {valid_observed}")
        context = dict(valid_context)
        raw, context, mutation = _s3_variant(module, root, valid_raw, context, index, omission)
        observed = _s3_observe(module, root, raw, context, index, omission)
        expected = row.get("omission_expected", row["expected"]) if omission else row["expected"]
        if index == 4:
            expected = expected | {"io": {"fetch": 0, "subprocess": 0, "upload": 0}}
        if index == 4 and not omission:
            oid_cases = (
                ("40-match", "a" * 40, "a" * 40, "a" * 40, (0, "AllowedExecution", "G", 0, 1)),
                ("64-match", "c" * 64, "c" * 64, "c" * 64, (0, "AllowedExecution", "G", 0, 1)),
                ("40-mismatch", "b" * 40, "a" * 40, "a" * 40, (69, "actor_context_binding", "G", 69, 0)),
                ("64-mismatch", "d" * 64, "c" * 64, "c" * 64, (69, "actor_context_binding", "G", 69, 0)),
                ("checkout-64-context-40-prefix", "a" * 40 + "b" * 24, "a" * 40, "a" * 40, (69, "actor_context_binding", "G", 69, 0)),
                ("checkout-40-context-64-prefix", "a" * 40, "a" * 40 + "b" * 24, "a" * 40 + "b" * 24, (69, "actor_context_binding", "G", 69, 0)),
                ("context-workflow-mismatch", "a" * 40, "a" * 40, "b" * 40, (69, "actor_context_binding", "G", 69, 0)),
                *((f"invalid-context-sha-{len(value)}", "a" * 40, value, value, (65, "actor_context_oid_shape", "G", 65, 0)) for value in ("a" * 39, "a" * 41, "a" * 63, "a" * 65)),
                ("uppercase-context-sha", "a" * 40, "A" * 40, "A" * 40, (65, "actor_context_oid_shape", "G", 65, 0)),
                ("nonhex-context-sha", "a" * 40, "g" * 40, "g" * 40, (65, "actor_context_oid_shape", "G", 65, 0)),
                ("invalid-workflow-sha", "a" * 40, "a" * 40, "A" * 40, (65, "actor_context_oid_shape", "G", 65, 0)),
                ("missing-context-sha", "a" * 40, "", "a" * 40, (69, "actor_context_missing", "G", 69, 0)),
                ("missing-workflow-sha", "a" * 40, "a" * 40, "", (69, "actor_context_missing", "G", 69, 0)),
            )
            matrix = {}
            for label, checkout_oid, sha, workflow_sha, expected_case in oid_cases:
                (root / ".git" / "HEAD").write_text(checkout_oid + "\n", encoding="ascii")
                case_context = dict(valid_context, sha=sha, workflow_sha=workflow_sha)
                case = _s3_observe(module, root, valid_raw, case_context, index, False)
                matrix[label] = case
            (root / ".git" / "HEAD").write_text("a" * 40 + "\n", encoding="ascii")
            parsed = module._parse_bundle(valid_raw, root, valid_context)
            verified = module.authorize_execution("supply", (), parsed, None).supply_adoption
            (root / ".git" / "HEAD").write_text("b" * 40 + "\n", encoding="ascii")
            fetch_attempts = []

            class FetchAttempted(Exception):
                pass

            def record_fetch(*_args, **_kwargs):
                fetch_attempts.append("fetch")
                raise FetchAttempted

            postgate: dict[str, int | str | None] = {}
            try:
                with patch.object(module, "urlopen", side_effect=record_fetch), \
                     patch.object(module.subprocess, "run") as controlled, \
                     patch.object(module, "release_artifact") as upload:
                    module.run_supply(verified)
            except module.GateFailure as error:
                postgate = {"code": error.code, "owner": error.owner}
            except FetchAttempted:
                postgate = {"code": "fetch_attempted", "owner": None}
            postgate.update({"fetches": len(fetch_attempts), "subprocess": controlled.call_count, "uploads": upload.call_count})
            observed = {"primary": observed, "oid_cases": matrix}
            observed["postgate_checkout_drift"] = postgate
            no_io = {"fetch": 0, "subprocess": 0, "upload": 0}
            expected = {
                "primary": expected | {"io": no_io},
                "oid_cases": {
                    label: dict(zip(("code", "owner", "stage", "main_code", "effects"), result, strict=True)) | {"io": no_io}
                    for label, _checkout, _sha, _workflow_sha, result in oid_cases
                },
            }
            expected["postgate_checkout_drift"] = {"code": 69, "owner": "actor_context_binding", "fetches": 0, "subprocess": 0, "uploads": 0}
        S3A_LAST_RESULT = {
            "plan_index": plan_index,
            "valid_first": {"input_sha256": hashlib.sha256(valid_raw).hexdigest(), "observed": valid_observed},
            "mutation": mutation,
            "case": {"input_sha256": hashlib.sha256(raw).hexdigest(), "input_bytes": len(raw), "expected": expected, "observed": observed},
            "contract_hashes": {"Craw": module.CONTRACT_CRAW, "Cci": module.CONTRACT_SHA256, "Cov": module.CONTRACT_COV},
        }
        return observed, expected


def _s4_update_bundle(module, root: Path, context: dict[str, str], bundle: dict) -> bytes:
    raw = canonical(module, bundle)
    docs = root / "docs/development/ci.md"
    docs.write_bytes(module._replace_release_block(docs.read_bytes(), raw))
    workflow = root / ".github/workflows/identity-realidp.yaml"
    old = f'      RELEASE_BUNDLE_SHA256: "{context["bundle_sha256"]}"\n'.encode()
    digest = hashlib.sha256(raw).hexdigest()
    new = f'      RELEASE_BUNDLE_SHA256: "{digest}"\n'.encode()
    if workflow.read_bytes().count(old) != 1:
        raise AssertionError("runtime fixture workflow anchor is not unique")
    workflow.write_bytes(workflow.read_bytes().replace(old, new, 1))
    context["release_sha256"] = digest
    context["bundle_sha256"] = digest
    return raw


def _s4_variant(module, root: Path, context: dict[str, str], index: int, omission: bool) -> bytes:
    if omission and index == 9:
        context["sha"] = ""
        return b""
    docs = root / "docs/development/ci.md"
    raw = module._read_bundle_from_docs(root)
    bundle = json.loads(raw)
    artifact = bundle["supply_adoption"]["artifact"]
    harness = bundle["harness_adoption"]
    if index in (0, 7):
        proof = harness["proof"]
        review = json.loads(proof["review_json"])
        if omission:
            del review["verdict"]
        else:
            review["verdict"] = "pending" if index == 0 else "changes_required"
        proof["review_json"] = canonical(module, review).decode()
    elif index == 1:
        if omission:
            del artifact["supply_json"]
        else:
            supply = json.loads(artifact["supply_json"])
            supply["files"][0]["sha256"] = "0" * 64
            supply_raw = (json.dumps(supply, ensure_ascii=False, indent=2) + "\n").encode()
            supply_sha = hashlib.sha256(supply_raw).hexdigest()
            file_hashes = {row["path"]: row["sha256"] for row in supply["files"]}
            checksum_inputs = {"supply.json": supply_sha, **file_hashes}
            checksums = "".join(f"{digest}  {path}\n" for path, digest in sorted(checksum_inputs.items())).encode("ascii")
            members = {**checksum_inputs, "SHA256SUMS": hashlib.sha256(checksums).hexdigest()}
            closure = json.loads(artifact["closure_manifest_json"])
            closure["supply_sha256"] = supply_sha
            closure["members"] = [{"path": path, "sha256": digest} for path, digest in sorted(members.items())]
            # Keep the closure accepted so the stale adoption target owns the failure.
            artifact["supply_json"] = supply_raw.decode()
            artifact["closure_manifest_json"] = canonical(module, closure).decode()
    elif index == 2:
        closure = json.loads(artifact["closure_manifest_json"])
        row = next(row for row in closure["members"] if row["path"] != "supply.json")
        if omission:
            del row["sha256"]
        else:
            row["sha256"] = "0" * 64
        artifact["closure_manifest_json"] = canonical(module, closure).decode()
    elif index == 3:
        if omission:
            del artifact["audit_source_manifest_json"]
        else:
            artifact["audit_source_manifest_json"] = "{}"
    elif index == 4:
        bundle["supply_adoption"]["artifact"] = None
    elif index == 5:
        bundle["harness_adoption"] = None
    elif index == 6:
        if omission:
            del harness["source_manifest_json"]
        else:
            harness["supply_sha256"] = "0" * 64
    elif index == 8:
        proof = artifact["proof"]
        if omission:
            del proof["review_json"]
        else:
            review = json.loads(proof["review_json"])
            review["verdict"] = "changes_required"
            proof["review_json"] = canonical(module, review).decode()
    elif index != 9:
        raise ValueError(f"unknown S4 runtime selector index: {index}")
    return _s4_update_bundle(module, root, context, bundle)


def _s4_observe(module, root: Path, context: dict[str, str]) -> dict:
    observations = []
    effects = []

    def deny_effect(name):
        def unexpected(*_args, **_kwargs):
            effects.append(name)
            raise AssertionError(f"runtime effect attempted: {name}")
        return unexpected

    def trace(frame, event, argument):
        if event == "exception" and isinstance(argument[1], module.GateFailure):
            error = argument[1]
            observations.append({"code": error.code, "owner": error.owner, "stage": "G"})
        elif event == "return" and frame.f_code is module._verify_artifact_adoption.__code__:
            observations.append({"artifact_verified": isinstance(argument, module.VerifiedSupplyArtifact)})
        elif event == "return" and frame.f_code is module._verify_harness_adoption.__code__:
            observations.append({"harness_verified": isinstance(argument, module.VerifiedHarnessAdoption)})
        elif event == "return" and frame.f_code is module.authorize_execution.__code__ and frame.f_locals.get("mode") == "runtime":
            observations.append({"runtime_allowed": isinstance(argument, module.AllowedExecution)})
        return trace

    environment = _s3a_environment(root, context)
    try:
        with patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")), \
             patch.dict(module.os.environ, environment, clear=True), \
             patch.object(module, "run_supply", side_effect=deny_effect("start")), \
             patch.object(module, "urlopen", side_effect=deny_effect("fetch")), \
             patch.object(module.subprocess, "run", side_effect=deny_effect("subprocess")), \
             patch.object(module, "release_artifact", side_effect=deny_effect("upload")), \
             patch("sys.stderr", new=io.StringIO()):
            sys.settrace(trace)
            try:
                main_code = module.main(["runtime"])
            finally:
                sys.settrace(None)
    except AssertionError:
        raise
    failures = [row for row in observations if "owner" in row]
    outcome = failures[0] if failures else {"code": main_code, "owner": None, "stage": "G"}
    return {
        **outcome,
        "main_code": main_code,
        "runtime_allowed": any(row.get("runtime_allowed") for row in observations),
        "artifact_verified": any(row.get("artifact_verified") for row in observations),
        "harness_verified": any(row.get("harness_verified") for row in observations),
        "effects": len(effects),
    }


S4_LAST_RESULT: dict | None = None


def _s4_case(row, omission: bool):
    global S4_LAST_RESULT
    module = load_supply_module()
    index = row["plan_index"]
    with tempfile.TemporaryDirectory(prefix="identity-s4-case-") as directory:
        root, _raw, base_context = runtime_release_fixture(module, Path(directory))
        valid_context = dict(base_context)
        valid_context["mode"] = "runtime"
        valid = _s4_observe(module, root, dict(valid_context))
        valid_expected = {"code": 69, "owner": "bootstrap_runtime_denied", "stage": "G", "main_code": 69, "runtime_allowed": False, "artifact_verified": True, "harness_verified": True, "effects": 0}
        context = dict(valid_context)
        _s4_variant(module, root, context, index, omission)
        observed = _s4_observe(module, root, context)
        expected = row["omission_expected"] if omission else row["expected"]
        S4_LAST_RESULT = {
            "valid_first": {"observed": valid, "expected": valid_expected},
            "case": {"expected": expected, "observed": observed},
            "contract_hashes": {"Craw": module.CONTRACT_CRAW, "Cci": module.CONTRACT_SHA256, "Cov": module.CONTRACT_COV},
        }
        combined_observed = {"valid_first": valid, "case": observed, "runtime_effects": valid["effects"] + observed["effects"]}
        combined_expected = {"valid_first": valid_expected, "case": expected, "runtime_effects": 0}
        return combined_observed, combined_expected


def _make_s4_test(row, omission: bool):
    method_name = row["omission_method"] if omission else row["test_method"]
    selector = row["selector"]
    def test(self):
        observed, expected = _s4_case(row, omission)
        self.assertEqual(observed, expected, f"S4 selected outcome {selector}")
        if not omission:
            S4_EXECUTED.append(selector)
    test.__name__ = method_name
    test.__code__ = test.__code__.replace(co_name=method_name)
    return test


def write_supply_fixture(module, root: Path):
    pins = module.validate_pins((ROOT / "scripts/ci/tool-pins.json").read_bytes(), CONTRACT)["identity_realidp"]
    public_files = {}
    file_rows = []

    def add_file(path, data, role):
        public_files[path] = data
        file_rows.append({"path": path, "sha256": hashlib.sha256(data).hexdigest(), "role": role})

    components = []
    images = []
    for name, row in pins["images"].items():
        child = {"config": {"digest": row["config_digest"]}, "layers": [{"digest": "sha256:" + ("b" if name == "pocket-id" else "d") * 64, "size": 12}]}
        index = {"manifests": [{"digest": row["linux_amd64_digest"], "platform": {"os": "linux", "architecture": "amd64"}}]}
        config = {"os": "linux", "architecture": "amd64"}
        child_raw, index_raw, config_raw = (json.dumps(value, separators=(",", ":")).encode() for value in (child, index, config))
        layers = child["layers"]
        images.append({
            "name": name, "version": row["version"], "platform": "linux/amd64",
            "index_digest": row["index_digest"], "child_digest": row["linux_amd64_digest"],
            "config_digest": row["config_digest"], "manifest_sha256": hashlib.sha256(child_raw).hexdigest(),
            "layers": layers,
        })
        add_file(f"metadata/{name}-index.json", index_raw, "public_manifest")
        add_file(f"metadata/{name}-child.json", child_raw, "public_manifest")
        add_file(f"metadata/{name}-config.json", config_raw, "public_manifest")
        component_supply = "pocket-id" if name == "pocket-id" else "playwright-image"
        component_name = f"synthetic-{name}-component"
        purl = f"pkg:generic/{component_name}@1.0"
        legal_path = f"legal/image/{name}/LICENSE.txt"
        legal = b"SPDX-License-Identifier: Apache-2.0\n"
        legal_sha = hashlib.sha256(legal).hexdigest()
        add_file(legal_path, legal, "license")
        notice_path = f"notice/image/{name}/NOTICE.txt"
        notice = b"Synthetic notice for contract tests.\n"
        notice_sha = hashlib.sha256(notice).hexdigest()
        add_file(notice_path, notice, "notice")
        components.append({
            "supply": component_supply, "name": component_name, "version": "1.0", "purl": purl,
            "license_expression": "Apache-2.0", "license_files": [{"path": legal_path, "sha256": legal_sha}],
            "notice_files": [{"path": notice_path, "sha256": notice_sha}], "scope": "synthetic_hosted_CI_only_not_product", "decision": "policy_allowed",
            "decision_reference": "synthetic fixture",
        })
        sbom = {
            "spdxVersion": "SPDX-2.3", "dataLicense": "CC0-1.0", "SPDXID": "SPDXRef-DOCUMENT",
            "name": f"{name}-synthetic", "documentNamespace": f"https://example.invalid/{name}",
            "creationInfo": {"creators": ["Tool: Syft v1.57.2"], "created": "2026-01-01T00:00:00Z"},
            "packages": [{
                "name": component_name, "SPDXID": "SPDXRef-Package", "versionInfo": "1.0",
                "downloadLocation": "NOASSERTION", "filesAnalyzed": False, "licenseConcluded": "Apache-2.0",
                "licenseDeclared": "Apache-2.0", "copyrightText": "NOASSERTION",
                "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": purl}],
            }],
        }
        add_file(f"sbom/{name}.spdx.json", json.dumps(sbom).encode(), "sbom")
    packages = []
    for name, row in pins["npm"].items():
        legal_path = f"legal/npm/{name}/LICENSE.txt"
        legal = b"SPDX-License-Identifier: Apache-2.0\n"
        legal_sha = hashlib.sha256(legal).hexdigest()
        add_file(legal_path, legal, "license")
        packages.append({
            "name": name, "version": row["version"], "url": row["tarball"],
            "sha256": row["sha256"], "integrity": row["integrity"],
            "legal_members": [{"path": legal_path, "sha256": legal_sha}],
        })
        components.append({
            "supply": "playwright-npm" if name == "playwright" else "playwright-core-npm",
            "name": name, "version": row["version"], "purl": f"pkg:npm/{name}@{row['version']}",
            "license_expression": "Apache-2.0", "license_files": [{"path": legal_path, "sha256": legal_sha}],
            "notice_files": [], "scope": "synthetic_hosted_CI_only_not_product", "decision": "policy_allowed",
            "decision_reference": "synthetic fixture",
        })
    lock = {"name": "identity-realidp-supply", "lockfileVersion": 3, "requires": True, "packages": {"": {},
        "node_modules/playwright": {"version": "1.66.0", "resolved": pins["npm"]["playwright"]["tarball"], "integrity": pins["npm"]["playwright"]["integrity"], "dependencies": {"playwright-core": "1.66.0"}},
        "node_modules/playwright-core": {"version": "1.66.0", "resolved": pins["npm"]["playwright-core"]["tarball"], "integrity": pins["npm"]["playwright-core"]["integrity"]},
    }}
    add_file("metadata/package-lock.json", json.dumps(lock, separators=(",", ":")).encode(), "lock")
    absent = [{"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]} for item in components if not item["notice_files"]]
    scanned_layers = {image["name"]: image["layers"] for image in images}
    report = {"scanner_version": "v1.57.2", "unresolved_count": 0, "notice_absent": absent, "scanned_layers": scanned_layers}
    add_file("metadata/audit-report.json", json.dumps(report, separators=(",", ":")).encode(), "audit_report")
    record = {
        "schema_version": 1, "contract_sha256": CONTRACT, "checkout_oid": "c" * 40,
        "images": images, "npm": packages, "components": components, "files": file_rows,
        "audit": {"status": "pass", "unresolved_count": 0, "complete_layer_coverage": True, "scanner_version": "v1.57.2"},
    }
    for path, data in public_files.items():
        target = root / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
    refresh_supply_fixture(root, record)
    return record, public_files


def registry_fixture(module):
    pins = module.validate_pins((ROOT / "scripts/ci/tool-pins.json").read_bytes(), CONTRACT)
    selected = pins["identity_realidp"]["images"]["pocket-id"]
    index = {"manifests": [{"digest": selected["linux_amd64_digest"], "platform": {"os": "linux", "architecture": "amd64"}}]}
    child = {"config": {"digest": selected["config_digest"]}, "layers": [{"digest": "sha256:" + "1" * 64, "size": 7}]}
    config = {"os": "linux", "architecture": "amd64"}
    return selected, index, child, config


def valid_supply_fixture(module, root: Path):
    record, files = write_supply_fixture(module, root)
    raw = (root / "metadata/supply.json").read_bytes()
    module.validate_supply(raw, files, hashlib.sha256(raw).hexdigest())
    return record, files, raw


def rewrite_supply_fixture(root: Path, record: dict, files: dict[str, bytes], path: str, data: bytes):
    changed_record = json.loads(json.dumps(record))
    changed_files = dict(files)
    changed_files[path] = data
    (root / path).write_bytes(data)
    next(item for item in changed_record["files"] if item["path"] == path)["sha256"] = hashlib.sha256(data).hexdigest()
    manifest = refresh_supply_fixture(root, changed_record)
    return changed_record, changed_files, manifest


class IdentitySupplyContractTests(unittest.TestCase):
    # Why/Risk/Contract: runtime must verify actual synthetic trust bindings before its typed bootstrap denial.
    def test_runtime_main_reaches_artifact_harness_checkpoints_before_deny(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, raw, context = runtime_release_fixture(module, Path(directory))
            context["mode"] = "runtime"
            observations = []

            def trace(frame, event, argument):
                if frame.f_code is module.authorize_execution.__code__:
                    supply = frame.f_locals.get("supply_adoption")
                    harness = frame.f_locals.get("harness_adoption")
                    if isinstance(supply, module.VerifiedSupplyAdoption):
                        artifact = getattr(supply, "artifact", None)
                        observations.append((
                            "verified_supply",
                            artifact is not None,
                            getattr(artifact, "supply_sha256", None),
                            getattr(artifact, "closure_inventory", None) is not None,
                        ))
                    if isinstance(harness, module.VerifiedHarnessAdoption):
                        observations.append((
                            "verified_harness",
                            harness.supply_sha256,
                            harness.allowed_runtime_command_plan,
                        ))
                    if event == "exception" and isinstance(argument[1], module.GateFailure):
                        observations.append(("failure", argument[1].code, argument[1].owner))
                return trace

            with patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")), \
                 patch.dict(module.os.environ, _s3a_environment(root, context), clear=True), \
                 patch("sys.stderr", new=io.StringIO()):
                sys.settrace(trace)
                try:
                    code = module.main(["runtime"])
                finally:
                    sys.settrace(None)
        self.assertEqual(code, 69)
        self.assertTrue(any(row[0] == "verified_supply" and row[1] and row[2] and row[3] for row in observations), observations)
        self.assertTrue(any(row[0] == "verified_harness" and row[1] and row[2] is None for row in observations), observations)
        self.assertIn(("failure", 69, "bootstrap_runtime_denied"), observations)
        self.assertFalse(any(row[0] == "allowed_execution" for row in observations), observations)

    # Why/Risk/Invariant: the unpublished placeholder (docs `null`, workflow anchor 0x64) must stay a hard stop;
    # a valid dispatch context alone must never reach run_supply or a subprocess. Replace when a real bundle is published.
    def test_main_rejects_unpublished_placeholder_before_any_effect(self):
        module = load_supply_module()
        placeholder = "0" * 64
        with tempfile.TemporaryDirectory() as directory:
            root, _raw, context = create_release_fixture(module, Path(directory))
            for relative in ("docs/development/ci.md", ".github/workflows/identity-realidp.yaml"):
                shutil.copy2(ROOT / relative, root / relative)
            environment = _s3a_environment(root, context) | {"IDENTITY_RELEASE_SHA256": placeholder, "RELEASE_BUNDLE_SHA256": placeholder}
            with (
                patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")),
                patch.dict(module.os.environ, environment, clear=True),
                patch.object(module, "run_supply") as supply,
                patch.object(module.subprocess, "run") as process,
                patch("sys.stderr", new=io.StringIO()),
            ):
                self.assertEqual(module.main(["supply"]), 65)
            supply.assert_not_called()
            process.assert_not_called()

    # Why/Risk/Contract: embedded trust data must be parsed by the initial G, not main's outer parser.
    def test_main_routes_embedded_review_schema_rejection_through_initial_g(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, valid_raw, context = create_release_fixture(module, Path(directory))
            raw = _s3a_variant_raw(module, valid_raw, 0)
            context = _s3a_release_context(module, root, raw, context)
            environment = _s3a_environment(root, context)
            supplied = []
            with (
                patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")),
                patch.dict(module.os.environ, environment, clear=True),
                patch.object(module, "run_supply", side_effect=lambda verified: supplied.append(verified) or 0),
                patch.object(module, "authorize_execution", wraps=module.authorize_execution) as gate,
                patch("sys.stderr", new=io.StringIO()),
            ):
                self.assertEqual(module.main(["supply"]), 65)
            self.assertEqual(gate.call_count, 1)
            self.assertEqual(supplied, [])
            parsed = module._parse_bundle(raw, root, context)
            with self.assertRaises(module.GateFailure) as error:
                module.authorize_execution("supply", (), parsed, None)
            self.assertEqual((error.exception.code, error.exception.owner), (65, "contract_review:schema"))

    # Why/Risk/Contract: G must bind the validated platform actor to the checkout it authorizes.
    def test_g_materializes_typed_actor_context_in_trusted_checkout(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, _raw, context = create_release_fixture(module, Path(directory))
            environment = _s3a_environment(root, context)
            supplied = []
            with (
                patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")),
                patch.dict(module.os.environ, environment, clear=True),
                patch.object(module, "run_supply", side_effect=lambda verified: supplied.append(verified) or 0),
                patch("sys.stderr", new=io.StringIO()),
            ):
                self.assertEqual(module.main(["supply"]), 0)
            self.assertEqual(len(supplied), 1)
            verified = supplied[0]
            self.assertTrue(hasattr(module, "ActorContext"), "G must materialize ActorContext")
            self.assertTrue(hasattr(module, "TrustedCheckout"), "G must materialize TrustedCheckout")
            self.assertIsInstance(verified, module.VerifiedSupplyAdoption)
            self.assertIsInstance(verified.context, module.TrustedCheckout)
            self.assertIsInstance(verified.context.actor_context, module.ActorContext)
            self.assertEqual(
                (verified.context.actor_context.repository_id, verified.context.actor_context.owner,
                 verified.context.actor_context.owner_id, verified.context.actor_context.actor,
                 verified.context.actor_context.actor_id, verified.context.actor_context.triggering_actor,
                 verified.context.actor_context.run_attempt),
                (1483793791, "AkatukiSora", 80885196, "AkatukiSora", 80885196, "AkatukiSora", 1),
            )
            self.assertEqual((verified.context.checkout_oid, verified.context.workflow_sha), (context["sha"], context["workflow_sha"]))
            self.assertEqual(verified.context.source_inventory, verified.source_inventory)
            workflow_raw = (root / ".github/workflows/identity-realidp.yaml").read_bytes()
            docs_raw = (root / "docs/development/ci.md").read_bytes()
            self.assertEqual(verified.context.workflow_raw_sha256, hashlib.sha256(workflow_raw).hexdigest())
            self.assertEqual(verified.context.doc_raw_sha256, hashlib.sha256(docs_raw).hexdigest())

    # Why/Risk/Contract: a selector omitted from the intermediate runner could
    # leave an untested production gate while the aggregate suite still passes.
    def test_s2_selector_registry_matches_plan_exactly_once(self):
        self.assertEqual(len(EXPECTED_S2_SELECTORS), 37)
        self.assertEqual(len(set(EXPECTED_S2_SELECTORS)), 37)
        self.assertEqual(S2_SELECTORS, EXPECTED_S2_SELECTORS)

    # Why/Risk/Contract: the outer runner must not pass when selector variants
    # are omitted, duplicated, or replaced by unplanned cases.
    def test_selector_coverage_rejects_missing_duplicate_and_extra(self):
        expected = (("SUP-001", "single"), ("SUP-002", "single"))
        self.assertEqual(_selector_coverage_error(expected, expected), "")
        self.assertIn("missing", _selector_coverage_error(expected, expected[:1]))
        self.assertIn("duplicate", _selector_coverage_error(expected, expected + expected[:1]))
        self.assertIn("unexpected", _selector_coverage_error(expected, expected + (("REL-001", "single"),)))
        self.assertIsNotNone(_selector_coverage_error(expected, ()))

    # Why/Risk/Contract: duplicate JSON keys and noncanonical encodings must
    # not change which release record the runner authorizes.
    def test_release_json_rejects_duplicate_keys_and_bad_encoding(self):
        module = load_supply_module()
        self.assertEqual(module.strict_release_json(b'{"schema_version":1}\n', 128)["schema_version"], 1)
        for raw in (
            b'{"schema_version":1,"schema_version":1}\n',
            b'\xef\xbb\xbf{"schema_version":1}\n',
            b'{"schema_version":1}\r\n',
            b'{"schema_version":1}',
            b'{"schema_version":NaN}\n',
        ):
            with self.subTest(raw=raw[:32]), self.assertRaises(module.EvidenceError):
                module.strict_release_json(raw, 128)

    # Why/Risk/Contract: ordinary CI must bind the adopted Cci and reject all
    # unknown or duplicate pin data before it can start a subprocess.
    def test_pins_accept_v7_contract_and_reject_shape_or_old_digest(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        pins = module.validate_pins(raw, CONTRACT)
        self.assertEqual(pins["contract_sha256"], CONTRACT)
        self.assertEqual(set(pins["identity_realidp"]["images"]), {"pocket-id", "playwright"})
        self.assertEqual(set(pins["identity_realidp"]["npm"]), {"playwright", "playwright-core"})

        def reject_pin_change(selector, change):
            changed = json.loads(raw)
            change(changed)
            with self.assertRaises(ValueError):
                module.validate_pins(json.dumps(changed).encode(), CONTRACT)
            mark_selector(selector)

        reject_pin_change(("SUP-003_other_valid_child_digest_reject", "single"), lambda value: value["identity_realidp"]["images"]["pocket-id"].__setitem__("linux_amd64_digest", "sha256:" + "0" * 64))
        reject_pin_change(("SUP-004_wrong_version_reject", "single"), lambda value: value["identity_realidp"]["images"]["pocket-id"].__setitem__("version", "v3.0.1"))
        reject_pin_change(("SUP-005_wrong_platform_reject", "single"), lambda value: value["identity_realidp"].__setitem__("platform", "linux/arm64"))
        reject_pin_change(("SUP-006_unknown_image_reject", "single"), lambda value: value["identity_realidp"]["images"].__setitem__("x", value["identity_realidp"]["images"]["pocket-id"].copy()))
        reject_pin_change(("SUP-007_authentik_reject_before_fetch", "single"), lambda value: value["identity_realidp"]["images"].__setitem__("authentik", value["identity_realidp"]["images"]["pocket-id"].copy()))
        reject_pin_change(("SUP-008_unknown_npm_reject", "single"), lambda value: value["identity_realidp"]["npm"].__setitem__("x", value["identity_realidp"]["npm"]["playwright-core"].copy()))

    # Why/Risk/Contract: an accepted exact pin tuple must survive validation unchanged.
    def test_pins_exact_tuple_accepts(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        pins = module.validate_pins(raw, CONTRACT)
        self.assertEqual(pins["identity_realidp"], json.loads(raw)["identity_realidp"], "SUP-001 exact accepted tuple")
        mark_selector(("SUP-001_exact_pins_accept", "single"))

    # Why/Risk/Contract: an old contract digest must be refused before supply effects.
    def test_pins_reject_old_contract(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        self.assertEqual(module.validate_pins(raw, CONTRACT)["contract_sha256"], CONTRACT)
        stale = json.loads(raw)
        stale["contract_sha256"] = "6c2e30e001e0920c7b01265bcdeb67250e3ceb1454adef33a15d665ea91b0dbe"
        with self.assertRaisesRegex(ValueError, "E_CONTRACT_DRIFT"):
            module.validate_pins(json.dumps(stale).encode(), CONTRACT)
        mark_selector(("SUP-002_old_contract_reject_before_subprocess", "single"))

    # Why/Risk/Contract: unknown pin keys must not be silently accepted.
    def test_pins_reject_unknown_top_level_key(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changed = json.loads(raw)
        changed["unexpected"] = "x"
        with self.assertRaisesRegex(module.EvidenceError, "E_SCHEMA"):
            module.validate_pins(json.dumps(changed).encode(), CONTRACT)
        mark_selector(("SUP-012_unknown_key_or_duplicate", "unknown top-level key"))

    # Why/Risk/Contract: duplicate JSON keys must be rejected before dict overwrite hides them.
    def test_pins_reject_duplicate_identity_realidp_key(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        duplicate = raw.replace(b'"identity_realidp": {', b'"identity_realidp": {}, "identity_realidp": {')
        with self.assertRaisesRegex(module.EvidenceError, "E_JSON_DUPLICATE"):
            module.validate_pins(duplicate, CONTRACT)
        mark_selector(("SUP-012_unknown_key_or_duplicate", "raw duplicate identity_realidp key"))

    # Why/Risk/Contract: absent selected pins must not fall back to defaults.
    def test_pins_reject_missing_identity_tuple(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        missing = json.loads(raw)
        del missing["identity_realidp"]
        with self.assertRaises(module.EvidenceError):
            module.validate_pins(json.dumps(missing).encode(), CONTRACT)

    # Why/Risk/Contract: a missing legacy supply artifact cannot be substituted by a shorter shared inventory.
    def test_pins_reject_missing_verified_artifact(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        missing = json.loads(raw)
        missing["verified_artifacts"].pop(0)
        with self.assertRaisesRegex(module.EvidenceError, "E_SCHEMA"):
            module.validate_pins(json.dumps(missing).encode(), CONTRACT)

    # Why/Risk/Contract: an absent contract hash must not be treated as current.
    def test_pins_reject_missing_contract_digest(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        missing = json.loads(raw)
        del missing["contract_sha256"]
        with self.assertRaises(module.EvidenceError):
            module.validate_pins(json.dumps(missing).encode(), CONTRACT)

    # Why/Risk/Contract: a removed index child must not yield layer data.
    def test_registry_rejects_index_child_mismatch(self):
        module = load_supply_module()
        selected, index, child, config = registry_fixture(module)
        self.assertEqual(module.validate_registry(index, child, config, selected), child["layers"])
        index["manifests"].clear()
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_INDEX_CHILD") as mismatch:
            module.validate_registry(index, child, config, selected)
        self.assertEqual(str(mismatch.exception), "E_SUPPLY_MISMATCH_INDEX_CHILD")
        mark_selector(("SUP-013_index_child_mismatch", "single"))

    # Why/Risk/Contract: an index without a membership field must be rejected.
    def test_registry_rejects_missing_index_memberships(self):
        module = load_supply_module()
        selected, index, child, config = registry_fixture(module)
        module.validate_registry(index, child, config, selected)
        del index["manifests"]
        with self.assertRaises(module.EvidenceError):
            module.validate_registry(index, child, config, selected)

    # Why/Risk/Contract: a config architecture mismatch must not return layers.
    def test_registry_rejects_config_platform_mismatch(self):
        module = load_supply_module()
        selected, index, child, config = registry_fixture(module)
        self.assertEqual(module.validate_registry(index, child, config, selected), child["layers"])
        wrong_config = {"os": "linux", "architecture": "arm64"}
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_CONFIG_PLATFORM") as mismatch:
            module.validate_registry(index, child, wrong_config, selected)
        self.assertEqual(str(mismatch.exception), "E_SUPPLY_MISMATCH_CONFIG_PLATFORM")
        mark_selector(("SUP-014_config_platform_mismatch", "single"))

    # Why/Risk/Contract: an absent parsed architecture must not inherit the host platform.
    def test_registry_rejects_missing_config_architecture(self):
        module = load_supply_module()
        selected, index, child, config = registry_fixture(module)
        module.validate_registry(index, child, config, selected)
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_CONFIG_PLATFORM"):
            module.validate_registry(index, child, {"os": "linux"}, selected)

    # Why/Risk/Contract: consumers must verify actual bytes, not registry
    # labels or caller-supplied success flags.
    def test_blob_and_registry_relationships_are_verified(self):
        module = load_supply_module()
        content = b"synthetic supply oracle baseline\n"
        sha256 = hashlib.sha256(content).hexdigest()
        sha512 = "sha512-" + base64.b64encode(hashlib.sha512(content).digest()).decode()
        self.assertEqual(module.verify_blob(content, sha256, "sha256"), sha256)
        self.assertEqual(module.verify_blob(content, sha512, "sha512"), sha512)
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA256"):
            module.verify_blob(content[:-1] + b"!", sha256, "sha256")
        mark_selector(("SUP-009_tarball_sha256_mismatch", "single"))
        changed_integrity = sha512.removeprefix("sha512-")
        changed_integrity = ("A" if changed_integrity[0] != "A" else "B") + changed_integrity[1:]
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA512"):
            module.verify_blob(content, "sha512-" + changed_integrity, "sha512")
        mark_selector(("SUP-010_integrity_mismatch", "single"))
        layer_bytes = b"synthetic image layer for SUP-015\n"
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA256"):
            module.verify_blob(layer_bytes[:-1] + b"!", hashlib.sha256(layer_bytes).hexdigest(), "sha256")
        mark_selector(("SUP-015_layer_blob_hash_mismatch", "single"))
        selected, index, child, config = registry_fixture(module)
        self.assertEqual(module.validate_registry(index, child, config, selected), child["layers"])
        self.assertTrue(module._image_has_no_declared_volumes({"config": {"Volumes": None}}))
        self.assertFalse(module._image_has_no_declared_volumes({"config": {"Volumes": {"/data": {}}}}))

    # Why/Risk/Contract: review fields are required inputs; omission cannot inherit a passing default.
    def test_review_rejects_missing_verdict(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, raw, context = create_release_fixture(module, Path(directory))
            parsed = module._parse_bundle(raw, root, context)
            proof = parsed.bundle["supply_adoption"]["code"]["proof"]
            review_raw = proof["review_json"].encode()
            source_manifest = parsed.bundle["supply_adoption"]["code"]["source_manifest_json"].encode()
            target = hashlib.sha256(source_manifest).hexdigest()
            self.assertEqual(module._review(review_raw, target, "supply_code_review")["verdict"], "pass")
            omitted = json.loads(review_raw)
            del omitted["verdict"]
            with self.assertRaises(module.GateFailure) as denied:
                module._review(canonical(module, omitted), target, "supply_code_review")
            self.assertEqual(denied.exception.owner, "supply_code_review:schema")

    # Why/Risk/Contract: the candidate binding must be explicit before a code-only review can pass.
    def test_review_rejects_missing_candidate_digest(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, raw, context = create_release_fixture(module, Path(directory))
            parsed = module._parse_bundle(raw, root, context)
            proof = parsed.bundle["supply_adoption"]["code"]["proof"]
            review_raw = proof["review_json"].encode()
            source_manifest = parsed.bundle["supply_adoption"]["code"]["source_manifest_json"].encode()
            target = hashlib.sha256(source_manifest).hexdigest()
            self.assertEqual(module._review(review_raw, target, "supply_code_review")["verdict"], "pass")
            omitted = json.loads(review_raw)
            del omitted["candidate_digest"]
            with self.assertRaises(module.GateFailure) as denied:
                module._review(canonical(module, omitted), target, "supply_code_review")
            self.assertEqual(denied.exception.owner, "supply_code_review:schema")

    # Why/Risk/Contract: no public argv runner may bypass G before subprocess execution.
    def test_supply_subprocess_is_single_call_inside_g_authorized_closure(self):
        tree = ast.parse(SCRIPT.read_text(encoding="utf-8"))
        run_supply = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == "run_supply")
        execute = next(node for node in run_supply.body if isinstance(node, ast.FunctionDef) and node.name == "execute")
        run_calls = [
            node for node in ast.walk(tree)
            if isinstance(node, ast.Call)
            and isinstance(node.func, ast.Attribute)
            and isinstance(node.func.value, ast.Name)
            and node.func.value.id == "subprocess"
            and node.func.attr == "run"
        ]
        self.assertEqual(len(run_calls), 1)
        self.assertIn(run_calls[0], ast.walk(execute))
        run_statement = next(statement for statement in execute.body if run_calls[0] in ast.walk(statement))
        run_index = execute.body.index(run_statement)
        authorization_statement = execute.body[run_index - 1]
        if not isinstance(authorization_statement, ast.Assign):
            self.fail("subprocess.run must immediately follow G authorization")
        authorization = authorization_statement.value
        if not isinstance(authorization, ast.Call):
            self.fail("G authorization must be a call")
        self.assertEqual(ast.unparse(authorization.func), "authorize_execution")
        self.assertEqual(ast.unparse(run_calls[0].args[0]), "allowed.argv_tuple")

    # Why/Risk/Contract: only the real source bytes, release projections, and
    # independent job context may authorize a supply-mode command.
    def test_main_g_accepts_bound_supply_and_rejects_actor_and_argv_mutations(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, raw, context = create_release_fixture(module, Path(directory))
            parsed = module._parse_bundle(raw, root, context)
            code_proof = parsed.bundle["supply_adoption"]["code"]["proof"]
            review_raw = code_proof["review_json"].encode()
            source_manifest = parsed.bundle["supply_adoption"]["code"]["source_manifest_json"].encode()
            source_digest = hashlib.sha256(source_manifest).hexdigest()
            self.assertEqual(module._review(review_raw, source_digest, "supply_code_review")["verdict"], "pass")
            pending_review = json.loads(review_raw)
            pending_review["verdict"] = "pending"
            with self.assertRaises(module.GateFailure) as pending:
                module._review(canonical(module, pending_review), source_digest, "supply_code_review")
            self.assertEqual((pending.exception.code, pending.exception.owner), (65, "supply_code_review:verdict_schema"))
            mark_selector(("SUP-019_pending_or_negative_review_no_start", "pending review"))
            negative_review = json.loads(review_raw)
            negative_review["verdict"] = "changes_required"
            with self.assertRaisesRegex(module.GateFailure, "E_NOT_AUTHORIZED") as negative:
                module._review(canonical(module, negative_review), source_digest, "supply_code_review")
            self.assertEqual(negative.exception.owner, "supply_code_review:not_accepted")
            mark_selector(("SUP-019_pending_or_negative_review_no_start", "negative review"))
            drift_review = json.loads(review_raw)
            drift_review["candidate_digest"] = "f" * 64
            with self.assertRaisesRegex(module.GateFailure, "E_NOT_AUTHORIZED") as drift:
                module._review(canonical(module, drift_review), source_digest, "supply_code_review")
            self.assertEqual(drift.exception.owner, "supply_code_review:target")
            mark_selector(("SUP-019_pending_or_negative_review_no_start", "review candidate drift"))
            allowed = module.authorize_execution("supply", (), parsed, None)
            self.assertEqual(allowed.argv_tuple, ())
            pins = module.validate_pins((root / "scripts/ci/tool-pins.json").read_bytes(), CONTRACT)
            image = pins["identity_realidp"]["images"]["pocket-id"]
            argv = ("docker", "pull", "--platform", "linux/amd64", image["image"].rsplit(":", 1)[0] + "@" + image["linux_amd64_digest"])
            self.assertEqual(module.authorize_execution("supply", argv, parsed, None).argv_tuple, argv)
            private_root = Path(directory) / "identity-realidp-s2"
            create_argv = (
                "docker", "create", "--name", f"identity-realidp-{private_root.name}-pocket-id",
                "--network", "none", "--read-only", "--entrypoint", "/__identity_never_started__",
                image["image"].rsplit(":", 1)[0] + "@" + image["linux_amd64_digest"],
            )
            private_parsed = module.ParsedSupplyAdoption(
                parsed.bundle, parsed.bundle_raw, parsed.bundle_sha256, parsed.root,
                parsed.context, parsed.source_inventory, private_root,
            )
            # Exercise the production closure without its registry fetch and Docker sequence.
            source_tree = ast.parse(SCRIPT.read_text(encoding="utf-8"))
            supply_function = next(node for node in source_tree.body if isinstance(node, ast.FunctionDef) and node.name == "run_supply")
            execute_node = next(node for node in supply_function.body if isinstance(node, ast.FunctionDef) and node.name == "execute")
            bind_execute = ast.FunctionDef(
                name="bind_execute",
                args=ast.arguments(
                    posonlyargs=[],
                    args=[ast.arg(arg="root"), ast.arg(arg="process_parsed"), ast.arg(arg="controlled_buffers")],
                    vararg=None, kwonlyargs=[], kw_defaults=[], kwarg=None, defaults=[],
                ),
                body=[execute_node, ast.Return(value=ast.Name(id="execute", ctx=ast.Load()))],
                decorator_list=[],
                type_comment=None,
                type_params=[],
            )
            ast.fix_missing_locations(bind_execute)
            namespace = module.__dict__.copy()
            exec(compile(ast.Module(body=[bind_execute], type_ignores=[]), str(SCRIPT), "exec"), namespace)
            production_execute = namespace["bind_execute"](root, private_parsed, {})
            forbidden = (
                ("docker", "start", f"identity-realidp-{private_root.name}-pocket-id"),
                ("docker", "run", "--network", "none", create_argv[-1]),
                ("docker", "exec", f"identity-realidp-{private_root.name}-pocket-id", "node", "-e", "process.exit(0)"),
                (*create_argv[:-2], "/usr/local/bin/node", create_argv[-1]),
                (*create_argv[:-2], "/usr/bin/chromium", create_argv[-1]),
            )
            calls = []

            def process_double(argv, **kwargs):
                calls.append(tuple(argv))
                return subprocess.CompletedProcess(argv, 0, b"", b"")

            with patch.object(module.subprocess, "run", side_effect=process_double):
                production_execute(create_argv)
                expected_calls = (create_argv,)
                self.assertEqual(tuple(calls), expected_calls, "G-authorized create reaches only the process double")

                def observe_denial(forbidden_argv):
                    calls_before = len(calls)
                    try:
                        production_execute(forbidden_argv)
                    except module.GateFailure as error:
                        return (type(error).__name__, getattr(error, "code", None), getattr(error, "owner", None), tuple(calls[calls_before:]))
                    return ("allowed", None, None, tuple(calls[calls_before:]))

                expected_denial = ("GateFailure", 69, "supply_argv_exact", ())
                self.assertEqual(observe_denial(forbidden[0]), expected_denial, "SUP-021 docker start is denied before process")
                mark_selector(("SUP-021_no_start_audit_entrypoint_guard", "docker start"))
                self.assertEqual(observe_denial(forbidden[1]), expected_denial, "SUP-021 docker run is denied before process")
                mark_selector(("SUP-021_no_start_audit_entrypoint_guard", "docker run"))
                self.assertEqual(observe_denial(forbidden[2]), expected_denial, "SUP-021 docker exec is denied before process")
                mark_selector(("SUP-021_no_start_audit_entrypoint_guard", "docker exec"))
                self.assertEqual(observe_denial(forbidden[3]), expected_denial, "SUP-021 node entrypoint is denied before process")
                mark_selector(("SUP-021_no_start_audit_entrypoint_guard", "node entrypoint"))
                self.assertEqual(observe_denial(forbidden[4]), expected_denial, "SUP-021 browser entrypoint is denied before process")
                mark_selector(("SUP-021_no_start_audit_entrypoint_guard", "browser entrypoint"))
            with self.assertRaisesRegex(module.GateFailure, "E_NOT_AUTHORIZED") as denied:
                module.authorize_execution("supply", (*argv, "--privileged"), parsed, None)
            self.assertEqual((denied.exception.code, denied.exception.owner), (69, "supply_argv_exact"))
            wrong_actor = dict(context, actor="OtherUser")
            changed = module.ParsedSupplyAdoption(parsed.bundle, parsed.bundle_raw, parsed.bundle_sha256, parsed.root, wrong_actor, parsed.source_inventory)
            with self.assertRaises(module.GateFailure) as denied:
                module.authorize_execution("supply", (), changed, None)
            self.assertEqual((denied.exception.code, denied.exception.owner), (69, "actor_context_binding"))

    # Why/Risk/Contract: a missing immutable image reference cannot inherit a default command target.
    def test_supply_argv_rejects_missing_image_reference(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, raw, context = create_release_fixture(module, Path(directory))
            parsed = module._parse_bundle(raw, root, context)
            pins = module.validate_pins((root / "scripts/ci/tool-pins.json").read_bytes(), CONTRACT)
            image = pins["identity_realidp"]["images"]["pocket-id"]
            image_ref = image["image"].rsplit(":", 1)[0] + "@" + image["linux_amd64_digest"]
            private_root = root / "identity-realidp-s2"
            private_parsed = module.ParsedSupplyAdoption(
                parsed.bundle, parsed.bundle_raw, parsed.bundle_sha256, parsed.root,
                parsed.context, parsed.source_inventory, private_root,
            )
            create_argv = (
                "docker", "create", "--name", f"identity-realidp-{private_root.name}-pocket-id",
                "--network", "none", "--read-only", "--entrypoint", "/__identity_never_started__", image_ref,
            )
            self.assertEqual(module.authorize_execution("supply", create_argv, private_parsed, None).argv_tuple, create_argv)
            with self.assertRaises(module.GateFailure) as denied:
                module.authorize_execution("supply", create_argv[:-1], private_parsed, None)
            self.assertEqual((denied.exception.code, denied.exception.owner), (69, "supply_argv_exact"))

    # Why/Risk/Contract: an image component is releasable only when the
    # checksum-verified Syft inventory has matching on-image license evidence.
    def test_syft_components_require_matching_rootfs_license_files(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            rootfs = Path(directory)
            legal = rootfs / "usr/share/doc/libexample/copyright"
            legal.parent.mkdir(parents=True)
            legal.write_bytes(b"Apache license")
            sbom = {
                "spdxVersion": "SPDX-2.3",
                "creationInfo": {"creators": ["Tool: Syft v1.57.2"]},
                "packages": [{
                    "name": "libexample", "SPDXID": "SPDXRef-libexample", "versionInfo": "1.0",
                    "licenseConcluded": "Apache-2.0",
                    "externalRefs": [{"referenceType": "purl", "referenceLocator": "pkg:deb/ubuntu/libexample@1.0"}],
                }],
            }
            components, files = module._syft_component_evidence("pocket-id", "pocket-id", json.dumps(sbom).encode(), rootfs)
            self.assertEqual(len(components), 1)
            self.assertEqual(components[0]["license_files"][0]["path"], "legal/image/pocket-id/usr/share/doc/libexample/copyright")
            self.assertEqual(files[components[0]["license_files"][0]["path"]], b"Apache license")
            legal.unlink()
            with self.assertRaises(module.GateFailure):
                module._syft_component_evidence("pocket-id", "pocket-id", json.dumps(sbom).encode(), rootfs)

    # Why/Risk/Contract: npm legal evidence must come from the checksum-pinned
    # tarball, not a caller-supplied manifest or package name alone.
    def test_npm_package_evidence_reads_pinned_metadata_and_legal_members(self):
        module = load_supply_module()
        pins = module.validate_pins((ROOT / "scripts/ci/tool-pins.json").read_bytes(), CONTRACT)
        pinned = pins["identity_realidp"]["npm"]["playwright"]
        package_json = json.dumps({"name": "playwright", "version": "1.66.0", "license": "Apache-2.0"}).encode()
        archive_raw = io.BytesIO()
        with tarfile.open(fileobj=archive_raw, mode="w:gz") as archive:
            for name, data in (("package/package.json", package_json), ("package/LICENSE", b"Apache license"), ("package/NOTICE.txt", b"Third-party notices")):
                member = tarfile.TarInfo(name)
                member.size = len(data)
                archive.addfile(member, io.BytesIO(data))
        metadata, members = module._npm_package_evidence("playwright", archive_raw.getvalue(), pinned)
        self.assertEqual((metadata["name"], metadata["version"], metadata["license"]), ("playwright", "1.66.0", "Apache-2.0"))
        self.assertEqual(members, [
            ("legal/npm/playwright/LICENSE", "license", b"Apache license"),
            ("notice/npm/playwright/NOTICE.txt", "notice", b"Third-party notices"),
        ])

    # Why/Risk/Contract: checkout_oid must come from the actual worktree Git
    # metadata, not the workflow SHA or another self-reported platform value.
    def test_checkout_oid_resolves_worktree_ref_from_common_gitdir(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            workspace = Path(directory)
            root = workspace / "checkout"
            root.mkdir()
            common = workspace / ".git"
            gitdir = common / "worktrees/checkout"
            gitdir.mkdir(parents=True)
            (root / ".git").write_text("gitdir: ../.git/worktrees/checkout\n", encoding="ascii")
            (gitdir / "commondir").write_text("../..\n", encoding="ascii")
            (gitdir / "HEAD").write_text("ref: refs/heads/supply\n", encoding="ascii")
            ref = common / "refs/heads/supply"
            ref.parent.mkdir(parents=True)
            ref.write_text("a" * 64 + "\n", encoding="ascii")
            with patch.dict(module.os.environ, {"GITHUB_SHA": "b" * 40}):
                self.assertEqual(module._checkout_oid(root), "a" * 64)

    # Why/Risk/Contract: the production CLI must enter its pinned supply
    # transport, and a transport failure must not start a controlled process.
    def test_main_supply_reaches_transport_and_stops_before_process_on_io_failure(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, _, context = create_release_fixture(module, Path(directory))
            event_path = root / "event.json"
            event_path.write_text(json.dumps({"repository": {
                "full_name": "AkatukiSora/personal-os",
                "owner": {"id": 80885196},
                "default_branch": "main",
            }}), encoding="utf-8")
            context_env = {
                "GITHUB_REPOSITORY": context["repository"],
                "IDENTITY_REPOSITORY_ID": context["repository_id"],
                "IDENTITY_REPOSITORY_OWNER": context["repository_owner"],
                "IDENTITY_REPOSITORY_OWNER_ID": context["repository_owner_id"],
                "GITHUB_EVENT_NAME": context["event_name"],
                "GITHUB_REF": context["ref"],
                "GITHUB_WORKFLOW_REF": context["workflow_ref"],
                "GITHUB_WORKFLOW_SHA": context["workflow_sha"],
                "GITHUB_SHA": context["sha"],
                "IDENTITY_ACTOR": context["actor"],
                "IDENTITY_ACTOR_ID": context["actor_id"],
                "IDENTITY_TRIGGERING_ACTOR": context["triggering_actor"],
                "IDENTITY_RUN_ATTEMPT": context["run_attempt"],
                "IDENTITY_MODE": context["mode"],
                "IDENTITY_RELEASE_SHA256": context["release_sha256"],
                "RELEASE_BUNDLE_SHA256": context["bundle_sha256"],
                "GITHUB_EVENT_PATH": str(event_path),
            }
            with patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")), \
                 patch.dict(module.os.environ, context_env, clear=True), \
                 patch.object(module, "urlopen", side_effect=OSError("synthetic registry transport failure")) as read, \
                 patch.object(module.subprocess, "run") as run:
                self.assertEqual(module.main(["supply"]), 69)
            read.assert_called()
            run.assert_not_called()
            with patch.object(module, "__file__", str(root / "scripts/ci/identity-realidp.py")), \
                 patch.dict(module.os.environ, context_env, clear=True), \
                 patch.object(module, "urlopen", return_value=io.BytesIO(b"tampered pinned manifest")) as read_bad, \
                 patch.object(module.subprocess, "run") as run_bad:
                self.assertEqual(module.main(["supply"]), 69)
            read_bad.assert_called()
            run_bad.assert_not_called()

    # Why/Risk/Contract: ordinary CI selectors must not acquire identity image,
    # Node, or browser prerequisites, and evidence must retain the accepted order.
    def test_dispatcher_cli_preserves_ordinary_scope_and_artifact_order(self):
        fixture_helper = runpy.run_path(str(ROOT / "scripts/ci/test-dispatcher-fixtures.py"))
        with tempfile.TemporaryDirectory() as directory:
            fixture_root = Path(directory) / "repo"
            fake_go = fixture_helper["prepare_fixture_root"](fixture_root, None)
            shutil.copytree(ROOT / "internal/archtest", fixture_root / "internal/archtest")
            shutil.copytree(ROOT / "experiments/identity", fixture_root / "experiments/identity")
            fake_go_text = fake_go.read_text(encoding="utf-8")
            old_dispatch = """elif args and args[0] == 'list':
    if not (Path.cwd() / 'internal/empty').is_dir():
        package = {'ImportPath': 'fixture/persistence', 'Dir': str(Path.cwd() / 'tests/persistence'), 'TestGoFiles': ['persistence_test.go'], 'XTestGoFiles': []}
        print(json.dumps(package))
elif args and args[0] == 'test' and '-list' in args:
    print(os.environ.get('CI_FAKE_TESTS', 'TestRoundTrip'))"""
            new_dispatch = """elif args and args[0] == 'list':
    for package in json.loads(os.environ['CI_FAKE_PACKAGES']):
        print(json.dumps(package))
elif args and args[0] == 'test' and '-list' in args:
    print('\\n'.join(json.loads(os.environ['CI_FAKE_TESTS_BY_PACKAGE'])[args[-1]]))"""
            self.assertIn(old_dispatch, fake_go_text)
            fake_go.write_text(fake_go_text.replace(old_dispatch, new_dispatch), encoding="utf-8")
            pins_path = fixture_root / "scripts/ci/tool-pins.json"
            pins = json.loads(pins_path.read_bytes())
            old_fake_hash = pins["go"]["binary_sha256"]
            new_fake_hash = hashlib.sha256(fake_go.read_bytes()).hexdigest()
            pins["go"]["binary_sha256"] = new_fake_hash
            pins_path.write_text(json.dumps(pins), encoding="utf-8")
            dispatcher_path = fixture_root / "scripts/ci/dispatcher.py"
            dispatcher_text = dispatcher_path.read_text(encoding="utf-8")
            self.assertIn(old_fake_hash, dispatcher_text)
            dispatcher_path.write_text(dispatcher_text.replace(old_fake_hash, new_fake_hash), encoding="utf-8")
            bin_dir = fake_go.parent
            docker_log = fixture_root / "fake-docker.log"
            fake_docker = bin_dir / "docker"
            fake_docker.write_text("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$CI_FAKE_DOCKER_LOG\"\nexit 1\n", encoding="ascii")
            fake_docker.chmod(0o755)
            (bin_dir / "python3").symlink_to(sys.executable)
            (bin_dir / "uname").write_text("#!/bin/sh\\necho Linux synthetic x86_64\\n", encoding="ascii")
            (bin_dir / "uname").chmod(0o755)
            package_dirs = {
                "fixture/root/internal/archtest": (fixture_root / "internal/archtest", ["intent_test.go"]),
                "fixture/root/tests/persistence": (fixture_root / "tests/persistence", ["persistence_test.go"]),
                "github.com/AkatukiSora/personal-os/experiments/identity": (
                    fixture_root / "experiments/identity", ["identity_test.go"]
                ),
            }
            suites = (
                ("unit", ["unit"], ["fixture/root/internal/archtest", "fixture/root/tests/persistence"], {
                    "fixture/root/internal/archtest": ["TestRepositoryTestIntent", "TestTestIntentBoundaries"],
                    "fixture/root/tests/persistence": ["TestRoundTrip"],
                }),
                ("poc-identity", ["poc", "identity"], ["github.com/AkatukiSora/personal-os/experiments/identity"], {
                    "github.com/AkatukiSora/personal-os/experiments/identity": [
                        case["test"] for case in json.loads((fixture_root / "experiments/identity/cases.json").read_bytes())["cases"]
                    ],
                }),
            )
            env = os.environ.copy()
            env.update({
                "PATH": str(bin_dir),
                "PERSONAL_OS_TEST_DSN": "postgres://fixture:***@localhost:5432/fixture",
                "PERSONAL_OS_TEST_ADMIN_DSN": "postgres://fixture:***@localhost:5432/fixture",
                "CI_FAKE_EVENTS": str(fixture_root / "fake-events.jsonl"),
                "CI_FAKE_DOCKER_LOG": str(docker_log),
            })
            observed_runs = {}
            for evidence_name, argv, imports, tests_by_package in suites:
                packages = [
                    {
                        "ImportPath": import_path,
                        "Dir": str(package_dirs[import_path][0]),
                        "TestGoFiles": package_dirs[import_path][1],
                        "XTestGoFiles": [],
                    }
                    for import_path in imports
                ]
                events = []
                for import_path, tests in tests_by_package.items():
                    events.append({"Action": "start", "Package": import_path, "Time": "2026-12-06T00:00:00Z"})
                    for test in tests:
                        events.extend((
                            {"Action": "run", "Package": import_path, "Test": test, "Time": "2026-12-06T00:00:00Z"},
                            {"Action": "pass", "Package": import_path, "Test": test, "Time": "2026-12-06T00:00:00Z"},
                        ))
                    events.append({"Action": "pass", "Package": import_path, "Time": "2026-12-06T00:00:00Z"})
                (fixture_root / "fake-events.jsonl").write_text(
                    "".join(json.dumps(event) + "\n" for event in events), encoding="utf-8"
                )
                env["CI_FAKE_PACKAGES"] = json.dumps(packages)
                env["CI_FAKE_TESTS_BY_PACKAGE"] = json.dumps(tests_by_package)
                if docker_log.exists():
                    docker_log.unlink()
                result = subprocess.run(
                    [sys.executable, str(fixture_root / "scripts/ci/dispatcher.py"), *argv],
                    cwd=fixture_root, env=env, capture_output=True, text=True, check=False,
                )
                summary = json.loads((fixture_root / f".ci-evidence/{evidence_name}/summary.json").read_bytes())
                docker_calls = tuple(docker_log.read_text(encoding="utf-8").splitlines()) if docker_log.exists() else ()
                observed_runs[evidence_name] = (result.returncode, summary["status"], docker_calls)
            self.assertEqual(observed_runs["unit"], (0, "pass", ()), "SUP-022 unit keeps ordinary scope without identity image probes")
            mark_selector(("SUP-022_no_new_ordinary_scope_prerequisite", "unit"))
            # A paired unit-scope mutant has no inventory; SUP-023 is measured separately.
            if observed_runs["unit"][0] != 0:
                return
            self.assertEqual(observed_runs["poc-identity"], (0, "pass", ()), "SUP-022 poc identity keeps ordinary scope without identity image probes")
            mark_selector(("SUP-022_no_new_ordinary_scope_prerequisite", "poc identity"))
            inventory = json.loads((fixture_root / ".ci-evidence/unit/tool-inventory.json").read_bytes())
            artifacts = [(item["name"], item["url"], item["sha256"]) for item in inventory["verified_artifacts"]]
            pins = json.loads((fixture_root / "scripts/ci/tool-pins.json").read_bytes())["verified_artifacts"]
            old_prefix = [
                ("go-official-linux-amd64", "https://dl.google.com/go/go1.27.4.linux-amd64.tar.gz", "7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840"),
                ("setup-go-linux-x64", "https://github.com/actions/go-versions/releases/download/1.27.4-42945153609/go-1.27.4-linux-x64.tar.gz", "dae9897ae6fceda276fdf32b0502125925a621af33044ef75074ded751c5a0b6"),
                ("atlas-community-executable", "https://atlasbinaries.com/atlas/atlas-community-linux-amd64-v1.4.0", "5f964b94afdb069661fb180fb07c2a536b8bccc6262296e3268411dfea3b95cc"),
                ("atlas-source-archive", "https://github.com/ariga/atlas/archive/refs/tags/v1.4.0.tar.gz", "572e85b029682e628475b4b8dfc330e10644810a4d7cba3daaa0cd7d7bdc8f34"),
                ("sqlc-linux-amd64-archive", "https://github.com/sqlc-dev/sqlc/releases/download/v1.31.1/sqlc_1.31.1_linux_amd64.tar.gz", "497ae4fcdfa64c5b0c311ffe4c2bd991e43991e82e5367792ed78bc2dca27354"),
                ("dbos-go-module-zip", "https://proxy.golang.org/github.com/dbos-inc/dbos-transact-golang/@v/v1.10.0.zip", "89cc78f0996e23d9f60c35ab97478d2e618d35c6a3c573c59c828445b360dd7a"),
                ("golangci-lint-linux-amd64-archive", "https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-amd64.tar.gz", "9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea"),
                ("syft-linux-amd64-archive", "https://github.com/anchore/syft/releases/download/v1.57.2/syft_1.57.2_linux_amd64.tar.gz", "ad92bd3ec1b94a3df01d4d0aec199afa9c42b72e86da436ff5f837914d32706b"),
                ("postgres-18.7-bookworm-oci-index", "docker.io/library/postgres:18.7-bookworm", "e742a2668255221388004f3a42b6150a2103f5054ab3a4a93ae9e4f01e551c35"),
            ]
            identity_additions = [(item["name"], item["url"], item["sha256"]) for item in pins[9:]]
            self.assertEqual(len(identity_additions), 8, "SUP-023 eight identity artifacts append to the legacy prefix")
            self.assertEqual(artifacts, old_prefix + identity_additions, "SUP-023 ordered legacy nine plus appended identity eight")
            mark_selector(("SUP-023_existing_artifact_prefix_unchanged", "single"))

    # Why/Risk/Contract: the bootstrap runtime path must validate trust first,
    # then fail inside G without invoking Docker, Node, or a browser.
    def test_runtime_g_denies_after_valid_code_record_without_subprocess(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root, raw, context = create_release_fixture(module, Path(directory))
            parsed = module._parse_bundle(raw, root, context)
            with patch.object(module.subprocess, "run") as run:
                with self.assertRaises(module.GateFailure) as denied:
                    module.authorize_execution("runtime", None, parsed, None)
                run.assert_not_called()
            self.assertEqual((denied.exception.code, denied.exception.owner), (69, "runtime_artifact_present"))

    # Why/Risk/Contract: artifact publication must reject canaries, unknown
    # archive members, and failed cleanup readback before exposing any path.
    def test_release_artifact_requires_allowlist_canary_scan_and_cleanup(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            artifact = root / "supply-evidence.tar"
            with tarfile.open(artifact, "w:") as archive:
                data = b"synthetic sanitized evidence\n"
                member = tarfile.TarInfo("metadata/supply.json")
                member.size = len(data)
                archive.addfile(member, __import__("io").BytesIO(data))
            tree = {"supply-evidence.tar": artifact}
            cleanup = lambda: {"containers": [], "volumes": [], "private_root_exists": False}
            result = module.release_artifact("supply", tree, {"stdout": b""}, [b"\xffsecret"], cleanup)
            self.assertEqual(result, [".ci-evidence/identity-realidp-supply/supply-evidence.tar"])
            raw_env_canary = b"SUP024_SYNTHETIC_PRIVATE_ENV_CANARY"
            with self.assertRaisesRegex(ValueError, "E_CANARY_DETECTED"):
                module.release_artifact("supply", tree, {"env": raw_env_canary}, [raw_env_canary], cleanup)
            mark_selector(("SUP-024_no_raw_env_or_inspect", "raw env buffer"))
            inspect_canary = b"SUP024_SYNTHETIC_INSPECT_CANARY"
            inspect_document = json.dumps({"Config": {"Env": ["TOKEN=" + inspect_canary.decode()]}, "State": {"Running": False}}).encode()
            with self.assertRaisesRegex(ValueError, "E_CANARY_DETECTED"):
                module.release_artifact("supply", tree, {"docker-inspect": inspect_document}, [inspect_canary], cleanup)
            mark_selector(("SUP-024_no_raw_env_or_inspect", "full inspect document"))
            with self.assertRaisesRegex(ValueError, "E_CANARY_DETECTED"):
                module.release_artifact("supply", tree, {"stderr": b"%FFsecret"}, [b"\xffsecret"], cleanup)
            with self.assertRaises(module.GateFailure):
                module.release_artifact("runtime", tree, {}, [b"x"], cleanup)
            with self.assertRaises(module.GateFailure):
                module.release_artifact("supply", tree, {}, [b"x"], lambda: {"containers": ["left"], "volumes": [], "private_root_exists": False})

    # Why/Risk/Contract: an omitted public artifact must never produce a release path.
    def test_release_artifact_rejects_missing_public_artifact(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            artifact = Path(directory) / "supply-evidence.tar"
            with tarfile.open(artifact, "w:") as archive:
                data = b"synthetic safe release omission oracle\\n"
                member = tarfile.TarInfo("metadata/supply.json")
                member.size = len(data)
                archive.addfile(member, io.BytesIO(data))
            cleanup = lambda: {"containers": [], "volumes": [], "private_root_exists": False}
            self.assertEqual(
                module.release_artifact("supply", {"supply-evidence.tar": artifact}, {}, [b"SUP024_OMISSION_CANARY_NOT_PRESENT"], cleanup),
                [".ci-evidence/identity-realidp-supply/supply-evidence.tar"],
            )
            with self.assertRaises(module.GateFailure) as denied:
                module.release_artifact("supply", {}, {}, [b"synthetic"], cleanup)
            self.assertEqual(denied.exception.owner, "artifact_allowlist")

    # Why/Risk/Contract: negative supply records cannot be treated as pass
    # evidence merely because the file set and digest syntax are valid.
    def test_supply_manifest_requires_closed_legal_file_references(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files = write_supply_fixture(module, root)
            baseline_files = dict(files)
            raw = (root / "metadata/supply.json").read_bytes()
            self.assertEqual(module.validate_supply(raw, files, hashlib.sha256(raw).hexdigest())["audit"]["status"], "pass")
            lock_path = "metadata/package-lock.json"
            lock_baseline = files[lock_path]
            for variant, change in (
                ("add extra node x", lambda lock: lock["packages"].__setitem__("node_modules/x", lock["packages"]["node_modules/playwright-core"].copy())),
                ("remove playwright-core node", lambda lock: lock["packages"].pop("node_modules/playwright-core")),
            ):
                changed_lock = json.loads(lock_baseline)
                change(changed_lock)
                changed_lock_raw = json.dumps(changed_lock, separators=(",", ":")).encode()
                files_with_lock = dict(files)
                files_with_lock[lock_path] = changed_lock_raw
                (root / lock_path).write_bytes(changed_lock_raw)
                changed_record = json.loads(raw)
                for item in changed_record["files"]:
                    if item["path"] == lock_path:
                        item["sha256"] = hashlib.sha256(changed_lock_raw).hexdigest()
                changed_manifest = refresh_supply_fixture(root, changed_record)
                with self.subTest(variant=variant), self.assertRaisesRegex(ValueError, "E_LOCK_CLOSURE"):
                    module.validate_supply(changed_manifest, files_with_lock, hashlib.sha256(changed_manifest).hexdigest())
                mark_selector(("SUP-011_lock_extra_or_missing_package", variant))
                (root / lock_path).write_bytes(lock_baseline)
            missing_mapping = json.loads(raw)
            sbom_path = "sbom/pocket-id.spdx.json"
            sbom = json.loads(baseline_files[sbom_path])
            sbom["packages"][0]["externalRefs"] = []
            missing_files = dict(baseline_files)
            missing_files[sbom_path] = json.dumps(sbom).encode()
            (root / sbom_path).write_bytes(missing_files[sbom_path])
            for item in missing_mapping["files"]:
                if item["path"] == sbom_path:
                    item["sha256"] = hashlib.sha256(missing_files[sbom_path]).hexdigest()
            missing_raw = refresh_supply_fixture(root, missing_mapping)
            with self.assertRaisesRegex(ValueError, "E_INVENTORY_MISMATCH"):
                module.validate_supply(missing_raw, missing_files, hashlib.sha256(missing_raw).hexdigest())
            mark_selector(("SUP-018_SBOM_incomplete_coverage_block", "single"))
            (root / sbom_path).write_bytes(baseline_files[sbom_path])
            missing = dict(baseline_files)
            missing.pop(record["components"][0]["license_files"][0]["path"])
            with self.assertRaises(module.GateFailure) as missing_error:
                module.validate_supply(raw, missing, hashlib.sha256(raw).hexdigest())
            self.assertEqual(missing_error.exception.owner, "supply_file_closure")
            mark_selector(("SUP-016_missing_license_or_notice", "remove referenced LICENSE"))
            missing_notice = dict(baseline_files)
            missing_notice.pop(record["components"][0]["notice_files"][0]["path"])
            with self.assertRaises(module.GateFailure) as notice_error:
                module.validate_supply(raw, missing_notice, hashlib.sha256(raw).hexdigest())
            self.assertEqual(notice_error.exception.owner, "supply_file_closure")
            mark_selector(("SUP-016_missing_license_or_notice", "remove referenced NOTICE"))
            for variant, expression in (("NOASSERTION", "NOASSERTION"), ("unapproved weak-copyleft", "MPL-2.0")):
                changed_record = json.loads(raw)
                changed_record["components"][0]["license_expression"] = expression
                changed_manifest = refresh_supply_fixture(root, changed_record)
                with self.subTest(variant=variant), self.assertRaisesRegex(ValueError, "E_LICENSE_UNRESOLVED"):
                    module.validate_supply(changed_manifest, baseline_files, hashlib.sha256(changed_manifest).hexdigest())
                mark_selector(("SUP-017_unknown_or_unapproved_license_block", variant))
            record["audit"]["complete_layer_coverage"] = False
            blocked = json.dumps(record, ensure_ascii=False, indent=2).encode() + b"\n"
            with self.assertRaisesRegex(ValueError, "E_LICENSE_UNRESOLVED"):
                module.validate_supply(blocked, files, hashlib.sha256(blocked).hexdigest())

    # Why/Risk/Contract: a supply member must remain inside the verified root,
    # and a symlink must not redirect validated bytes outside that root.
    def test_supply_paths_reject_absolute_and_symlink_targets(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "verified-supply"
            root.mkdir()
            record, _ = write_supply_fixture(module, root)
            relative = record["files"][0]["path"]
            self.assertEqual(module._safe_relative_path(relative, "supply_file_path"), relative)
            posix_absolute = str(root / "synthetic-outside-public-file")
            with self.assertRaises(module.GateFailure) as denied:
                module._safe_relative_path(posix_absolute, "supply_file_path")
            self.assertEqual(denied.exception.owner, "supply_file_path")
            absolute = "C:/synthetic-outside-public-file"
            with self.assertRaises(module.GateFailure) as drive_absolute:
                module._safe_relative_path(absolute, "supply_file_path")
            self.assertEqual(drive_absolute.exception.owner, "supply_file_path")
            mark_selector(("SUP-020_outside_or_symlink_artifact_reject", "absolute outside path"))
            self.assertEqual(module.verify_supply_root(root)["audit"]["status"], "pass")
            outside_root = root.parent / "synthetic-outside-supply"
            root.rename(outside_root)
            symlink_root = root.parent / "synthetic-supply-link"
            symlink_root.symlink_to(outside_root, target_is_directory=True)
            with self.assertRaises(module.GateFailure) as symlink:
                module.verify_supply_root(symlink_root)
            self.assertEqual(symlink.exception.owner, "verify_root")
            mark_selector(("SUP-020_outside_or_symlink_artifact_reject", "symlink"))

    # Why/Risk/Contract: the documented offline verify entrypoint must reach
    # the same supply gate and refuse incomplete audit evidence.
    def test_main_verify_supply_routes_to_validator_and_rejects_incomplete_audit(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, _ = write_supply_fixture(module, root)
            args = ["verify", "--mode", "supply", "--root", str(root)]
            self.assertEqual(module.main(args), 0)
            record["audit"]["complete_layer_coverage"] = False
            (root / "metadata/supply.json").write_bytes(json.dumps(record, indent=2).encode() + b"\n")
            self.assertEqual(module.main(args), 69)
            sbom_path = root / "sbom/pocket-id.spdx.json"
            sbom = json.loads(sbom_path.read_bytes())
            sbom["packages"] = []
            sbom_path.write_bytes(json.dumps(sbom).encode())
            for item in record["files"]:
                if item["path"] == "sbom/pocket-id.spdx.json":
                    item["sha256"] = hashlib.sha256(sbom_path.read_bytes()).hexdigest()
            refresh_supply_fixture(root, record)
            self.assertEqual(module.main(args), 69)

    # Why/Risk/Contract: a syntactically valid child digest from another platform must not replace the pinned amd64 child.
    def test_pins_reject_valid_alternate_child_digest(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changed = json.loads(raw)
        alt_digest = "sha256:" + hashlib.sha256(b"synthetic arm64 child manifest\n").hexdigest()
        synthetic_index = {"manifests": [{"digest": alt_digest, "platform": {"os": "linux", "architecture": "arm64"}}]}
        self.assertEqual(synthetic_index["manifests"][0]["digest"], alt_digest)
        changed["identity_realidp"]["images"]["pocket-id"]["linux_amd64_digest"] = alt_digest
        with self.assertRaisesRegex(ValueError, "E_PIN_DRIFT") as child_drift:
            module.validate_pins(json.dumps(changed).encode(), CONTRACT)

    # Why/Risk/Contract: version drift must be rejected before selecting image bytes.
    def test_pins_reject_wrong_version(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changed = json.loads(raw)
        changed["identity_realidp"]["images"]["pocket-id"]["version"] = "v3.0.1"
        with self.assertRaisesRegex(ValueError, "E_PIN_DRIFT") as version_drift:
            module.validate_pins(json.dumps(changed).encode(), CONTRACT)

    # Why/Risk/Contract: the supply platform must not drift to another architecture.
    def test_pins_reject_wrong_platform(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changed = json.loads(raw)
        changed["identity_realidp"]["platform"] = "linux/arm64"
        with self.assertRaisesRegex(ValueError, "E_PIN_DRIFT") as platform_drift:
            module.validate_pins(json.dumps(changed).encode(), CONTRACT)

    # Why/Risk/Contract: unknown image names must not expand the pinned fetch set.
    def test_pins_reject_unknown_image(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changed = json.loads(raw)
        changed["identity_realidp"]["images"]["x"] = changed["identity_realidp"]["images"]["pocket-id"].copy()
        with self.assertRaisesRegex(module.EvidenceError, "E_SCHEMA") as unknown_image:
            module.validate_pins(json.dumps(changed).encode(), CONTRACT)

    # Why/Risk/Contract: excluded authentik data must not create a third image target.
    def test_pins_reject_authentik(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changed = json.loads(raw)
        changed["identity_realidp"]["images"]["authentik"] = changed["identity_realidp"]["images"]["pocket-id"].copy()
        with self.assertRaisesRegex(module.EvidenceError, "E_SCHEMA") as authentik_error:
            module.validate_pins(json.dumps(changed).encode(), CONTRACT)

    # Why/Risk/Contract: unknown npm packages must not expand the tarball fetch set.
    def test_pins_reject_unknown_npm(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changed = json.loads(raw)
        changed["identity_realidp"]["npm"]["x"] = changed["identity_realidp"]["npm"]["playwright-core"].copy()
        with self.assertRaisesRegex(module.EvidenceError, "E_SCHEMA") as unknown_npm:
            module.validate_pins(json.dumps(changed).encode(), CONTRACT)

    # Why/Risk/Contract: every required pin value must be present; no omitted field may inherit a default.
    def test_pins_reject_missing_target_values(self):
        module = load_supply_module()
        raw = (ROOT / "scripts/ci/tool-pins.json").read_bytes()
        module.validate_pins(raw, CONTRACT)
        changes = (
            lambda value: value["identity_realidp"].pop("platform"),
            lambda value: value["identity_realidp"]["images"]["pocket-id"].pop("version"),
            lambda value: value["identity_realidp"]["images"]["pocket-id"].pop("linux_amd64_digest"),
            lambda value: value["identity_realidp"]["images"].pop("pocket-id"),
            lambda value: value["identity_realidp"]["npm"].pop("playwright"),
        )
        for change in changes:
            missing = json.loads(raw)
            change(missing)
            with self.subTest(missing=missing["identity_realidp"]), self.assertRaises(ValueError):
                module.validate_pins(json.dumps(missing).encode(), CONTRACT)

    # Why/Risk/Contract: a changed tarball must not be consumed under its prior SHA-256.
    def test_blob_rejects_tarball_sha256_mismatch(self):
        module = load_supply_module()
        content = b"synthetic npm tarball bytes\n"
        digest = hashlib.sha256(content).hexdigest()
        self.assertEqual(module.verify_blob(content, digest, "sha256"), digest)
        changed = content + b"tampered\n"
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA256") as tarball_mismatch:
            module.verify_blob(changed, digest, "sha256")

    # Why/Risk/Contract: npm integrity is an independent byte check, not a duplicate SHA-256 label.
    def test_blob_rejects_sha512_integrity_mismatch(self):
        module = load_supply_module()
        content = b"synthetic npm integrity bytes\n"
        digest = "sha512-" + base64.b64encode(hashlib.sha512(content).digest()).decode()
        self.assertEqual(module.verify_blob(content, digest, "sha512"), digest)
        changed = "sha512-" + base64.b64encode(hashlib.sha512(content + b"x").digest()).decode()
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA512") as integrity_mismatch:
            module.verify_blob(content, changed, "sha512")

    # Why/Risk/Contract: absence of either expected digest must not disable blob verification.
    def test_blob_rejects_missing_expected_digest(self):
        module = load_supply_module()
        content = b"synthetic digest omission oracle\n"
        sha256 = hashlib.sha256(content).hexdigest()
        sha512 = "sha512-" + base64.b64encode(hashlib.sha512(content).digest()).decode()
        module.verify_blob(content, sha256, "sha256")
        module.verify_blob(content, sha512, "sha512")
        with self.assertRaises(module.EvidenceError):
            module.verify_blob(content, "", "sha256")
        with self.assertRaises(module.EvidenceError):
            module.verify_blob(content, "", "sha512")

    # Why/Risk/Contract: npm closure rejects a well-formed extra package node.
    def test_lock_closure_rejects_extra_package(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            lock_path = "metadata/package-lock.json"
            changed_lock = json.loads(files[lock_path])
            changed_lock["packages"]["node_modules/x"] = changed_lock["packages"]["node_modules/playwright-core"].copy()
            changed_record, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, lock_path, json.dumps(changed_lock, separators=(",", ":")).encode())
            try:
                module.validate_supply(changed_raw, changed_files, hashlib.sha256(changed_raw).hexdigest())
            except Exception as error:
                extra_node_error = str(error)
            else:
                extra_node_error = "accepted"
            self.assertEqual(extra_node_error, "E_LOCK_CLOSURE")

    # Why/Risk/Contract: removing a required npm lock node must not shrink the pinned closure.
    def test_lock_closure_rejects_missing_playwright_core(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            lock_path = "metadata/package-lock.json"
            changed_lock = json.loads(files[lock_path])
            changed_lock["packages"].pop("node_modules/playwright-core")
            changed_record, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, lock_path, json.dumps(changed_lock, separators=(",", ":")).encode())
            try:
                module.validate_supply(changed_raw, changed_files, hashlib.sha256(changed_raw).hexdigest())
            except Exception as error:
                missing_core_error = str(error)
            else:
                missing_core_error = "accepted"
            self.assertEqual(missing_core_error, "E_LOCK_CLOSURE")

    # Why/Risk/Contract: a selected image child must be a unique member of its accepted index.
    def test_sensitivity_rejects_index_child_mismatch(self):
        module = load_supply_module()
        selected, index, child, config = registry_fixture(module)
        self.assertEqual(module.validate_registry(index, child, config, selected), child["layers"])
        index["manifests"].clear()
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_INDEX_CHILD") as sensitivity_mismatch:
            module.validate_registry(index, child, config, selected)

    # Why/Risk/Contract: an image config for another architecture must never yield layers.
    def test_sensitivity_rejects_config_platform_mismatch(self):
        module = load_supply_module()
        selected, index, child, config = registry_fixture(module)
        self.assertEqual(module.validate_registry(index, child, config, selected), child["layers"])
        wrong_config = {"os": "linux", "architecture": "arm64"}
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_CONFIG_PLATFORM") as sensitivity_mismatch:
            module.validate_registry(index, child, wrong_config, selected)

    # Why/Risk/Contract: layer bytes must match their independent digest before use.
    def test_blob_rejects_layer_sha256_mismatch(self):
        module = load_supply_module()
        layer = b"synthetic local image layer bytes\n"
        digest = hashlib.sha256(layer).hexdigest()
        self.assertEqual(module.verify_blob(layer, digest, "sha256"), digest)
        changed = layer + b"tampered"
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA256") as layer_mismatch:
            module.verify_blob(changed, digest, "sha256")

    # Why/Risk/Contract: a referenced LICENSE cannot disappear from the closed evidence set.
    def test_supply_rejects_missing_license_reference(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            target = record["components"][0]["license_files"][0]["path"]
            changed_record = json.loads(json.dumps(record))
            changed_record["files"] = [item for item in changed_record["files"] if item["path"] != target]
            changed_files = dict(files)
            changed_files.pop(target)
            changed_raw = refresh_supply_fixture(root, changed_record)
            with self.assertRaisesRegex(ValueError, "E_EVIDENCE_REFERENCE") as missing_license:
                module.validate_supply(changed_raw, changed_files, hashlib.sha256(changed_raw).hexdigest())

    # Why/Risk/Contract: a referenced NOTICE cannot disappear from the closed evidence set.
    def test_supply_rejects_missing_notice_reference(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            target = record["components"][0]["notice_files"][0]["path"]
            changed_record = json.loads(json.dumps(record))
            changed_record["files"] = [item for item in changed_record["files"] if item["path"] != target]
            changed_files = dict(files)
            changed_files.pop(target)
            changed_raw = refresh_supply_fixture(root, changed_record)
            with self.assertRaisesRegex(ValueError, "E_EVIDENCE_REFERENCE") as missing_notice:
                module.validate_supply(changed_raw, changed_files, hashlib.sha256(changed_raw).hexdigest())

    # Why/Risk/Contract: removing an SPDX expression cannot make unresolved licensing acceptable.
    def test_supply_rejects_missing_license_expression(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            record["components"][0]["license_expression"] = ""
            with self.assertRaisesRegex(ValueError, "E_LICENSE_UNRESOLVED"):
                module.validate_supply(refresh_supply_fixture(root, record), files, hashlib.sha256((root / "metadata/supply.json").read_bytes()).hexdigest())

    # Why/Risk/Contract: NOASSERTION in the actual SBOM mapping must block supply acceptance.
    def test_supply_rejects_noassertion_license(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            expression = "NOASSERTION"
            record["components"][0]["license_expression"] = expression
            sbom_path = "sbom/pocket-id.spdx.json"
            sbom = json.loads(files[sbom_path])
            sbom["packages"][0]["licenseConcluded"] = expression
            changed_record, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, sbom_path, json.dumps(sbom).encode())
            with self.assertRaisesRegex(ValueError, "E_LICENSE_UNRESOLVED") as noassertion_error:
                module.validate_supply(changed_raw, changed_files, hashlib.sha256(changed_raw).hexdigest())

    # Why/Risk/Contract: an unapproved weak-copyleft license cannot be made admissible by a pass audit.
    def test_supply_rejects_unapproved_weak_copyleft(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            expression = "MPL-2.0"
            record["components"][0]["license_expression"] = expression
            sbom_path = "sbom/pocket-id.spdx.json"
            sbom = json.loads(files[sbom_path])
            sbom["packages"][0]["licenseConcluded"] = expression
            changed_record, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, sbom_path, json.dumps(sbom).encode())
            with self.assertRaisesRegex(ValueError, "E_LICENSE_UNRESOLVED") as weak_copyleft_error:
                module.validate_supply(changed_raw, changed_files, hashlib.sha256(changed_raw).hexdigest())

    # Why/Risk/Contract: actual SBOM package mappings must reconcile even when the audit claims complete coverage.
    def test_supply_rejects_unmapped_sbom_component(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            self.assertTrue(record["audit"]["complete_layer_coverage"])
            sbom_path = "sbom/pocket-id.spdx.json"
            sbom = json.loads(files[sbom_path])
            sbom["packages"][0]["externalRefs"][0]["referenceLocator"] = "pkg:generic/unmapped-component@1.0"
            changed_record, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, sbom_path, json.dumps(sbom).encode())
            with self.assertRaisesRegex(ValueError, "E_INVENTORY_MISMATCH") as inventory_mismatch:
                module.validate_supply(changed_raw, changed_files, hashlib.sha256(changed_raw).hexdigest())


# Why/Risk/Contract: generate one owned test per REL selector and its omission variant from the case tables.
for _s3a_row in S3A_REL_CASES + S3_REL_CASES:
    setattr(IdentitySupplyContractTests, _s3a_row["test_method"], _make_s3a_test(_s3a_row, False))
    setattr(IdentitySupplyContractTests, _s3a_row["omission_method"], _make_s3a_test(_s3a_row, True))
for _s4_row in S4_REL_CASES:
    setattr(IdentitySupplyContractTests, _s4_row["test_method"], _make_s4_test(_s4_row, False))
    setattr(IdentitySupplyContractTests, _s4_row["omission_method"], _make_s4_test(_s4_row, True))


def run_suite() -> int:
    suite = unittest.defaultTestLoader.loadTestsFromModule(sys.modules[__name__])
    cases = []
    pending: list[unittest.TestSuite | unittest.TestCase] = [suite]
    while pending:
        item = pending.pop()
        if isinstance(item, unittest.TestSuite):
            pending.extend(reversed(list(item)))
        else:
            cases.append(item)
    names = [case.id() for case in cases]
    if not names or len(names) != len(set(names)):
        print("E_TEST_CASE_SET", file=sys.stderr)
        return 1
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    s2_coverage_error = _selector_coverage_error(EXPECTED_S2_SELECTORS, S2_EXECUTED)
    s3a_coverage_error = _selector_coverage_error(EXPECTED_S3A_SELECTORS, S2_EXECUTED + S3A_EXECUTED)
    s3_coverage_error = _selector_coverage_error(EXPECTED_S3_SELECTORS, S2_EXECUTED + S3A_EXECUTED + S3_EXECUTED)
    s4_coverage_error = _selector_coverage_error(EXPECTED_S4_SELECTORS, S2_EXECUTED + S3A_EXECUTED + S3_EXECUTED + S4_EXECUTED)
    if s2_coverage_error:
        print(f"E_S2_SELECTOR_SET {s2_coverage_error}", file=sys.stderr)
    if s3a_coverage_error:
        print(f"E_S3A_SELECTOR_SET {s3a_coverage_error}", file=sys.stderr)
    if s3_coverage_error:
        print(f"E_S3_SELECTOR_SET {s3_coverage_error}", file=sys.stderr)
    if s4_coverage_error:
        print(f"E_S4_SELECTOR_SET {s4_coverage_error}", file=sys.stderr)
    if (
        result.skipped
        or result.expectedFailures
        or result.unexpectedSuccesses
        or not result.wasSuccessful()
        or s2_coverage_error
        or s3a_coverage_error
        or s3_coverage_error
        or s4_coverage_error
    ):
        return 1
    print(f"S4_SELECTOR_RESULT {len(S2_EXECUTED) + len(S3A_EXECUTED) + len(S3_EXECUTED) + len(S4_EXECUTED)}/{len(EXPECTED_S4_SELECTORS)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(run_suite())
