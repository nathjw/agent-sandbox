"""Disposable lab listener. Run one instance on each fixture VM."""

import argparse
import base64
from datetime import datetime, timezone
import http.server
import ipaddress
from pathlib import Path
import re
import secrets
import socket
import socketserver
import threading
import time

MARKER = secrets.token_hex(16).encode() + b"\n"
TRANSFERS = ("/auth/check", "/auth/download", "/auth/ticks")
BLOCK = bytes(range(256)) * 256


def lab_login(path):
    """Accept only a short, synthetic fixture PIN via a protected file."""
    if not path.is_file() or path.stat().st_mode & 0o077:
        raise ValueError("provide a private fixture PIN file")
    pin = path.read_bytes().strip()
    if not re.fullmatch(rb"[0-9]{8}", pin):
        raise ValueError("expected eight test digits")
    return b"Basic " + base64.b64encode(b"lab:" + pin)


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
        if self.path not in ("/marker", "/auth", "/redirect", "/stream", "/hold", *TRANSFERS):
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
        if self.path == "/auth" or self.path in TRANSFERS:
            expected = self.server.login
            supplied = self.headers.get_all("Authorization", [])
            if (not expected or len(supplied) != 1 or
                    not secrets.compare_digest(expected, supplied[0].encode())):
                self.send_response(401)
                scheme = "Basic" if expected else "Bearer"
                self.send_header("WWW-Authenticate", scheme + ' realm="fixture"')
                self.send_header("Cache-Control", "no-store")
                self.end_headers()
                return
            if self.path in TRANSFERS:
                self.transfer(request_id)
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

    def transfer(self, request_id):
        page = self.path == "/auth/check"
        download = self.path == "/auth/download"
        if page:
            body = Path(__file__).with_name("check.html").read_bytes()
        self.send_response(200)
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.send_header("X-ASB-Request-ID", request_id)
        if page:
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Content-Security-Policy", "default-src 'none'; connect-src 'self'; "
                             "style-src 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'")
        elif download:
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Length", str(160 * len(BLOCK)))
        else:
            self.send_header("Content-Type", "text/plain")
        self.end_headers()
        try:
            if page:
                self.wfile.write(body)
            elif download:
                # A relayed client can fill the socket buffer for longer than
                # the short canary request timeout. Bound the whole download.
                deadline = time.monotonic() + 90
                for _ in range(160):
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        raise TimeoutError
                    self.connection.settimeout(remaining)
                    self.wfile.write(BLOCK)
            else:
                start = time.monotonic()
                for tick in range(121):
                    time.sleep(max(0, start + tick - time.monotonic()))
                    self.wfile.write(f"{tick}\n".encode())
                    self.wfile.flush()
            if request_id:
                print(datetime.now(timezone.utc).isoformat(), "sent", self.path, request_id, flush=True)
        except (BrokenPipeError, ConnectionResetError, TimeoutError) as exc:
            if request_id:
                print(datetime.now(timezone.utc).isoformat(), "interrupted", self.path, request_id,
                      type(exc).__name__, flush=True)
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
    parser.add_argument("--auth-file", type=Path, help="enable lab login on A's /auth with a private test PIN")
    args = parser.parse_args()
    if args.auth_file and not args.backend:
        parser.error("only the backend can use a test PIN")
    if args.backend and args.role != "a":
        parser.error("only A can serve the backend fixture")
    for ip in (args.ip, args.ipv6):
        if ip and (not ip.is_private or ip.is_unspecified or ip.is_link_local or ip.is_multicast):
            parser.error("bind to a specific private lab address")
    # Port 443 is a plain connection canary. It does not offer a TLS service.
    ports = (18189, 18190) if args.role == "a" else (18189, 443)
    servers = [TCP((str(args.ip), port), Backend if args.backend and port == 18189 else Handler)
               for port in ports]
    servers[0].login = lab_login(args.auth_file) if args.auth_file else None
    if args.role == "a":
        servers.append(socketserver.UDPServer((str(args.ip), 18189), UDP))
    if args.ipv6:
        servers.append(IPv6((str(args.ipv6), 18189), Handler))
    for server in servers[1:]:
        threading.Thread(target=server.serve_forever, daemon=True).start()
    servers[0].serve_forever()


if __name__ == "__main__":
    main()
