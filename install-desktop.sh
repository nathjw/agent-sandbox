#!/usr/bin/env bash
# Compatibility for the original desktop-only install command.
set -euo pipefail
installer=$(curl -q -fsSL --proto '=https' --proto-redir '=https' https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.sh)
bash -c "$installer" -- --desktop-only
