#!/usr/bin/env python3
"""Run the one-shot Pocket ID OIDC interoperability harness on a disposable GitHub-hosted runner.

The only entrypoint is `run`. Every external command is an exact argv built from typed values; a command that is
not in that set is refused before it starts. The raw output of every process stays in a private directory, and
the only public output is one allowlisted JSON file.
"""
from __future__ import annotations

import argparse
import base64
import dataclasses
import hashlib
import importlib.util
import io
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
from pathlib import Path, PurePosixPath
from typing import Any
from urllib.parse import urlencode
from urllib.request import Request, urlopen

sys.path.insert(0, str(Path(__file__).resolve().parent))
from evidence import EvidenceError, strict_json_loads  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
_spec = importlib.util.spec_from_file_location("identity_realidp_supply", Path(__file__).with_name("identity-realidp.py"))
assert _spec and _spec.loader
SUPPLY = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(SUPPLY)
GateFailure = SUPPLY.GateFailure

RESULT_NAME = "oidc_profile_interop"
PUBLIC_RESULT = ".ci-evidence/identity-realidp-runtime/result.json"
READINESS_SECONDS = 180
BROWSER_SECONDS = 15 * 60
RP_OWNER = "rp-driver.test"
POCKET_OWNER = "pocket-id"
# The result schema: every observation the browser driver and the RP test may report, each exactly once.
ITEM_IDS = (
    "bootstrap_passkey_registration", "bootstrap_client_configured", "bootstrap_relogin_assertion", "browser_origin_allowlist",
    "discovery_issuer_exact", "discovery_endpoints_origin", "discovery_capabilities", "jwks_rs256_key", "rp_start",
    "idp_logout_rp_cookie_persists", "idp_reauth_required_after_logout", "rp_login_code_pkce_session", "rp_logout_old_cookie_rejected",
    "pkce_wrong_verifier_rejected", "pkce_wrong_verifier_control", "id_token_claims_verified", "code_reuse_control", "code_reuse_rejected",
    "callback_other_browser_rejected", "callback_state_tamper_rejected", "rp_cookie_expires_at_deadline",
)
REASONS = frozenset({
    "ok", "unexpected_status", "unexpected_response", "oauth_error_mismatch", "claims_invalid", "transport_failed",
    "ui_step_failed", "timeout", "handshake_rejected", "not_reached",
})
# What the browser driver may report when a callback capture fails: fixed words, booleans and small numbers only, never page text.
DIAGNOSTIC_CALLS = ("authorize", "rp_login")
DIAGNOSTIC_GOTO = ("none", "aborted", "failed", "other")
DIAGNOSTIC_ORIGINS = ("pocket", "rp", "other")
DIAGNOSTIC_PATHS = ("/", "/authorize", "/interaction", "/interaction/error", "/login", "/logout", "/callback", "/protected", "/csrf", "other")
DIAGNOSTIC_PHASES = ("request", "response", "failed")
CONSTRAINTS = (
    "browser_tls_spki_exception",
    "synthetic_user_and_virtual_passkey_not_a_physical_key",
    "profile_interoperability_not_oidc_certification",
    "single_idp_logout_trial_not_a_universal_maximum",
    "supply_audit_findings_are_not_a_legal_clearance",
)
POCKET_ENV = {
    "APP_ENV": "production", "HOST": "127.0.0.1", "PORT": "1411",
    "APP_URL": "https://localhost:1411", "INTERNAL_APP_URL": "https://localhost:1411",
    "FRANCIS_RUNTIME_ADDRESS": "embedded", "HA_ENABLED": "false", "CLUSTER_ADDRESS": "127.0.0.1", "CLUSTER_PORT": "1414",
    "ANALYTICS_DISABLED": "true", "VERSION_CHECK_DISABLED": "true",
    "ICON_LIBRARY_URL": "disabled", "FIDO_MDS_URL": "disabled", "FIDO_CMDS_URL": "disabled",
    "OTEL_METRICS_EXPORTER": "none", "OTEL_TRACES_EXPORTER": "none", "OTEL_LOGS_EXPORTER": "none",
    "ENCRYPTION_KEY_FILE": "/pocket/encryption.key", "TLS_CERT_FILE": "/tls/leaf.pem", "TLS_KEY_FILE": "/tls/leaf.key",
}
POCKET_LISTENERS = frozenset({("tcp", "127.0.0.1", 1411, POCKET_OWNER), ("udp", "127.0.0.1", 1414, POCKET_OWNER)})
# Which listeners may exist at each stage. A role that has not started yet is simply absent from its stage.
STAGE_LISTENERS = {
    "pocket": POCKET_LISTENERS,
    "bootstrap_done": POCKET_LISTENERS,
    "rp_up": POCKET_LISTENERS | {("tcp", "127.0.0.1", 8443, RP_OWNER)},
    "after": POCKET_LISTENERS,
}


