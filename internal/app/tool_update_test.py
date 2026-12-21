"""Exercise the embedded guest transaction with local release and npm fixtures."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

module = importlib.util.spec_from_file_location("update", Path(__file__).with_name("tool_update.py"))
update = importlib.util.module_from_spec(module)
module.loader.exec_module(update)

NPM = r'''#!/bin/bash
set -eu
test "$https_proxy" = http://gateway:3128
test "$npm_config_registry" = https://registry.npmjs.org/
base=$(dirname "$0")
mode=$(cat "$base/mode")
if [ "$1" = view ]; then
    test "$mode" != unavailable
    test "$3" = version
    cat "$base/version"
    exit
fi
test "$1" = install && test "$2" = --global && test "$3" = --prefix
prefix="$4"
name=${7%@*}
cli=${name##*/}
case "$cli" in
    cli) cli=opencode ;;
    claude-code) cli=claude ;;
esac
version=${7##*@}
pkg="$prefix/lib/node_modules/$name"
mkdir -p "$pkg" "$prefix/bin"
echo "{\"name\":\"$name\",\"bin\":{\"$cli\":\"cli\"},\"version\":\"$version\"}" > "$pkg/package.json"
if [ "$mode" = mismatch ]; then version=9.9.9; fi
cat > "$pkg/cli" <<EOF
#!/bin/sh
test "\$HOME" != "$base" || exit 17
if [ "\$1" = --version ]; then echo "tool $version"; exit; fi
test "\$1" = --help || exit 1
if [ "$mode" = bad ] || { [ "$mode" = rollback ] && [ "\$0" = "$base/$cli" ]; }; then exit 1; fi
exit 0
EOF
chmod +x "$pkg/cli"
ln -s "$pkg/cli" "$prefix/bin/$cli"
'''


class Transaction(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.bin = self.home / ".local/bin"
        self.bin.mkdir(parents=True)
        self.live = self.bin / "dsh"
        self.version = self.bin / "version"
        self.version.write_text('"0.2.2-rc.5"')
        self.mode = self.bin / "mode"
        self.mode.write_text("good")
        (self.bin / "npm").write_text(NPM)
        (self.bin / "npm").chmod(0o700)
        self.enterContext(patch.dict(os.environ, HOME=tmp.name, PATH=f"{self.bin}:/usr/bin:/bin",
                                     https_proxy="http://gateway:3128"))
        self.spec = dict(package="@deepseek-ai/dsh", executable="dsh", desired="latest",
                         probe="--version", health="--help", update="npm-stage")
        self.work = self.home / "isolated"
        self.work.mkdir()
        self.idle = self.enterContext(patch.object(update, "activity", return_value="idle"))

    def check(self, expected=None, bulk=False, adopt=False):
        result = {}
        update.transaction(dict(spec=self.spec, bulk=bulk, expected=expected, adopt=adopt),
                           result, str(self.work))
        return result

    def install(self):
        plan = self.check()
        self.assertEqual(plan, self.check())
        self.assertFalse((self.home / ".local/share").exists())
        self.assertEqual(self.check(plan)["action"], "installed")
        self.assertEqual(self.check()["action"], "current")
        self.version.write_text('"0.3.0"')
        return self.live.resolve(strict=True)

    def test_npm_variants(self):
        for cli, package in (("opencode", "@opencode/cli"), ("codex", "@openai/codex"),
                             ("claude", "@anthropic-ai/claude-code")):
            with self.subTest(cli=cli):
                self.spec.update(executable=cli, package=package)
                self.assertEqual(self.check(self.check())["action"], "installed")
                self.assertEqual(self.check()["action"], "current")

    def native_claude(self):
        self.spec.update(executable="claude", package="@anthropic-ai/claude-code")
        self.live = self.bin / "claude"
        native = self.home / ".local/share/claude/versions/2.1.332"
        native.parent.mkdir(parents=True)
        native.write_text("#!/bin/sh\necho '2.1.332 (Claude Code)'")
        native.chmod(0o700)
        self.live.symlink_to(native)
        self.enterContext(patch.object(update, "CLAUDE_PLATFORM", "linux-x64"))
        curl = self.bin / "curl"
        curl.write_text(r"""#!/bin/bash
