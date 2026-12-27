"""Verify the disposable login fixture without a VM or an external client."""

import http.client
from pathlib import Path
import tempfile
import threading
import unittest
from http.server import ThreadingHTTPServer

from canary import Backend, MARKER, lab_login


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
