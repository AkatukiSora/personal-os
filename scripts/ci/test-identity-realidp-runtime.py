"""Regression tests for the Pocket ID runtime harness gates.

Nothing here starts Docker, a browser, an IdP, or a network request. The tests protect the boundaries that keep an
untrusted image and a hostile IdP response away from the runner: the container shape, the command allowlist, the
listener gate, the result allowlist and the dispatch guard.
"""
from __future__ import annotations

import importlib.util
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

SCRIPT = Path(__file__).resolve().parents[2] / "scripts/ci/identity-realidp-runtime.py"


def load_runtime():
    sys.path.insert(0, str(SCRIPT.parent))
    spec = importlib.util.spec_from_file_location("identity_realidp_runtime_fixture", SCRIPT)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


RT = load_runtime()
POCKET_SOCKETS = (
    'tcp   LISTEN 0 4096 127.0.0.1:1411 0.0.0.0:* users:(("pocket-id",pid=7,fd=8))\n'
    'udp   UNCONN 0 0    127.0.0.1:1414 0.0.0.0:* users:(("pocket-id",pid=7,fd=9))\n'
)
RP_SOCKET = 'tcp   LISTEN 0 4096 127.0.0.1:8443 0.0.0.0:* users:(("rp-driver.test",pid=9,fd=3))\n'
LOOPBACK_ONLY = "1: lo: <LOOPBACK,UP,LOWER_UP> mtu 65536 qdisc noqueue state UNKNOWN\n"


def make_plan(root: str):
    return RT.Plan(Path(root), "abc12345", 1001, 1001, f"ghcr.io/pocket-id/pocket-id@sha256:{'a' * 64}",
                   f"mcr.microsoft.com/playwright@sha256:{'b' * 64}", "A" * 43 + "=")


def passing_items():
    return [{"id": name, "status": "pass", "reason": "ok", "http_status": None, "elapsed_ms": 1} for name in RT.ITEM_IDS]


def hosted_env(temp: str) -> dict[str, str]:
    return {
        "GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "github-hosted", "GITHUB_EVENT_NAME": "workflow_dispatch",
        "GITHUB_REF": "refs/heads/main", "GITHUB_SHA": "c" * 40, "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "1", "RUNNER_TEMP": temp,
    }


