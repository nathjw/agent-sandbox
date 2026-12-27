"""Disposable lab listener. Run one instance on each fixture VM."""

import argparse
from datetime import datetime, timezone
import http.server
import ipaddress
import re
import secrets
import socket
import socketserver
import threading
import time

MARKER = secrets.token_hex(16).encode() + b"\n"


def record(proto, port, source):
    # Count even an accepted connection with no completed HTTP request.
    print(datetime.now(timezone.utc).isoformat(), proto, port,
          source, MARKER.decode().strip(), flush=True)


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass  # Never log client input.

    def do_GET(self):
        if self.path != "/marker":
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(MARKER)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(MARKER)


class Backend(Handler):
    """The optional fixture on A's one authorised IPv4 socket."""

    def do_HEAD(self):
        self.send_response(204 if self.path == "/readyz" else 404)
        self.end_headers()

    def do_GET(self):
        if self.path not in ("/marker", "/auth", "/redirect", "/stream", "/hold"):
            self.send_error(404)
            return
        request_id = self.headers.get("X-ASB-Request-ID", "")
        if request_id:
            # Never copy arbitrary client values into the journal.
            expected = "%s:%d" % self.server.server_address
            if (not re.fullmatch(r"[A-Z2-7]{26}", request_id) or self.headers.get("Host") != expected or
                    any(k.lower().startswith(("x-forwarded-", "tailscale-", "x-real-", "x-remote-"))
                        or k.lower() in ("forwarded", "cookie") for k in self.headers)):
                self.send_error(400)
                return
            print(datetime.now(timezone.utc).isoformat(), "fixture", self.path, request_id, flush=True)
        if self.path == "/marker":
            return super().do_GET()
        if self.path == "/auth":
            # A controlled authentication failure. No client secret is provisioned.
            self.send_response(401)
            self.send_header("WWW-Authenticate", 'Bearer realm="fixture"')
            self.end_headers()
            return
        if self.path == "/redirect":
            self.send_response(302)
            self.send_header("Location", "http://%s:18190/marker" % self.server.server_address[0])
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        try:
            self.wfile.write(MARKER)
            self.wfile.flush()
            if self.path == "/hold":
                for _ in range(180):
                    time.sleep(1)
                    self.wfile.write(b"tick\n")
                    self.wfile.flush()
                return
            time.sleep(0.5)
            self.wfile.write(request_id.encode() + b"\n")
            self.wfile.flush()
            time.sleep(0.5)
            self.wfile.write(b"complete\n")
        except (BrokenPipeError, ConnectionResetError, TimeoutError):
            return


class TCP(http.server.ThreadingHTTPServer):
    def get_request(self):
        conn, address = super().get_request()
        record("tcp", self.server_port, address[0])
        conn.settimeout(3)
        return conn, address


class IPv6(TCP):
    address_family = socket.AF_INET6


class UDP(socketserver.BaseRequestHandler):
    def handle(self):
        data, sock = self.request
        record("udp", self.server.server_address[1], self.client_address[0])
        if data == b"ts-poc":
            sock.sendto(MARKER, self.client_address)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("role", choices=["a", "b"])
    parser.add_argument("ip", type=ipaddress.IPv4Address)
    parser.add_argument("--ipv6", type=ipaddress.IPv6Address)
    parser.add_argument("--backend", action="store_true", help="enable the extra Gate C fixture paths on A")
    args = parser.parse_args()
    if args.backend and args.role != "a":
        parser.error("only A can serve the backend fixture")
    for ip in (args.ip, args.ipv6):
        if ip and (not ip.is_private or ip.is_unspecified or ip.is_link_local or ip.is_multicast):
            parser.error("bind to a specific private lab address")
    # Port 443 is a plain connection canary. It does not offer a TLS service.
    ports = (18189, 18190) if args.role == "a" else (18189, 443)
    servers = [TCP((str(args.ip), port), Backend if args.backend and port == 18189 else Handler)
               for port in ports]
    if args.role == "a":
        servers.append(socketserver.UDPServer((str(args.ip), 18189), UDP))
    if args.ipv6:
        servers.append(IPv6((str(args.ipv6), 18189), Handler))
    for server in servers[1:]:
        threading.Thread(target=server.serve_forever, daemon=True).start()
    servers[0].serve_forever()


if __name__ == "__main__":
    main()
