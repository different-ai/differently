#!/usr/bin/env python3
"""Capture an HTTPS page or the built-in offline fixture in headless Chromium."""

import argparse
from html.parser import HTMLParser
from pathlib import Path
import subprocess
import tempfile
from urllib.parse import urlsplit


class PageTitle(HTMLParser):
    def __init__(self):
        super().__init__()
        self.inside = False
        self.parts = []

    def handle_starttag(self, tag, attrs):
        if tag == "title":
            self.inside = True

    def handle_endtag(self, tag):
        if tag == "title":
            self.inside = False

    def handle_data(self, data):
        if self.inside:
            self.parts.append(data)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("url", nargs="?", help="HTTPS page permitted by sandbox egress")
    parser.add_argument("--output", default="/tmp/agent-browser.png")
    args = parser.parse_args()
    fixture = args.url is None
    if fixture:
        target = Path(__file__).resolve().with_name("example.html").as_uri()
    else:
        target = args.url
        try:
            parsed = urlsplit(target)
            valid = (
                parsed.scheme == "https"
                and parsed.hostname
                and parsed.username is None
                and parsed.password is None
            )
        except ValueError:
            valid = False
        if not valid:
            parser.error("provide an HTTPS URL without embedded credentials")

    output = Path(args.output)
    with tempfile.TemporaryDirectory(prefix="dly-chromium-") as scratch:
        captured = Path(scratch) / "capture.png"
        command = [
            "chromium",
            "--headless",
            "--disable-background-networking",
            "--disable-dev-shm-usage",
            "--window-size=1280,720",
            "--user-data-dir=" + str(Path(scratch) / "profile"),
            "--screenshot=" + str(captured),
            "--dump-dom",
        ]
        if fixture:
            # The static local fixture contains no scripts or external content.
            command.append("--no-sandbox")
        command.append(target)
        try:
            page = subprocess.run(command, check=True, capture_output=True, text=True, timeout=45)
            png = captured.read_bytes()
        except (OSError, subprocess.CalledProcessError, subprocess.TimeoutExpired) as error:
            parser.exit(1, f"Chromium capture failed ({type(error).__name__}). Check runtime and egress requirements.\n")
    title = PageTitle()
    title.feed(page.stdout)
    rendered_title = " ".join("".join(title.parts).split())
    if not rendered_title or rendered_title in {"Privacy error", "This site can’t be reached"}:
        parser.exit(1, "Chromium did not render a page title. Check the page and its egress policy.\n")
    if not png.startswith(b"\x89PNG\r\n\x1a\n"):
        parser.exit(1, "Chromium did not produce a PNG.\n")
    output.write_bytes(png)
    print(rendered_title)


if __name__ == "__main__":
    main()
