#!/usr/bin/env python3
"""Convert go-licenses output to the common third-party-licenses JSON and judge it.

  licenses.py build --module-dir DIR --package PKG [--package PKG ...] \
      --component-name NAME --component-version VER --kind KIND \
      [--supplement FILE] --out FILE
  licenses.py validate FILE

Policy: docs/licensing/license-policy.json (deny by default).
Exit: 0 pass, 1 policy violations (JSON array on stderr), 2 input/schema/tool failure.
A failed build never writes --out.
"""

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
POLICY_PATH = HERE.parents[1] / "docs" / "licensing" / "license-policy.json"
TEMPLATE = HERE / "go-licenses.tpl"
SCHEMA_VERSION = 1
KINDS = ("backend", "web", "pc-agent", "android", "bundled-oss", "container-image")
SCOPES = ("distributed", "test-only", "dev-ci-only")
DETECTOR = {"name": "go-licenses", "version": "v2.0.1"}
DETECTOR_MODULE = "github.com/google/go-licenses/v2"
UNKNOWN_SPDX = ("", "unknown", "noassertion")


class InputError(Exception):
    pass


def _str(v):
    return isinstance(v, str)


def _text(v):
    return isinstance(v, str) and v != ""


def _opt(check):
    return lambda v: v is None or check(v)


def _sha256(v):
    return isinstance(v, str) and re.fullmatch(r"[0-9a-f]{64}", v) is not None


def _schema_version(v):
    return type(v) is int and v == SCHEMA_VERSION


DOC_FIELDS = {
    "schema_version": _schema_version,
    "component": lambda v: isinstance(v, dict),
    "detector": lambda v: isinstance(v, dict),
    "dependencies": lambda v: isinstance(v, list),
}
COMPONENT_FIELDS = {"name": _text, "version": _text, "kind": lambda v: v in KINDS}
DETECTOR_FIELDS = {"name": _text, "version": _text}
DEP_FIELDS = {
    "name": _text,
    "version": _text,
    "spdx": _str,
    "repository": _str,
    "license_text": _str,
    "notice": _opt(_str),
    "scope": lambda v: v in SCOPES,
    "direct": lambda v: isinstance(v, bool),
    "copyright": lambda v: isinstance(v, list) and all(map(_str, v)),
    "artifact_sha256": _opt(_sha256),
    "source": lambda v: v in ("go-licenses", "supplement"),
    "exception": _opt(_text),
}
POLICY_FIELDS = {
    "schema_version": _schema_version,
    "allowed_spdx": lambda v: isinstance(v, list) and all(map(_text, v)),
    "exceptions": lambda v: isinstance(v, list),
}
EXCEPTION_FIELDS = {
    "id": _text,
    "name": _text,
    "version": _opt(_text),
    "spdx": _text,
    "scope": lambda v: v in SCOPES,
    "artifact_sha256": _opt(_sha256),
}


def check_object(obj, fields, where):
    """Exact key set and per-field validity; unknown or missing keys are rejected."""
    if not isinstance(obj, dict) or set(obj) != set(fields):
        got = set(obj) if isinstance(obj, dict) else set()
        raise InputError(
            f"{where}: unexpected keys {sorted(got - set(fields))}, missing keys {sorted(set(fields) - got)}"
        )
    for key, valid in fields.items():
        if not valid(obj[key]):
            raise InputError(f"{where}.{key}: invalid value")


def check_document(doc):
    check_object(doc, DOC_FIELDS, "document")
    check_object(doc["component"], COMPONENT_FIELDS, "component")
    check_object(doc["detector"], DETECTOR_FIELDS, "detector")
    for i, dep in enumerate(doc["dependencies"]):
        check_object(dep, DEP_FIELDS, f"dependencies[{i}]")


def load_policy():
    policy = json.loads(POLICY_PATH.read_text(encoding="utf-8"))
    check_object(policy, POLICY_FIELDS, "policy")
    for i, exc in enumerate(policy["exceptions"]):
        check_object(exc, EXCEPTION_FIELDS, f"policy.exceptions[{i}]")
    return policy


