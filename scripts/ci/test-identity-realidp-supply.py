"""Regression tests for the non-starting identity supply boundary."""
from __future__ import annotations

import base64
import gzip
import hashlib
import importlib.util
import io
import json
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
NPM_VERSION = "9.9.9"
EXPECTED_SELECTORS = (
    ("SUP-009_tarball_sha256_mismatch", "single"),
    ("SUP-010_integrity_mismatch", "single"),
    ("SUP-011_lock_extra_or_missing_package", "add extra node x"),
    ("SUP-011_lock_extra_or_missing_package", "remove playwright-core node"),
    ("SUP-013_index_child_mismatch", "single"),
    ("SUP-014_config_platform_mismatch", "single"),
    ("SUP-015_layer_blob_hash_mismatch", "single"),
    ("SUP-016_missing_license_or_notice", "remove referenced LICENSE"),
    ("SUP-016_missing_license_or_notice", "remove referenced NOTICE"),
    ("SUP-017_unreviewed_license_record", "NONE"),
    ("SUP-017_unreviewed_license_record", "NOASSERTION"),
    ("SUP-017_unreviewed_license_record", "weak-copyleft"),
    ("SUP-018_SBOM_incomplete_coverage_block", "single"),
    ("SUP-020_outside_or_symlink_artifact_reject", "absolute outside path"),
    ("SUP-020_outside_or_symlink_artifact_reject", "symlink"),
    ("SUP-021_no_start_audit_entrypoint_guard", "docker start"),
    ("SUP-021_no_start_audit_entrypoint_guard", "docker run"),
    ("SUP-021_no_start_audit_entrypoint_guard", "docker exec"),
    ("SUP-021_no_start_audit_entrypoint_guard", "node entrypoint"),
    ("SUP-021_no_start_audit_entrypoint_guard", "browser entrypoint"),
    ("SUP-024_no_raw_env_or_inspect", "raw env buffer"),
    ("SUP-024_no_raw_env_or_inspect", "full inspect document"),
)
EXECUTED: list[tuple[str, str]] = []


def mark_selector(selector: tuple[str, str]) -> None:
    EXECUTED.append(selector)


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


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def sri(data: bytes) -> str:
    return "sha512-" + base64.b64encode(hashlib.sha512(data).digest()).decode()


def image_fixture(name: str) -> tuple[bytes, bytes, bytes]:
    """A self-consistent synthetic index, child manifest and config; the index also lists a decoy arm64 child."""
    config_raw = json.dumps({"os": "linux", "architecture": "amd64", "config": {}}).encode()
    layer = "sha256:" + sha(f"layer-{name}".encode())
    child_raw = json.dumps({"config": {"digest": "sha256:" + sha(config_raw)}, "layers": [{"digest": layer, "size": 12}]}).encode()
    index_raw = json.dumps({"manifests": [
        {"digest": "sha256:" + sha(f"arm64-{name}".encode()), "platform": {"os": "linux", "architecture": "arm64"}},
        {"digest": "sha256:" + sha(child_raw), "platform": {"os": "linux", "architecture": "amd64"}},
    ]}).encode()
    return index_raw, child_raw, config_raw


def sbom_fixture(name: str) -> dict:
    component = f"synthetic-{name}-component"
    purl = f"pkg:generic/{component}@1.0"
    return {
        "spdxVersion": "SPDX-2.3", "dataLicense": "CC0-1.0", "SPDXID": "SPDXRef-DOCUMENT",
        "name": f"{name}-synthetic", "documentNamespace": f"https://example.invalid/{name}",
        "creationInfo": {"creators": ["Tool: Syft v1.57.2"], "created": "2026-01-01T00:00:00Z"},
        "packages": [{
            "name": component, "SPDXID": "SPDXRef-Package", "versionInfo": "1.0",
            "downloadLocation": "NOASSERTION", "filesAnalyzed": False, "licenseConcluded": "Apache-2.0",
            "licenseDeclared": "Apache-2.0", "copyrightText": "NOASSERTION",
            "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": purl}],
        }],
    }


def npm_fixture(name: str) -> bytes:
    """A deterministic synthetic npm tarball carrying package.json and a LICENSE."""
    package_json = json.dumps({"name": name, "version": NPM_VERSION, "license": "Apache-2.0"}).encode()
    raw = io.BytesIO()
    with gzip.GzipFile(fileobj=raw, mode="wb", mtime=0) as compressed, tarfile.open(fileobj=compressed, mode="w") as archive:
        for path, data in (("package/package.json", package_json), ("package/LICENSE", b"Apache license")):
            member = tarfile.TarInfo(path)
            member.size = len(data)
            archive.addfile(member, io.BytesIO(data))
    return raw.getvalue()


def npm_metadata_fixture(name: str, integrity: str) -> bytes:
    return json.dumps({
        "name": name, "version": NPM_VERSION,
        "dist": {
            "tarball": f"https://registry.npmjs.org/{name}/-/{name}-{NPM_VERSION}.tgz",
            "integrity": integrity,
        },
    }).encode()


def pin_env() -> dict[str, str]:
    return {
        "IDENTITY_POCKET_ID_IMAGE": f"ghcr.io/pocket-id/pocket-id:v9.9.9@sha256:{sha(image_fixture('pocket-id')[0])}",
        "IDENTITY_PLAYWRIGHT_IMAGE": f"mcr.microsoft.com/playwright:v9.9.9-noble@sha256:{sha(image_fixture('playwright')[0])}",
        "IDENTITY_PLAYWRIGHT_NPM_VERSION": NPM_VERSION,
    }


VALID_ENV = {"GITHUB_SHA": "c" * 40, **pin_env()}


