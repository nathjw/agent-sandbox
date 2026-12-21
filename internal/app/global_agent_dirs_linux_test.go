package app

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersistentSeedDirs(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("guest directory checks require python3")
	}
	target := globalAgentTarget{
		PersistentHome: filepath.Join(t.TempDir(), "dsh home"),
		Files: map[string][]byte{
			"cordis.patch.yml":              nil,
			"profiles/web/cordis.patch.yml": nil,
			"profiles/web/package.json":     nil,
		},
	}
	const runner = `
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch
import sys

script = sys.stdin.read()
home = Path(sys.argv[1])
home.mkdir()
profiles = home / 'profiles'
web = profiles / 'web'
assert sys.argv[2:] == [str(profiles), str(web)]
changes = []

def record(fd, uid, gid):
    changes.append((Path('/proc/self/fd', str(fd)).resolve(), uid, gid))

agent = SimpleNamespace(pw_uid=1000, pw_gid=1000)
with patch('pwd.getpwnam', return_value=agent), patch('os.fchown', record), patch('os.fstat') as stat:
    # Fresh home, before the staged file transfers.
    stat.return_value = SimpleNamespace(st_uid=1000)
    exec(script, {'__name__': '__main__'})
    assert changes == [(profiles, 1000, 1000), (web, 1000, 1000)], changes
    assert web.stat().st_mode & 0o777 == 0o700

    # Unchanged seed on a guest with root-owned directories and live settings.
    settings = web / 'cordis.patch.yml'
    settings.write_text('local settings')
    (home / 'sessions').mkdir()
    changes.clear()
    stat.return_value = SimpleNamespace(st_uid=0)
    exec(script, {'__name__': '__main__'})
    assert changes == [(profiles, 1000, 1000), (web, 1000, 1000)], changes
    assert settings.read_text() == 'local settings'

    changes.clear()
    stat.return_value = SimpleNamespace(st_uid=1000)
    exec(script, {'__name__': '__main__'})
    assert not changes, changes
`
	args := append([]string{"-c", runner, target.PersistentHome}, persistentSeedDirs(target)...)
	cmd := exec.Command(python, args...)
	cmd.Stdin = strings.NewReader(globalAgentDirsScript)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("prepare persistent seed directories: %v: %s", err, out)
	}
}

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