def judge(dep, policy):
    """Return ((code, detail) or None, applied exception id or None). First matching rule wins."""
    spdx = dep["spdx"]
    if spdx.lower() in UNKNOWN_SPDX or re.search(r"[\s()]", spdx):
        return ("UNKNOWN_LICENSE", f"spdx {spdx!r} is empty, unknown or an expression"), None
    exception_id = None
    if spdx not in policy["allowed_spdx"]:
        named = [e for e in policy["exceptions"] if e["name"] == dep["name"]]
        # version null = any version; digest must match exactly (null matches only null).
        exact = [
            e
            for e in named
            if e["spdx"] == spdx
            and e["scope"] == dep["scope"]
            and e["version"] in (None, dep["version"])
            and e["artifact_sha256"] == dep["artifact_sha256"]
        ]
        if not exact:
            if named:
                return ("EXCEPTION_MISMATCH", f"{spdx} in scope {dep['scope']} does not match the approved exception"), None
            return ("NOT_ALLOWED", f"{spdx} is not an allowed license"), None
        exception_id = exact[0]["id"]
    if dep["license_text"].strip() == "":
        return ("EMPTY_LICENSE_TEXT", "license_text is empty"), None
    return None, exception_id


def check_policy(doc, policy):
    """Return violations; records the matched exception id (the policy, not the producer, decides it)."""
    violations = []
    for dep in doc["dependencies"]:
        violation, dep["exception"] = judge(dep, policy)
        if violation:
            code, detail = violation
            violations.append({"name": dep["name"], "version": dep["version"], "code": code, "detail": detail})
    return violations


