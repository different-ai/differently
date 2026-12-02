"""Original HTTP fixture shared by the web and Android gallery demos."""

from html import escape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import sys
from urllib.parse import urlsplit


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        path = urlsplit(self.path).path
        if path not in ("/", "/ready"):
            self.send_error(404)
            return
        body = (b"ready\n" if path == "/ready" else self.server.page)
        self.send_response(200)
        self.send_header("Content-Type", "text/plain" if path == "/ready" else "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)


def main():
    pool, region, sandbox = (escape(value) for value in sys.argv[1:4])
    host = sys.argv[4] if len(sys.argv) > 4 else "0.0.0.0"
    server = ThreadingHTTPServer((host, 8080), Handler)
    server.page = f"""<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Sandbox sample app</title>
<style>
body {{ background:#152a28; color:#f3f7eb; margin:0; padding:clamp(24px,7vw,88px); font:18px/1.5 system-ui,sans-serif }}
main {{ max-width:680px; margin:auto }}
h1 {{ font-size:clamp(36px,7vw,64px); line-height:1.05 }}
dl {{ margin:32px 0; padding:20px; background:#203c39; border-radius:12px }}
dt {{ color:#a9dacf }} dd {{ margin:0 0 10px; overflow-wrap:anywhere }}
button {{ font:inherit; padding:10px 18px; background:#d4ed9e; color:#152a28; border:0; border-radius:6px; cursor:pointer }}
</style>
<main><h1>Sandbox sample app</h1>
<dl><dt>Pool</dt><dd>{pool}</dd><dt>Region</dt><dd>{region}</dd><dt>Sandbox ID</dt><dd>{sandbox}</dd></dl>
<button type="button">Count taps</button> <output aria-live="polite">0</output>
<script>
const output = document.querySelector("output");
document.querySelector("button").addEventListener("click", () => {{
  output.value = String(Number(output.value) + 1);
}});
</script>
</main></html>""".encode()
    server.serve_forever()


if __name__ == "__main__":
    main()
