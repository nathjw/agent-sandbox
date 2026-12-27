"""Model the two HTTP upgrades in a fresh, loopback-only gateway netns."""

import http.client
import http.server
import os
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import time

NAME = "ts-poc.test"
TOKENS = {"/ts2021": "tailscale-control-protocol", "/derp": "DERP"}

# Lab only. The host, TLS scheme and port match both rules. Each protocol
# also has its own request method, exact path and response token.
UPGRADES = """
acl secure proto https
acl post method POST
acl get method GET
acl control_path urlpath_regex ^/ts2021$
acl relay_path urlpath_regex ^/derp$
acl control_reply rep_header Upgrade ^tailscale-control-protocol$
acl relay_reply rep_header Upgrade ^DERP$
acl switching http_status 101
http_upgrade_request_protocols tailscale-control-protocol allow lab secure lab_port post control_path
http_upgrade_request_protocols tailscale-control-protocol deny all
http_upgrade_request_protocols DERP allow lab secure lab_port get relay_path
http_upgrade_request_protocols DERP deny all
http_upgrade_request_protocols OTHER deny all
http_reply_access allow switching lab secure lab_port post control_path control_reply
http_reply_access allow switching lab secure lab_port get relay_path relay_reply
http_reply_access deny switching
http_reply_access allow all
"""


class Origin(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def reply(self):
        token = self.headers.get("Upgrade", "")
        upgrade = self.headers.get("Connection", "").lower() == "upgrade"
        print("origin", self.command, self.path, "Upgrade", token or "absent", flush=True)
        if self.path == "/control":
            self.send_response(200)
        elif upgrade and token:
            self.send_response(101)
            self.send_header("Connection", "Upgrade")
            self.send_header("Upgrade", self.headers.get("X-Lab-Reply", token))
        else:
            self.send_response(426)
        self.send_header("Content-Length", "0")
        self.end_headers()
        if upgrade and token and self.rfile.read(4) == b"ping":
            self.wfile.write(b"pong")
        self.close_connection = True

    do_GET = do_POST = reply


def request(path, proxied, trust, method=None, token=None, mismatch=False):
    headers = {"Host": NAME}
    if mismatch:
        headers["X-Lab-Reply"] = "unexpected"
    if path in TOKENS or token:
        headers.update({"Connection": "Upgrade", "Upgrade": token or TOKENS[path]})
    client = http.client.HTTPSConnection("127.0.0.1", 3128 if proxied else 443, context=trust, timeout=8)
    try:
        if proxied:
            client.set_tunnel(NAME, 443)
        method = method or ("POST" if path == "/ts2021" else "GET")
        client.request(method, path, headers=headers)
        res = http.client.HTTPResponse(client.sock)
        res.begin()
        if res.status == 101:
            if res.getheader("Upgrade") != headers["Upgrade"]:
                raise RuntimeError("proxy passed an unexpected upgrade response")
            client.sock.sendall(b"ping")
            if res.fp.read(4) != b"pong":
                raise RuntimeError("upgraded stream failed")
        print("proxy" if proxied else "direct", path, res.status, flush=True)
        return res.status
    finally:
        client.close()


def certificate(name):
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                    "-days", "1", "-subj", "/CN=" + name, "-addext",
                    f"subjectAltName=DNS:{name},IP:127.0.0.1", "-keyout", name+".key",
                    "-out", name+".crt"], stderr=subprocess.DEVNULL, check=True)


