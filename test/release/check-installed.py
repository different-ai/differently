#!/usr/bin/env python3
"""Exercise the installed CLI and server together in a disposable local installation."""

import argparse
import json
import math
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time


def executable(directory, name):
    binary = str(directory / name) if directory else shutil.which(name)
    if not binary or not os.access(binary, os.X_OK):
        raise RuntimeError(f"Cannot run {name}. Install the release or pass --bin-dir.")
    return str(Path(binary).resolve())


def check(directory):
    cli = executable(directory, "differently")
    server = executable(directory, "differently-server")
    with tempfile.TemporaryDirectory(prefix="differently-release-") as temp:
        with socket.socket() as probe:
            probe.bind(("127.0.0.1", 0))
            address = f"127.0.0.1:{probe.getsockname()[1]}"
        env = {
            "HOME": temp,
            "PATH": os.pathsep.join([str(Path(cli).parent), os.defpath]),
            "DIFFERENTLY_URL": f"http://{address}",
            "DIFFERENTLY_PROJECT": "prj_default",
            "DIFFERENTLY_NO_LOCAL_SERVER": "1",
        }

        def run(*args):
            return subprocess.check_output(
                [cli, *args], cwd=temp, env=env, text=True, timeout=45
            )

        config = Path(temp) / "server.json"
        config.write_text(json.dumps({
            "dataDir": str(Path(temp) / ".differently" / "dev"),
            "store": {"driver": "memory"},
            "pools": [{
                "name": "local", "adapter": "devhost", "trust": "private",
                "maxConcurrency": 2, "config": {"root": str(Path(temp) / "sandbox")},
                "costModel": {"currency": "USD", "cpuHour": 1.20, "memoryGiBHour": 0.20},
            }],
        }))
        with open(Path(temp) / "server.log", "w+") as log:
            process = subprocess.Popen(
                [server, "--dev", "--config", str(config), "--listen", address],
                cwd=temp, env=env, stdout=log, stderr=log
            )
            try:
                token_file = Path(temp) / ".differently" / "dev" / "token"
                until = time.monotonic() + 20
                while time.monotonic() < until:
                    if process.poll() is not None:
                        raise RuntimeError(f"Local server exited with status {process.returncode}")
                    if token_file.is_file():
                        snapshot = json.loads(run("console", "-o", "json"))
                        if snapshot.get("authenticated"):
                            break
                    time.sleep(0.15)
                else:
                    raise RuntimeError("Local server did not accept the local console connection")

                def active_slots():
                    summary = json.loads(run("console", "-o", "json"))
                    pool = next(p for p in summary["pools"] if p["pool"] == "local")
                    return pool["active"], pool["maxConcurrency"]

                version = subprocess.check_output([server, "version"], text=True).strip()
                print(f"Local server {version}", flush=True)
                idle, slots = active_slots()
                if (idle, slots) != (0, 2):
                    raise RuntimeError(f"Unexpected initial sandbox capacity: {idle}/{slots}")
                sandbox = json.loads(run("sandbox", "create", "--cpu", "1", "--memory", "512", "--wait", "-o", "json"))
                identifier = sandbox["id"]
                if run("sandbox", "exec", identifier, "--", "echo", "openwork-ready").strip() != "openwork-ready":
                    raise RuntimeError("Sandbox command did not return the expected output")
                active, total = active_slots()
                if active != 1 or total != slots:
                    raise RuntimeError(f"Expected one occupied slot, saw {active}/{total}")
                print(f"Sandbox command succeeded. Console shows {active}/{total} slots in use.")
                usage = json.loads(run("usage", "-o", "json"))
                total_usage = usage["total"]
                seconds = total_usage["runSeconds"]
                expected_cost = seconds * 1.30 / 3600
                if seconds <= 0 or not math.isclose(total_usage["estimatedCost"], expected_cost, rel_tol=1e-6):
                    raise RuntimeError("The usage estimate differs from the configured CPU and memory rates")
                print("Estimated runtime cost matches the test rate of USD 1.30/hour.")
                run("sandbox", "delete", identifier)
                until = time.monotonic() + 20
                while time.monotonic() < until and active_slots()[0] != 0:
                    time.sleep(0.15)
                if active_slots()[0] != 0:
                    raise RuntimeError("Capacity did not return after deleting the sandbox")
                print(f"After teardown the console shows 0/{slots} slots in use.")
            finally:
                process.terminate()
                try:
                    process.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin-dir", type=Path, help="directory holding the extracted release binaries")
    try:
        check(parser.parse_args().bin_dir)
    except (OSError, ValueError, RuntimeError, KeyError, StopIteration, subprocess.SubprocessError) as exc:
        sys.exit(f"Release check failed: {exc}")
