#!/usr/bin/env python3
"""Validate, deploy, or smoke-test reviewed Differently Helm values, and apply
the reviewed setup file (differently.yaml) to the deployed control plane."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import time


def run(*args, timeout=60):
    result = subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True,
                            text=True, timeout=timeout)
    if result.returncode:
        # Helm manifests and server diagnostics can contain credentials.
        command = args[3] if args[1:3] == ("--output", "json") else args[1]
        raise ValueError(f"{Path(args[0]).name} {command} exited {result.returncode}")
    return result.stdout


def smoke(args, result):
    if not all(os.environ.get(key) for key in
               ("DIFFERENTLY_URL", "DIFFERENTLY_API_KEY", "DIFFERENTLY_PROJECT")):
        raise ValueError("Set DIFFERENTLY_URL, DIFFERENTLY_API_KEY and DIFFERENTLY_PROJECT")
    if not args.pool:
        raise ValueError("Specify at least one expected --pool")
    result["sandboxes"] = []
    for pool in args.pool:
        cli = (args.cli, "--output", "json", "sandbox")
        created = json.loads(run(*cli, "create", "--pool", pool, "--ttl", "600"))
        sandbox = created["id"]
        record = {"id": sandbox, "pool": pool, "executed": False, "terminated": False}
        result["sandboxes"].append(record)
        try:
            current = json.loads(run(*cli, "wait", sandbox, "--timeout", "3m", timeout=190))
            if current["pool"] != pool:
                raise ValueError("Sandbox landed outside the requested pool")
            if run(*cli, "exec", sandbox, "--", "echo", "differently-ci").strip() != "differently-ci":
                raise ValueError("Sandbox command output did not match")
            record["executed"] = True
        finally:
            run(*cli, "delete", sandbox)
            for _ in range(30):
                current = json.loads(run(*cli, "get", sandbox, timeout=10))
                if current["status"] == "terminated":
                    record["terminated"] = True
                    break
                time.sleep(2)
            if not record["terminated"]:
                raise ValueError("Sandbox termination was not confirmed")


def setup(args, result):
    path = Path(args.file).resolve(strict=True)
    result["fileSha256"] = hashlib.sha256(path.read_bytes()).hexdigest()
    if args.offline:
        out = run(args.cli, "diff", "--offline", "-f", str(path))
        result["validation"] = "offline-read"
        result["summary"] = out.strip()
        return
    if not all(os.environ.get(key) for key in ("DIFFERENTLY_URL", "DIFFERENTLY_API_KEY")):
        raise ValueError("Set DIFFERENTLY_URL and an operator key in DIFFERENTLY_API_KEY")
    # The setup file holds credential references, never values, so apply's
    # plan and the server's refusals are safe to show.
    applied = subprocess.run((args.cli, "apply", "-f", str(path)), stdin=subprocess.DEVNULL,
                             capture_output=True, text=True, timeout=300)
    result["plan"] = applied.stdout.strip().splitlines()[-20:]
    if applied.returncode:
        lines = [line.strip() for line in applied.stderr.splitlines() if line.strip()]
        reason = " / ".join(lines[-4:]) or "no reason given"
        raise ValueError(f"differently apply exited {applied.returncode}: {reason}")
    left = json.loads(run(args.cli, "--output", "json", "diff", "-f", str(path)))
    result["toApply"], result["blocked"] = left["toApply"], left["blocked"]
    if left["toApply"] or left["blocked"]:
        raise ValueError("The server still differs from the setup file after apply")


def helm(args, result):
    chart = Path(args.chart).resolve(strict=True)
    values = [Path(path).resolve(strict=True) for path in args.values]
    result["valuesSha256"] = [hashlib.sha256(path.read_bytes()).hexdigest() for path in values]
    values_flags = tuple(flag for path in values for flag in ("-f", str(path)))
    if chart.is_file():
        if not args.chart_sha256:
            raise ValueError("A chart archive requires --chart-sha256")
        if hashlib.sha256(chart.read_bytes()).hexdigest() != args.chart_sha256:
            raise ValueError("Chart archive SHA-256 mismatch")
    metadata = run("helm", "show", "chart", str(chart))
    if not re.search(r"^name: differently$", metadata, re.MULTILINE):
        raise ValueError("Expected the differently chart")
    if not re.search(r"^version: ['\"]?" + re.escape(args.chart_version) + r"['\"]?$",
                     metadata, re.MULTILINE):
        raise ValueError("Chart version mismatch")
    run("helm", "lint", str(chart), "--namespace", args.namespace, *values_flags, "--strict")
    target = ("--namespace", args.namespace, "--kube-context", args.context)
    if args.stage == "plan":
        run("helm", "template", args.release, str(chart), *target, *values_flags)
        run("helm", "template", args.release, str(chart), *target, *values_flags, "--is-upgrade")
        result["validation"] = "offline-render"
        return
    command = ("helm", "upgrade", "--install", args.release, str(chart), *target,
               *values_flags, "--reset-values", "--wait", "--timeout", args.timeout)
    run(*command, "--dry-run=server", "--hide-secret", timeout=120)
    if args.rollback:
        # --atomic is supported by Helm 3 and remains an alias in Helm 4.
        command += ("--atomic",)
    run(*command, timeout=1200)
    status = json.loads(run("helm", "status", args.release, *target, "-o", "json"))
    result["revision"] = status["version"]
    if status["info"]["status"] != "deployed":
        raise ValueError("Helm release is not deployed")


def stop(_signum, _frame):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_subparsers(dest="stage", required=True)
    for stage in ("plan", "deploy"):
        command = modes.add_parser(stage)
        for flag in ("context", "namespace", "release", "chart", "chart-version"):
            command.add_argument("--" + flag, required=True)
        command.add_argument("--values", action="append", required=True)
        command.add_argument("--chart-sha256")
        if stage == "deploy":
            command.add_argument("--timeout", default="5m")
            command.add_argument("--rollback", action="store_true")
    command = modes.add_parser("verify")
    command.add_argument("--cli", default="differently")
    command.add_argument("--pool", action="append")
    command = modes.add_parser("setup")
    command.add_argument("--cli", default="differently")
    command.add_argument("--file", required=True)
    command.add_argument("--offline", action="store_true")
    args = parser.parse_args()
    result = {"stage": args.stage, "ok": False}
    if args.stage in ("plan", "deploy"):
        result.update(context=args.context, namespace=args.namespace,
                      release=args.release, chartVersion=args.chart_version)
    signal.signal(signal.SIGTERM, stop)
    try:
        {"verify": smoke, "setup": setup}.get(args.stage, helm)(args, result)
        result["ok"] = True
    except (subprocess.TimeoutExpired, OSError, KeyboardInterrupt, KeyError, TypeError, json.JSONDecodeError) as exc:
        result["error"] = type(exc).__name__
    except ValueError as exc:
        result["error"] = str(exc)
    print(json.dumps(result))
    return 0 if result["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
