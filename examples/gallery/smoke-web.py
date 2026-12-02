#!/usr/bin/env python3
"""Run the protected web demo on one explicitly chosen, approved pool."""

from html import escape
from http.cookiejar import CookieJar
import json
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlsplit, urlunsplit
from urllib.request import Request, build_opener, HTTPCookieProcessor


def cli(*args):
    return subprocess.check_output(["differently", "sandbox", *args], text=True)


def get(opener, url):
    try:
        request = Request(url, headers={"User-Agent": "Mozilla/5.0 Chrome/130.0.0.0 Safari/537.36"})
        with opener.open(request, timeout=10) as response:
            return response.status, response.geturl(), response.read().decode()
    except HTTPError as err:
        return err.code, url, ""


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def show_browser_grant(grant):
    # The user's local clipboard receives the bearer link only on request.
    subprocess.run(["pbcopy"], input=grant, text=True, check=True)
    try:
        input("Open the clipboard link privately, verify identity, click Count taps, capture the clean page, then press Enter. ")
    finally:
        clipboard = subprocess.check_output(["pbpaste"], text=True)
        if clipboard == grant:
            subprocess.run(["pbcopy"], input="", text=True, check=True)


def run(pool, browser):
    created = json.loads(cli("create", "--template", "gallery-web", "--pool", pool,
                             "--cpu", "1", "--memory", "512", "--disk", "2",
                             "--ttl", "600", "--capability", "exec,ports.expose",
                             "--label", "differently.gallery=sample-web", "-o", "json"))
    sandbox = created["id"]
    clean = grant = None
    signed = build_opener(HTTPCookieProcessor(CookieJar()))
    anonymous = build_opener()
    try:
        running = json.loads(cli("wait", sandbox, "--timeout", "180s", "-o", "json"))
        region = running.get("region")
        check(running["pool"] == pool and region, "Running sandbox must report the requested pool and an actual region")
        print(f"{sandbox} on {pool} in {region}", flush=True)
        cli("exec", sandbox, "--", "/opt/gallery/start", pool, region, sandbox)
        route = json.loads(cli("port", sandbox, "8080", "--mode", "gateway", "--ttl", "300", "-o", "json"))
        parts = urlsplit(route["url"])
        check(parts.scheme == "https" and "__dly_access" in parse_qs(parts.query),
              "Expected an HTTPS browser grant")
        clean = urlunsplit(parts._replace(query="", fragment=""))
        grant = route["url"]
        check(get(anonymous, clean)[0] == 404, "Anonymous request should return 404")
        for attempt in range(20):
            status, resolved, body = get(signed, grant if attempt == 0 else clean)
            if status == 200:
                break
            time.sleep(1)
        check(status == 200 and resolved == clean, "Grant did not lead to a clean, working URL")
        check(all(escape(value) in body for value in (pool, region, sandbox)), "Incorrect sandbox identity on page")
        if browser:
            show_browser_grant(grant)
    finally:
        try:
            cli("delete", sandbox)
            for _ in range(30):
                status = json.loads(cli("get", sandbox, "-o", "json"))["status"]
                if status == "terminated":
                    break
                time.sleep(2)
            check(status == "terminated", f"{sandbox} has not terminated")
            if clean and grant:
                check(get(signed, clean)[0] == 404 and get(anonymous, grant)[0] == 404,
                      "Browser access survived sandbox deletion")
            print(f"Confirmed termination for {sandbox}", flush=True)
        except (RuntimeError, subprocess.CalledProcessError, URLError):
            print(f"Cleanup requires attention for {sandbox}", file=sys.stderr)
            raise
    print("Protected HTTP smoke passed.")


if __name__ == "__main__":
    import argparse

    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("pool", help="previously approved pool with gallery-web mapping")
    parser.add_argument("--browser", action="store_true", help="pause for a private browser check on macOS")
    args = parser.parse_args()
    try:
        run(args.pool, args.browser)
    except URLError:
        # A urllib exception can include a URL carrying a browser grant.
        sys.exit("Protected route request failed")