@dataclasses.dataclass(frozen=True)
class Plan:
    """Everything a run needs, resolved once; commands and mounts are derived from it and nothing else."""

    root: Path
    suffix: str
    uid: int
    gid: int
    pocket_image: str
    browser_image: str
    spki: str

    @property
    def pocket(self) -> str:
        return f"identity-realidp-{self.suffix}-pocket"

    @property
    def browser(self) -> str:
        return f"identity-realidp-{self.suffix}-browser"

    def path(self, name: str) -> Path:
        return self.root / name


def mount(source: Path, destination: str, readonly: bool = True) -> str:
    return f"--mount=type=bind,src={source},dst={destination}" + (",readonly" if readonly else "")


def pocket_argv(plan: Plan) -> tuple[str, ...]:
    tmpfs = f"rw,nosuid,nodev,size=128m,uid={plan.uid},gid={plan.gid},mode=0700"
    return (
        "docker", "run", "-d", f"--name={plan.pocket}", "--network=none", "--read-only", "--cap-drop=ALL",
        "--security-opt=no-new-privileges", f"--user={plan.uid}:{plan.gid}",
        f"--tmpfs=/app/data:{tmpfs}", f"--tmpfs=/app/cache:{tmpfs}", f"--tmpfs=/tmp:{tmpfs}",
        mount(plan.path("tls"), "/tls"), mount(plan.path("pocket-secrets"), "/pocket"),
        *(f"--env={name}={value}" for name, value in POCKET_ENV.items()),
        plan.pocket_image,
    )


def browser_argv(plan: Plan) -> tuple[str, ...]:
    tmpfs = f"rw,nosuid,nodev,size=512m,uid={plan.uid},gid={plan.gid},mode=0700"
    return (
        "docker", "run", f"--name={plan.browser}", f"--network=container:{plan.pocket}", "--read-only", "--cap-drop=ALL",
        "--security-opt=no-new-privileges", f"--user={plan.uid}:{plan.gid}", "--shm-size=1g",
        f"--tmpfs=/tmp:{tmpfs}", f"--tmpfs=/home/pw:{tmpfs}",
        mount(plan.path("driver"), "/driver"), mount(plan.path("rp"), "/rp"), mount(plan.path("tls"), "/tls"),
        mount(plan.path("secrets"), "/secrets"), mount(plan.path("exchange"), "/exchange", readonly=False),
        "--env=HOME=/home/pw", f"--env=IDENTITY_REALIDP_SPKI={plan.spki}",
        plan.browser_image, "node", "/driver/driver.mjs",
    )


def tls_commands(plan: Plan) -> dict[str, tuple[str, ...]]:
    work = plan.path("tls-work")
    curve = ("-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes")
    return {
        "ca": ("openssl", "req", "-x509", *curve, "-keyout", str(work / "ca.key"), "-out", str(work / "ca.pem"),
               "-subj", "/CN=identity-realidp-ca", "-days", "1",
               "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign"),
        "csr": ("openssl", "req", *curve, "-keyout", str(work / "leaf.key"), "-out", str(work / "leaf.csr"), "-subj", "/CN=localhost"),
        "leaf": ("openssl", "x509", "-req", "-in", str(work / "leaf.csr"), "-CA", str(work / "ca.pem"), "-CAkey", str(work / "ca.key"),
                 "-CAcreateserial", "-out", str(work / "leaf.pem"), "-days", "1", "-extfile", str(work / "leaf.ext")),
        "spki": ("openssl", "x509", "-in", str(work / "leaf.pem"), "-noout", "-pubkey"),
    }


