#!/usr/bin/env python3
"""Minimal Miniflux API mock used by the Docker smoke test in CI."""
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Handler(BaseHTTPRequestHandler):
    server_version = "MinifluxCIMock/1.0"

    def log_message(self, fmt, *args):
        sys.stderr.write("mock " + fmt % args + "\n")

    def send_json(self, payload):
        raw = json.dumps(payload).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path == "/v1/entries":
            self.send_json({"total": 0, "entries": []})
            return
        if path == "/v1/categories":
            self.send_json([])
            return
        if path == "/v1/feeds":
            self.send_json([])
            return
        if path in ("/healthcheck", "/"):
            raw = b"OK"
            self.send_response(200)
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
            return
        self.send_response(404)
        self.end_headers()

    def do_PUT(self):
        length = int(self.headers.get("Content-Length", "0"))
        if length:
            self.rfile.read(length)
        self.send_response(204)
        self.end_headers()


if __name__ == "__main__":
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 18081
    print(f"mock Miniflux on 127.0.0.1:{port}", flush=True)
    ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
