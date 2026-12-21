"""Prepare seeded CLI directories without changing files or following links."""
from contextlib import ExitStack
import os
from pathlib import Path
import pwd
import sys


def prepare(home, destination, uid, gid):
    flags = os.O_DIRECTORY | os.O_NOFOLLOW
    with ExitStack() as stack:
        directory = os.open(home, flags)
        stack.callback(os.close, directory)
        for part in destination.relative_to(home).parts:
            try:
                os.mkdir(part, mode=0o700, dir_fd=directory)
                created = True
            except FileExistsError:
                created = False
            directory = os.open(part, flags, dir_fd=directory)
            stack.callback(os.close, directory)
            # Existing shared parents (such as .config) keep their owner.
            if created or (part == destination.name and os.fstat(directory).st_uid == 0):
                os.fchown(directory, uid, gid)


if __name__ == '__main__':
    agent = pwd.getpwnam('agent')
    home = Path(sys.argv[1])
    for destination in sys.argv[2:]:
        prepare(home, Path(destination), agent.pw_uid, agent.pw_gid)