def namespace_commands(pid: int) -> dict[str, tuple[str, ...]]:
    prefix = ("sudo", "-n", "nsenter", "-t", str(pid), "-n")
    return {"sockets": (*prefix, "ss", "-H", "-lntup"), "links": (*prefix, "ip", "-o", "link", "show")}


def allowed_commands(plan: Plan, pid: int | None = None) -> frozenset[tuple[str, ...]]:
    """The complete set of argv this run may execute."""
    commands = {
        ("docker", "pull", "--platform", "linux/amd64", plan.pocket_image),
        ("docker", "pull", "--platform", "linux/amd64", plan.browser_image),
        ("go", "test", "-mod=readonly", "-c", "-tags=realidp", "-o", str(plan.path("rp") / "rp-driver.test"), "."),
        pocket_argv(plan), browser_argv(plan),
        ("docker", "inspect", "--format", "{{.State.Pid}}", plan.pocket),
        ("docker", "inspect", "--format", "{{.State.Running}}", plan.pocket),
        *tls_commands(plan).values(),
    }
    for name in (plan.pocket, plan.browser):
        commands |= {("docker", "ps", "-aq", "--filter", f"name={name}"), ("docker", "rm", "-f", name)}
    if pid is not None:
        commands |= set(namespace_commands(pid).values())
    return frozenset(commands)


class Runner:
    """Executes only exact, pre-approved argv with a minimal environment; raw output is never printed or published."""

    def __init__(self, plan: Plan, base_env: dict[str, str]):
        self.plan = plan
        self.env = {key: base_env[key] for key in ("PATH", "HOME", "DOCKER_HOST", "GOROOT", "GOPATH", "GOMODCACHE", "GOCACHE") if key in base_env}
        self.pid: int | None = None

    def _approve(self, argv: tuple[str, ...]) -> None:
        if argv not in allowed_commands(self.plan, self.pid):
            raise GateFailure(69, "runtime_argv_exact")

    def run(self, argv: tuple[str, ...], cwd: Path | None = None, extra_env: dict[str, str] | None = None, timeout: int = 300) -> bytes:
        self._approve(argv)
        try:
            completed = subprocess.run(argv, cwd=cwd, env={**self.env, **(extra_env or {})}, stdin=subprocess.DEVNULL,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout, check=False)
        except subprocess.TimeoutExpired:
            raise GateFailure(69, "runtime_process_timeout") from None
        if completed.returncode != 0:
            raise GateFailure(69, "runtime_process")
        return completed.stdout

    def start(self, argv: tuple[str, ...], stdout: Any, stderr: Any) -> subprocess.Popen:
        self._approve(argv)
        return subprocess.Popen(argv, env=self.env, stdin=subprocess.DEVNULL, stdout=stdout, stderr=stderr)


def require_hosted_dispatch(env: dict[str, str]) -> Path:
    """The IdP may only start from a manual dispatch of main on a GitHub-hosted runner, never from a PR or a local shell."""
    temp = env.get("RUNNER_TEMP", "")
    if (
        env.get("GITHUB_ACTIONS") != "true" or env.get("RUNNER_ENVIRONMENT") != "github-hosted"
        or env.get("GITHUB_EVENT_NAME") != "workflow_dispatch" or env.get("GITHUB_REF") != "refs/heads/main"
        or re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", env.get("GITHUB_SHA", "")) is None
        or re.fullmatch(r"[0-9]{1,20}", env.get("GITHUB_RUN_ID", "")) is None
        or re.fullmatch(r"[0-9]{1,6}", env.get("GITHUB_RUN_ATTEMPT", "")) is None
        or not temp.startswith("/") or not Path(temp).is_dir()
    ):
        raise GateFailure(69, "dispatch_on_main_only")
    return Path(temp)


def parse_sockets(text: str) -> set[tuple[str, str, int | None, frozenset[str]]]:
    """Parse `ss -H -lntup`. Anything that is not a plain address:port with an owner is kept as unknown so the caller fails closed."""
    listeners = set()
    for line in text.splitlines():
        match = re.match(r"^(tcp|udp)\s+\S+\s+\d+\s+\d+\s+(\S+)\s+\S+(?:\s+(.*))?$", line.strip())
        if match is None:
            listeners.add(("unparsed", line.strip(), None, frozenset()))
            continue
        address, _, port = match[2].rpartition(":")
        owners = frozenset(re.findall(r'\("([^"]+)",pid=[0-9]+', match[3] or ""))
        listeners.add((match[1], address, int(port) if port.isdigit() else None, owners))
    return listeners