def prepare(folder):
    certificate(NAME)
    certificate("bump")
    Path("bump.pem").write_bytes(Path("bump.crt").read_bytes() + Path("bump.key").read_bytes())
    os.chmod("bump.pem", 0o600)
    shutil.chown("bump.pem", "proxy", "proxy")
    Path("hosts").write_text(f"127.0.0.1 {NAME} localhost\n")
    helper = "/usr/lib/squid/security_file_certgen"
    subprocess.run([helper, "-c", "-s", folder + "/db", "-M", "32MB"],
                   user="proxy", group="proxy", extra_groups=[], check=True)
    # Mirror the active bump rules and the exact-host, single-port ACL.
    # The test uses its own CA, PID, database, upstream trust and logs.
    Path("squid.conf").write_text(f"""
visible_hostname offline.test
pid_filename {folder}/pid
cache_log {folder}/cache.log
access_log stdio:{folder}/access.log
coredump_dir {folder}
hosts_file {folder}/hosts
tls_outgoing_options cafile={folder}/{NAME}.crt
sslcrtd_program {helper} -s {folder}/db -M 32MB
http_port 127.0.0.1:3128 ssl-bump cert={folder}/bump.pem generate-host-certificates=on dynamic_cert_mem_cache_size=32MB
acl step1 at_step SslBump1
ssl_bump peek step1
ssl_bump bump all
acl lab dstdomain {NAME}
acl lab_port port 443
http_access allow lab lab_port
http_access deny all
cache deny all
shutdown_lifetime 1 second
""")


def exercise(folder, narrow):
    os.chdir(folder)
    shutil.chown(folder, "proxy", "proxy")
    prepare(folder)
    if narrow:
        with open("squid.conf", "a") as config:
            config.write(UPGRADES)
    server = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    server.load_cert_chain(NAME + ".crt", NAME + ".key")
    trust = ssl.create_default_context(cafile=NAME + ".crt")
    trust.load_verify_locations("bump.crt")
    with http.server.ThreadingHTTPServer(("127.0.0.1", 443), Origin) as origin:
        origin.socket = server.wrap_socket(origin.socket, server_side=True)
        threading.Thread(target=origin.serve_forever, daemon=True).start()
        proxy = subprocess.Popen(["squid", "-N", "-n", "tspoc", "-f", folder + "/squid.conf"])
        try:
            for _ in range(100):
                if proxy.poll() is not None:
                    raise RuntimeError("test proxy exited")
                try:
                    with socket.create_connection(("127.0.0.1", 3128), 0.2):
                        break
                except OSError:
                    time.sleep(0.1)
            for path in ["/control", *TOKENS]:
                if request(path, False, trust) != (101 if path in TOKENS else 200):
                    raise RuntimeError("direct positive control failed")
                status = request(path, True, trust)
                if path == "/control" and status != 200:
                    raise RuntimeError("proxy positive control failed")
                if path in TOKENS and status != (101 if narrow else 426):
                    raise RuntimeError("unexpected proxy upgrade behaviour")
            if narrow:
                for method, path, token in [
                    ("GET", "/ts2021", TOKENS["/ts2021"]),
                    ("POST", "/derp", "DERP"),
                    ("GET", "/derp/other", "DERP"),
                    ("POST", "/ts2021", "DERP"),
                    ("GET", "/derp", "websocket"),
                ]:
                    if request(path, True, trust, method, token) != 426:
                        raise RuntimeError("unexpected upgrade permission")
                for path in TOKENS:
                    if request(path, True, trust, mismatch=True) not in (403, 502):
                        raise RuntimeError("unexpected response to mismatched protocol")
        finally:
            proxy.terminate()
            proxy.wait(timeout=10)
            origin.shutdown()
            if Path("cache.log").exists():
                for line in Path("cache.log").read_text().splitlines():
                    if "ERROR:" in line or "FATAL:" in line:
                        print(line)


if __name__ == "__main__":
    if [dev for _, dev in socket.if_nameindex()] != ["lo"]:
        raise SystemExit("requires a fresh network namespace with only lo")
    subprocess.run(["ip", "link", "set", "lo", "up"], check=True)
    for narrow in (False, True):
        print("exact upgrade rules" if narrow else "stock upgrade defaults", flush=True)
        with tempfile.TemporaryDirectory() as directory:
            exercise(directory, narrow)