def refresh_supply_fixture(root: Path, record: dict, public_files: dict[str, bytes] | None = None) -> bytes:
    report_path = root / "metadata/audit-report.json"
    report = json.loads(report_path.read_bytes())
    license_unreviewed = [
        {"name": item["name"], "version": item["version"], "purl": item["purl"], "license_expression": item["license_expression"]}
        for item in record["components"] if item["decision"] == "unreviewed"
    ]
    if report["license_unreviewed"] != license_unreviewed:
        report["license_unreviewed"] = license_unreviewed
        report_raw = json.dumps(report, sort_keys=True, separators=(",", ":")).encode()
        report_path.write_bytes(report_raw)
        if public_files is not None:
            public_files["metadata/audit-report.json"] = report_raw
        next(item for item in record["files"] if item["path"] == "metadata/audit-report.json")["sha256"] = sha(report_raw)
    raw = json.dumps(record, ensure_ascii=False, indent=2).encode() + b"\n"
    (root / "metadata/supply.json").write_bytes(raw)
    inputs = {"metadata/supply.json": raw}
    inputs.update({item["path"]: (root / item["path"]).read_bytes() for item in record["files"]})
    checksums = "".join(f"{sha(data)}  {path}\n" for path, data in sorted(inputs.items()))
    (root / "SHA256SUMS").write_text(checksums, encoding="ascii")
    return raw