def check_listeners(stage: str, sockets: str, links: str) -> None:
    """Every TCP/UDP listener in both families, with its owner, must be exactly the stage's allowlist; the only interface is lo."""
    observed = parse_sockets(sockets)
    expected = {(proto, address, port, frozenset({owner})) for proto, address, port, owner in STAGE_LISTENERS[stage]}
    if observed != expected:
        raise GateFailure(69, "listener_allowlist")
    if re.findall(r"^[0-9]+:\s+([^:@\s]+)", links, flags=re.MULTILINE) != ["lo"]:
        raise GateFailure(69, "interface_allowlist")


def fetch_child_digest(pin: dict[str, str]) -> str:
    """Resolve the single linux/amd64 child of the pinned index, checking the index bytes against the pinned digest."""
    base = f"https://{pin['host']}/v2/{pin['repository']}"
    headers = {"Accept": ", ".join(("application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json"))}
    token = None
    if pin["host"] == "ghcr.io":
        query = urlencode({"service": pin["host"], "scope": f"repository:{pin['repository']}:pull"})
        with urlopen(Request(f"https://{pin['host']}/token?{query}", headers={"Accept": "application/json"}), timeout=60) as response:
            record = strict_json_loads(response.read())
        token = record.get("token") if isinstance(record, dict) else None
        if not isinstance(token, str) or not token:
            raise GateFailure(69, "registry_auth_token")
    request = Request(f"{base}/manifests/{pin['index_digest']}", headers=headers)
    if token is not None:
        request.add_unredirected_header("Authorization", f"Bearer {token}")
    with urlopen(request, timeout=60) as response:
        raw = response.read()
    SUPPLY.verify_blob(raw, pin["index_digest"], "sha256")
    manifests = strict_json_loads(raw).get("manifests")
    children = [
        item.get("digest") for item in manifests or []
        if isinstance(item, dict) and item.get("platform") == {"os": "linux", "architecture": "amd64"}
    ]
    if len(children) != 1 or not isinstance(children[0], str) or re.fullmatch(r"sha256:[0-9a-f]{64}", children[0]) is None:
        raise GateFailure(65, "image_child_digest")
    return f"{pin['image']}@{children[0]}"


def prepare_driver(plan: Plan, pins: dict[str, Any]) -> None:
    """Extract the pinned Playwright packages after checking each tarball against its registry integrity; no install scripts run."""
    driver = plan.path("driver")
    shutil.copyfile(ROOT / "experiments/identity/realidp/driver.mjs", driver / "driver.mjs")
    shutil.copyfile(ROOT / "experiments/identity/realidp/callback-capture.mjs", driver / "callback-capture.mjs")
    (driver / "package.json").write_text('{"name":"identity-realidp-driver","private":true,"type":"module"}\n')
    for name, pin in pins["npm"].items():
        with urlopen(Request(pin["metadata"]), timeout=60) as response:
            metadata = response.read()
        integrity = SUPPLY.validate_npm_metadata(metadata, name, pin)
        with urlopen(Request(pin["tarball"]), timeout=120) as response:
            tarball = response.read()
        SUPPLY.verify_blob(tarball, integrity, "sha512")
        with tarfile.open(fileobj=io.BytesIO(tarball), mode="r:gz") as archive:
            for member in archive.getmembers():
                parts = PurePosixPath(member.name).parts
                if not parts or parts[0] != "package" or ".." in parts or not (member.isfile() or member.isdir()):
                    raise GateFailure(65, "npm_archive_member")
            staging = plan.path(f"npm-{name}")
            staging.mkdir(mode=0o700)
            archive.extractall(staging, filter="data")
        destination = driver / "node_modules" / name
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.move(str(staging / "package"), destination)


def make_root(runner_temp: Path) -> Path:
    root = Path(tempfile.mkdtemp(prefix="identity-realidp-", dir=runner_temp))
    root.chmod(0o700)
    for name in ("tls-work", "tls", "secrets", "pocket-secrets", "exchange", "rp", "driver", "logs"):
        root.joinpath(name).mkdir(mode=0o700)
    return root


