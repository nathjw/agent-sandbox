"""Guest-side software transaction. Run as agent, through the configured gateway."""
from contextlib import contextmanager, nullcontext
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tempfile

VERSION = re.compile(r"\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?")
CLAUDE_RELEASES = "https://downloads.claude.ai/claude-code-releases"
CLAUDE_PLATFORM = {"x86_64": "linux-x64", "aarch64": "linux-arm64"}.get(os.uname().machine)
REGISTRY = "https://registry.npmjs.org/"


class Failure(Exception):
    """A diagnostic safe to return without tool output or environment."""


def activity(cli, package):
    try:
        if cli == "dsh":
            status = subprocess.check_output(
                ["systemctl", "show", "asb-harness-dsh.service", "-p", "ActiveState", "--value"],
                timeout=10, text=True, stderr=subprocess.DEVNULL).strip()
            if status not in ("inactive", "failed"):
                return "busy" if status in ("active", "activating", "deactivating", "reloading") else "unknown"
        if not Path("/proc/self/cmdline").is_file():
            return "unknown"
        for proc in Path("/proc").iterdir():
            if not proc.name.isdigit() or int(proc.name) == os.getpid():
                continue
            try:
                if proc.stat().st_uid != os.getuid():
                    continue
                args = (proc / "cmdline").read_bytes().decode(errors="replace").split("\0")
                comm = (proc / "comm").read_text().strip()
                if (comm == cli or comm.startswith(cli + "-") or
                        any(Path(a).name == cli or f"/{package}/" in a for a in args[:3])):
                    return "busy"
                # A direct invocation can have a version number as its name.
                if (cli == "claude" and (VERSION.fullmatch(comm) or VERSION.fullmatch(Path(args[0]).name)) and
                        (proc / "exe").readlink().parent == Path.home() / ".local/share/claude/versions"):
                    return "busy"
            except (FileNotFoundError, ProcessLookupError):
                continue  # process exited
        return "idle"
    except (OSError, subprocess.SubprocessError):
        return "unknown"


def run(argv, work, timeout=30, *, verified_fd=None):
    # A probe, installer or help command must never migrate the real home.
    env = {k: os.environ[k] for k in ("PATH", "http_proxy", "https_proxy", "HTTP_PROXY",
           "HTTPS_PROXY", "no_proxy", "NO_PROXY", "NODE_EXTRA_CA_CERTS") if k in os.environ}
    env.update(HOME=work, DSH_TELEMETRY_DISABLED="1", OPENCODE_DISABLE_AUTOUPDATE="1",
               DISABLE_AUTOUPDATER="1", npm_config_registry=REGISTRY,
               npm_config_fetch_retries="1")
    # Preserve argv[0] but execute the approved inode even if a concurrent
    # installer replaces the version path between the two probes.
    options = {} if verified_fd is None else {
        "executable": f"/proc/self/fd/{verified_fd}", "pass_fds": (verified_fd,)}
    return subprocess.check_output(argv, cwd=work, env=env, stdin=subprocess.DEVNULL, **options,
                                   stderr=subprocess.DEVNULL, timeout=timeout, text=True).strip()


def package_version(prefix, binary, spec):
    package = prefix / "lib/node_modules" / spec["package"]
    meta = json.loads((package / "package.json").read_text())
    entry = meta["bin"]
    if isinstance(entry, dict):
        entry = entry[spec["executable"]]
    target = binary.resolve(strict=True)
    if (not binary.is_symlink() or not target.is_relative_to(package) or
            target != (package / entry).resolve(strict=True) or
            meta["name"] != spec["package"] or not VERSION.fullmatch(meta["version"])):
        raise Failure("unexpected npm package or executable")
    return meta["version"]


def verify(binary, version, spec, work, health=False, *, verified_fd=None):
    try:
        output = run([binary, spec["probe"]], work, verified_fd=verified_fd)
        if VERSION.findall(output) != [version]:
            raise Failure("executable version disagrees with expected version")
        if health:
            run([binary, spec["health"]], work, verified_fd=verified_fd)
    except (OSError, subprocess.SubprocessError) as exc:
        raise Failure("executable probe or health check failed") from exc


