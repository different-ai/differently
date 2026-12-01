#!/usr/bin/env python3
"""Launch the same app through the Differently project API."""

import argparse
import http.cookiejar
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
import webbrowser

from differently import Differently

APP = """from html import escape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        marker = Path("/tmp/dly-app-marker").read_text()
        body = ("<!doctype html><title>Differently project demo</title>"
                "<h1>Differently project demo</h1><p>" + escape(marker) + "</p>").encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
"""
START = """import subprocess, sys
subprocess.Popen([sys.executable, "/tmp/dly-app.py"], stdin=subprocess.DEVNULL,
                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                 start_new_session=True)
"""


def command(sandbox, args, timeout=20):
    result = sandbox.exec(args, timeout_seconds=timeout)
    if result.exit_code != 0:
        raise RuntimeError(f"Sandbox command exited {result.exit_code}")
    return result.stdout


def browser_check(url, marker, chrome, open_browser):
    client = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    request = urllib.request.Request(url, headers={"User-Agent": "Mozilla/5.0 Chrome/131.0 Safari/537.36"})
    for attempt in range(30):
        try:
            with client.open(request, timeout=5) as response:
                if response.status != 200 or marker.encode() not in response.read():
                    raise RuntimeError("The browser route served unexpected content")
            break
        except urllib.error.HTTPError as error:
            if error.code not in (502, 503) or attempt == 29:
                raise RuntimeError(f"Sandbox route returned HTTP {error.code}") from None
            time.sleep(0.5)
        except urllib.error.URLError:
            raise RuntimeError("The sandbox hostname is unreachable from this client") from None
    if chrome:
        with tempfile.TemporaryDirectory(prefix="dly-browser-") as profile:
            try:
                result = subprocess.run([chrome, "--headless", "--no-first-run",
                                         f"--user-data-dir={profile}", "--dump-dom", url],
                                        text=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                        timeout=45, check=False)
            except subprocess.TimeoutExpired:
                raise RuntimeError("Chrome timed out rendering the sandbox") from None
            if result.returncode or marker not in result.stdout:
                raise RuntimeError("Chrome did not render the sandbox marker")
    if open_browser:
        webbrowser.open(url)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--template", default="project-web")
    parser.add_argument("--pool", action="append", default=[], help="Repeat to target multiple pools")
    parser.add_argument("--require", action="append", default=[])
    parser.add_argument("--mode", choices=("native", "gateway"))
    parser.add_argument("--run-id", default=None, help="Retain this identifier if you retry a workflow")
    parser.add_argument("--chrome", help="Chrome or Chromium executable for headless verification")
    parser.add_argument("--open", action="store_true", help="Open the signed URL in a browser")
    parser.add_argument("--next-pool", help="Pause for an operator placement change, then verify this pool")
    parser.add_argument("--egress-probe", type=Path, help="Optional Python egress probe for operator fixtures")
    parser.add_argument("--fixture-ca", type=Path, help="Trust certificate for the fixture services")
    parser.add_argument("--denied-ip", action="append", default=[], metavar="POOL=IP")
    args = parser.parse_args()
    try:
        denied = dict(item.split("=", 1) for item in args.denied_ip)
    except ValueError:
        parser.error("--denied-ip must use POOL=IP")
    if args.egress_probe and not args.fixture_ca:
        parser.error("--egress-probe needs --fixture-ca and each --denied-ip")
    for name in ("DIFFERENTLY_URL", "DIFFERENTLY_API_KEY"):
        if not os.environ.get(name):
            parser.error(f"Set {name} explicitly")
    client = Differently()
    principal = client.me()
    if principal["operator"] or not principal["projectId"]:
        parser.error("Use a project-scoped sandbox credential")
    capabilities = sorted(set(["exec", "files", "ports.expose"] + args.require))
    run_id = args.run_id or str(uuid.uuid4())
    print(json.dumps({"version": client.version(), "project": principal["projectId"],
                      "runId": run_id, "profiles": [p["name"] for p in client.profiles.list()],
                      "pools": client.capabilities.list(), "quotas": client.quotas.get()}), flush=True)
    if args.template not in {t["name"] for t in client.templates.list()}:
        parser.error(f"Configured template {args.template!r} was not discovered")
    tracked = []

    def create(pool, index):
        request = dict(template=args.template, resources={"cpu": 1, "memoryMiB": 512, "diskGiB": 1},
                       capabilities=capabilities, ttl_seconds=900,
                       placement={"allowedPools": [pool]} if pool else None)
        preview = client.sandboxes.preview(**request)
        print(json.dumps({"target": pool, "preview": preview}), flush=True)
        if preview["accepted"] != 1:
            raise RuntimeError("Placement preview refused the request")
        key = f"{run_id}-{index}"
        sandbox = client.sandboxes.create(wait=False, idempotency_key=key, **request)
        tracked.append(sandbox)
        replay = client.sandboxes.create(wait=False, idempotency_key=key, **request)
        if replay.id != sandbox.id:
            tracked.append(replay)
            raise RuntimeError("Create replay returned a different sandbox ID")
        sandbox.wait(timeout=180)
        return sandbox

    try:
        initial = []
        for index, pool in enumerate(args.pool or [None]):
            sandbox = create(pool, index)
            placed = sandbox.info["pool"]
            if pool and placed != pool:
                raise RuntimeError("Sandbox landed outside the requested pool")
            marker = f"{placed} | {sandbox.info.get('region', '')} | {sandbox.id}"
            sandbox.files.write("/tmp/dly-app.py", APP)
            sandbox.files.write("/tmp/dly-app-marker", marker)
            if sandbox.files.read_text("/tmp/dly-app-marker") != marker:
                raise RuntimeError("File round trip returned different data")
            command(sandbox, ["python", "-c", START])
            address = sandbox.expose_port(8080, mode=args.mode)
            browser_check(address["url"], marker, args.chrome, args.open)
            parsed = urllib.parse.urlsplit(address["url"])
            record = {"id": sandbox.id, "pool": placed, "region": sandbox.info.get("region"),
                      "browser": {"origin": f"{parsed.scheme}://{parsed.netloc}",
                                  "mode": address.get("mode"), "expiresAt": address.get("expiresAt"),
                                  "status": 200, "chrome": bool(args.chrome)},
                      "idempotentReplay": True, "fileRoundTrip": True}
            if args.egress_probe:
                sandbox.files.write("/tmp/dly-egress.py", args.egress_probe.read_bytes())
                sandbox.files.write("/tmp/dly-fixture.crt", args.fixture_ca.read_bytes())
                record["egress"] = command(sandbox, ["python", "/tmp/dly-egress.py",
                                                    "/tmp/dly-fixture.crt", denied[placed]]).splitlines()
            print(json.dumps(record), flush=True)
            initial.append((sandbox, placed, address["url"], marker))
        if args.next_pool:
            print(f"Operator, redirect new work to {args.next_pool}, then press Enter.", file=sys.stderr, flush=True)
            input()
            next_sandbox = create(None, len(initial))
            if next_sandbox.info["pool"] != args.next_pool or any(
                s.refresh().info.get("pool") != p or s.status != "running" for s, p, _, _ in initial
            ):
                raise RuntimeError("Routing did not preserve existing placements")
            for _, _, url, marker in initial:
                browser_check(url, marker, chrome=None, open_browser=False)
            print(json.dumps({"newId": next_sandbox.id, "nextPool": args.next_pool,
                              "existingPlacementsPreserved": True, "existingBrowserRoutesPreserved": True}), flush=True)
    finally:
        failures = []
        for sandbox in reversed(tracked):
            try:
                sandbox.delete().wait("terminated", timeout=120)
                print(json.dumps({"id": sandbox.id, "status": sandbox.status}), flush=True)
            except Exception as error:
                failures.append(sandbox.id)
                print(f"Cleanup did not converge for {sandbox.id} ({type(error).__name__})", flush=True)
        if failures:
            raise RuntimeError("Use the listed sandbox IDs to retry deletion")


if __name__ == "__main__":
    main()