def new_plan(root: Path, pins: dict[str, Any]) -> Plan:
    refs = {name: fetch_child_digest(pin) for name, pin in pins["images"].items()}
    return Plan(root, secrets.token_hex(4), os.getuid(), os.getgid(), refs["pocket-id"], refs["playwright"], "")


def make_tls_and_keys(plan: Plan, runner: Runner) -> tuple[Plan, list[bytes]]:
    """Throwaway localhost CA and leaf plus the private keys; returns the plan with the leaf SPKI and the secret canaries."""
    work = plan.path("tls-work")
    work.joinpath("leaf.ext").write_text(
        "subjectAltName=DNS:localhost,IP:127.0.0.1\nbasicConstraints=CA:FALSE\nkeyUsage=digitalSignature\nextendedKeyUsage=serverAuth\n")
    commands = tls_commands(plan)
    for step in ("ca", "csr", "leaf"):
        runner.run(commands[step])
    public_key = runner.run(commands["spki"]).decode("ascii")
    der = base64.b64decode("".join(line for line in public_key.splitlines() if not line.startswith("-----")))
    spki = base64.b64encode(hashlib.sha256(der).digest()).decode("ascii")
    canaries = [work.joinpath(name).read_bytes() for name in ("ca.key", "leaf.key")]
    for name in ("ca.pem", "leaf.pem", "leaf.key"):
        shutil.copyfile(work / name, plan.path("tls") / name)
        plan.path("tls").joinpath(name).chmod(0o600 if name.endswith(".key") else 0o644)
    csrf = secrets.token_bytes(32)
    plan.path("secrets").joinpath("csrf.key").write_bytes(csrf)
    plan.path("secrets").joinpath("csrf.key").chmod(0o600)
    encryption = base64.b64encode(secrets.token_bytes(32))
    plan.path("pocket-secrets").joinpath("encryption.key").write_bytes(encryption)
    plan.path("pocket-secrets").joinpath("encryption.key").chmod(0o600)
    shutil.rmtree(work)
    return dataclasses.replace(plan, spki=spki), [*canaries, csrf, encryption]


def validate_items(raw: bytes) -> list[dict[str, Any]]:
    """Accept only fixed ids, statuses and reason codes. Anything the IdP or browser could smuggle in free text is rejected."""
    record = strict_json_loads(raw, max_bytes=1_048_576)
    items = record.get("items") if isinstance(record, dict) else None
    if not isinstance(items, list):
        raise GateFailure(65, "result_schema")
    seen: dict[str, dict[str, Any]] = {}
    for item in items:
        status = item.get("http_status") if isinstance(item, dict) else None
        elapsed = item.get("elapsed_ms") if isinstance(item, dict) else None
        if (
            not isinstance(item, dict) or set(item) != {"id", "status", "reason", "http_status", "elapsed_ms"}
            or not all(isinstance(item[key], str) for key in ("id", "status", "reason"))
            or item["id"] not in ITEM_IDS or item["id"] in seen or item["status"] not in {"pass", "fail"}
            or item["reason"] not in REASONS or (item["status"] == "pass") != (item["reason"] == "ok")
            or not (status is None or (type(status) is int and 100 <= status <= 599))
            or type(elapsed) is not int or not 0 <= elapsed <= 1_200_000
        ):
            raise GateFailure(65, "result_schema")
        seen[item["id"]] = item
    return [seen.get(name, {"id": name, "status": "not_run", "reason": "not_reached", "http_status": None, "elapsed_ms": 0}) for name in ITEM_IDS]


