#!/usr/bin/env python3
"""Exercise requirements-based placement or reopen an existing workspace."""

import argparse
import hashlib
import json
import os
import time
import uuid

from differently import Differently


def wait_open(client, workspace, operation, timeout=660):
    deadline = time.monotonic() + timeout
    while operation["status"] not in ("succeeded", "failed"):
        if time.monotonic() >= deadline:
            raise RuntimeError(f"Timed out waiting for {operation['id']}")
        time.sleep(2)
        operation = client.workspaces.operation(workspace, operation["id"])
    if operation["status"] == "failed":
        raise RuntimeError(f"Open {operation['id']} failed: {operation.get('error', 'inspect the operation')}")
    return operation["result"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--request-id", default=None, help="Keep the same key when retrying the same request")
    commands = parser.add_subparsers(dest="command", required=True)
    launch = commands.add_parser("launch", help="Preview, optionally launch, then delete the sandbox")
    launch.add_argument("--template")
    launch.add_argument("--require", action="append", default=[])
    launch.add_argument("--prefer", action="append", default=[])
    launch.add_argument("--pool", action="append", default=[])
    launch.add_argument("--allow-egress", action="append", choices=("none", "allowlist", "public"), default=[])
    launch.add_argument("--expect-refusal", choices=("no_eligible_pool", "unsupported_capability"))
    reopen = commands.add_parser("open", help="Reopen an operator-prepared workspace")
    reopen.add_argument("workspace")
    reopen.add_argument("--expect-action", choices=("initialized", "reused", "resumed", "restarted", "restored"))
    reopen.add_argument("--expect-pool")
    reopen.add_argument("--check-file", help="Absolute path to hash after readiness")
    args = parser.parse_args()
    if not all(os.environ.get(key) for key in ("DIFFERENTLY_URL", "DIFFERENTLY_API_KEY")):
        parser.error("Set DIFFERENTLY_URL and DIFFERENTLY_API_KEY")
    client = Differently()
    principal = client.me()
    if principal["operator"] or not principal["projectId"]:
        parser.error("Use a project-scoped key")
    print(json.dumps({"version": client.version(), "project": principal["projectId"]}), flush=True)
    request_id = args.request_id or str(uuid.uuid4())
    if args.command == "open":
        initial = client.workspaces.open(args.workspace, request_id)
        replay = client.workspaces.open(args.workspace, request_id)
        if initial["id"] != replay["id"]:
            raise RuntimeError("Retry returned a different operation")
        print(json.dumps({"operationId": initial["id"], "workspaceId": args.workspace}), flush=True)
        result = wait_open(client, args.workspace, replay)
        if args.expect_action and result["action"] != args.expect_action:
            raise RuntimeError(f"Expected {args.expect_action}, got {result['action']}")
        if args.expect_pool and result["pool"] != args.expect_pool:
            raise RuntimeError(f"Expected {args.expect_pool}, got {result['pool']}")
        output = {"result": result}
        if args.check_file:
            data = client.sandboxes.get(result["sandboxId"]).files.read(args.check_file)
            output["sha256"] = hashlib.sha256(data).hexdigest()
        print(json.dumps(output), flush=True)
        return

    placement = {}
    if args.pool:
        placement["allowedPools"] = args.pool
    if args.allow_egress:
        placement["allowedEgress"] = args.allow_egress
    request = dict(template=args.template, capabilities=args.require or None,
                   preferred_capabilities=args.prefer or None, placement=placement or None)
    preview = client.sandboxes.preview(**request)
    print(json.dumps({"preview": preview}), flush=True)
    if args.expect_refusal:
        if preview.get("refusal", {}).get("code") != args.expect_refusal:
            raise RuntimeError("Preview returned an unexpected refusal result")
        return
    if preview["accepted"] != 1:
        raise RuntimeError("Preview refused the launch")
    sandbox = client.sandboxes.create(wait=False, idempotency_key=request_id, **request)
    try:
        sandbox.wait("running", timeout=180)
        selected = sandbox.info["decision"]["selected"]
        if selected["pool"] != sandbox.info["pool"] or not set(args.require).issubset(selected["effectiveCapabilities"]):
            raise RuntimeError("Actual placement did not match the launch contract")
        print(json.dumps({"sandboxId": sandbox.id, "selected": selected}), flush=True)
    finally:
        sandbox.delete()
        sandbox.wait("terminated", timeout=180)


if __name__ == "__main__":
    main()