class RuntimeGateTests(unittest.TestCase):
    # Why: 供給監査を通っただけの外部imageを、host資源や外向き通信へ触れる形で起動しない。
    # Risk: containerにhost network・公開port・特権・docker socket・書込可能な根を足す変更が、起動前に気づかれない。
    # Contract: POC-013 / realidp_container_isolation。Pocketは--network=none、browserはPocketのnamespaceだけに参加する。両方ともread-only・全capability破棄・digest固定で、公開port/特権/host PID・IPC/docker socket/env継承を含まない。bind mountは私有領域内で、書込可能なのはexchangeだけである。
    def test_container_argv_keeps_the_isolation_shape(self):
        with tempfile.TemporaryDirectory() as temp:
            plan = make_plan(temp)
            self.assertEqual([t for t in RT.pocket_argv(plan) if t.startswith("--network")], ["--network=none"])
            self.assertEqual([t for t in RT.browser_argv(plan) if t.startswith("--network")], [f"--network=container:{plan.pocket}"])
            for argv in (RT.pocket_argv(plan), RT.browser_argv(plan)):
                image = next(i for i, token in enumerate(argv) if re.search(r"@sha256:[0-9a-f]{64}$", token))
                options = argv[2:image]
                self.assertTrue({"--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges"} <= set(options))
                self.assertFalse({"--privileged", "-p", "-P", "-v", "--publish", "--volume", "--pid=host", "--ipc=host", "--userns=host"} & set(options))
                self.assertFalse([t for t in options if t.startswith(("--cap-add", "--device", "--add-host", "--dns", "--env-file", "--network=host"))])
                self.assertFalse([t for t in argv if "docker.sock" in t])
                for token in options:
                    if token.startswith("--env="):
                        self.assertRegex(token, r"^--env=[A-Z_]+=")
                        self.assertNotRegex(token.split("=")[1], r"TOKEN|SECRET|GITHUB|PASSWORD")
                    if token.startswith("--mount="):
                        source = re.search(r"src=([^,]+)", token).group(1)
                        self.assertTrue(source.startswith(temp))
                        self.assertEqual(token.endswith(",readonly"), "dst=/exchange" not in token)

    # Why: 承認した固定commandの外へ、harnessの経路から別のDocker操作を通さない。
    # Risk: argvの一部だけ書き換える（host network追加、tag参照、docker exec等）変更が実行される。
    # Contract: POC-013 / realidp_command_allowlist。許可集合に完全一致しないargvはprocessを起動せず拒否する。許可されたargvだけが起動する。
    def test_runner_refuses_anything_outside_the_exact_command_set(self):
        with tempfile.TemporaryDirectory() as temp:
            plan = make_plan(temp)
            runner = RT.Runner(plan, {"PATH": "/usr/bin"})
            pocket = list(RT.pocket_argv(plan))
            browser = list(RT.browser_argv(plan))
            swapped = [t if not t.startswith("--network") else "--network=host" for t in pocket]
            deviations = [
                tuple(swapped), (*pocket[:3], "-p", "1411:1411", *pocket[3:]), (*browser[:2], "--privileged", *browser[2:]),
                tuple(t for t in browser if t != "--read-only"),
                tuple(t if "@sha256:" not in t else "ghcr.io/pocket-id/pocket-id:v3.0.0" for t in pocket),
                (*pocket[:3], "--mount=type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock", *pocket[3:]),
                ("docker", "exec", plan.pocket, "sh"), ("docker", "run", "--network=host", "alpine"),
            ]
            with patch.object(RT.subprocess, "run") as run:
                for argv in deviations:
                    with self.assertRaises(RT.GateFailure):
                        runner.run(argv)
                run.assert_not_called()
                run.return_value = subprocess.CompletedProcess([], 0, b"", b"")
                runner.run(tuple(pocket))
                run.assert_called_once()

    # Why: 外部imageが想定外のportを開いても、未検査のまま認証試験へ進まない。
    # Risk: IPv6やwildcard bind、未知のowner、同一address:portに別ownerが並ぶ行、検査不能を成功扱いして、共有namespaceの暴露を見逃す。
    # Contract: POC-013 / realidp_listener_gate。段階ごとの許可listenerと完全に一致するときだけ通る。未起動roleの除外は段階表だけで行い、未知listener・owner不明・空出力・loopback以外のinterfaceは拒否する。
    def test_listener_gate_fails_closed(self):
        RT.check_listeners("pocket", POCKET_SOCKETS, LOOPBACK_ONLY)
        RT.check_listeners("bootstrap_done", POCKET_SOCKETS, LOOPBACK_ONLY)
        RT.check_listeners("rp_up", POCKET_SOCKETS + RP_SOCKET, LOOPBACK_ONLY)
        RT.check_listeners("after", POCKET_SOCKETS, LOOPBACK_ONLY)
        rejected = {
            "rp_after_stop": ("after", POCKET_SOCKETS + RP_SOCKET, LOOPBACK_ONLY),
            "rp_missing": ("rp_up", POCKET_SOCKETS, LOOPBACK_ONLY),
            "extra_tcp": ("pocket", POCKET_SOCKETS + "tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:((\"sshd\",pid=1,fd=3))\n", LOOPBACK_ONLY),
            "ipv6_wildcard": ("pocket", POCKET_SOCKETS + "tcp LISTEN 0 4096 [::]:1411 [::]:* users:((\"pocket-id\",pid=7,fd=10))\n", LOOPBACK_ONLY),
            "wrong_owner": ("pocket", POCKET_SOCKETS.replace("pocket-id", "other"), LOOPBACK_ONLY),
            "second_owner_on_same_port": ("pocket", POCKET_SOCKETS + 'tcp   LISTEN 0 4096 127.0.0.1:1411 0.0.0.0:* users:(("rogue",pid=8,fd=3))\n', LOOPBACK_ONLY),
            "unknown_owner": ("pocket", re.sub(r" users:.*", "", POCKET_SOCKETS), LOOPBACK_ONLY),
            "unreachable": ("pocket", "", LOOPBACK_ONLY),
            "outbound_interface": ("pocket", POCKET_SOCKETS, LOOPBACK_ONLY + "2: eth0@if5: <BROADCAST,UP> mtu 1500\n"),
        }
        for name, (stage, sockets, links) in rejected.items():
            with self.subTest(name), self.assertRaises(RT.GateFailure):
                RT.check_listeners(stage, sockets, links)

    # Why: 起動したcontainerが `docker rm` 後も残るとき、cleanup成功として公開結果に載せない。
    # Risk: rm後に残ったcontainerを数え損ね、残存0と報告して資源を後続の実行へ持ち越す。
    # Contract: POC-013 / realidp_cleanup_count。cleanupはrm後も残るcontainerだけを数え、全て消えたときは0を返す。
    def test_cleanup_counts_only_containers_that_survive_removal(self):
        class FakeDocker:
            def __init__(self, plan, stubborn):
                self.alive, self.stubborn = {plan.browser, plan.pocket}, stubborn

            def run(self, argv):
                if argv[1] == "rm":
                    if argv[-1] != self.stubborn:
                        self.alive.discard(argv[-1])
                    return b""
                return b"id\n" if argv[-1].removeprefix("name=") in self.alive else b""

        plan = make_plan("/unused")
        self.assertEqual(RT.cleanup(None, plan, FakeDocker(plan, plan.pocket)), {"containers_remaining": 1, "private_root_removed": True})
        self.assertEqual(RT.cleanup(None, plan, FakeDocker(plan, None)), {"containers_remaining": 0, "private_root_removed": True})

    # Why: IdPやbrowser由来の自由文・未知項目・欠落を、公開結果の成功として扱わない。
    # Risk: 欠落や未観測をpassに数える、固定語彙外の文字列が公開される、cleanup失敗が成功に見える。
    # Contract: POC-013 / realidp_result_allowlist。固定のid・status・reason・数値範囲だけを受理し、未報告の項目はnot_runでpassにならない。全項目pass・container残存0・私有領域削除・gate失敗なしのときだけpassedとする。
    def test_result_is_allowlisted_and_unobserved_is_not_a_pass(self):
        complete = RT.validate_items(json.dumps({"items": passing_items()}).encode())
        clean = {"containers_remaining": 0, "private_root_removed": True}
        self.assertTrue(RT.passed(complete, clean, None))
        partial = RT.validate_items(json.dumps({"items": passing_items()[1:]}).encode())
        self.assertEqual(partial[0]["status"], "not_run")
        self.assertFalse(RT.passed(partial, clean, None))
        self.assertFalse(RT.passed(complete, {**clean, "containers_remaining": 1}, None))
        self.assertFalse(RT.passed(complete, {**clean, "private_root_removed": False}, None))
        self.assertFalse(RT.passed(complete, clean, "listener_allowlist"))
        first = passing_items()[0]
        for mutation in (
            {"id": "unknown_item"}, {"reason": "free text from the idp"}, {"status": "fail"}, {"status": "skipped"},
            {"http_status": 99}, {"http_status": "200"}, {"elapsed_ms": -1}, {"elapsed_ms": True}, {"extra": 1},
        ):
            with self.subTest(mutation), self.assertRaises(RT.GateFailure):
                RT.validate_items(json.dumps({"items": [{**first, **mutation}]}).encode())

    # Why: 私有領域の秘密が公開artifactに混入しても、そのままuploadされる形で書かない。
    # Risk: client secretやTLS鍵が結果ファイルへ流れ、秘密を含むartifactが残る。
    # Contract: POC-013 / realidp_secret_canary。結果に秘密canaryが現れた場合はfileを書かずに拒否し、現れない場合だけ0600で書く。
    def test_public_result_is_not_written_when_a_secret_appears(self):
        with tempfile.TemporaryDirectory() as temp:
            destination = Path(temp) / "out" / "result.json"
            record = {"run_id": "synthetic-secret-value"}
            with self.assertRaises(RT.GateFailure):
                RT.write_public_result(destination, record, [b"synthetic-secret-value"])
            self.assertFalse(destination.exists())
            RT.write_public_result(destination, record, [b"another-secret"])
            self.assertEqual(destination.stat().st_mode & 0o777, 0o600)

    # Why: IdPを起動できる経路をmainの手動dispatchだけに閉じる。
    # Risk: PR・別ref・手元実行から実image起動へ到達する。
    # Contract: POC-013 / realidp_dispatch_guard。GitHub hosted runnerのmain workflow_dispatch以外では、いかなる外部commandも起動する前に拒否する。
    def test_only_a_hosted_main_dispatch_can_start_the_run(self):
        with tempfile.TemporaryDirectory() as temp:
            self.assertEqual(RT.require_hosted_dispatch(hosted_env(temp)), Path(temp))
            for name, value in (("GITHUB_EVENT_NAME", "pull_request"), ("GITHUB_EVENT_NAME", "push"), ("GITHUB_REF", "refs/heads/topic"),
                                ("RUNNER_ENVIRONMENT", "self-hosted"), ("GITHUB_ACTIONS", ""), ("GITHUB_SHA", "main"), ("RUNNER_TEMP", "relative")):
                with self.subTest(name, value=value), self.assertRaises(RT.GateFailure):
                    RT.require_hosted_dispatch({**hosted_env(temp), name: value})
            with patch.dict(os.environ, {}, clear=True), patch.object(RT.subprocess, "run") as run, patch.object(RT.subprocess, "Popen") as popen:
                self.assertEqual(RT.main(["run"]), 69)
                run.assert_not_called()
                popen.assert_not_called()


if __name__ == "__main__":
    unittest.main()