def validate_diagnostics(raw: bytes) -> list[dict[str, Any]]:
    """Accept only the fixed vocabulary the driver adds when a callback capture fails; a missing key is an empty list."""
    record = strict_json_loads(raw, max_bytes=1_048_576)
    diagnostics = record.get("diagnostics", []) if isinstance(record, dict) else None
    if not isinstance(diagnostics, list) or len(diagnostics) > 8:
        raise GateFailure(65, "result_schema")

    def in_place(value: Any, extra: tuple[str, ...] = ()) -> bool:
        return isinstance(value, dict) and set(value) == {"origin", "path", *extra} and value["origin"] in DIAGNOSTIC_ORIGINS and value["path"] in DIAGNOSTIC_PATHS

    def in_chain(link: Any) -> bool:
        return in_place(link, ("phase", "status")) and link["phase"] in DIAGNOSTIC_PHASES and (
            type(link["status"]) is int and 100 <= link["status"] <= 599 if link["phase"] == "response" else link["status"] is None
        )

    for entry in diagnostics:
        if not (
            isinstance(entry, dict) and set(entry) == {"call", "goto", "route_hit", "chain", "final", "visible", "buttons"}
            and entry["call"] in DIAGNOSTIC_CALLS and entry["goto"] in DIAGNOSTIC_GOTO and type(entry["route_hit"]) is bool
            and isinstance(entry["chain"], list) and len(entry["chain"]) <= 10 and all(in_chain(link) for link in entry["chain"])
            and in_place(entry["final"]) and isinstance(entry["visible"], list) and len(entry["visible"]) == 4
            and all(type(flag) is bool for flag in entry["visible"]) and type(entry["buttons"]) is int and 0 <= entry["buttons"] <= 20
        ):
            raise GateFailure(65, "result_schema")
    return diagnostics


def passed(items: list[dict[str, Any]], cleanup: dict[str, Any], failure: str | None) -> bool:
    """Success needs every observation to pass, nothing left running, and no gate failure; skipped or unobserved is not a pass."""
    return (
        failure is None and len(items) == len(ITEM_IDS) and all(item["status"] == "pass" for item in items)
        and cleanup == {"containers_remaining": 0, "private_root_removed": True}
    )


def write_public_result(destination: Path, record: dict[str, Any], canaries: list[bytes]) -> None:
    """Write the result only after no private secret appears in it."""
    raw = (json.dumps(record, sort_keys=True, separators=(",", ":")) + "\n").encode()
    try:
        SUPPLY.reject_secret_material([raw], canaries)
    except ValueError:
        raise GateFailure(69, "secret_canary") from None
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_bytes(raw)
    destination.chmod(0o600)


def cleanup(root: Path | None, plan: Plan | None, runner: Runner | None) -> dict[str, Any]:
    remaining = 0
    if plan is not None and runner is not None:
        for name in (plan.browser, plan.pocket):
            listing = ("docker", "ps", "-aq", "--filter", f"name={name}")
            if runner.run(listing).strip():
                runner.run(("docker", "rm", "-f", name))
                remaining += bool(runner.run(listing).strip())
    removed = True
    if root is not None:
        shutil.rmtree(root, ignore_errors=False)
        removed = not root.exists()
    return {"containers_remaining": remaining, "private_root_removed": removed}


def drive_browser(plan: Plan, runner: Runner) -> None:
    """Run the browser container and answer its stage handshakes after checking every listener in the shared namespace."""
    exchange = plan.path("exchange")
    logs = [plan.path("logs") / "browser.out", plan.path("logs") / "browser.err"]
    for log in logs:
        log.touch(mode=0o600)
    with logs[0].open("wb") as out, logs[1].open("wb") as err:
        process = runner.start(browser_argv(plan), out, err)
        deadline = time.monotonic() + BROWSER_SECONDS
        pending = ["bootstrap_done", "rp_up"]
        try:
            while process.poll() is None:
                if time.monotonic() > deadline:
                    raise GateFailure(69, "browser_timeout")
                if pending and exchange.joinpath(f"stage-{pending[0]}").exists():
                    stage = pending.pop(0)
                    observe_namespace(runner, stage)
                    exchange.joinpath(f"ack-{stage}").touch()
                time.sleep(0.5)
        except GateFailure:
            exchange.joinpath("abort").touch()
            process.terminate()
            raise
    if process.returncode != 0 and not exchange.joinpath("result.json").exists():
        raise GateFailure(69, "browser_failed")
    if pending:
        raise GateFailure(69, "browser_stage_unobserved")


def observe_namespace(runner: Runner, stage: str) -> None:
    commands = namespace_commands(runner.pid)
    check_listeners(stage, runner.run(commands["sockets"]).decode("utf-8", "replace"), runner.run(commands["links"]).decode("utf-8", "replace"))


