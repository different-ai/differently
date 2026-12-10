#!/usr/bin/env python3
"""Run the two-pool demo with a private session directory and open forwards."""

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("session", type=Path, help="mode-0700 directory with the demo files")
parser.add_argument("--cli", default="differently")
parser.add_argument("--chrome")
parser.add_argument("--cleanup", action="store_true")
parser.add_argument("--pause-before-switch", action="store_true")
args = parser.parse_args()
session = args.session.absolute()
here = Path(__file__).resolve().parent
os.umask(0o077)
if session.stat().st_mode & 0o077:
    parser.error("session directory must be private")
env = dict(os.environ, DIFFERENTLY_URL="http://127.0.0.1:18080")
env["DIFFERENTLY_API_KEY"] = (session / "operator").read_text().strip()
env["KUBECONFIG"] = str(session / "kubeconfig")
state = session / "live-sandbox-ids.txt"
if state.exists() and not args.cleanup:
    parser.error("session already contains demo sandbox IDs")
if not args.chrome and not args.cleanup:
    parser.error("--chrome is required for browser verification")
verify = session / "demo-result.json"


def cli(*words):
    return subprocess.check_output((args.cli, *words), env=env, text=True, timeout=180).strip()


def req(url, key, data=None, header="Authorization"):
    headers = {header: key}
    if data is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(data).encode()
    request = urllib.request.Request(url, headers=headers, data=data)
    with urllib.request.urlopen(request, timeout=20) as response:
        return json.load(response)


def api(path, data=None):
    return req(env["DIFFERENTLY_URL"] + path, "Bearer " + env["DIFFERENTLY_API_KEY"], data)


def backend(cloud, sb):
    port = {"azure": 18090, "gcp": 18092}[cloud]
    query = urllib.parse.urlencode({"metadata": "differently-sandbox-id=" + sb})
    key = (session / (cloud + "-key")).read_text().strip()
    return req(f"http://127.0.0.1:{port}/v1/sandboxes?" + query, key, header="OPEN-SANDBOX-API-KEY")["items"]


def save(report):
    verify.write_text(json.dumps(report, indent=2) + "\n")


def create(cloud=None):
    flags = ["--pool", cloud] if cloud else []
    record = json.loads(cli("-o", "json", "sandbox", "create", "--ttl", "900",
                            "--profile", "small", "--capability", "ports.expose,network.egress-control", *flags))
    with state.open("a") as file:
        file.write(record["id"] + "\n")
    result = json.loads(cli("-o", "json", "sandbox", "wait", record["id"]))
    assert result["status"] == "running"
    return result


def browser(url, marker):
    # Use a separate browser profile and keep the bearer URL out of artifacts.
    out = subprocess.run((args.chrome, "--headless", "--disable-gpu", "--no-first-run",
                          "--no-default-browser-check", f"--user-data-dir={session / 'chrome-demo'}",
                          "--dump-dom", url), stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                         check=True, text=True, timeout=30).stdout
    assert "<h1>Differently sandbox · " + marker + "</h1>" in out


if args.cleanup:
    report = json.loads(verify.read_text()) if verify.exists() else {}
    finished = []
    for sb in state.read_text().splitlines():
        allocation = api("/v1/sandboxes/" + sb)
        if allocation["status"] != "terminated":
            cli("sandbox", "delete", sb)
        for attempt in range(60):
            allocation = api("/v1/sandboxes/" + sb)
            if allocation["status"] == "terminated" and not any(
                backend(cloud, sb) for cloud in ("azure", "gcp")
            ):
                break
            time.sleep(2)
        else:
            raise SystemExit("Deletion did not converge for " + sb)
        finished.append({"id": sb, "status": "terminated", "absentFromBothBackends": True})
        print("Terminated and absent from both runtimes", sb, flush=True)
    report["cleanup"] = finished
    save(report)
    state.rename(session / "terminated-sandbox-ids.txt")
    raise SystemExit(0)


