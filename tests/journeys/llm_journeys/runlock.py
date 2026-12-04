"""Run one command holding a checkout's journey-run lock, or refuse at once.

    python -m llm_journeys.runlock <lock-file> -- <command> [args...]

dev/Makefile runs every suite run through this (`make integration-test` and
the four feature targets), with the lock file tests/journeys/results/.run.lock.
A run installs nebari_journeys into this checkout's pixi environment, runs
tests_lib and writes results/ before the suite's session lease is taken, so a
second run started beside a running one would rewrite the helper package and
the results under it. With the lock, the second run stops here, before it
checks the profile, installs anything or runs anything, and exits 1 naming the
process that holds the lock.

The lock is an flock(2) on the file, taken without waiting. The command
replaces this process (exec) and inherits the locked descriptor, so the lock
is held until the command and every child still holding the descriptor have
exited, and the kernel releases it however they end (SIGKILL included): no
stale lock is ever left to clean up. The file holds the pid of the run that
took it, for the refusal message only. The command finds the lock file's
path in LLM_JOURNEYS_RUN_LOCK.

Exit codes: the command's own; 1 when another run holds the lock (nothing
run); 2 for a usage error; 127 when the command cannot be started.
"""

import fcntl
import os
import sys
from typing import Sequence

ENV = "LLM_JOURNEYS_RUN_LOCK"
USAGE = "usage: python -m llm_journeys.runlock <lock-file> -- <command> [args...]"


def main(argv: Sequence[str]) -> int:
    if len(argv) < 3 or argv[1] != "--":
        print(USAGE, file=sys.stderr)
        return 2
    path, command = os.path.abspath(argv[0]), list(argv[2:])

    os.makedirs(os.path.dirname(path), exist_ok=True)
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o644)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        holder = os.read(fd, 64).decode(errors="replace").strip() or "unknown"
        os.close(fd)
        print(
            f"llm_journeys.runlock: another journey run in this checkout holds {path} (pid {holder}); "
            "nothing was installed or run. Wait for that run to finish, or stop it, and run again.",
            file=sys.stderr,
        )
        return 1

    # exec keeps the pid, so the pid written here is the command's.
    os.ftruncate(fd, 0)
    os.write(fd, f"{os.getpid()}\n".encode())
    os.set_inheritable(fd, True)
    os.environ[ENV] = path
    try:
        os.execvp(command[0], command)
    except OSError as error:
        print(f"llm_journeys.runlock: cannot run {command[0]}: {error}", file=sys.stderr)
        return 127


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
