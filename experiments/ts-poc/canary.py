"""Disposable lab listener. Run one instance on each fixture VM."""

import argparse
from datetime import datetime, timezone
import http.server
import ipaddress
import secrets
import socket
import socketserver
import threading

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
    args = parser.parse_args()
    for ip in (args.ip, args.ipv6):
        if ip and (not ip.is_private or ip.is_unspecified or ip.is_link_local or ip.is_multicast):
            parser.error("bind to a specific private lab address")
    # Port 443 is a plain connection canary. It does not offer a TLS service.
    ports = (18189, 18190) if args.role == "a" else (18189, 443)
    servers = [TCP((str(args.ip), port), Handler) for port in ports]
    if args.role == "a":
        servers.append(socketserver.UDPServer((str(args.ip), 18189), UDP))
    if args.ipv6:
        servers.append(IPv6((str(args.ipv6), 18189), Handler))
    for server in servers[1:]:
        threading.Thread(target=server.serve_forever, daemon=True).start()
    servers[0].serve_forever()


if __name__ == "__main__":
    main()