summary = json.loads(cli("summary", "-o", "json"))
assert summary["authenticated"] and sum(p["health"] == "healthy" for p in summary["pools"]) == 2
project = api("/v1/admin/organizations", {"name": f"cloud-demo-{int(time.time())}", "defaultProject": "demo"})["project"]
env["DIFFERENTLY_PROJECT"] = project["id"]
report = {"installation": summary["installation"], "version": summary["version"], "pools": {}}
save(report)
for cloud, region, gateway in [("gcp", "us-central1", 18183), ("azure", "eastus", 18182)]:
    print("Preview and create", cloud, flush=True)
    request = {"projectId": project["id"], "profile": "small", "ttlSeconds": 900,
               "capabilities": ["ports.expose", "network.egress-control"],
               "placement": {"allowedPools": [cloud]}}
    preview = api("/v1/sandboxes/preview", request)
    assert preview["accepted"] == preview["startNow"] == 1
    result = create(cloud)
    sb = result["id"]
    assert result["pool"] == cloud and result["region"] == region
    back = backend(cloud, sb)
    assert len(back) == 1 and not backend("azure" if cloud == "gcp" else "gcp", sb)
    assert back[0]["metadata"]["differently-installation"] == summary["installation"]
    record = {"id": sb, "cloud": cloud, "region": region, "backendID": back[0]["id"],
              "preview": preview, "runtime": "kubernetes container"}
    report["pools"][cloud] = record
    save(report)
    for path in [here / "sandbox-web.py", here / "egress-probe.py", session / "fixture.crt"]:
        cli("sandbox", "files", "put", sb, str(path), "/tmp/" + path.name)
    marker = "GCP · us-central1" if cloud == "gcp" else "Azure · eastus"
    launch = ("import os,subprocess,sys; os.environ['DEMO_CLOUD']=sys.argv[1]; "
              "subprocess.Popen(['python','/tmp/sandbox-web.py'],stdin=subprocess.DEVNULL,"
              "stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,start_new_session=True)")
    cli("sandbox", "exec", sb, "--", "python", "-c", launch, marker)
    url = cli("sandbox", "port", sb, "8080")
    parsed = urllib.parse.urlsplit(url)
    assert parsed.hostname == "localhost" and parsed.port == gateway
    for attempt in range(20):
        try:
            with urllib.request.urlopen(url, timeout=10) as response:
                assert response.status == 200 and marker in response.read().decode()
            break
        except urllib.error.HTTPError as error:
            if error.code != 502 or attempt == 19:
                raise
            time.sleep(0.5)
    browser(url, marker)
    (session / (cloud + "-browser-url")).write_text(url + "\n")
    record["browser"] = {"origin": f"{parsed.scheme}://{parsed.netloc}", "status": 200,
                         "marker": marker,
                         "expiresAt": datetime.fromtimestamp(
                             int(parsed.path.split("/")[-2], 36), timezone.utc).isoformat(),
                         "verifiedBy": "headless Chrome"}
    save(report)
    denied_ip = subprocess.check_output(
        ("kubectl", "--context", "demo-" + cloud, "-n", "demo-egress", "get", "svc",
         "denied", "-o", "jsonpath={.spec.clusterIP}"), env=env, text=True).strip()
    record["egress"] = cli("sandbox", "exec", sb, "--", "python", "/tmp/egress-probe.py",
                           "/tmp/fixture.crt", denied_ip).splitlines()
    save(report)
    print(cloud, "browser verified and egress", record["egress"], flush=True)

if args.pause_before_switch:
    input("Open the two browser URL files in the session directory. Press Enter to redirect new work. ")

print("Redirecting new work to Azure", flush=True)
cli("admin", "pool", "use", "azure")
switched = create()
assert switched["pool"] == "azure" and len(backend("azure", switched["id"])) == 1
for cloud, record in report["pools"].items():
    current = api("/v1/sandboxes/" + record["id"])
    assert current["pool"] == cloud and current["status"] == "running"
    assert len(backend(cloud, record["id"])) == 1
report["switch"] = {"new": switched["id"], "pool": switched["pool"], "existingStayed": True}
save(report)
print("Placement switched and running sandboxes stayed on their original pools.", flush=True)