def fingerprint(binary):
    with binary.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def inspect(spec, live, root, result, work, adopt):
    found = shutil.which(spec["executable"])
    if not found and not os.path.lexists(live):
        result["installed"] = "absent"
        return True
    result["action"] = "unmanaged executable or PATH override"
    if found != str(live) or not live.is_symlink():
        return False
    target = live.resolve()
    if spec["executable"] == "claude" and target.parent == live.parents[1] / "share/claude/versions":
        if (not VERSION.fullmatch(target.name) or not target.is_file() or
                Path(os.path.abspath(live.parent / live.readlink())) != target):
            return False
        result["native"] = True
        result["installed"] = target.name
        result["identity"] = str(target) + ":" + fingerprint(live)
        verify(live, target.name, spec, work)
        return True
    staged = target.is_relative_to(root)
    prefix = root / target.relative_to(root).parts[0] if staged else live.parents[1]
    try:
        version = package_version(prefix, live, spec)
    except (OSError, KeyError, ValueError, TypeError, Failure):
        return False
    result["installed"] = version
    result["identity"] = str(target) + ":" + fingerprint(live)
    receipt = prefix / ".asb-receipt" if staged else root / "original"
    if not receipt.is_file():
        result["action"] = "unmanaged npm install (select explicitly with --adopt)"
        if staged or not adopt:
            return False
        result["adopting"] = True
    elif receipt.read_text().strip() != result["identity"]:
        result["action"] = "unmanaged (executable changed outside ASB)"
        return False
    verify(live, version, spec, work)
    return True


def claude_release(desired, result, work):
    if not CLAUDE_PLATFORM:
        raise Failure("unsupported Claude platform")
    try:
        version = desired
        if version == "latest":
            version = run(["curl", "-qfsS", CLAUDE_RELEASES + "/latest"], work, 60)
        if not VERSION.fullmatch(version):
            raise ValueError()
        manifest = json.loads(run(["curl", "-qfsS", f"{CLAUDE_RELEASES}/{version}/manifest.json"], work, 60))
        entry = manifest["platforms"][CLAUDE_PLATFORM]
        if (manifest["version"] != version or entry["binary"] != "claude" or
                not re.fullmatch(r"[a-f0-9]{64}", entry["checksum"])):
            raise ValueError()
        result["checksum"] = entry["checksum"]
        return version
    except (OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError) as exc:
        raise Failure("Claude release unavailable (check version and gateway policy)") from exc


def stage_claude(spec, live, root, result, work):
    version = result["available"]
    versions = live.parents[1] / "share/claude/versions"
    with tempfile.TemporaryDirectory(dir=versions.parent) as directory:
        stage = Path(directory)
        binary = stage / "claude"
        try:
            url = f"{CLAUDE_RELEASES}/{version}/{CLAUDE_PLATFORM}/claude"
            run(["curl", "-qfsS", "-o", binary, url], work, 480)
            if fingerprint(binary) != result["checksum"]:
                raise Failure("Claude download checksum mismatch")
            binary.chmod(0o755)
            verify(binary, version, spec, work, True)
        except (OSError, subprocess.SubprocessError) as exc:
            raise Failure("Claude download failed (check gateway policy)") from exc
        activate(spec, live, root, result, work, stage, versions / version)


def stage_npm(spec, live, root, result, work):
    root.mkdir(parents=True, exist_ok=True)
    version = result["available"]
    original = live.readlink() if result.get("identity") else None
    prefix = Path(tempfile.mkdtemp(prefix=version + "-", dir=root))
    try:
        candidate = install_npm(spec, version, prefix, work)
        activate(spec, live, root, result, work, prefix, candidate)
    finally:
        # Reclaim only this attempt, and only if the old installation is
        # still in place (including a verified link restoration on rollback).
        # A new or uncertain target retains the prefix for recovery.
        if original is None:
            unused = not os.path.lexists(live)
        else:
            unused = live.is_symlink() and live.readlink() == original
        if unused:
            shutil.rmtree(prefix)


def install_npm(spec, version, stage, work):
    candidate = stage / "bin" / spec["executable"]
    try:
        run(["npm", "install", "--global", "--prefix", stage, "--no-audit", "--no-fund",
             spec["package"] + "@" + version], work, 480)
        if package_version(stage, candidate, spec) != version:
            raise Failure("staged package version mismatch")
        verify(candidate, version, spec, work, True)
        identity = str(candidate.resolve()) + ":" + fingerprint(candidate)
        (stage / ".asb-receipt").write_text(identity)
    except (OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError) as exc:
        raise Failure("npm staging failed (check package availability and gateway policy)") from exc
    return candidate


def file_identity(info):
    if not stat.S_ISREG(info.st_mode):
        raise Failure("expected a regular native Claude executable")
    return info.st_dev, info.st_ino, info.st_ctime_ns, info.st_size


