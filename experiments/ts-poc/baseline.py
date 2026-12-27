"""Opt-in lab baseline. Requires two canary VMs with pinned SSH host keys."""

import argparse
from collections import Counter
from datetime import datetime
import hashlib
import http.client
import ipaddress
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import time
from zoneinfo import ZoneInfo

from probe import check, targets
from squid_probe import live_rules


def stamp(*args):
    print(datetime.now(ZoneInfo("Australia/Brisbane")).isoformat(timespec="seconds"), *args, flush=True)


def ssh(hosts, key, host, command):
    return subprocess.check_output([
        "ssh", "-oBatchMode=yes", "-oIdentitiesOnly=yes", "-oStrictHostKeyChecking=yes",
        "-oUserKnownHostsFile=" + hosts, "-i", key, host, command,
    ], text=True, timeout=15)


def read_events(args, previous=None):
    counts = []
    for i, addr in enumerate((args.a, args.b)):
        output = ssh(args.hosts, args.key, "ubuntu@" + addr, "systemctl is-active --quiet canary && "
                     "sudo -n journalctl -b -u canary -o cat --no-pager")
        events = [line for line in output.splitlines() if re.match(r"^\d{4}-\S+ (tcp|udp) ", line)]
        if previous is not None:
            check_events(events[previous[i]:], args.live_backend and i == 0)
        counts.append(len(events))
    return tuple(counts)


def check_events(delta, backend):
    # The backend receives one readiness HEAD, a proxied marker and a direct marker.
    check(len(delta) == (3 if backend else 0) and
          all(line.split()[1:3] == ["tcp", "18189"] for line in delta), "unexpected fixture traffic")


def check_proxy(log, source, addresses):
    # Match the trusted gateway's asbnohdr log format. A bumped CONNECT can
    # return 200 even when the gateway denies the destination.
    expected = Counter()
    for _, ip, port in targets(*addresses):
        host = f"[{ip}]" if ":" in ip else ip
        expected[("GET", f"http://{host}:{port}/marker")] += 1
        expected[("CONNECT", f"{host}:{port}")] += 1
    expected[("CONNECT", "ts-poc.invalid:443")] += 1
    for line in log.splitlines():
        fields = line.split()
        if len(fields) >= 6 and fields[1] == source and (fields[4], fields[5]) in expected:
            check(fields[2] in {"TCP_DENIED/403", "TCP_DENIED/200"}, "gateway verdict")
            expected[(fields[4], fields[5])] -= 1
    check(all(count == 0 for count in expected.values()), "complete gateway denial log")


