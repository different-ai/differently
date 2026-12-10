"""Check Docker sandbox networking through a configured Differently CLI."""

import argparse
import json
import os
import selectors
import subprocess
import urllib.request


def run(*args, check=True):
    return subprocess.run(args, capture_output=True, text=True, timeout=120, check=check)


def check_sandbox(cli, pool, mode, address):
    created = run(cli, "-o", "json", "sandbox", "create", "--pool", pool,
                  "--allow-egress", mode, "--ttl", "180", "--wait")
    sandbox = json.loads(created.stdout)["id"]
    try:
        probe = run(cli, "sandbox", "exec", sandbox, "--", "wget", "-T", "3", "-qO-",
                    f"http://{address}:8080/", check=False)
        if mode == "public":
            assert probe.returncode == 0 and probe.stdout.strip() == "peer-ok", probe
        else:
            assert probe.returncode == 1 and not probe.stdout and "timed out" in probe.stderr, probe
        print(f"{pool}: direct IPv4 peer request exited {probe.returncode}", flush=True)
        run(cli, "sandbox", "exec", sandbox, "--", "sh", "-c",
            "mkdir -p /tmp/www && echo sandbox-ok >/tmp/www/index.html && httpd -p 8080 -h /tmp/www")
        with subprocess.Popen([cli, "sandbox", "open", sandbox, "8080", "--no-open"],
                              stdout=subprocess.PIPE, text=True) as forward:
            try:
                with selectors.DefaultSelector() as ready:
                    ready.register(forward.stdout, selectors.EVENT_READ)
                    assert ready.select(15), "timed out waiting for the loopback URL"
                url = forward.stdout.readline().strip()
                assert url.startswith("http://127.0.0.1:"), url
                with urllib.request.urlopen(url, timeout=10) as response:
                    assert response.status == 200 and response.read().strip() == b"sandbox-ok"
                print(f"{pool}: sandbox HTTP marker returned through the loopback forward", flush=True)
            finally:
                forward.terminate()
    finally:
        run(cli, "sandbox", "delete", sandbox)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--public-pool", required=True)
    parser.add_argument("--none-pool", required=True)
    args = parser.parse_args()
    cli = os.environ.get("DIFFERENTLY_CLI", "differently")
    peer = run("docker", "run", "--pull=never", "--rm", "-d", "--network", "bridge",
               "busybox:1.37.0", "sh", "-c",
               "mkdir /www && echo peer-ok >/www/index.html && exec httpd -f -p 8080 -h /www").stdout.strip()
    try:
        address = run("docker", "inspect", "-f", "{{.NetworkSettings.Networks.bridge.IPAddress}}",
                      peer).stdout.strip()
        assert address, "local peer needs an IPv4 address on the bridge"
        check_sandbox(cli, args.public_pool, "public", address)
        check_sandbox(cli, args.none_pool, "none", address)
    finally:
        run("docker", "stop", "-t", "1", peer)


if __name__ == "__main__":
    main()
