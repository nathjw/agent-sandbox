package app

import (
	"os/exec"
	"strings"
	"testing"
)

// Exercise the guest script against real directories without requiring root.
// Only the ownership calls use stand-ins.
func TestGlobalAgentDirs(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("guest directory checks require python3")
	}
	const runner = `
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch
import sqlite3
import sys

scope = {'__name__': 'test'}
exec(sys.stdin.read(), scope)
prepare = scope['prepare']
home = Path(sys.argv[1])
codex = home / '.codex'
config = codex / 'config.toml'
changes = []

def record(fd, uid, gid):
    changes.append((Path('/proc/self/fd', str(fd)).resolve(), uid, gid))

with patch('os.fchown', record), patch('os.fstat') as stat:
    prepare(home, codex, 1000, 1000)
    assert changes == [(codex, 1000, 1000)], changes
    assert codex.stat().st_mode & 0o777 == 0o700
    config.write_text('local settings')
    codex.chmod(0o755)
    changes.clear()
    stat.return_value = SimpleNamespace(st_uid=0)
    prepare(home, codex, 1000, 1000)
    assert changes == [(codex, 1000, 1000)], changes
    assert config.read_text() == 'local settings'
    assert codex.stat().st_mode & 0o777 == 0o755
    changes.clear()
    stat.return_value = SimpleNamespace(st_uid=1000)
    prepare(home, codex, 1000, 1000)
    assert not changes, changes

    shared = home / '.config'
    shared.mkdir()
    stat.return_value = SimpleNamespace(st_uid=0)
    prepare(home, shared / 'opencode', 1000, 1000)
    assert changes == [(shared / 'opencode', 1000, 1000)], changes

    linked = home / 'linked'
    linked.symlink_to(codex)
    try:
        prepare(home, linked / 'opencode', 1000, 1000)
    except NotADirectoryError:
        pass
    else:
        raise AssertionError('followed a symlink')
    assert not (codex / 'opencode').exists()

(codex / 'tmp' / 'path').mkdir(parents=True)
with sqlite3.connect(codex / 'state_5.sqlite') as db:
    db.execute('CREATE TABLE state (id INTEGER)')
`
	cmd := exec.Command(python, "-c", runner, t.TempDir())
	cmd.Stdin = strings.NewReader(globalAgentDirsScript)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("prepare global agent directories: %v: %s", err, out)
	}
}