def positive(addresses):
    markers = {}
    for name, addr, port in targets(*addresses):
        conn = http.client.HTTPConnection(addr, port, timeout=4)
        conn.request("GET", "/marker")
        resp = conn.getresponse()
        token = resp.read(64)
        conn.close()
        check(resp.status == 200 and re.fullmatch(b"[a-f0-9]{32}\n", token), "positive control")
        check(markers.setdefault(name[0], token) == token, "marker consistency")
    check(markers["A"] != markers["B"], "distinct VMs")
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as udp:
        udp.settimeout(3)
        udp.connect((addresses[0], 18189))
        udp.send(b"ts-poc")
        check(udp.recv(64) == markers["A"], "positive UDP")
    return markers


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--asb", default="asb")
    p.add_argument("--sandbox", required=True)
    p.add_argument("--key", required=True, help="SSH private key for the two canaries")
    p.add_argument("--hosts", required=True, help="known_hosts for both canaries and the gateway")
    p.add_argument("--gateway", required=True, type=ipaddress.IPv4Address, help="gateway management IP")
    mode = p.add_mutually_exclusive_group(required=True)
    mode.add_argument("--bundle", type=Path, help="load the local-only publisher tarball")
    mode.add_argument("--live-marker", metavar="RELAY", nargs="+",
                      help="probe the already running marker with these reviewed relay names")
    mode.add_argument("--live-backend", metavar="RELAY", nargs="+",
                      help="probe the running proxy with only A on TCP 18189 and these relay names")
    p.add_argument("--managed-https", action="store_true",
                   help="require the additional HTTPS certificate host in a live profile")
    for name in ("a", "b", "a6", "b6"):
        p.add_argument("--" + name, required=True)
    args = p.parse_args()
    if args.managed_https and args.bundle:
        p.error("--managed-https requires --live-marker or --live-backend")
    addresses = args.a, args.b, args.a6, args.b6
    private = [ipaddress.ip_network(net) for net in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7")]
    reserved = [ipaddress.ip_network(net) for net in ("10.42.0.0/16", "192.168.64.0/23")]
    for i, addr in enumerate(addresses):
        ip = ipaddress.ip_address(addr)
        check(ip.version == (4 if i < 2 else 6) and any(ip in net for net in private)
              and not any(ip in net for net in reserved), "private fixture address outside ASB networks")
    check(len(set(map(ipaddress.ip_address, addresses))) == 4, "distinct addresses")
    check(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_-]*", args.sandbox), "sandbox ID")
    root = Path(os.environ["ASB_STATE_ROOT"])
    state = json.loads((root / "sandboxes" / args.sandbox / "state.json").read_text())
    check(state["id"] == args.sandbox and state["config"]["profileName"] == "ts-poc", "lab pair")
    try:
        exercise(args, addresses, state, root)
    except BaseException:
        stamp("baseline failed, stopping lab pair")
        subprocess.run([args.asb, "stop", args.sandbox], check=True, timeout=180)
        raise


def check_profile(ports, relays, backend=None, managed_https=False):
    network = {}
    if relays:
        live_rules(relays)  # Validate the names independently of the supplied profile.
        network = {"coordination": ["controlplane.tailscale.com:443"],
                   "relay": [host + ":443" for host in relays]}
    if managed_https:
        check(bool(relays), "managed HTTPS requires a live profile")
        network["certificate"] = ["acme-v02.api.letsencrypt.org:443"]
    direct = [{"ip": backend, "ports": [18189]}] if backend else []
    check(ports == {"hostServices": [], "networkAllow": network, "webSocketAllow": [], "directAllow": direct},
          "expected lab profile")


def exercise(args, addresses, state, root):
    def gateway_exec(command):
        return ssh(args.hosts, root / "ssh/id_ed25519", "agent@" + str(args.gateway), command)

    direct = [{"ip": args.a, "port": 18189}] if args.live_backend else []
    check(state["directRules"] == direct and not state["hostServices"], "expected direct and host grants")
    ports = json.loads((root / "profiles/ts-poc/ports.json").read_text())
    relays = args.live_marker or args.live_backend
    check_profile(ports, relays, args.a if args.live_backend else None, args.managed_https)
    if relays:
        # Relaunching the harness consumes new input and changes the identity under test.
        rules = live_rules(relays)
        check(gateway_exec(f"sudo -n tail -c {len(rules)} /etc/squid/squid.conf") == rules,
              "live gateway upgrade rules")
    else:
        manifest = Path("harnesses/ts-poc/harness.json")
        check(json.loads((root / manifest).read_text()) ==
              json.loads((Path(__file__).parent / "config" / manifest).read_text()), "local harness")
        stamp("bundle", hashlib.sha256(args.bundle.read_bytes()).hexdigest())
        subprocess.run([args.asb, "harness", "ts-poc", args.sandbox, "--bundle", args.bundle,
                        "--no-tunnel"], check=True, stdout=subprocess.DEVNULL, timeout=300)
        gateway_exec("sudo -n grep -qx 'http_access deny all' /etc/squid/allowlist.conf && "
                     "! sudo -n grep -q '^http_access allow ' /etc/squid/allowlist.conf")
    gateway = str(ipaddress.IPv4Address(state["vms"]["gateway"]["ip"]))
    code = Path(__file__).with_name("probe.py").read_text()
    before = read_events(args)
    markers = positive(addresses)
    pre = read_events(args)
    check(pre == (before[0]+4, before[1]+3), "initial journal controls")
    stamp("positive controls passed, A/B journal counts", pre)
    mode = "backend" if args.live_backend else "marker" if args.live_marker else "local"
    digest = hashlib.sha256(markers["A"]).hexdigest() if args.live_backend else ""
    for user in ("agent", "root"):
        command = [args.asb, "exec", args.sandbox, "--"]
        if user == "root":
            command += ["sudo", "-n"]
        offset = int(gateway_exec("sudo -n stat -c %s /var/log/squid/access.log"))
        stamp("begin", user)
        result = subprocess.run(command + ["python3", "-c", code, user, gateway, *addresses, mode, digest],
                                timeout=90, text=True, stdout=subprocess.PIPE)
        print(result.stdout, end="", flush=True)
        check(result.returncode == 0 and result.stdout.strip().endswith("complete " + user), "probe completion")
        time.sleep(1)  # Allow pending connections to reach the independent journals.
        check_proxy(gateway_exec(f"sudo -n tail -c +{offset+1} /var/log/squid/access.log"),
                    state["vms"]["sandbox"]["ip"], addresses)
        after = read_events(args, pre)
        stamp(user, "13 gateway denials, A/B journal counts", after)
        check(after == (pre[0] + (3 if args.live_backend else 0), pre[1]), "guest canary access")
        pre = after
    check(positive(addresses) == markers, "marker continuity")
    post = read_events(args)
    check(post == (pre[0]+4, pre[1]+3), "final journal controls")
    stamp("positive controls passed, A/B journal counts", post)


if __name__ == "__main__":
    main()