@contextmanager
def verified_claude(stage, candidate, checksum):
    # A previous attempt may already have published this version.
    try:
        candidate.hardlink_to(stage / "claude")
    except FileExistsError:
        pass
    try:
        fd = os.open(candidate, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as exc:
        raise Failure("conflicting native Claude version") from exc
    with os.fdopen(fd, "rb") as stream:
        identity = file_identity(os.fstat(fd))
        if hashlib.file_digest(stream, "sha256").hexdigest() != checksum:
            raise Failure("conflicting native Claude version")
        yield fd, identity


def activate(spec, live, root, result, work, stage, candidate):
    old = result.get("identity")
    if old:
        previous = live.readlink()
        if not result.get("native"):
            (stage / "previous").symlink_to(live.resolve(strict=True))
    # Verify the live target and activity again after the slow network step.
    current = {}
    if (not inspect(spec, live, root, current, work, result.get("adopting"))
            or current.get("identity") != old):
        raise Failure("installation changed during staging")
    result["busy"] = activity(live.name, spec["package"])
    if result["busy"] != "idle":
        result["action"] = "deferred (restart pending)"
        return
    check = (verified_claude(stage, candidate, result["checksum"]) if result.get("native")
             else nullcontext((None, None)))
    with check as (fd, identity):
        live.parent.mkdir(parents=True, exist_ok=True)
        if old:
            pending = stage / "activate"
            pending.symlink_to(candidate)
            if str(live.resolve()) + ":" + fingerprint(live) != old or live.readlink() != previous:
                raise Failure("installation changed before activation")
            if fd is not None and file_identity(candidate.lstat()) != identity:
                raise Failure("native Claude version changed before activation")
            pending.replace(live)
        else:
            live.symlink_to(candidate)  # exclusive creation, including dangling links
        try:
            # A fresh Ubuntu login adds ~/.local/bin only after its creation.
            if (old and shutil.which(live.name) != str(live)) or live.resolve() != candidate.resolve():
                raise Failure("PATH changed")
            if fd is not None and (live.readlink() != candidate or file_identity(live.stat()) != identity):
                raise Failure("native Claude version changed at activation")
            verify(live, result["available"], spec, work, True, verified_fd=fd)
            if fd is not None and (live.readlink() != candidate or file_identity(live.stat()) != identity):
                raise Failure("native Claude version changed during verification")
        except Exception as exc:
            if not live.is_symlink() or live.readlink() != candidate:
                raise Failure("activation changed externally, inspect retained versions") from exc
            if old:
                restore = stage / "restore"
                restore.symlink_to(previous)
                restore.replace(live)
            else:
                live.unlink()
            raise Failure("activation failed, rolled back") from exc
    result["action"] = "updated" if old else "installed"


def transaction(request, result, work):
    spec = request["spec"]
    cli = spec["executable"]
    local = Path.home() / ".local"
    live = local / "bin" / cli
    root = local / "share/asb-tools" / cli
    result["busy"] = activity(cli, spec["package"])
    managed = inspect(spec, live, root, result, work, request["adopt"])
    if not managed and not result["action"].startswith("unmanaged npm"):
        return
    if request["adopt"] and managed and not result.get("adopting"):
        raise Failure("no unowned legacy npm link to adopt")
    if managed and spec.get("pinned"):
        result["action"] = "pinned"
        return
    if managed and result["installed"] == "absent" and request["bulk"]:
        result["action"] = "not installed (select explicitly)"
        return
    if result.get("native"):
        version = claude_release(spec["desired"], result, work)
    else:
        try:
            version = json.loads(run(["npm", "view", spec["package"] + "@" + spec["desired"],
                                      "version", "--json"], work, 60))
            if not VERSION.fullmatch(version) or spec["desired"] not in ("latest", version):
                raise ValueError()
        except (OSError, TypeError, ValueError, subprocess.SubprocessError) as exc:
            if not managed:
                return
            raise Failure("version unavailable (check npm package and gateway policy)") from exc
    result["available"] = version
    if not managed:
        return
    if result["installed"] == version:
        result["action"] = "adopt" if result.get("adopting") else "current"
    else:
        result["action"] = "install" if result["installed"] == "absent" else "update"
    if result["action"] != "current" and result["busy"] != "idle":
        result["action"] = "deferred (restart pending)"
        return
    expected = request.get("expected")
    if expected is None:
        return
    fields = ("installed", "identity", "available", "action", "native", "checksum")
    if any(result.get(k, "") != expected.get(k, "") for k in fields):
        raise Failure("plan changed, check again")
    if result["action"] in ("install", "update"):
        if result.get("native"):
            stage_claude(spec, live, root, result, work)
        else:
            stage_npm(spec, live, root, result, work)
    elif result["action"] == "adopt":
        root.mkdir(parents=True, exist_ok=True)
        with (root / "original").open("x") as receipt:
            receipt.write(result["identity"])
        result["action"] = "adopted"


if __name__ == "__main__":
    result = {}
    try:
        with tempfile.TemporaryDirectory() as work:
            transaction(json.loads(sys.argv[1]), result, work)
    except Failure as error:
        result["error"] = str(error)
    except Exception:
        result["error"] = "cannot verify or activate installation, inspect retained versions"
    print(json.dumps(result))
