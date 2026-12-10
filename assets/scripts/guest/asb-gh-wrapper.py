#!/usr/bin/env python3
"""asb GitHub CLI shim.

Selects a public owner placeholder as GH_TOKEN so the gateway can inject the
matching fine-grained PAT. Real tokens never enter the sandbox: this shim only
ever handles `asb-gh-owner-<owner>` / `asb-gh-default` placeholders.

Installed at /usr/local/bin/gh; delegates to the distro gh (normally
/usr/bin/gh). The gateway's secret include maps:
  - `token <placeholder>` on api.github.com/graphql to that owner's PAT;
  - repo paths (git/REST) to that owner's PAT;
  - no owner/placeholder to the plain `github-token` fallback.
"""

import os
import re
import subprocess
import sys

PLACEHOLDER_PREFIX = "asb-gh-owner-"
DEFAULT_PLACEHOLDER = "asb-gh-default"


def real_gh():
    """Resolve the distro gh binary, never this shim."""
    configured = os.environ.get("ASB_REAL_GH")
    if configured:
        return configured
    me = os.path.realpath(__file__)
    for d in os.environ.get("PATH", "").split(":"):
        cand = os.path.join(d, "gh")
        if os.path.isfile(cand) and os.path.realpath(cand) != me:
            return cand
    return "/usr/bin/gh"


def is_placeholder(value):
    return not value or value.startswith("asb-gh-")


def owner_from_repo(value):
    """Extract OWNER from OWNER/REPO, HOST/OWNER/REPO, or a git remote URL."""
    if not value:
        return ""
    value = value.strip()
    value = re.sub(r"\.git$", "", value, flags=re.IGNORECASE).rstrip("/")
    if value.startswith("git@github.com:"):
        value = value[len("git@github.com:"):]
    elif value.startswith("ssh://git@github.com/"):
        value = value[len("ssh://git@github.com/"):]
    elif "://" in value:
        match = re.search(r"://[^/]+/(.+)$", value)
        if not match:
            return ""
        value = match.group(1)
    parts = [p for p in value.split("/") if p]
    # GH_REPO accepts [HOST/]OWNER/REPO.
    if len(parts) >= 3 and ("." in parts[0] or ":" in parts[0]):
        parts = parts[1:]
    if len(parts) >= 2:
        return parts[0]
    return ""


def owner_from_git_remote():
    try:
        out = subprocess.run(
            ["git", "config", "--get", "remote.origin.url"],
            capture_output=True, text=True, timeout=2)
    except Exception:
        return ""
    if out.returncode != 0:
        return ""
    return owner_from_repo(out.stdout)


def owner_from_git_credential(data):
    for line in data.splitlines():
        if line.startswith("path="):
            return owner_from_repo(line[len("path="):])
    return ""


def owner_from_api_endpoint(endpoint):
    match = re.match(r"^/?repos/([A-Za-z0-9][A-Za-z0-9-]*)(?:/|$)", endpoint)
    if match:
        return match.group(1)
    match = re.match(r"^/?(?:orgs|users)/([A-Za-z0-9][A-Za-z0-9-]*)(?:/|$)", endpoint)
    if match:
        return match.group(1)
    return ""


def read_at_file(value):
    """Read an @file argument (gh's field syntax); missing file is ignored."""
    if not value.startswith("@"):
        return value
    try:
        with open(value[1:], "r", encoding="utf-8", errors="replace") as handle:
            return handle.read()
    except OSError:
        return ""


def owner_from_graphql(args):
    """Best-effort owner extraction from `gh api graphql` fields/input."""
    chunks = []
    i = 0
    while i < len(args):
        arg = args[i]
        if arg in ("-f", "--raw-field", "-F", "--field") and i + 1 < len(args):
            value = args[i + 1]
            if value.startswith("query="):
                chunks.append(read_at_file(value[len("query="):]))
            else:
                chunks.append(value)
            i += 2
            continue
        if arg in ("--input",) and i + 1 < len(args):
            chunks.append(read_at_file("@" + args[i + 1]))
            i += 2
            continue
        for prefix in ("--raw-field=", "--field=", "-f=", "-F="):
            if arg.startswith(prefix):
                value = arg.split("=", 1)[1]
                if value.startswith("query="):
                    chunks.append(read_at_file(value[len("query="):]))
                else:
                    chunks.append(value)
                break
        i += 1
    text = "\n".join(chunks)
    owners = set()
    # GraphQL variables: owner=OWNER (raw field) or "owner":"OWNER" (JSON).
    owners.update(re.findall(
        r'(?:^|[\s,{])"?owner"?\s*[:=]\s*"?([A-Za-z0-9][A-Za-z0-9-]*)"?', text))
    # Inline argument: repository(owner:"OWNER", name:"...")
    owners.update(re.findall(
        r'owner\s*:\s*"([A-Za-z0-9][A-Za-z0-9-]*)"', text))
    # Inline organization/user lookup: organization(login:"OWNER")
    owners.update(re.findall(
        r'(?:organization|user)\s*\(\s*login\s*:\s*"([A-Za-z0-9][A-Za-z0-9-]*)"', text))
    if len(owners) == 1:
        return owners.pop()
    if len(owners) > 1:
        # A query spanning several owners (search): no single token is safe.
        return None
    # No owner in the query; let the caller try the cwd repo.
    return ""


