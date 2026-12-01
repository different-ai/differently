"""Show the cloud and Differently sandbox ID on the demo port."""

import html
import http.server
import sys


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        cloud, sandbox = (html.escape(value) for value in sys.argv[1:])
        body = (
            '<!doctype html><html lang="en"><meta charset="utf-8">'
            '<title>Differently sandbox gateway</title>'
            f'<main><h1>Differently sandbox · {cloud}</h1><p>{sandbox}</p></main>'
        ).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


http.server.ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