def build(args):
    module_dir = Path(args.module_dir).resolve()
    with tempfile.TemporaryDirectory() as tmp:
        # go-licenses needs -mod=mod, which rewrites go.sum; work on copies so the repo stays clean.
        # shortcut: relative replace directives break with a copied go.mod, upgrade when one is needed.
        shutil.copy(module_dir / "go.mod", tmp)
        if (module_dir / "go.sum").exists():
            shutil.copy(module_dir / "go.sum", tmp)
        env = {
            **os.environ,
            "CGO_ENABLED": "0",
            "GOOS": "linux",
            "GOARCH": "amd64",
            "GOFLAGS": f"{os.environ.get('GOFLAGS', '')} -mod=mod -modfile={tmp}/go.mod".strip(),
        }

        def run(*cmd):
            proc = subprocess.run(cmd, cwd=module_dir, env=env, capture_output=True, text=True)
            if proc.returncode != 0:
                raise InputError(f"{cmd[0]} exited {proc.returncode}: {proc.stderr.strip()[:500]}")
            return proc

        exe = shutil.which("go-licenses", path=env.get("PATH"))
        if exe is None:
            raise InputError("go-licenses not found on PATH")
        built = [
            line.split("\t")[3]
            for line in run("go", "version", "-m", exe).stdout.split("\n")
            if line.startswith("\tmod\t") and line.split("\t")[2] == DETECTOR_MODULE
        ]
        if built != [DETECTOR["version"]]:
            raise InputError(f"go-licenses {built} is not the pinned {DETECTOR['version']}")
        dist = run(exe, "report", *args.package, "--template", str(TEMPLATE))
        everything = run(exe, "report", "--include_tests", "./...", "--template", str(TEMPLATE))
        modules_text = run("go", "list", "-m", "-json", "all").stdout

    modules, pos = [], 0
    while True:  # `go list -m -json` prints concatenated pretty JSON objects
        while pos < len(modules_text) and modules_text[pos].isspace():
            pos += 1
        if pos == len(modules_text):
            break
        module, pos = json.JSONDecoder().raw_decode(modules_text, pos)
        modules.append(module)

    deps = {}
    # dist first: a dependency seen in dist stays distributed; only all-minus-dist is test-only.
    for scope, proc in (("distributed", dist), ("test-only", everything)):
        rows = [line.split("\t") for line in proc.stdout.split("\n") if line]
        if any(len(row) != 5 for row in rows):
            raise InputError("go-licenses template output is not 5 tab-separated columns")
        listed = {row[0] for row in rows}
        # A failed identification becomes an Unknown row (and is rejected), never silently dropped.
        for pkg in re.findall(r'Error identifying license for "([^"]+)"', proc.stderr):
            if pkg not in listed:
                rows.append([pkg, "Unknown", "Unknown", "Unknown", "Unknown"])
        for pkg, version, spdx, _url, license_path in rows:
            owners = [m for m in modules if pkg == m["Path"] or pkg.startswith(m["Path"] + "/")]
            if not owners:
                # Go external tests use the main module path with a `_test` suffix.
                owners = [m for m in modules if m.get("Main") and pkg == m["Path"] + "_test"]
            if not owners:
                raise InputError(f"package {pkg} is not in `go list -m all`")
            module = max(owners, key=lambda m: len(m["Path"]))
            if module.get("Main"):
                continue
            if version == "Unknown":
                version = module.get("Version") or version
            text, notice = "", None
            if license_path != "Unknown":
                text = Path(license_path).read_text(encoding="utf-8")
                notices = sorted(
                    p for p in Path(license_path).parent.iterdir() if p.is_file() and p.name.upper().startswith("NOTICE")
                )
                notice = "\n".join(p.read_text(encoding="utf-8") for p in notices) or None
            key = (module["Path"], version, spdx, text)
            if key not in deps:
                deps[key] = {
                    "name": module["Path"],
                    "version": version,
                    "spdx": spdx,
                    "repository": "https://" + module["Path"],
                    "license_text": text,
                    "notice": notice,
                    "scope": scope,
                    "direct": not module.get("Indirect", False),
                    "copyright": [ln.strip() for ln in text.split("\n") if ln.strip().startswith("Copyright")],
                    "artifact_sha256": None,
                    "source": "go-licenses",
                    "exception": None,
                }

    dependencies = sorted(deps.values(), key=lambda d: (d["name"], d["version"], d["license_text"]))
    if args.supplement:
        supplement = json.loads(Path(args.supplement).read_text(encoding="utf-8"))
        check_object(supplement, {"dependencies": lambda v: isinstance(v, list)}, "supplement")
        for i, dep in enumerate(supplement["dependencies"]):
            check_object(dep, DEP_FIELDS, f"supplement.dependencies[{i}]")
            if dep["source"] != "supplement":
                raise InputError(f"supplement.dependencies[{i}].source must be 'supplement'")
        dependencies += supplement["dependencies"]
    return {
        "schema_version": SCHEMA_VERSION,
        "component": {"name": args.component_name, "version": args.component_version, "kind": args.kind},
        "detector": dict(DETECTOR),
        "dependencies": dependencies,
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    b = sub.add_parser("build", help="run go-licenses, convert, judge, write --out only on pass")
    b.add_argument("--module-dir", required=True)
    b.add_argument("--package", action="append", required=True, help="distributed package (repeatable)")
    b.add_argument("--component-name", required=True)
    b.add_argument("--component-version", required=True)
    b.add_argument("--kind", required=True, choices=KINDS)
    b.add_argument("--supplement")
    b.add_argument("--out", required=True)
    v = sub.add_parser("validate", help="check schema and policy of an existing JSON file")
    v.add_argument("file")
    args = parser.parse_args(argv)

    try:
        policy = load_policy()
        doc = build(args) if args.command == "build" else json.loads(Path(args.file).read_text(encoding="utf-8"))
        check_document(doc)
        violations = check_policy(doc, policy)
        if violations:
            print(json.dumps(violations, indent=2, ensure_ascii=False), file=sys.stderr)
            return 1
        if args.command == "build":
            Path(args.out).write_text(json.dumps(doc, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    except (InputError, OSError, ValueError) as err:  # ValueError covers JSON and UTF-8 decoding
        print(f"error: {err}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
