"""Verify the disposable login fixture without a VM or an external client."""

import hashlib
import http.client
from pathlib import Path
import socket
import tempfile
import threading
import time
import unittest
from unittest.mock import patch
from http.server import ThreadingHTTPServer

from canary import Backend, MARKER, TRANSFERS, lab_login


class LabLogin(unittest.TestCase):
    def test_protected_pin(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "pin"
            path.write_bytes(b"12345678\n")
            path.chmod(0o644)
            with self.assertRaises(ValueError):
                lab_login(path)
            path.chmod(0o600)
            self.assertEqual(lab_login(path), b"Basic bGFiOjEyMzQ1Njc4")
            for data in (b"", b"1234567", b"123456789", b"abcdefgh"):
                path.write_bytes(data)
                with self.assertRaises(ValueError):
                    lab_login(path)

    def test_auth_response(self):
        server = ThreadingHTTPServer(("127.0.0.1", 0), Backend)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        valid = b"Basic bGFiOjEyMzQ1Njc4"
        for expected, supplied, status, scheme in (
                (None, valid, 401, "Bearer"),
                (valid, None, 401, "Basic"),
                (valid, b"Basic bad", 401, "Basic"),
                (valid, valid, 200, None)):
            server.login = expected
            client = http.client.HTTPConnection(*server.server_address, timeout=4)
            self.addCleanup(client.close)
            headers = {"Authorization": supplied} if supplied else {}
            client.request("GET", "/auth", headers=headers)
            response = client.getresponse()
            self.assertEqual(response.status, status)
            self.assertEqual(response.getheader("Cache-Control"), "no-store")
            if scheme:
                self.assertEqual(response.getheader("WWW-Authenticate"), scheme + ' realm="fixture"')
                self.assertEqual(response.read(), b"")
            else:
                self.assertEqual(response.read(), MARKER + b"\ncomplete\n")

    def test_transfers(self):
        server = ThreadingHTTPServer(("127.0.0.1", 0), Backend)
        server.login = b"Basic fixture"
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)

        def fetch(path, headers, status):
            client = http.client.HTTPConnection(*server.server_address, timeout=4)
            self.addCleanup(client.close)
            client.request("GET", path, headers=headers)
            response = client.getresponse()
            self.assertEqual(response.status, status)
            self.assertEqual(response.getheader("Cache-Control"), "no-store")
            return response.read()

        for path in TRANSFERS:
            self.assertEqual(fetch(path, {}, 401), b"")
        headers = {"Authorization": server.login}
        page = fetch("/auth/check", headers, 200)
        body = fetch("/auth/download", headers, 200)
        self.assertEqual(len(body), 10 * 1024 * 1024)
        self.assertIn(hashlib.sha256(body).hexdigest().encode(), page)
        with patch("canary.time.sleep"):
            ticks = fetch("/auth/ticks", headers, 200)
        self.assertEqual(ticks, b"".join(f"{n}\n".encode() for n in range(121)))

    def test_download_replaces_short_socket_timeout(self):
        class ShortTimeoutServer(ThreadingHTTPServer):
            def get_request(self):
                conn, addr = super().get_request()
                conn.setsockopt(socket.SOL_SOCKET, socket.SO_SNDBUF, 16384)
                conn.settimeout(0.1)
                return conn, addr

        server = ShortTimeoutServer(("127.0.0.1", 0), Backend)
        server.login = b"Basic fixture"
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        client = http.client.HTTPConnection(*server.server_address, timeout=5)
        self.addCleanup(client.close)
        client.request("GET", "/auth/download", headers={"Authorization": server.login})
        response = client.getresponse()
        self.assertEqual(response.status, 200)
        time.sleep(0.35)
        self.assertEqual(len(response.read()), 10 * 1024 * 1024)
