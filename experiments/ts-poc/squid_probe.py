"""Model the two HTTP upgrades in a fresh, loopback-only gateway netns."""

import argparse
import http.client
import http.server
import os
from pathlib import Path
import re
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import time

NAME = "control.test"
RELAY = "relay.test"
TOKENS = {"/ts2021": "tailscale-control-protocol", "/derp": "DERP"}


def upgrade_rules(control, relays):
    """Build only the upgrade checks. The existing HTTP allowlist still applies."""
    common = f"""
acl ts_secure proto https
acl ts_port port 443
acl ts_coord dstdom_regex -i ^{re.escape(control)}$
acl ts_post method POST
acl ts_ctrl_path urlpath_regex ^/ts2021$
acl ts_ctrl_reply rep_header Upgrade ^tailscale-control-protocol$
acl ts_switch http_status 101
http_upgrade_request_protocols tailscale-control-protocol allow ts_coord ts_secure ts_port ts_post ts_ctrl_path
http_upgrade_request_protocols tailscale-control-protocol deny all
http_reply_access allow ts_switch ts_coord ts_secure ts_port ts_post ts_ctrl_path ts_ctrl_reply
"""
    if relays:
        names = " ".join(f"^{re.escape(host)}$" for host in sorted(set(relays)))
        common += f"""
acl ts_relays dstdom_regex -i {names}
acl ts_get method GET
acl ts_relay_path urlpath_regex ^/derp$
acl ts_relay_reply rep_header Upgrade ^DERP$
http_upgrade_request_protocols DERP allow ts_relays ts_secure ts_port ts_get ts_relay_path
http_upgrade_request_protocols DERP deny all
http_reply_access allow ts_switch ts_relays ts_secure ts_port ts_get ts_relay_path ts_relay_reply
"""
    return common + """
http_upgrade_request_protocols OTHER deny all
http_reply_access deny ts_switch
http_reply_access allow all
"""


def live_rules(relays):
    for host in relays:
        if not re.fullmatch(r"derp[1-9][0-9]{0,3}[a-z]\.tailscale\.com", host):
            raise ValueError("expected an exact, individually reviewed Tailscale relay hostname")
    return upgrade_rules("controlplane.tailscale.com", relays)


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


def request(path, proxied, trust, method=None, token=None, mismatch=False, host=None):
    host = host or (RELAY if path.startswith("/derp") else NAME)
    headers = {"Host": host}
    if mismatch:
        headers["X-Lab-Reply"] = "unexpected"
    if path in TOKENS or token:
        headers.update({"Connection": "Upgrade", "Upgrade": token or TOKENS[path]})
    client = http.client.HTTPSConnection("127.0.0.1", 3128 if proxied else 443, context=trust, timeout=8)
    try:
        if proxied:
            client.set_tunnel(host, 443)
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
                    f"subjectAltName=DNS:{name},DNS:{RELAY},IP:127.0.0.1", "-keyout", name+".key",
                    "-out", name+".crt"], stderr=subprocess.DEVNULL, check=True)


def prepare(folder):
    certificate(NAME)
    certificate("bump")
    Path("bump.pem").write_bytes(Path("bump.crt").read_bytes() + Path("bump.key").read_bytes())
    os.chmod("bump.pem", 0o600)
    shutil.chown("bump.pem", "proxy", "proxy")
    Path("hosts").write_text(f"127.0.0.1 {NAME} {RELAY} localhost\n")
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
acl lab dstdomain {NAME} {RELAY}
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
            config.write(upgrade_rules(NAME, [RELAY]))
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
                for path, wrong_host in [("/ts2021", RELAY), ("/derp", NAME)]:
                    if request(path, True, trust, host=wrong_host) != 426:
                        raise RuntimeError("unexpected cross-host upgrade")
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
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--render", metavar="RELAY", nargs="*",
                        help="print the isolated trial rules and exit, with optional exact relay names")
    args = parser.parse_args()
    if args.render is not None:
        try:
            print(live_rules(args.render), end="")
        except ValueError as err:
            parser.error(str(err))
        raise SystemExit(0)
    if [dev for _, dev in socket.if_nameindex()] != ["lo"]:
        raise SystemExit("requires a fresh network namespace with only lo")
    subprocess.run(["ip", "link", "set", "lo", "up"], check=True)
    for narrow in (False, True):
        print("exact upgrade rules" if narrow else "stock upgrade defaults", flush=True)
        with tempfile.TemporaryDirectory() as directory:
            exercise(directory, narrow)
