#!/usr/bin/env python3
"""Minimal portal used by the macOS local simulation."""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import os
import sys


def main() -> None:
    if len(sys.argv) != 3:
        raise SystemExit("usage: portal_server.py <dir> <port>")
    root = sys.argv[1]
    port = int(sys.argv[2])
    os.chdir(root)

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self) -> None:  # noqa: N802
            version = "unknown"
            version_path = os.path.join(root, "current", "VERSION")
            if os.path.isfile(version_path):
                with open(version_path, encoding="utf-8") as fh:
                    version = fh.read().strip() or "unknown"
            if self.path.split("?", 1)[0] in ("/healthz", "/"):
                body = f"ok {version}\n".encode()
                self.send_response(200)
                self.send_header("Content-Type", "text/plain; charset=utf-8")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
                return
            self.send_error(404)

        def log_message(self, fmt: str, *args) -> None:
            sys.stderr.write("%s - %s\n" % (self.address_string(), fmt % args))

    ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
