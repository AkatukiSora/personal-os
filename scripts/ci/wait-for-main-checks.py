#!/usr/bin/env python3
"""Wait for successful exact-SHA go and docs runs before GHCR publication."""

import json
import subprocess
import sys
import time


def latest_run(workflow, sha):
    result = subprocess.run(
        [
            "gh",
            "run",
            "list",
            "--workflow",
            workflow,
            "--branch",
            "main",
            "--commit",
            sha,
            "--limit",
            "100",
            "--json",
            "headSha,event,status,conclusion,createdAt",
        ],
        check=True,
        capture_output=True,
        text=True,
    )
    runs = [
        run
        for run in json.loads(result.stdout)
        if run["headSha"] == sha and run["event"] == "push"
    ]
    return max(runs, key=lambda run: run["createdAt"], default=None)


sha = sys.argv[1]
deadline = time.monotonic() + 600
pending = {"go.yaml", "ci.yaml"}
while pending and time.monotonic() < deadline:
    for workflow in tuple(pending):
        run = latest_run(workflow, sha)
        if run is None:
            continue
        if run["status"] == "completed":
            if run["conclusion"] != "success":
                print(
                    f"{workflow} for {sha} completed with {run['conclusion']}",
                    file=sys.stderr,
                )
                raise SystemExit(1)
            pending.remove(workflow)
    if pending:
        time.sleep(10)

if pending:
    print(
        f"timed out waiting for exact-SHA workflows: {', '.join(sorted(pending))}",
        file=sys.stderr,
    )
    raise SystemExit(1)
print(f"Exact-SHA go and docs workflows passed: {sha}")
