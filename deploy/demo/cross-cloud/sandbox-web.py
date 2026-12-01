import html
import http.server
import os


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        marker = html.escape(os.environ["DEMO_CLOUD"])
        body = (
            "<!doctype html><html lang='en'><meta charset='utf-8'>"
            "<title>Differently cloud demo</title>"
            f"<main><h1>Differently sandbox · {marker}</h1>"
            "<p>The same app is running through Differently on both clouds.</p></main>"
        ).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


http.server.ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