def run_harness(env: dict[str, str]) -> int:
    runner_temp = require_hosted_dispatch(env)
    pins = SUPPLY.read_env_pins(env)
    began = time.monotonic()
    root: Path | None = None
    plan: Plan | None = None
    runner: Runner | None = None
    canaries: list[bytes] = []
    items: list[dict[str, Any]] = validate_items(b'{"items":[]}')
    diagnostics: list[dict[str, Any]] = []
    failure: str | None = None
    exit_code = 0
    try:
        root = make_root(runner_temp)
        plan = new_plan(root, pins)
        runner = Runner(plan, env)
        for image in (plan.pocket_image, plan.browser_image):
            runner.run(("docker", "pull", "--platform", "linux/amd64", image), timeout=600)
        runner.run(("go", "test", "-mod=readonly", "-c", "-tags=realidp", "-o", str(plan.path("rp") / "rp-driver.test"), "."),
                   cwd=ROOT / "experiments/identity", extra_env={"CGO_ENABLED": "0", "GOTOOLCHAIN": "local", "GOWORK": "off"}, timeout=600)
        prepare_driver(plan, pins)
        plan, canaries = make_tls_and_keys(plan, runner)
        runner = Runner(plan, env)

        runner.run(pocket_argv(plan))
        runner.pid = int(runner.run(("docker", "inspect", "--format", "{{.State.Pid}}", plan.pocket)).strip())
        deadline = time.monotonic() + READINESS_SECONDS
        while True:
            if runner.run(("docker", "inspect", "--format", "{{.State.Running}}", plan.pocket)).strip() != b"true":
                raise GateFailure(69, "pocket_exited")
            try:
                observe_namespace(runner, "pocket")
                break
            except GateFailure:
                if time.monotonic() > deadline:
                    raise GateFailure(69, "pocket_readiness") from None
                time.sleep(2)

        drive_browser(plan, runner)
        observe_namespace(runner, "after")
        result_path = plan.path("exchange") / "result.json"
        if not result_path.is_file() or result_path.is_symlink():
            raise GateFailure(69, "browser_result_missing")
        items = validate_items(result_path.read_bytes())
        diagnostics = validate_diagnostics(result_path.read_bytes())
        client_secret = plan.path("exchange") / "client-secret"
        if client_secret.is_file():
            canaries.append(client_secret.read_bytes())
        # A driver that reports every item as passed but whose RP test exited non-zero is not a pass; a missing code fails closed.
        if strict_json_loads(result_path.read_bytes()).get("rp_exit_code") != 0:
            raise GateFailure(69, "rp_test_exit")
    except GateFailure as error:
        failure, exit_code = error.owner, error.code
        print(f"identity_realidp_runtime failure={error.owner}", file=sys.stderr)
    finally:
        cleaned = cleanup(root, plan, runner)
    ok = passed(items, cleaned, failure)
    record = {
        "schema_version": 1, "result": RESULT_NAME, "passed": ok, "failure": failure,
        "checkout_sha": env["GITHUB_SHA"], "run_id": env["GITHUB_RUN_ID"], "run_attempt": env["GITHUB_RUN_ATTEMPT"],
        "images": [
            {"name": name, "version": pin["version"], "index_digest": pin["index_digest"],
             "child_digest": (plan.pocket_image if name == "pocket-id" else plan.browser_image).rsplit("@", 1)[1] if plan else None}
            for name, pin in pins["images"].items()
        ],
        "playwright_npm_version": pins["npm"]["playwright"]["version"],
        "items": items, "diagnostics": diagnostics, "constraints": list(CONSTRAINTS), "cleanup": cleaned,
        "elapsed_seconds": int(time.monotonic() - began),
    }
    write_public_result(ROOT / PUBLIC_RESULT, record, canaries)
    print(f"identity_realidp_runtime result={'pass' if ok else 'fail'}")
    return 0 if ok else exit_code or 1


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=("run",))
    parser.parse_args(argv)
    try:
        return run_harness(dict(os.environ))
    except GateFailure as error:
        print("E_INPUT_INVALID" if error.code == 65 else "E_NOT_AUTHORIZED", file=sys.stderr)
        print(f"gate_failure_owner={error.owner}", file=sys.stderr)
        return error.code
    except EvidenceError as error:
        print("E_INPUT_INVALID", file=sys.stderr)
        print(f"evidence_error_code={error.code}", file=sys.stderr)
        return 65
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print("E_NOT_AUTHORIZED", file=sys.stderr)
        print(f"runtime_error={type(error).__name__}", file=sys.stderr)
        return 69


if __name__ == "__main__":
    sys.exit(main())
