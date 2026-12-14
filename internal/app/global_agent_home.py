"""Bind a CLI's default home to its persistent harness home without losing data."""
import json
import os
from pathlib import Path
import shutil
import sys
import uuid


def merge_missing(source, target):
    conflicts = 0
    for item in source.iterdir():
        dest = target / item.name
        if not os.path.lexists(dest):
            if item.is_dir() and not item.is_symlink():
                shutil.copytree(item, dest, symlinks=True)
            else:
                shutil.copy2(item, dest, follow_symlinks=False)
        elif item.is_dir() and not item.is_symlink() and dest.is_dir() and not dest.is_symlink():
            conflicts += merge_missing(item, dest)
        else:
            conflicts += 1
    return conflicts


def check_idle(default, cli):
    for process in Path('/proc').glob('[0-9]*'):
        try:
            args = (process / 'cmdline').read_bytes().split(b'\0')
            if not args or not (Path(os.fsdecode(args[0])).name == cli or
                                    ('/@deepseek-ai/' + cli + '/').encode() in b' '.join(args)):
                continue
            env = dict(value.split(b'=', 1) for value in (process / 'environ').read_bytes().split(b'\0') if b'=' in value)
            home = env.get(b'DSH_HOME') if cli == 'dsh' else None
            if not home and cli == 'dsh' and env.get(b'HOME'):
                home = os.path.join(env[b'HOME'], b'.dsh')
            if not home or Path(os.fsdecode(home)).resolve() == default.resolve():
                raise RuntimeError(f'stop {cli} processes using {default} before migrating its home')
        except (FileNotFoundError, ProcessLookupError, PermissionError):
            continue


def bind(default, persistent, cli):
    if default == persistent or default in persistent.parents or persistent in default.parents:
        raise RuntimeError('global and persistent homes must be separate, non-nested directories')
    if persistent.is_symlink():
        raise RuntimeError('persistent home must be a directory, not a symlink')
    if default.is_symlink():
        if default.resolve() != persistent.resolve():
            raise RuntimeError(f'{default} points elsewhere; refusing to replace it')
        created = not persistent.exists()
        persistent.mkdir(mode=0o700, parents=True, exist_ok=True)
        return {'created': created}
    if os.path.lexists(default) and not default.is_dir():
        raise RuntimeError(f'{default} is not a directory; refusing to replace it')
    if default.exists():
        check_idle(default, cli)
    created = not persistent.exists()
    persistent.mkdir(mode=0o700, parents=True, exist_ok=True)
    if persistent.is_symlink():
        raise RuntimeError('persistent home must be a directory, not a symlink')
    backup = None
    local_backup = None
    conflicts = 0
    if default.exists():
        conflicts = merge_missing(default, persistent)
        backups = persistent / '.asb-home-backups'
        backups.mkdir(mode=0o700, exist_ok=True)
        backup = backups / ('home-' + uuid.uuid4().hex)
        shutil.copytree(default, backup, symlinks=True)
        local_backup = default.with_name(default.name + '.asb-old-' + uuid.uuid4().hex)
    default.parent.mkdir(parents=True, exist_ok=True)
    temporary = default.with_name(default.name + '.asb-link-' + uuid.uuid4().hex)
    try:
        temporary.symlink_to(persistent, target_is_directory=True)
        if backup is not None:
            default.rename(local_backup)
        try:
            temporary.replace(default)
        except BaseException:
            if backup is not None and not os.path.lexists(default):
                local_backup.rename(default)
            raise
    finally:
        temporary.unlink(missing_ok=True)
    if local_backup is not None:
        try:
            shutil.rmtree(local_backup)
        except OSError:
            print(f'old global home retained at {local_backup}', file=sys.stderr)
    if backup is not None:
        print(f'global home backup: {backup}; existing destination entries retained: {conflicts}', file=sys.stderr)
    return {'created': created}


if __name__ == '__main__':
    try:
        print(json.dumps(bind(Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3])))
    except Exception as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
