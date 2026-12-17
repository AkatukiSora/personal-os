#!/usr/bin/env python3
"""Serve synthetic OIDC discovery over a test-only TLS endpoint."""

import http.server
import json
import ssl
import sys
from pathlib import Path


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        issuer = self.server.issuer
        if self.path == "/issuer/.well-known/openid-configuration":
            body = {
                "issuer": issuer,
                "authorization_endpoint": issuer + "authorize",
                "token_endpoint": issuer + "token",
                "jwks_uri": issuer + "jwks",
                "response_types_supported": ["code"],
                "subject_types_supported": ["public"],
                "id_token_signing_alg_values_supported": ["RS256"],
            }
        elif self.path == "/issuer/jwks":
            body = {"keys": []}
        else:
            self.send_error(404)
            return
        payload = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, _format, *args):
        return


server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
server.issuer = f"https://127.0.0.1:{server.server_port}/issuer/"
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(sys.argv[1], sys.argv[2])
server.socket = context.wrap_socket(server.socket, server_side=True)
Path(sys.argv[3]).write_text(str(server.server_port), encoding="ascii")
server.serve_forever()
