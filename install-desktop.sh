#!/usr/bin/env bash
# Compatibility for the original desktop-only install command.
set -euo pipefail
python3 -I -c '
import hashlib, json, os, subprocess, sys
def get(path, accept):
    return subprocess.check_output(["curl", "-q", "-fsSL", "--proto", "=https", "-H", "Accept: "+accept, "https://api.github.com/repos/nathjw/agent-sandbox/releases/"+path])
r = json.loads(get("latest", "application/vnd.github+json"))
if r.get("immutable") is not True: sys.exit("Expected an immutable GitHub release")
a, = [a for a in r["assets"] if a["name"] == "install.sh" and a["state"] == "uploaded"]
script = get("assets/"+str(int(a["id"])), "application/octet-stream")
if a["digest"] != "sha256:"+hashlib.sha256(script).hexdigest(): sys.exit("Installer digest mismatch")
os.execl("/bin/bash", "bash", "-c", script, "--", *sys.argv[1:])
' --desktop-only
