import contextlib
import copy
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import licenses  # noqa: E402

FIXTURES = Path(__file__).resolve().parent / "fixtures"
MIT_TEXT = "MIT License\n\nCopyright (c) 2024 Example Authors\n\n(synthetic)"

FAKE_GO = """#!/bin/sh
case "$1" in
  version) printf '/x/go-licenses: go1.27.4\\n\\tpath\\tgithub.com/google/go-licenses/v2\\n\\tmod\\tgithub.com/google/go-licenses/v2\\t%s\\th1:x\\n' "$FAKE_DETECTOR_VERSION" ;;
  list) cat "$FAKE_DIR/modules.json" ;;
esac
"""
FAKE_TOOL = """#!/bin/sh
[ -n "$FAKE_TOOL_FAIL" ] && { echo boom >&2; exit 1; }
case "$*" in *--include_tests*) f=all ;; *) f=dist ;; esac
cat "$FAKE_DIR/$f.tsv"
[ -f "$FAKE_DIR/$f.err" ] && cat "$FAKE_DIR/$f.err" >&2
exit 0
"""


def cli(*argv):
    err = io.StringIO()
    with contextlib.redirect_stderr(err):
        code = licenses.main([str(a) for a in argv])
    return code, err.getvalue()


def fixture(name="valid-backend.json"):
    return json.loads((FIXTURES / name).read_text(encoding="utf-8"))


def validate(tmp, doc):
    path = Path(tmp) / "doc.json"
    path.write_text(json.dumps(doc), encoding="utf-8")
    return cli("validate", path)


def dep(doc, name):
    return next(d for d in doc["dependencies"] if d["name"] == name)


class FakeDetector:
    """Stands in for the external go / go-licenses executables (the I/O boundary), not for licenses.py."""

    def __init__(self, tmp, modules, dist, everything, dist_err="", all_err="", version="v2.0.1", fail=False):
        # modules: [(path, version, extra)]; rows: [(package, version, license name, license text or None)]
        root = Path(tmp)
        self.data, self.out = root / "data", root / "out.json"
        self.module_dir = root / "mod"
        for d in (self.data, root / "bin", root / "lic", self.module_dir):
            d.mkdir(exist_ok=True)
        (self.module_dir / "go.mod").write_text("module example.com/app\n", encoding="utf-8")
        for name, body in (("go", FAKE_GO), ("go-licenses", FAKE_TOOL)):
            (root / "bin" / name).write_text(body, encoding="utf-8")
            (root / "bin" / name).chmod(0o755)
        (self.data / "modules.json").write_text(
            "".join(json.dumps({"Path": p, "Version": v, **extra}, indent=1) + "\n" for p, v, extra in modules),
            encoding="utf-8",
        )
        self.count = 0
        for label, rows, err in (("dist", dist, dist_err), ("all", everything, all_err)):
            (self.data / f"{label}.tsv").write_text("".join(self.row(root, r) for r in rows), encoding="utf-8")
            (self.data / f"{label}.err").write_text(err, encoding="utf-8")
        self.env = {
            "PATH": f"{root / 'bin'}{os.pathsep}{os.environ['PATH']}",
            "FAKE_DIR": str(self.data),
            "FAKE_DETECTOR_VERSION": version,
            "FAKE_TOOL_FAIL": "1" if fail else "",
        }

    def row(self, root, row):
        pkg, version, name, text = row
        if text is None:
            return "\t".join([pkg, version, name, "Unknown", "Unknown"]) + "\n"
        self.count += 1
        path = root / "lic" / f"{self.count}"
        path.mkdir()
        (path / "LICENSE").write_text(text, encoding="utf-8")
        return "\t".join([pkg, version, name, "https://example.invalid", str(path / "LICENSE")]) + "\n"

    def build(self, *extra):
        with mock.patch.dict(os.environ, self.env):
            return cli(
                "build", "--module-dir", self.module_dir, "--package", "example.com/lib/a",
                "--component-name", "synthetic", "--component-version", "0", "--kind", "backend",
                "--out", self.out, *extra,
            )


APP = ("example.com/app", "", {"Main": True})
LIB = ("example.com/lib", "v1.0.0", {})