set -eu
test "$https_proxy" = http://gateway:3128
base=$(dirname "$0")
test "$HOME" != "$(dirname "$(dirname "$base")")"
url=https://downloads.claude.ai/claude-code-releases
case "${!#}" in
    "$url/latest") echo 2.1.353 ;;
    "$url/2.1.353/manifest.json") cat "$base/manifest" ;;
    "$url/2.1.353/linux-x64/claude") test "$2" = -o; cp "$base/download" "$3" ;;
    *) exit 1 ;;
esac
""")
        curl.chmod(0o700)
        self.download = self.bin / "download"
        self.download.write_text(r"""#!/bin/sh
if [ "$1" = --version ]; then echo '2.1.353 (Claude Code)'; exit; fi
test "$1" = --help || exit 1
live=$(command -v claude)
if [ "$0" -ef "$live" ]; then test "$(cat "$(dirname "$live")/mode")" != rollback; fi
""")
        self.manifest = self.bin / "manifest"
        entry = dict(binary="claude", checksum=update.fingerprint(self.download))
        self.manifest.write_text(json.dumps(dict(version="2.1.353", platforms={"linux-x64": entry})))
        return native

    def test_native_claude_bulk_update(self):
        old = self.native_claude()
        plan = self.check(bulk=True)
        self.assertTrue(plan["native"])
        self.assertEqual((plan["installed"], plan["available"], plan["action"]),
                         ("2.1.332", "2.1.353", "update"))
        self.assertEqual(list(old.parent.iterdir()), [old])
        self.assertEqual(self.check(plan, bulk=True)["action"], "updated")
        self.assertEqual(self.live.readlink(), old.with_name("2.1.353"))
        self.assertTrue(old.is_file())
        self.assertEqual(self.check()["action"], "current")
        self.assertFalse((self.home / ".local/share/asb-tools").exists())

    def test_native_claude_policy_and_activity(self):
        old = self.native_claude()
        with self.assertRaisesRegex(update.Failure, "no unowned legacy npm"):
            self.check(adopt=True)
        self.spec.update(pinned=True)
        self.assertEqual(self.check()["action"], "pinned")
        self.spec.update(pinned=False, desired="2.1.353")
        plan = self.check()
        self.idle.side_effect = ["idle", "busy", "unknown"]
        self.assertIn("deferred", self.check(plan)["action"])
        self.assertIn("deferred", self.check()["action"])
        self.assertEqual(list(old.parent.iterdir()), [old])
        self.assertEqual(self.live.readlink(), old)

    def test_native_claude_verification(self):
        old = self.native_claude()
        plan = self.check()
        self.download.write_text("unverified")
        with self.assertRaisesRegex(update.Failure, "checksum"):
            self.check(plan)
        self.manifest.write_text(self.manifest.read_text().replace(plan["checksum"], "0" * 64))
        with self.assertRaisesRegex(update.Failure, "plan changed"):
            self.check(plan)
        self.manifest.write_text("{}")
        with self.assertRaisesRegex(update.Failure, "Claude release unavailable"):
            self.check()
        self.assertEqual(self.live.readlink(), old)
        self.assertEqual(list(old.parent.iterdir()), [old])

    def test_native_claude_rollback_and_retry(self):
        old = self.native_claude()
        plan = self.check()
        self.mode.write_text("rollback")
        with self.assertRaisesRegex(update.Failure, "rolled back"):
            self.check(plan)
        self.assertEqual(self.live.readlink(), old)
        self.mode.write_text("good")
        self.assertEqual(self.check(plan)["action"], "updated")

    def test_native_claude_preserves_conflicting_file(self):
        old = self.native_claude()
        other = old.with_name("2.1.353")
        other.write_text("different")
        with self.assertRaisesRegex(update.Failure, "conflicting"):
            self.check(self.check())
        self.assertEqual(self.live.readlink(), old)
        self.assertEqual(other.read_text(), "different")

    def test_native_claude_replacement_before_switch(self):
        self.check_replacement("before")

    def test_native_claude_replacement_after_switch(self):
        self.check_replacement("after")

    def test_native_claude_replacement_between_probes(self):
        self.check_replacement("between probes")

    def check_replacement(self, phase):
        old = self.native_claude()
        plan = self.check()
        candidate = old.with_name(plan["available"])
        marker = self.home / "replacement-ran"
        replacement = self.home / "replacement"
        fingerprint = update.fingerprint
        replace = Path.replace

        def swap_during_hash(path):
            digest = fingerprint(path)
            if path == self.live and candidate.exists():
                replacement.replace(candidate)
            return digest

        def swap_at_switch(path, target):
            replace(path, target)
            if path.name == "activate":
                replace(replacement, candidate)

        run = update.run

        def swap_before_help(argv, *args, **kwargs):
            if argv == [self.live, "--help"]:
                replacement.replace(candidate)
            return run(argv, *args, **kwargs)

        replacement.write_text(f"#!/bin/sh\ntouch '{marker}'\necho 2.1.353\n")
        replacement.chmod(0o700)
        hook = {
            "before": patch.object(update, "fingerprint", swap_during_hash),
            "after": patch.object(Path, "replace", swap_at_switch),
            "between probes": patch.object(update, "run", swap_before_help),
        }[phase]
        error = "before activation" if phase == "before" else "rolled back"
        with hook, self.assertRaisesRegex(update.Failure, error):
            self.check(plan)
        self.assertFalse(replacement.exists())
        self.assertFalse(marker.exists())
        self.assertEqual(self.live.readlink(), old)
        self.assertEqual(update.run([self.live, "--version"], str(self.work)), "2.1.332 (Claude Code)")

    def test_native_claude_rechecks_launcher(self):
        old = self.native_claude()
        plan = self.check()
        old.write_text(old.read_text() + "\n# changed")
        with self.assertRaisesRegex(update.Failure, "plan changed"):
            self.check(plan)
        alias = self.home / "custom"
        alias.symlink_to(old)
        self.live.unlink()
        self.live.symlink_to(alias)
        self.assertIn("unmanaged", self.check()["action"])
        self.assertEqual(self.live.readlink(), alias)

    def test_home_retention_and_previous(self):
        persistent = self.home / "persistent"
        persistent.mkdir()
        (self.home / ".dsh").symlink_to(persistent)
        for f in ["session", "credentials", "config"]:
            (persistent / f).write_text("original")
        old = self.install()
        plan = self.check(bulk=True)
        self.assertEqual(self.check(plan, bulk=True)["action"], "updated")
        self.assertEqual(self.check()["installed"], "0.3.0")
        self.assertEqual((self.live.readlink().parents[1] / "previous").resolve(strict=True), old)
        self.assertEqual((self.home / ".dsh").readlink(), persistent)
        self.assertEqual([f.read_text() for f in persistent.iterdir()], ["original"] * 3)

    def test_busy_and_unknown(self):
        old = self.install()
        for state in ["busy", "unknown"]:
            self.idle.return_value = state
            self.assertIn("deferred", self.check()["action"])
        self.idle.return_value = "idle"
        plan = self.check()
        root = self.live.readlink().parents[2]
        retained = set(root.iterdir())
        for state in ["busy", "unknown", "busy"]:
            self.idle.side_effect = ["idle", state]
            self.assertIn("pending", self.check(plan)["action"])
            self.assertEqual(self.live.resolve(strict=True), old)
            self.assertEqual(set(root.iterdir()), retained)

    def test_explicit_check_unavailable_registry(self):
        old = self.install()
        self.mode.write_text("unavailable")
        with self.assertRaisesRegex(update.Failure, "version unavailable.*gateway policy"):
            self.check(bulk=False)
        self.assertEqual(self.live.resolve(strict=True), old)

    def test_failed_first_install(self):
        plan = self.check()
        self.mode.write_text("bad")
        with self.assertRaisesRegex(update.Failure, "health"):
            self.check(plan)
        self.assertFalse(os.path.lexists(self.live))
        self.assertEqual(list((self.home / ".local/share/asb-tools/dsh").iterdir()), [])

    def test_failures_preserve_version(self):
        previous = self.install()
        self.assertEqual(self.check(self.check())["action"], "updated")
        old = self.live.resolve(strict=True)
        self.version.write_text('"0.4.0"')
        plan = self.check()
        root = self.live.readlink().parents[2]
        retained = set(root.iterdir())
        for mode, error in [("mismatch", "version"), ("bad", "health"), ("rollback", "rolled back"),
                            ("unavailable", "unavailable")]:
            self.mode.write_text(mode)
            with self.assertRaisesRegex(update.Failure, error):
                self.check(plan)
            self.assertEqual(self.live.resolve(strict=True), old)
            self.assertEqual(set(root.iterdir()), retained, mode)
            self.assertEqual((self.live.readlink().parents[1] / "previous").resolve(strict=True), previous)
        self.mode.write_text("good")
        self.version.write_text('"1.0.0"')
        with self.assertRaisesRegex(update.Failure, "plan changed"):
            self.check(plan)

    def test_absent_pinned_and_unmanaged(self):
        self.assertIn("not installed", self.check(bulk=True)["action"])
        self.spec["pinned"] = True
        self.assertEqual(self.check()["action"], "pinned")
        self.live.write_text("#!/bin/sh\nexit 1")
        self.live.chmod(0o700)
        self.assertIn("unmanaged", self.check(adopt=True)["action"])

    def test_legacy_adoption_requires_verified_entry(self):
        update.run(["npm", "install", "--global", "--prefix", self.home / ".local", "--no-audit",
                    "--no-fund", self.spec["package"] + "@0.2.2-rc.5"], str(self.work))
        self.assertIn("unmanaged", self.check()["action"])
        plan = self.check(adopt=True)
        self.assertEqual(self.check(plan, adopt=True)["action"], "adopted")
        self.assertEqual(self.check()["action"], "current")
        self.live.write_text("changed")
        self.assertIn("unmanaged", self.check()["action"])


class Activity(unittest.TestCase):
    def test_unreadable_exe_only_blocks_plausible_claude(self):
        with tempfile.TemporaryDirectory() as home:
            proc = Path(home) / "123"
            proc.mkdir()
            with patch.object(Path, "iterdir", return_value=[proc]), patch.object(os, "getpid", return_value=1), \
                    patch.object(Path, "readlink", side_effect=PermissionError) as readlink:
                (proc / "cmdline").write_bytes(b"sshd: agent@pts/0\0")
                (proc / "comm").write_text("sshd")
                self.assertEqual(update.activity("claude", "@anthropic-ai/claude-code"), "idle")
                readlink.assert_not_called()
                (proc / "cmdline").write_bytes(b"2.1.332\0")
                (proc / "comm").write_text("2.1.332")
                self.assertEqual(update.activity("claude", "@anthropic-ai/claude-code"), "unknown")

    def test_versioned_claude_process(self):
        with tempfile.TemporaryDirectory() as home, patch.dict(os.environ, HOME=home):
            proc = Path(home) / "123"
            proc.mkdir()
            (proc / "cmdline").write_bytes(b"2.1.332\0")
            (proc / "comm").write_text("2.1.332")
            (proc / "exe").symlink_to(Path(home) / ".local/share/claude/versions/2.1.332")
            with patch.object(Path, "iterdir", return_value=[proc]), patch.object(os, "getpid", return_value=1):
                self.assertEqual(update.activity("claude", "@anthropic-ai/claude-code"), "busy")

    def test_active_cli(self):
        # Wait for the fixture itself before sampling its /proc command line.
        script = "import sys; print('ready', flush=True); sys.stdin.read()"
        with subprocess.Popen(["codex", "-c", script], executable=sys.executable,
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE) as process:
            try:
                self.assertEqual(process.stdout.readline(), b"ready\n")
                self.assertEqual(update.activity("codex", "@openai/codex"), "busy")
            finally:
                process.terminate()

    def test_web_or_unknown(self):
        with patch.object(subprocess, "check_output", return_value="active"):
            self.assertEqual(update.activity("dsh", "@deepseek-ai/dsh"), "busy")
        with patch.object(subprocess, "check_output", side_effect=OSError):
            self.assertEqual(update.activity("dsh", "@deepseek-ai/dsh"), "unknown")


if __name__ == "__main__":
    unittest.main()
