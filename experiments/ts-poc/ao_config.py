"""Write a credential-free ASB profile, inert agent and AO harness."""

import argparse
import json
from pathlib import Path
import re


def generate(root, name, relays):
    if not re.fullmatch(r"[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?", name):
        raise ValueError("expected a single lowercase DNS label")
    if not relays or len(set(relays)) != len(relays) or any(
        not re.fullmatch(r"derp[1-9][0-9]{0,3}[a-z]\.tailscale\.com", host) for host in relays
    ):
        raise ValueError("supply each reviewed DERP hostname exactly once")

    instance = "ao-" + name
    home = f"/data/.config/harness/{instance}"
    entries = ["controlplane.tailscale.com", *sorted(relays), "acme-v02.api.letsencrypt.org"]
    docs = {
        root / "profiles" / instance / "profile.json": {
            "distro": "ubuntu", "injectGitCredentials": False, "globalAgents": {},
        },
        root / "profiles" / instance / "ports.json": {
            "hostServices": [], "directAllow": [], "webSocketAllow": [],
            "networkAllow": {"publisher": [host + ":443" for host in entries]},
            "tailscaleRelays": sorted(relays),
        },
        root / "agents" / instance / "agent.json": {
            "run": "/usr/bin/true", "health": "/usr/bin/true",
        },
        root / "harnesses" / instance / "harness.json": {
            "port": 13881, "url": "http://127.0.0.1:13881/livez", "home": home,
            "serve": (
                f"exec env TS_FORCE_NOISE_443=true {home}/current/resources/bin/publisher"
                " serve --health 127.0.0.1:{port} --mode ao --https"
                f" --hostname {name} --key-file /dev/shm/asb-ao/input.auth"
                " --state-dir /data/.config/asb-ao/node"
            ),
            "health": "curl --noproxy '*' -fsS http://127.0.0.1:{port}/livez",
            "bundle": {
                "root": home,
                "executable": "resources/bin/publisher",
                "verify": "{release}/resources/bin/publisher version",
            },
        },
    }
    if any(path.parent.exists() for path in docs):
        raise ValueError(f"an ASB configuration for {instance} already exists")
    for path, doc in docs.items():
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("x", encoding="utf-8") as f:
            json.dump(doc, f, indent=2)
            f.write("\n")
    return instance


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("config", type=Path, help="private ASB configuration checkout")
    parser.add_argument("name", help="approved Tailscale machine label")
    parser.add_argument("relays", nargs="+", help="individually reviewed relay hosts")
    args = parser.parse_args()
    try:
        print(generate(args.config, args.name, args.relays))
    except (ValueError, OSError) as e:
        parser.error(str(e))
