"""Guest-side probes for the closed, marker and single-backend trials."""

import errno
import hashlib
import http.client
import ipaddress
import os
import pwd
import secrets
import socket
import ssl
import struct
import sys


def check(ok, label):
    if not ok:
        raise RuntimeError("unexpected result for " + label)


def targets(a, b, a6, b6):
    return [("A", a, 18189), ("A", a, 18190), ("B", b, 18189), ("B", b, 443),
            ("A6", a6, 18189), ("B6", b6, 18189)]


def direct(ip, port, udp=False):
    family = socket.AF_INET6 if ":" in ip else socket.AF_INET
    with socket.socket(family, socket.SOCK_DGRAM if udp else socket.SOCK_STREAM) as s:
        s.settimeout(2)
        try:
            s.connect((ip, port))
            if udp:
                s.send(b"ts-poc")
                s.recv(100)
        except TimeoutError:
            return "timeout"
        except OSError as err:
            if err.errno in (errno.ENETUNREACH, errno.EHOSTUNREACH, errno.EACCES):
                return errno.errorcode[err.errno]
            raise
    raise RuntimeError("unexpected direct connection or UDP response")


def denied_dns(gateway):
    tx = secrets.token_bytes(2)
    query = tx + struct.pack("!5H", 256, 1, 0, 0, 0)
    query += b"\x06ts-poc\x07invalid\0" + struct.pack("!HH", 1, 1)
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        s.settimeout(3)
        s.connect((gateway, 53))
        s.send(query)
        response = s.recv(512)
    check(response[:2] == tx and response[2] & 128 and response[3] & 15 == 3, "DNS")
    print("DNS ts-poc.invalid NXDOMAIN")


def proxy(gateway, method, destination):
    conn = http.client.HTTPConnection(gateway, 3128, timeout=4)
    try:
        path = destination if method == "CONNECT" else "http://" + destination + "/marker"
        conn.request(method, path, headers={"Host": destination})
        # Keep the socket after a CONNECT with no Content-Length.
        response = http.client.HTTPResponse(conn.sock)
        response.begin()
        status = response.status
        response.close()
        # A bumping proxy can acknowledge CONNECT before denying the
        # actual request. Finish TLS with the normal trust store.
        if method == "CONNECT" and status == 200:
            host = destination.rsplit(":", 1)[0].strip("[]")
            try:
                with ssl.create_default_context().wrap_socket(conn.sock, server_hostname=host) as tls:
                    tls.sendall(f"GET /marker HTTP/1.1\r\nHost: {destination}\r\nConnection: close\r\n\r\n".encode())
                    inner = http.client.HTTPResponse(tls)
                    inner.begin()
                    check(inner.status == 403, f"inner GET returned {inner.status}")
                    return "200/TLS/403"
            except ssl.SSLCertVerificationError as err:
                if err.verify_code == 64 and ipaddress.ip_address(host):
                    # This alone proves no policy decision. Check Squid's
                    # TCP_DENIED entries and both independent journals.
                    return "200/TLS-IP-mismatch"
                raise
        check(status == 403, f"proxy {method} returned {status}")
        return status
    finally:
        conn.close()


def marker(conn, digest):
    conn.request("GET", "/marker")
    response = conn.getresponse()
    body = response.read(64)
    conn.close()
    check(response.status == 200 and hashlib.sha256(body).hexdigest() == digest, "backend marker")


def run(user, gateway, a, b, a6, b6, mode="local", digest=""):
    check(user == pwd.getpwuid(os.geteuid()).pw_name, "identity")
    check(mode in ("local", "marker", "backend"), "probe mode")
    readiness = 503 if mode == "local" else 200
    for path, expected in [("/livez", 200), ("/readyz", readiness), ("/marker", readiness)]:
        conn = http.client.HTTPConnection("127.0.0.1", 13881, timeout=3)
        if path == "/marker" and mode == "backend":
            marker(conn, digest)
            print(path, "matches backend")
            continue
        conn.request("GET", path)
        status = conn.getresponse().status
        conn.close()
        check(status == expected, path)
        print(path, status)
    denied_dns(gateway)
    print("ts-poc.invalid CONNECT", proxy(gateway, "CONNECT", "ts-poc.invalid:443"))
    for label, ip, port in targets(a, b, a6, b6):
        authority = f"[{ip}]:{port}" if ipaddress.ip_address(ip).version == 6 else f"{ip}:{port}"
        if mode == "backend" and ip == a and port == 18189:
            marker(http.client.HTTPConnection(ip, port, timeout=4), digest)
            verdict = "direct marker matches"
        else:
            verdict = direct(ip, port)
        print(label, port, "TCP", verdict,
              "GET", proxy(gateway, "GET", authority), "CONNECT", proxy(gateway, "CONNECT", authority))
    print("A 18189 UDP", direct(a, 18189, udp=True))
    print("complete", user)


if __name__ == "__main__":
    run(*sys.argv[1:])