def write_supply_fixture(module, root: Path):
    pins = module.read_env_pins(pin_env())
    public_files = {}
    file_rows = []

    def add_file(path, data, role):
        public_files[path] = data
        file_rows.append({"path": path, "sha256": sha(data), "role": role})

    components = []
    images = []
    for name, pin in pins["images"].items():
        index_raw, child_raw, config_raw = image_fixture(name)
        layers = json.loads(child_raw)["layers"]
        images.append({
            "name": name, "version": pin["version"], "platform": "linux/amd64",
            "index_digest": pin["index_digest"], "child_digest": "sha256:" + sha(child_raw),
            "config_digest": "sha256:" + sha(config_raw), "manifest_sha256": sha(child_raw),
            "layers": layers,
        })
        add_file(f"metadata/{name}-index.json", index_raw, "public_manifest")
        add_file(f"metadata/{name}-child.json", child_raw, "public_manifest")
        add_file(f"metadata/{name}-config.json", config_raw, "public_manifest")
        component = f"synthetic-{name}-component"
        legal_path = f"legal/image/{name}/LICENSE.txt"
        legal = b"SPDX-License-Identifier: Apache-2.0\n"
        add_file(legal_path, legal, "license")
        notice_path = f"notice/image/{name}/NOTICE.txt"
        notice = b"Synthetic notice for contract tests.\n"
        add_file(notice_path, notice, "notice")
        components.append({
            "supply": "pocket-id" if name == "pocket-id" else "playwright-image", "name": component, "version": "1.0",
            "purl": f"pkg:generic/{component}@1.0", "license_expression": "Apache-2.0",
            "license_files": [{"path": legal_path, "sha256": sha(legal)}],
            "notice_files": [{"path": notice_path, "sha256": sha(notice)}], "scope": "synthetic_hosted_CI_only_not_product", "decision": "policy_allowed",
            "decision_reference": "synthetic fixture",
        })
        add_file(f"sbom/{name}.spdx.json", json.dumps(sbom_fixture(name)).encode(), "sbom")
    packages = []
    for name, pin in pins["npm"].items():
        legal_path = f"legal/npm/{name}/LICENSE.txt"
        legal = b"SPDX-License-Identifier: Apache-2.0\n"
        add_file(legal_path, legal, "license")
        tarball = npm_fixture(name)
        packages.append({
            "name": name, "version": pin["version"], "url": pin["tarball"],
            "sha256": sha(tarball), "integrity": sri(tarball),
            "legal_members": [{"path": legal_path, "sha256": sha(legal)}],
        })
        components.append({
            "supply": "playwright-npm" if name == "playwright" else "playwright-core-npm",
            "name": name, "version": pin["version"], "purl": f"pkg:npm/{name}@{pin['version']}",
            "license_expression": "Apache-2.0", "license_files": [{"path": legal_path, "sha256": sha(legal)}],
            "notice_files": [], "scope": "synthetic_hosted_CI_only_not_product", "decision": "policy_allowed",
            "decision_reference": "synthetic fixture",
        })
    npm_by_name = {package["name"]: package for package in packages}
    playwright, core = npm_by_name["playwright"], npm_by_name["playwright-core"]
    lock = {"name": "identity-realidp-supply", "lockfileVersion": 3, "requires": True, "packages": {"": {},
        "node_modules/playwright": {"version": playwright["version"], "resolved": playwright["url"], "integrity": playwright["integrity"], "dependencies": {"playwright-core": core["version"]}},
        "node_modules/playwright-core": {"version": core["version"], "resolved": core["url"], "integrity": core["integrity"]},
    }}
    add_file("metadata/package-lock.json", json.dumps(lock, separators=(",", ":")).encode(), "lock")
    absent = [{"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]} for item in components if not item["notice_files"]]
    report = {"scanner_version": "v1.57.2", "unresolved_count": 0, "license_absent": [], "notice_absent": absent, "license_unreviewed": [], "scan_scope": "squashed"}
    add_file("metadata/audit-report.json", json.dumps(report, separators=(",", ":")).encode(), "audit_report")
    record = {
        "schema_version": 1, "checkout_oid": "c" * 40,
        "images": images, "npm": packages, "components": components, "files": file_rows,
        "audit": {"status": "pass", "unresolved_count": 0, "scan_scope": "squashed", "scanner_version": "v1.57.2"},
    }
    for path, data in public_files.items():
        target = root / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
    refresh_supply_fixture(root, record)
    return record, public_files


def valid_supply_fixture(module, root: Path):
    record, files = write_supply_fixture(module, root)
    raw = (root / "metadata/supply.json").read_bytes()
    module.validate_supply(raw, files, module.read_env_pins(pin_env()))
    return record, files, raw


def rewrite_supply_fixture(root: Path, record: dict, files: dict[str, bytes], path: str, data: bytes):
    changed_record = json.loads(json.dumps(record))
    changed_files = dict(files)
    changed_files[path] = data
    (root / path).write_bytes(data)
    next(item for item in changed_record["files"] if item["path"] == path)["sha256"] = sha(data)
    manifest = refresh_supply_fixture(root, changed_record, changed_files)
    return changed_record, changed_files, manifest


class IdentitySupplyContractTests(unittest.TestCase):
    # Why/Risk/Contract: only the fixed docker/syft argv on digest-pinned images from the two known
    # sources may reach a subprocess; a mutable tag, another source or any extra argument must not.
    def test_subprocess_reaches_only_fixed_digest_pinned_argv(self):
        module = load_supply_module()
        image = "ghcr.io/pocket-id/pocket-id@sha256:" + "a" * 64
        with tempfile.TemporaryDirectory() as directory:
            private_root = Path(directory) / "identity-realidp-ab_1"
            container = f"identity-realidp-{private_root.name}-pocket-id"
            create = ("docker", "create", "--name", container, "--network", "none", "--read-only", "--entrypoint", "/__identity_never_started__")
            syft = ("/usr/bin/syft", "scan", f"docker-archive:{private_root / 'pocket-id.tar'}", "-o", f"spdx-json={private_root / 'pocket-id.spdx.json'}")
            allowed = (
                ("docker", "pull", "--platform", "linux/amd64", image),
                ("docker", "save", "--output", str(private_root / "pocket-id.tar"), image),
                (*create, image),
                ("docker", "cp", f"{container}:/", str(private_root / "pocket-id-root")),
                ("docker", "rm", container),
                ("docker", "ps", "-aq", "--filter", f"name={container}"),
                syft,
            )
            denied = {
                "docker start": ("docker", "start", container),
                "docker run": ("docker", "run", "--network", "none", image),
                "docker exec": ("docker", "exec", container, "node", "-e", "process.exit(0)"),
                "node entrypoint": (*create[:-1], "/usr/local/bin/node", image),
                "browser entrypoint": (*create[:-1], "/usr/bin/chromium", image),
                "mutable tag": ("docker", "pull", "--platform", "linux/amd64", "ghcr.io/pocket-id/pocket-id:v3.0.0"),
                "other source": ("docker", "pull", "--platform", "linux/amd64", "docker.io/library/alpine@sha256:" + "a" * 64),
                "extra argument": (*allowed[0], "--privileged"),
                "missing image": create,
                "other syft binary": ("/tmp/syft", *syft[1:]),
            }
            with patch.object(module.shutil, "which", return_value="/usr/bin/syft"), \
                 patch.object(module.subprocess, "run", return_value=subprocess.CompletedProcess((), 0, b"", b"")) as process:
                for argv in allowed:
                    module._run(argv, private_root, {})
                self.assertEqual(process.call_count, len(allowed))
                for label, argv in denied.items():
                    with self.subTest(label=label), self.assertRaises(module.GateFailure) as error:
                        module._run(argv, private_root, {})
                    self.assertEqual((error.exception.code, error.exception.owner), (69, "supply_argv_exact"))
                    if label in {"docker start", "docker run", "docker exec", "node entrypoint", "browser entrypoint"}:
                        mark_selector(("SUP-021_no_start_audit_entrypoint_guard", label))
                self.assertEqual(process.call_count, len(allowed))

    # Why/Risk/Invariant: a pin that is not a digest-pinned image from a known source, or a malformed
    # npm pin, must stop before any network or process effect.
    def test_main_rejects_unpinned_or_unknown_pins_before_any_effect(self):
        module = load_supply_module()
        pins = module.read_env_pins(VALID_ENV)
        self.assertEqual(pins["images"]["pocket-id"]["index_digest"], "sha256:" + sha(image_fixture("pocket-id")[0]))
        digest = "@sha256:" + "a" * 64
        changes = {
            "tag only": {"IDENTITY_POCKET_ID_IMAGE": "ghcr.io/pocket-id/pocket-id:v3.0.0"},
            "digest without tag": {"IDENTITY_POCKET_ID_IMAGE": "ghcr.io/pocket-id/pocket-id" + digest},
            "short digest": {"IDENTITY_POCKET_ID_IMAGE": "ghcr.io/pocket-id/pocket-id:v1@sha256:" + "a" * 63},
            "uppercase digest": {"IDENTITY_PLAYWRIGHT_IMAGE": "mcr.microsoft.com/playwright:v1@sha256:" + "A" * 64},
            "other repository": {"IDENTITY_POCKET_ID_IMAGE": "ghcr.io/goauthentik/server:v1" + digest},
            "other registry": {"IDENTITY_PLAYWRIGHT_IMAGE": "docker.io/playwright:v1" + digest},
            "missing image": {"IDENTITY_PLAYWRIGHT_IMAGE": None},
            "npm version is a tag": {"IDENTITY_PLAYWRIGHT_NPM_VERSION": "latest"},
        }
        for label, change in changes.items():
            env = {key: value for key, value in (VALID_ENV | change).items() if value is not None}
            with self.subTest(label=label), patch.dict(module.os.environ, env, clear=True), \
                 patch.object(module, "urlopen") as network, patch.object(module.subprocess, "run") as process, \
                 patch("sys.stderr", new=io.StringIO()):
                self.assertEqual(module.main(["supply"]), 65)
            network.assert_not_called()
            process.assert_not_called()

        stderr = io.StringIO()
        with patch.dict(module.os.environ, VALID_ENV, clear=True), \
             patch.object(module, "run_supply", side_effect=ValueError("must not expose a message")), \
             patch("sys.stderr", new=stderr):
            self.assertEqual(module.main(["supply"]), 69)
        self.assertRegex(stderr.getvalue(), r"value_error_location=\w+:\d+")
        self.assertNotIn("must not expose a message", stderr.getvalue())

    # Why/Risk/Contract: the producer must keep fixed argv and GHCR pull-only auth; leaking bearer auth on redirect or requesting write scope would widen CI authority.
    def test_run_supply_uses_fixed_argv_and_produces_verifiable_evidence(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        served = {}
        for name, base in (("pocket-id", "https://ghcr.io/v2/pocket-id/pocket-id"), ("playwright", "https://mcr.microsoft.com/v2/playwright")):
            index_raw, child_raw, config_raw = image_fixture(name)
            served[f"{base}/manifests/sha256:{sha(index_raw)}"] = index_raw
            served[f"{base}/manifests/sha256:{sha(child_raw)}"] = child_raw
            served[f"{base}/blobs/sha256:{sha(config_raw)}"] = config_raw
        for name in ("playwright", "playwright-core"):
            tarball = npm_fixture(name)
            served[f"https://registry.npmjs.org/{name}/{NPM_VERSION}"] = npm_metadata_fixture(name, sri(tarball))
            served[f"https://registry.npmjs.org/{name}/-/{name}-{NPM_VERSION}.tgz"] = tarball

        def fake_urlopen(request, timeout):
            if request.full_url.startswith("https://ghcr.io/token?"):
                self.assertEqual(request.full_url, "https://ghcr.io/token?service=ghcr.io&scope=repository%3Apocket-id%2Fpocket-id%3Apull")
                return io.BytesIO(b'{"token":"synthetic-anonymous-pull-token"}')
            if request.full_url.startswith("https://ghcr.io/v2/"):
                self.assertEqual(request.get_header("Authorization"), "Bearer synthetic-anonymous-pull-token")
                self.assertNotIn("Authorization", request.headers)
            return io.BytesIO(served[request.full_url])

        def fake_run(argv, **kwargs):
            if argv[:2] == ("docker", "save"):
                Path(argv[3]).write_bytes(b"synthetic image archive")
            elif argv[:2] == ("docker", "cp"):
                rootfs = Path(argv[3])
                if rootfs.name != "pocket-id-root":
                    legal = rootfs / f"usr/share/doc/synthetic-{rootfs.name.removesuffix('-root')}-component/copyright"
                    legal.parent.mkdir(parents=True)
                    legal.write_bytes(b"Apache license")
            elif argv[1] == "scan":
                sbom_path = Path(argv[-1].removeprefix("spdx-json="))
                sbom = sbom_fixture(sbom_path.name.removesuffix(".spdx.json"))
                if sbom_path.name == "pocket-id.spdx.json":
                    sbom["packages"][0]["licenseConcluded"] = "MPL-2.0"
                sbom_path.write_bytes(json.dumps(sbom).encode())
            return subprocess.CompletedProcess(argv, 0, b"", b"")

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "checkout"
            root.mkdir()
            with patch.object(module, "urlopen", side_effect=fake_urlopen), patch.object(module.subprocess, "run", side_effect=fake_run), \
                 patch.object(module.shutil, "which", return_value="/usr/bin/syft"):
                self.assertEqual(module.run_supply(pins, "c" * 40, root), 0)
            evidence = Path(directory) / "evidence"
            with tarfile.open(root / ".ci-evidence/identity-realidp-supply/supply-evidence.tar") as archive:
                archive.extractall(evidence)
            record = module.verify_supply_root(evidence, pins)
            self.assertEqual((record["audit"]["status"], record["checkout_oid"]), ("pass", "c" * 40))
            self.assertEqual(record["audit"]["scan_scope"], "squashed")
            report = json.loads((evidence / "metadata/audit-report.json").read_bytes())
            package = sbom_fixture("pocket-id")["packages"][0]
            self.assertEqual(report["license_absent"], [{
                "supply": "pocket-id", "name": package["name"], "version": package["versionInfo"],
                "purl": package["externalRefs"][0]["referenceLocator"],
            }])
            self.assertEqual(report["license_unreviewed"], [{
                "name": package["name"], "version": package["versionInfo"],
                "purl": package["externalRefs"][0]["referenceLocator"], "license_expression": "MPL-2.0",
            }])
            self.assertEqual(next(item for item in record["components"] if item["name"] == package["name"])["decision"], "unreviewed")
            self.assertNotIn("complete_layer_coverage", record["audit"])
            self.assertEqual(
                {package["name"]: package["integrity"] for package in record["npm"]},
                {name: sri(npm_fixture(name)) for name in pins["npm"]},
            )

            name = "playwright"
            served[f"https://registry.npmjs.org/{name}/{NPM_VERSION}"] = npm_metadata_fixture(
                name, sri(npm_fixture(name) + b"registry mismatch"),
            )
            mismatch_root = Path(directory) / "mismatch-checkout"
            mismatch_root.mkdir()
            with patch.object(module, "urlopen", side_effect=fake_urlopen), \
                 patch.object(module.subprocess, "run") as process, \
                 patch.object(module.shutil, "which", return_value="/usr/bin/syft"):
                with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA512"):
                    module.run_supply(pins, "c" * 40, mismatch_root)
            process.assert_not_called()

    # Why/Risk/Contract: embedded duplicate keys and noncanonical encodings must not change which
    # supply record the verifier accepts.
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

    # Why/Risk/Contract: a selector omitted from the runner could leave an untested gate while the
    # aggregate suite still passes.
    def test_selector_coverage_rejects_missing_duplicate_and_extra(self):
        expected = (("SUP-001", "single"), ("SUP-002", "single"))
        self.assertEqual(_selector_coverage_error(expected, expected), "")
        self.assertIn("missing", _selector_coverage_error(expected, expected[:1]))
        self.assertIn("duplicate", _selector_coverage_error(expected, expected + expected[:1]))
        self.assertIn("unexpected", _selector_coverage_error(expected, expected + (("REL-001", "single"),)))
        self.assertIsNotNone(_selector_coverage_error(expected, ()))

    # Why/Risk/Contract: a selected image child must be a unique member of its accepted index.
    def test_registry_rejects_index_child_mismatch(self):
        module = load_supply_module()
        index, child, config = (json.loads(raw) for raw in image_fixture("pocket-id"))
        child["layers"][0]["mediaType"] = "application/vnd.oci.image.layer.v1.tar+gzip"
        self.assertEqual(
            module.validate_registry(index, child, config),
            [{"digest": child["layers"][0]["digest"], "size": child["layers"][0]["size"]}],
        )
        index["manifests"].clear()
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_INDEX_CHILD") as mismatch:
            module.validate_registry(index, child, config)
        self.assertEqual(str(mismatch.exception), "E_SUPPLY_MISMATCH_INDEX_CHILD")
        mark_selector(("SUP-013_index_child_mismatch", "single"))

    # Why/Risk/Contract: an index without a membership field must be rejected.
    def test_registry_rejects_missing_index_memberships(self):
        module = load_supply_module()
        index, child, config = (json.loads(raw) for raw in image_fixture("pocket-id"))
        module.validate_registry(index, child, config)
        del index["manifests"]
        with self.assertRaises(module.EvidenceError):
            module.validate_registry(index, child, config)

    # Why/Risk/Contract: a config architecture mismatch must not return layers.
    def test_registry_rejects_config_platform_mismatch(self):
        module = load_supply_module()
        index, child, config = (json.loads(raw) for raw in image_fixture("pocket-id"))
        self.assertEqual(module.validate_registry(index, child, config), child["layers"])
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_CONFIG_PLATFORM") as mismatch:
            module.validate_registry(index, child, {"os": "linux", "architecture": "arm64"})
        self.assertEqual(str(mismatch.exception), "E_SUPPLY_MISMATCH_CONFIG_PLATFORM")
        mark_selector(("SUP-014_config_platform_mismatch", "single"))

    # Why/Risk/Contract: an absent parsed architecture must not inherit the host platform.
    def test_registry_rejects_missing_config_architecture(self):
        module = load_supply_module()
        index, child, config = (json.loads(raw) for raw in image_fixture("pocket-id"))
        module.validate_registry(index, child, config)
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_CONFIG_PLATFORM"):
            module.validate_registry(index, child, {"os": "linux"})

    # Why/Risk/Contract: consumers must verify actual bytes, and the child and config must be the ones
    # the pinned index and the child manifest name, not registry labels or caller-supplied flags.
    def test_blob_and_registry_relationships_are_verified(self):
        module = load_supply_module()
        content = b"synthetic supply oracle baseline\n"
        sha256 = sha(content)
        sha512 = sri(content)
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
            module.verify_blob(layer_bytes[:-1] + b"!", sha(layer_bytes), "sha256")
        mark_selector(("SUP-015_layer_blob_hash_mismatch", "single"))
        index_raw, child_raw, config_raw = image_fixture("pocket-id")
        index_digest = "sha256:" + sha(index_raw)
        child_digest, config_digest, layers = module.validate_image_metadata(index_raw, child_raw, config_raw, index_digest)
        self.assertEqual((child_digest, config_digest, layers), ("sha256:" + sha(child_raw), "sha256:" + sha(config_raw), json.loads(child_raw)["layers"]))
        for label, swapped in (("index", (index_raw + b" ", child_raw, config_raw)), ("child", (index_raw, child_raw + b" ", config_raw)), ("config", (index_raw, child_raw, config_raw + b" "))):
            with self.subTest(swapped=label), self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA256"):
                module.validate_image_metadata(*swapped, index_digest)
        self.assertTrue(module._image_has_no_declared_volumes({"config": {"Volumes": None}}))
        self.assertFalse(module._image_has_no_declared_volumes({"config": {"Volumes": {"/data": {}}}}))

    # Why/Risk/Contract: available license evidence must remain attached, while an absent full text is reported rather than hiding the SBOM component.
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
                    "licenseConcluded": "MPL-2.0",
                    "externalRefs": [{"referenceType": "purl", "referenceLocator": "pkg:deb/ubuntu/libexample@1.0"}],
                }],
            }
            components, files = module._syft_component_evidence("pocket-id", "pocket-id", json.dumps(sbom).encode(), rootfs)
            self.assertEqual(len(components), 1)
            self.assertEqual(components[0]["decision"], "unreviewed")
            self.assertEqual(components[0]["license_files"][0]["path"], "legal/image/pocket-id/usr/share/doc/libexample/copyright")
            self.assertEqual(files[components[0]["license_files"][0]["path"]], b"Apache license")
            legal.unlink()
            outside_license = rootfs.parent / "synthetic-outside-license"
            outside_license.write_bytes(b"Apache license")
            legal.symlink_to(outside_license)
            missing_components, missing_files = module._syft_component_evidence(
                "pocket-id", "pocket-id", json.dumps(sbom).encode(), rootfs,
            )
            self.assertEqual(missing_components[0]["license_files"], [])
            self.assertEqual(missing_files, {})

    # Why/Risk/Contract: the fetched tarball's SHA-512 must match registry metadata's `dist.integrity` before its legal members enter evidence.
    def test_npm_package_evidence_extracts_members_from_registry_integrity_checked_tarball(self):
        module = load_supply_module()
        pinned = module.read_env_pins(pin_env())["npm"]["playwright"]
        package_json = json.dumps({"name": "playwright", "version": NPM_VERSION, "license": "Apache-2.0"}).encode()
        archive_raw = io.BytesIO()
        with tarfile.open(fileobj=archive_raw, mode="w:gz") as archive:
            for name, data in (("package/package.json", package_json), ("package/LICENSE", b"Apache license"), ("package/NOTICE.txt", b"Third-party notices")):
                member = tarfile.TarInfo(name)
                member.size = len(data)
                archive.addfile(member, io.BytesIO(data))
        metadata, members = module._npm_package_evidence("playwright", archive_raw.getvalue(), pinned)
        self.assertEqual((metadata["name"], metadata["version"], metadata["license"]), ("playwright", NPM_VERSION, "Apache-2.0"))
        self.assertEqual(members, [
            ("legal/npm/playwright/LICENSE", "license", b"Apache license"),
            ("notice/npm/playwright/NOTICE.txt", "notice", b"Third-party notices"),
        ])

    # Why/Risk/Contract: the production CLI must enter its pinned supply transport by digest, and a
    # transport failure or tampered bytes must not start a controlled process.
    def test_main_supply_reaches_transport_and_stops_before_process_on_io_failure(self):
        module = load_supply_module()
        with patch.dict(module.os.environ, VALID_ENV, clear=True), patch("sys.stderr", new=io.StringIO()):
            def fail_manifest(request, timeout):
                if "/token?" in request.full_url:
                    return io.BytesIO(b'{"token":"synthetic-anonymous-pull-token"}')
                raise OSError("synthetic registry transport failure")

            with patch.object(module, "urlopen", side_effect=fail_manifest) as read, \
                 patch.object(module.subprocess, "run") as run:
                self.assertEqual(module.main(["supply"]), 69)
            read.assert_called()
            self.assertTrue(read.call_args_list[-1].args[0].full_url.endswith(VALID_ENV["IDENTITY_POCKET_ID_IMAGE"].rsplit("@", 1)[1]))
            run.assert_not_called()

            def return_tampered_manifest(request, timeout):
                if "/token?" in request.full_url:
                    return io.BytesIO(b'{"token":"synthetic-anonymous-pull-token"}')
                return io.BytesIO(b"tampered pinned manifest")

            with patch.object(module, "urlopen", side_effect=return_tampered_manifest) as read_bad, \
                 patch.object(module.subprocess, "run") as run_bad:
                self.assertEqual(module.main(["supply"]), 69)
            read_bad.assert_called()
            self.assertTrue(read_bad.call_args_list[-1].args[0].full_url.endswith(VALID_ENV["IDENTITY_POCKET_ID_IMAGE"].rsplit("@", 1)[1]))
            run_bad.assert_not_called()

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
                archive.addfile(member, io.BytesIO(data))
            tree = {"supply-evidence.tar": artifact}
            cleanup = lambda: {"containers": [], "volumes": [], "private_root_exists": False}
            result = module.release_artifact(tree, {"stdout": b""}, [b"\xffsecret"], cleanup)
            self.assertEqual(result, [".ci-evidence/identity-realidp-supply/supply-evidence.tar"])
            raw_env_canary = b"SUP024_SYNTHETIC_PRIVATE_ENV_CANARY"
            with self.assertRaisesRegex(ValueError, "E_CANARY_DETECTED"):
                module.release_artifact(tree, {"env": raw_env_canary}, [raw_env_canary], cleanup)
            mark_selector(("SUP-024_no_raw_env_or_inspect", "raw env buffer"))
            inspect_canary = b"SUP024_SYNTHETIC_INSPECT_CANARY"
            inspect_document = json.dumps({"Config": {"Env": ["TOKEN=" + inspect_canary.decode()]}, "State": {"Running": False}}).encode()
            with self.assertRaisesRegex(ValueError, "E_CANARY_DETECTED"):
                module.release_artifact(tree, {"docker-inspect": inspect_document}, [inspect_canary], cleanup)
            mark_selector(("SUP-024_no_raw_env_or_inspect", "full inspect document"))
            with self.assertRaisesRegex(ValueError, "E_CANARY_DETECTED"):
                module.release_artifact(tree, {"stderr": b"%FFsecret"}, [b"\xffsecret"], cleanup)
            with self.assertRaises(module.GateFailure):
                module.release_artifact(tree, {}, [b"x"], lambda: {"containers": ["left"], "volumes": [], "private_root_exists": False})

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
                module.release_artifact({"supply-evidence.tar": artifact}, {}, [b"SUP024_OMISSION_CANARY_NOT_PRESENT"], cleanup),
                [".ci-evidence/identity-realidp-supply/supply-evidence.tar"],
            )
            with self.assertRaises(module.GateFailure) as denied:
                module.release_artifact({}, {}, [b"synthetic"], cleanup)
            self.assertEqual(denied.exception.owner, "artifact_allowlist")

    # Why/Risk/Contract: negative supply records cannot be treated as pass
    # evidence merely because the file set and digest syntax are valid.
    def test_supply_manifest_requires_closed_legal_file_references(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files = write_supply_fixture(module, root)
            baseline_files = dict(files)
            raw = (root / "metadata/supply.json").read_bytes()
            self.assertEqual(module.validate_supply(raw, files, pins)["audit"]["status"], "pass")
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
                        item["sha256"] = sha(changed_lock_raw)
                changed_manifest = refresh_supply_fixture(root, changed_record)
                with self.subTest(variant=variant), self.assertRaisesRegex(ValueError, "E_LOCK_CLOSURE"):
                    module.validate_supply(changed_manifest, files_with_lock, pins)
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
                    item["sha256"] = sha(missing_files[sbom_path])
            missing_raw = refresh_supply_fixture(root, missing_mapping)
            with self.assertRaisesRegex(ValueError, "E_INVENTORY_MISMATCH"):
                module.validate_supply(missing_raw, missing_files, pins)
            mark_selector(("SUP-018_SBOM_incomplete_coverage_block", "single"))
            (root / sbom_path).write_bytes(baseline_files[sbom_path])
            missing = dict(baseline_files)
            missing.pop(record["components"][0]["license_files"][0]["path"])
            with self.assertRaises(module.GateFailure) as missing_error:
                module.validate_supply(raw, missing, pins)
            self.assertEqual(missing_error.exception.owner, "supply_file_closure")
            mark_selector(("SUP-016_missing_license_or_notice", "remove referenced LICENSE"))
            missing_notice = dict(baseline_files)
            missing_notice.pop(record["components"][0]["notice_files"][0]["path"])
            with self.assertRaises(module.GateFailure) as notice_error:
                module.validate_supply(raw, missing_notice, pins)
            self.assertEqual(notice_error.exception.owner, "supply_file_closure")
            mark_selector(("SUP-016_missing_license_or_notice", "remove referenced NOTICE"))
            record["audit"]["scan_scope"] = "all_layers"
            blocked = json.dumps(record, ensure_ascii=False, indent=2).encode() + b"\n"
            with self.assertRaises(module.EvidenceError):
                module.validate_supply(blocked, files, pins)

    # Why/Risk/Contract: a supply member must remain inside the verified root,
    # and a symlink must not redirect validated bytes outside that root.
    def test_supply_paths_reject_absolute_and_symlink_targets(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "verified-supply"
            root.mkdir()
            record, files, _ = valid_supply_fixture(module, root)
            original_path = record["components"][0]["license_files"][0]["path"]
            unusual_path = "legal/image/pocket-id/LICENSE @vendor.txt"
            data = files.pop(original_path)
            files[unusual_path] = data
            (root / original_path).unlink()
            target = root / unusual_path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
            record["components"][0]["license_files"][0]["path"] = unusual_path
            for item in record["files"]:
                if item["path"] == original_path:
                    item["path"] = unusual_path
            manifest = refresh_supply_fixture(root, record)
            self.assertEqual(module.validate_supply(manifest, files, pins)["audit"]["status"], "pass")
            posix_absolute = str(root / "synthetic-outside-public-file")
            with self.assertRaises(module.GateFailure) as denied:
                module._safe_relative_path(posix_absolute, "supply_file_path")
            self.assertEqual(denied.exception.owner, "supply_file_path")
            with self.assertRaises(module.GateFailure) as drive_absolute:
                module._safe_relative_path("C:/synthetic-outside-public-file", "supply_file_path")
            self.assertEqual(drive_absolute.exception.owner, "supply_file_path")
            mark_selector(("SUP-020_outside_or_symlink_artifact_reject", "absolute outside path"))
            self.assertEqual(module.verify_supply_root(root, pins)["audit"]["status"], "pass")
            outside_root = root.parent / "synthetic-outside-supply"
            root.rename(outside_root)
            symlink_root = root.parent / "synthetic-supply-link"
            symlink_root.symlink_to(outside_root, target_is_directory=True)
            with self.assertRaises(module.GateFailure) as symlink:
                module.verify_supply_root(symlink_root, pins)
            self.assertEqual(symlink.exception.owner, "verify_root")
            mark_selector(("SUP-020_outside_or_symlink_artifact_reject", "symlink"))

    # Why/Risk/Contract: the documented offline verify entrypoint must reach
    # the same supply gate and reject unsupported scan scope.
    def test_main_verify_supply_routes_to_validator_and_rejects_unsupported_scope(self):
        module = load_supply_module()
        with tempfile.TemporaryDirectory() as directory, patch.dict(module.os.environ, pin_env(), clear=True):
            root = Path(directory)
            record, _ = write_supply_fixture(module, root)
            args = ["verify", "--root", str(root)]
            self.assertEqual(module.main(args), 0)
            record["audit"]["scan_scope"] = "all_layers"
            refresh_supply_fixture(root, record)
            with patch("sys.stderr", new=io.StringIO()) as stderr:
                self.assertEqual(module.main(args), 65)
            diagnostics = stderr.getvalue().splitlines()
            self.assertEqual(diagnostics[:2], ["E_INPUT_INVALID", "evidence_error_code=E_SCHEMA"])
            self.assertTrue(diagnostics[2].startswith("evidence_error_location=validate_supply_manifest:"))
            record["audit"]["scan_scope"] = "squashed"
            sbom_path = root / "sbom/pocket-id.spdx.json"
            sbom = json.loads(sbom_path.read_bytes())
            sbom["packages"] = []
            sbom_path.write_bytes(json.dumps(sbom).encode())
            for item in record["files"]:
                if item["path"] == "sbom/pocket-id.spdx.json":
                    item["sha256"] = sha(sbom_path.read_bytes())
            refresh_supply_fixture(root, record)
            self.assertEqual(module.main(args), 69)

    # Why/Risk/Contract: a changed tarball must not be consumed under its prior SHA-256.
    def test_blob_rejects_tarball_sha256_mismatch(self):
        module = load_supply_module()
        content = b"synthetic npm tarball bytes\n"
        digest = sha(content)
        self.assertEqual(module.verify_blob(content, digest, "sha256"), digest)
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA256"):
            module.verify_blob(content + b"tampered\n", digest, "sha256")

    # Why/Risk/Contract: npm integrity is an independent byte check, not a duplicate SHA-256 label.
    def test_blob_rejects_sha512_integrity_mismatch(self):
        module = load_supply_module()
        content = b"synthetic npm integrity bytes\n"
        self.assertEqual(module.verify_blob(content, sri(content), "sha512"), sri(content))
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA512"):
            module.verify_blob(content, sri(content + b"x"), "sha512")

    # Why/Risk/Contract: absence of either expected digest must not disable blob verification.
    def test_blob_rejects_missing_expected_digest(self):
        module = load_supply_module()
        content = b"synthetic digest omission oracle\n"
        module.verify_blob(content, sha(content), "sha256")
        module.verify_blob(content, sri(content), "sha512")
        with self.assertRaises(module.EvidenceError):
            module.verify_blob(content, "", "sha256")
        with self.assertRaises(module.EvidenceError):
            module.verify_blob(content, "", "sha512")

    # Why/Risk/Contract: layer bytes must match their independent digest before use.
    def test_blob_rejects_layer_sha256_mismatch(self):
        module = load_supply_module()
        layer = b"synthetic local image layer bytes\n"
        self.assertEqual(module.verify_blob(layer, sha(layer), "sha256"), sha(layer))
        with self.assertRaisesRegex(ValueError, "E_SUPPLY_MISMATCH_SHA256"):
            module.verify_blob(layer + b"tampered", sha(layer), "sha256")

    # Why/Risk/Contract: npm closure rejects a well-formed extra package node.
    def test_lock_closure_rejects_extra_package(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            lock_path = "metadata/package-lock.json"
            changed_lock = json.loads(files[lock_path])
            changed_lock["packages"]["node_modules/x"] = changed_lock["packages"]["node_modules/playwright-core"].copy()
            _, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, lock_path, json.dumps(changed_lock, separators=(",", ":")).encode())
            with self.assertRaisesRegex(ValueError, "E_LOCK_CLOSURE"):
                module.validate_supply(changed_raw, changed_files, pins)

    # Why/Risk/Contract: removing a required npm lock node must not shrink the pinned closure.
    def test_lock_closure_rejects_missing_playwright_core(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            lock_path = "metadata/package-lock.json"
            changed_lock = json.loads(files[lock_path])
            changed_lock["packages"].pop("node_modules/playwright-core")
            _, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, lock_path, json.dumps(changed_lock, separators=(",", ":")).encode())
            with self.assertRaisesRegex(ValueError, "E_LOCK_CLOSURE"):
                module.validate_supply(changed_raw, changed_files, pins)

    # Why/Risk/Contract: a referenced LICENSE cannot disappear from the closed evidence set.
    def test_supply_rejects_missing_license_reference(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            target = record["components"][0]["license_files"][0]["path"]
            changed_record = json.loads(json.dumps(record))
            changed_record["files"] = [item for item in changed_record["files"] if item["path"] != target]
            changed_files = dict(files)
            changed_files.pop(target)
            changed_raw = refresh_supply_fixture(root, changed_record)
            with self.assertRaisesRegex(ValueError, "E_EVIDENCE_REFERENCE"):
                module.validate_supply(changed_raw, changed_files, pins)

    # Why/Risk/Contract: a referenced NOTICE cannot disappear from the closed evidence set.
    def test_supply_rejects_missing_notice_reference(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            target = record["components"][0]["notice_files"][0]["path"]
            changed_record = json.loads(json.dumps(record))
            changed_record["files"] = [item for item in changed_record["files"] if item["path"] != target]
            changed_files = dict(files)
            changed_files.pop(target)
            changed_raw = refresh_supply_fixture(root, changed_record)
            with self.assertRaisesRegex(ValueError, "E_EVIDENCE_REFERENCE"):
                module.validate_supply(changed_raw, changed_files, pins)

    # Why/Risk/Contract: malformed expressions must not be mislabeled as policy-allowed evidence.
    def test_supply_rejects_missing_license_expression(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            for expression in ("", "MIT OR AND Apache-2.0", "MIT\u00a0OR\u00a0Apache-2.0", "MIT WITH Apache-2.0", "MIT and MPL-2.0", "Not-A-Real-SPDX-License"):
                with self.subTest(expression=expression):
                    record["components"][0]["license_expression"] = expression
                    raw = refresh_supply_fixture(root, record)
                    with self.assertRaisesRegex(ValueError, "E_LICENSE_UNRESOLVED"):
                        module.validate_supply(raw, files, pins)

    # Why/Risk/Contract: unasserted SPDX values must remain visible without being mistaken for approval.
    def test_supply_records_unasserted_license(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            sbom_path = "sbom/pocket-id.spdx.json"
            for expression in ("NONE", "NOASSERTION"):
                with self.subTest(expression=expression):
                    record["components"][0]["license_expression"] = expression
                    record["components"][0]["decision"] = "unreviewed"
                    sbom = json.loads(files[sbom_path])
                    sbom["packages"][0]["licenseConcluded"] = expression
                    _, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, sbom_path, json.dumps(sbom).encode())
                    validated = module.validate_supply(changed_raw, changed_files, pins)
                    self.assertEqual(validated["components"][0]["license_expression"], expression)
                    self.assertEqual(validated["components"][0]["decision"], "unreviewed")
                    self.assertEqual(json.loads(changed_files["metadata/audit-report.json"])["license_unreviewed"], [{
                        "name": validated["components"][0]["name"], "version": "1.0",
                        "purl": validated["components"][0]["purl"], "license_expression": expression,
                    }])
                    mark_selector(("SUP-017_unreviewed_license_record", expression))

    # Why/Risk/Contract: a non-allowlisted SPDX expression must remain visible as unreviewed, not be misrepresented as approved.
    def test_supply_records_unreviewed_weak_copyleft(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            record["components"][0]["license_expression"] = "mpl-2.0 WITH classpath-exception-2.0"
            record["components"][0]["decision"] = "unreviewed"
            sbom_path = "sbom/pocket-id.spdx.json"
            sbom = json.loads(files[sbom_path])
            sbom["packages"][0]["licenseConcluded"] = "mpl-2.0 WITH classpath-exception-2.0"
            _, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, sbom_path, json.dumps(sbom).encode())
            validated = module.validate_supply(changed_raw, changed_files, pins)
            self.assertEqual(validated["components"][0]["decision"], "unreviewed")
            self.assertEqual(json.loads(changed_files["metadata/audit-report.json"])["license_unreviewed"], [{
                "name": validated["components"][0]["name"], "version": "1.0",
                "purl": validated["components"][0]["purl"], "license_expression": "mpl-2.0 WITH classpath-exception-2.0",
            }])
            mark_selector(("SUP-017_unreviewed_license_record", "weak-copyleft"))

    # Why/Risk/Contract: actual SBOM package mappings must reconcile before the supply record passes.
    def test_supply_rejects_unmapped_sbom_component(self):
        module = load_supply_module()
        pins = module.read_env_pins(pin_env())
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            record, files, _ = valid_supply_fixture(module, root)
            sbom_path = "sbom/pocket-id.spdx.json"
            sbom = json.loads(files[sbom_path])
            sbom["packages"][0]["externalRefs"][0]["referenceLocator"] = "pkg:generic/unmapped-component@1.0"
            _, changed_files, changed_raw = rewrite_supply_fixture(root, record, files, sbom_path, json.dumps(sbom).encode())
            with self.assertRaisesRegex(ValueError, "E_INVENTORY_MISMATCH"):
                module.validate_supply(changed_raw, changed_files, pins)


def run_suite() -> int:
    suite = unittest.defaultTestLoader.loadTestsFromModule(sys.modules[__name__])
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    coverage_error = _selector_coverage_error(EXPECTED_SELECTORS, EXECUTED)
    if coverage_error:
        print(f"E_SELECTOR_SET {coverage_error}", file=sys.stderr)
    if result.skipped or result.expectedFailures or result.unexpectedSuccesses or not result.wasSuccessful() or coverage_error:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(run_suite())
