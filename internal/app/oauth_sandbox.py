"""Converge public OAuth placeholders without changing unrelated CLI state."""
import json
import os
from pathlib import Path
import pwd
import stat
import sys
import tempfile


def write_changed(path, content, mode, uid, gid):
    path = path.resolve()
    try:
        info = path.stat()
        if path.read_bytes() == content:
            changed = False
            if stat.S_IMODE(info.st_mode) != mode:
                path.chmod(mode)
                changed = True
            if (info.st_uid, info.st_gid) != (uid, gid):
                os.chown(path, uid, gid)
                changed = True
            return changed
    except FileNotFoundError:
        pass
    fd, temporary = tempfile.mkstemp(prefix='.asb-oauth-', dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as stream:
            os.fchmod(stream.fileno(), mode)
            os.fchown(stream.fileno(), uid, gid)
            stream.write(content)
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)
    return True


def prepare_home(home, uid, gid):
    missing = []
    current = home
    while not current.exists():
        missing.append(current)
        current = current.parent
    home.mkdir(mode=0o700, parents=True, exist_ok=True)
    for path in missing:
        path.chmod(0o700)
        os.chown(path, uid, gid)


def apply_codex(plan, uid, gid):
    credentials = plan['codexCredentials']
    writes = 0
    for name in plan['codexHomes'] or []:
        home = Path(name)
        path = home / 'auth.json'
        backup = home / '.asb-pre-oauth-auth.json'
        managed = False
        if path.is_file():
            try:
                data = json.loads(path.read_bytes())
                managed = data['tokens']['refresh_token'] == 'asb-codex-oauth-refresh-placeholder'
            except (ValueError, KeyError, TypeError):
                pass
        if credentials:
            prepare_home(home, uid, gid)
            if os.path.lexists(path) and not managed:
                if os.path.lexists(backup):
                    raise ValueError('Codex home contains two unmanaged login files')
                path.rename(backup)
            writes += write_changed(path, credentials.encode(), 0o600, uid, gid)
        elif managed or not os.path.lexists(path):
            if managed:
                path.unlink()
                writes += 1
            if os.path.lexists(backup):
                backup.rename(path)
                writes += 1
    return writes


def apply(plan, uid, gid, root_uid=0, root_gid=0):
    profile = Path(plan['profilePath'])
    if not plan['enabled'] and not plan['codexCredentials']:
        present = profile.exists()
        profile.unlink(missing_ok=True)
        writes = apply_codex(plan, uid, gid)
        return {'changed': present or writes > 0, 'writes': writes}

    homes = [Path(home) for home in plan['homes'] or []]
    metadata_paths = [Path(plan['globalConfigPath'])] + [home / '.claude.json' for home in homes]
    metadata = []
    for path in metadata_paths if plan['enabled'] else []:
        try:
            original = path.read_bytes()
            current = json.loads(original)
        except FileNotFoundError:
            original = b''
            current = {}
        if not isinstance(current, dict):
            raise ValueError('Claude config must contain a JSON object')
        updated = dict(current, hasCompletedOnboarding=True, oauthAccount=plan['account'])
        metadata.append((path, json.dumps(updated).encode() if current != updated else original))

    writes = int(write_changed(profile, plan['profile'].encode(), 0o644, root_uid, root_gid))
    for home in homes:
        prepare_home(home, uid, gid)
        writes += write_changed(home / '.credentials.json', plan['credentials'].encode(), 0o600, uid, gid)
    for path, content in metadata:
        writes += write_changed(path, content, 0o600, uid, gid)
    writes += apply_codex(plan, uid, gid)
    return {'changed': writes > 0, 'writes': writes}


if __name__ == '__main__':
    account = pwd.getpwnam('agent')
    print(json.dumps(apply(json.loads(sys.argv[1]), account.pw_uid, account.pw_gid)))