# `gh repo <sub>` flags that take a separate value, so the value is not
# mistaken for the OWNER or OWNER/REPO positional.
REPO_VALUE_FLAGS = {
    "list": frozenset({"-q", "--jq", "--json", "-l", "--language", "-L",
                       "--limit", "-t", "--template", "--topic",
                       "--visibility"}),
    "create": frozenset({"-d", "--description", "-g", "--gitignore", "-h",
                         "--homepage", "-l", "--license", "-r", "--remote",
                         "-s", "--source", "-t", "--team", "-p",
                         "--template"}),
    "view": frozenset({"-b", "--branch", "-q", "--jq", "--json", "-t",
                       "--template"}),
    "clone": frozenset({"-u", "--upstream-remote-name"}),
    "fork": frozenset({"--fork-name", "--org", "--remote-name"}),
    "edit": frozenset({"--add-topic", "--default-branch", "-d",
                       "--description", "-h", "--homepage", "--remove-topic",
                       "--squash-merge-commit-message", "--visibility"}),
    "sync": frozenset({"-b", "--branch", "-s", "--source"}),
}
REPO_VALUE_FLAGS["ls"] = REPO_VALUE_FLAGS["list"]


def owner_from_args(args):
    env_repo = os.environ.get("GH_REPO", "").strip()
    if env_repo:
        owner = owner_from_repo(env_repo)
        if owner:
            return owner

    for i, arg in enumerate(args):
        if arg in ("-R", "--repo") and i + 1 < len(args):
            owner = owner_from_repo(args[i + 1])
            if owner:
                return owner
        if arg.startswith("--repo=") or arg.startswith("-R="):
            owner = owner_from_repo(arg.split("=", 1)[1])
            if owner:
                return owner
        if arg.startswith("-R") and not arg.startswith("--") and len(arg) > 2:
            owner = owner_from_repo(arg[2:])
            if owner:
                return owner

    if not args:
        return ""
    command, rest = args[0], args[1:]

    if command == "api":
        if rest and rest[0] == "graphql":
            owner = owner_from_graphql(rest[1:])
            if owner is None:
                return ""  # query spans several owners → default token
            if owner:
                return owner
            return owner_from_git_remote()
        if rest:
            # A REST endpoint with an owner in it selects that owner. Endpoints
            # without one (/user, /user/repos, /notifications, /search/...) are
            # genuinely context-free and must use the default token.
            return owner_from_api_endpoint(rest[0])
        return ""

    if command == "repo" and rest:
        sub = rest[0]
        value_flags = REPO_VALUE_FLAGS.get(sub, frozenset())
        skip = False
        for arg in rest[1:]:
            if skip:
                skip = False
                continue
            if arg == "--":
                break
            if arg.startswith("-"):
                skip = arg in value_flags
                continue
            if "/" in arg:
                return owner_from_repo(arg)
            if sub in ("list", "ls"):
                return arg
            break
        # `repo list` with no owner is a context-free listing; `repo create`
        # without OWNER/NAME targets the authenticated user. Other repo
        # subcommands without an argument are cwd-scoped.
        if sub in ("list", "ls", "create"):
            return ""
        return owner_from_git_remote()

    if command == "search":
        for i, arg in enumerate(rest):
            if arg == "--owner" and i + 1 < len(rest):
                return rest[i + 1]
            if arg.startswith("--owner="):
                return arg.split("=", 1)[1]
        match = re.search(r'repo:([A-Za-z0-9][A-Za-z0-9-]*)/', " ".join(rest))
        if match:
            return match.group(1)
        return ""

    if command in ("version", "help", "completion", "config", "alias",
                   "extension", "auth", "gist", "copilot"):
        return ""

    return owner_from_git_remote()


def main():
    args = sys.argv[1:]
    current = os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN") or ""
    if not is_placeholder(current):
        # A real token was supplied explicitly; never overwrite it.
        os.execvpe(real_gh(), [real_gh()] + args, os.environ)

    if len(args) >= 2 and args[0] == "auth" and args[1] == "git-credential":
        data = sys.stdin.read()
        owner = owner_from_git_credential(data)
        placeholder = (PLACEHOLDER_PREFIX + owner.lower()) if owner else DEFAULT_PLACEHOLDER
        env = dict(os.environ)
        env["GH_TOKEN"] = placeholder
        env.pop("GITHUB_TOKEN", None)
        proc = subprocess.run([real_gh()] + args, input=data, text=True, env=env)
        sys.exit(proc.returncode)

    owner = owner_from_args(args)
    placeholder = (PLACEHOLDER_PREFIX + owner.lower()) if owner else DEFAULT_PLACEHOLDER
    env = dict(os.environ)
    env["GH_TOKEN"] = placeholder
    env.pop("GITHUB_TOKEN", None)
    os.execvpe(real_gh(), [real_gh()] + args, env)


if __name__ == "__main__":
    main()
