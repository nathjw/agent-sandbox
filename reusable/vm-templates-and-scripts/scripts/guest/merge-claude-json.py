#!/usr/bin/env python3
#
# merge-claude-json.py — ensure the agent user's .claude.json exists and carries the default
# onboarding flags, shallow-merged over whatever is already on disk (our keys win, every existing
# key is preserved).
#
# This replaces a host-rendered, string-substituted python one-liner. Every environment-specific
# value (the target path, the default JSON object) now arrives as a POSITIONAL argument so the
# script body carries NO hardcoded paths and the C# constants stay the single source of truth.
# The C# caller (ClaudeJsonInitializer.EnsureDefaultsAsync) owns those constants and hands them to
# `python3 -c <this body> <target_path> <defaults_json>`; this file owns only the mechanics.
#
# Positional arguments (all required):
#   sys.argv[1]  target_path     — on-guest path of the .claude.json to create/merge
#   sys.argv[2]  defaults_json    — the default flags as a JSON object string (parsed with json.loads)
#
# why:
#   * defaults_json is parsed with json.loads — it MUST be a JSON object string.
#   * A missing, invalid, or non-dict existing file is treated as an empty object, so a file Claude
#     Code never wrote (or wrote as garbage / a non-object) still ends up valid with our defaults.
#   * Our keys win via dict.update (the defaults are applied LAST), but every other key already in
#     the file is preserved.
#   * The file is written with indent=2 and its mode reset to 0o600 (owner read/write only).
#   * Taking the values as argv elements (NOT string-substituted into this body) removes the old
#     quote-injection edge: a value containing a single quote can no longer break out of a python
#     string literal, because nothing is ever embedded in the body — argv passes verbatim.

import json, os, sys
path = sys.argv[1]
defaults = json.loads(sys.argv[2])
data = {}
if os.path.exists(path):
    try:
        with open(path, "r") as f:
            loaded = json.load(f)
        if isinstance(loaded, dict):
            data = loaded
    except (ValueError, OSError):
        data = {}
data.update(defaults)
with open(path, "w") as f:
    json.dump(data, f, indent=2)
os.chmod(path, 0o600)