class LicenseCheckerTest(unittest.TestCase):
    def test_unacceptable_licenses_are_rejected_and_write_no_output(self):
        # Why: a GPL/unknown/expression/empty license must never reach a shipped notice file.
        # Risk: a rejected build still leaves an output file that a later step trusts.
        # Invariant: exit 1 and --out is not created; the same setup with MIT passes (control).
        for distributed in (True, False):  # GPL is rejected even when only tests use it
            for name in ("GPL-3.0", "MIT OR GPL-3.0", "", "Unknown"):
                with self.subTest(license=name, distributed=distributed), tempfile.TemporaryDirectory() as tmp:
                    row = ("example.com/lib/a", "v1.0.0", name, MIT_TEXT)
                    d = FakeDetector(tmp, [APP, LIB], [row] if distributed else [], [row])
                    self.assertEqual(d.build()[0], 1)
                    self.assertFalse(d.out.exists())
        with tempfile.TemporaryDirectory() as tmp:
            row = ("example.com/lib/a", "v1.0.0", "MIT", MIT_TEXT)
            d = FakeDetector(tmp, [APP, LIB], [row], [row])
            self.assertEqual(d.build()[0], 0)
            self.assertTrue(d.out.exists())

    def test_two_license_names_for_one_file_are_each_judged_in_either_order(self):
        # Why: go-licenses emits one row per detected license name for the same file.
        # Risk: collapsing them keeps only the first row, so a GPL row is silently dropped depending on order.
        # Invariant: MIT+GPL-3.0 for the same package is rejected whichever row comes first.
        mit = ("example.com/lib/a", "v1.0.0", "MIT", MIT_TEXT)
        gpl = ("example.com/lib/a", "v1.0.0", "GPL-3.0", MIT_TEXT)
        for rows in ([mit, gpl], [gpl, mit]):
            with self.subTest(first=rows[0][2]), tempfile.TemporaryDirectory() as tmp:
                d = FakeDetector(tmp, [APP, LIB], rows, rows)
                self.assertEqual(d.build()[0], 1)
                self.assertFalse(d.out.exists())

    def test_detector_failures_reject_instead_of_passing(self):
        # Why: the detector is the only source of truth for what ships.
        # Risk: a crash, a wrong tool version, or an unidentified license is read as "no problem".
        # Invariant: tool failure / unpinned version -> exit 2; "Error identifying license" -> exit 1; no output file.
        row = ("example.com/lib/a", "v1.0.0", "MIT", MIT_TEXT)
        cases = {
            "tool exits non-zero": (dict(fail=True), 2),
            "unpinned detector version": (dict(version="v2.0.0"), 2),
            "identification error without a row": (dict(dist_err='E1 report.go:1] Error identifying license for "example.com/lib/b": no license found\n'), 1),
        }
        for label, (kwargs, expected) in cases.items():
            with self.subTest(label), tempfile.TemporaryDirectory() as tmp:
                modules = [APP, LIB]
                d = FakeDetector(tmp, modules, [row], [row], **kwargs)
                self.assertEqual(d.build()[0], expected)
                self.assertFalse(d.out.exists())

    def test_exceptions_pass_only_in_the_approved_scope_version_and_digest(self):
        # Why: Rapid (test-only) and Atlas v1.4.0 (dev-ci-only, fixed digest) are the only MPL-2.0 approvals.
        # Risk: an exception leaks to another scope, version, binary or module, shipping MPL-2.0 unreviewed.
        # Invariant: the approved shape passes; every deviation is rejected.
        with tempfile.TemporaryDirectory() as tmp:
            self.assertEqual(validate(tmp, fixture())[0], 0)
            other_digest = "0" * 64
            deviations = {
                "rapid distributed": ("pgregory.net/rapid", {"scope": "distributed"}, "EXCEPTION_MISMATCH"),
                "other MPL module test-only": ("pgregory.net/rapid", {"name": "example.com/other-mpl"}, "NOT_ALLOWED"),
                "rapid with another license": ("pgregory.net/rapid", {"spdx": "GPL-3.0"}, "EXCEPTION_MISMATCH"),
                "atlas distributed": ("atlas-community", {"scope": "distributed"}, "EXCEPTION_MISMATCH"),
                "atlas v1.5.0": ("atlas-community", {"version": "v1.5.0"}, "EXCEPTION_MISMATCH"),
                "atlas other digest": ("atlas-community", {"artifact_sha256": other_digest}, "EXCEPTION_MISMATCH"),
                "atlas without digest": ("atlas-community", {"artifact_sha256": None}, "EXCEPTION_MISMATCH"),
                "GPL test-only": ("pgregory.net/rapid", {"name": "example.com/gpl", "spdx": "GPL-3.0"}, "NOT_ALLOWED"),
            }
            for label, (name, change, code_expected) in deviations.items():
                with self.subTest(label):
                    doc = fixture()
                    dep(doc, name).update(change)
                    code, err = validate(tmp, doc)
                    self.assertEqual(code, 1)
                    self.assertEqual([v["code"] for v in json.loads(err)], [code_expected])

    def test_validate_rejects_other_versions_unknown_keys_and_empty_text(self):
        # Why: readers (Web/CLI/Android) trust any file that validate accepts.
        # Risk: a newer/older schema, a silently dropped key, or an empty license text gets published.
        # Invariant: wrong schema_version / unknown or missing key / empty version -> 2; empty license_text -> 1.
        def with_(change):
            doc = fixture()
            change(doc)
            return doc

        cases = {
            "other schema_version": (lambda d: d.update(schema_version=2), 2),
            "unknown top-level key": (lambda d: d.update(extra=1), 2),
            "unknown dependency key": (lambda d: d["dependencies"][0].update(extra=1), 2),
            "missing dependency key": (lambda d: d["dependencies"][0].pop("notice"), 2),
            "empty version": (lambda d: d["dependencies"][0].update(version=""), 2),
            "empty license_text on an allowed license": (lambda d: d["dependencies"][0].update(license_text=" \n"), 1),
        }
        with tempfile.TemporaryDirectory() as tmp:
            for label, (change, expected) in cases.items():
                with self.subTest(label):
                    self.assertEqual(validate(tmp, with_(change))[0], expected)

    def test_every_producer_kind_has_a_valid_example(self):
        # Contract: producers of each kind emit this shape; examples must stay acceptable to the reader.
        kinds = set()
        with tempfile.TemporaryDirectory() as tmp:
            for path in sorted(FIXTURES.glob("valid-*.json")):
                with self.subTest(path.name):
                    doc = json.loads(path.read_text(encoding="utf-8"))
                    kinds.add(doc["component"]["kind"])
                    self.assertEqual(validate(tmp, doc)[0], 0)
        self.assertTrue({"backend", "web", "pc-agent", "android", "bundled-oss"} <= kinds)

    def test_external_test_package_is_part_of_main_module(self):
        # Why: Go names an external root test package as <module>_test, not <module>/....
        # Risk: the license hook rejects a valid module before it can inspect test-only dependencies.
        # Contract: local main-module packages never become third-party license entries.
        app_test = (f"{APP[0]}_test", "v1.0.0", "MIT", MIT_TEXT)
        with tempfile.TemporaryDirectory() as tmp:
            detector = FakeDetector(tmp, [APP, LIB], [], [app_test])
            code, err = detector.build()
            self.assertEqual(code, 0, err)
            document = json.loads(detector.out.read_text(encoding="utf-8"))
            self.assertEqual(document["dependencies"], [])

    def test_build_keeps_versions_apart_and_decides_test_only_by_difference(self):
        # Why: test-only status decides whether a license is shown to users and whether Rapid may pass.
        # Risk: merging same-name different-version (or different-text) entries, or marking a shipped package test-only.
        # Invariant: distributed = in dist; test-only = in all but not dist; main module excluded; output validates.
        a = ("example.com/lib/a", "v1.0.0", "MIT", MIT_TEXT)
        b = ("example.com/lib/b", "v1.0.0", "MIT", MIT_TEXT)  # same module, version, text as a -> one element
        c = ("example.com/lib/c", "v1.1.0", "MIT", MIT_TEXT)  # same name, other version
        e = ("example.com/lib/e", "v1.0.0", "MIT", MIT_TEXT + "\nvendored")  # same name+version, other text
        t = ("example.com/testonly/x", "v2.0.0", "BSD-3-Clause", "BSD text\nCopyright 2009 The Go Authors.")
        main = ("example.com/app/cmd", "Unknown", "Unknown", None)
        modules = [APP, LIB, ("example.com/testonly", "v2.0.0", {"Indirect": True})]
        with tempfile.TemporaryDirectory() as tmp:
            d = FakeDetector(tmp, modules, [a], [a, b, c, e, t, main])
            self.assertEqual(d.build()[0], 0)
            doc = json.loads(d.out.read_text(encoding="utf-8"))
            got = [(x["name"], x["version"], x["scope"], x["direct"]) for x in doc["dependencies"]]
            self.assertEqual(
                sorted(got),
                [
                    ("example.com/lib", "v1.0.0", "distributed", True),
                    ("example.com/lib", "v1.0.0", "test-only", True),
                    ("example.com/lib", "v1.1.0", "test-only", True),
                    ("example.com/testonly", "v2.0.0", "test-only", False),
                ],
            )
            self.assertEqual(dep(doc, "example.com/testonly")["copyright"], ["Copyright 2009 The Go Authors."])
            self.assertEqual(cli("validate", d.out)[0], 0)

    def test_supplement_entries_are_judged_like_detected_ones(self):
        # Why: tools that are not Go modules (Atlas) enter only through the supplement file.
        # Risk: the supplement bypasses the policy, so a distributed Atlas is accepted.
        # Invariant: dev-ci-only Atlas passes and gets its exception id; a distributed one is rejected.
        row = ("example.com/lib/a", "v1.0.0", "MIT", MIT_TEXT)
        atlas = copy.deepcopy(dep(fixture(), "atlas-community"))
        for scope, expected in (("dev-ci-only", 0), ("distributed", 1)):
            with self.subTest(scope), tempfile.TemporaryDirectory() as tmp:
                d = FakeDetector(tmp, [APP, LIB], [row], [row])
                supplement = Path(tmp) / "supplement.json"
                supplement.write_text(json.dumps({"dependencies": [{**atlas, "scope": scope, "exception": None}]}), encoding="utf-8")
                self.assertEqual(d.build("--supplement", supplement)[0], expected)
                self.assertEqual(d.out.exists(), expected == 0)
                if expected == 0:
                    built = dep(json.loads(d.out.read_text(encoding="utf-8")), "atlas-community")
                    self.assertEqual(built["exception"], "atlas-community-v1.4.0")


if __name__ == "__main__":
    unittest.main()
