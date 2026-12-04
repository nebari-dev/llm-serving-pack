"""Tests for llm_journeys.runlock: one journey run per checkout. No cluster.

The module is run as `python -m llm_journeys.runlock` in a subprocess, as
dev/Makefile runs it, since it replaces its own process with the command.
"""

import fcntl
import os
import subprocess
import sys
from pathlib import Path

import pytest

SUITE = Path(__file__).resolve().parent.parent


def runlock(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(
        [sys.executable, "-m", "llm_journeys.runlock", *args],
        cwd=SUITE,
        capture_output=True,
        text=True,
        timeout=30,
    )


@pytest.mark.parametrize(
    "command, want_code, want_stdout",
    [
        (["sh", "-c", "echo ran"], 0, "ran\n"),
        (["sh", "-c", "exit 7"], 7, ""),
        # The command sees the lock file named in the environment and holds
        # the lock: a second open of the same file cannot take it.
        (
            [
                sys.executable,
                "-c",
                "import fcntl, os\n"
                "fd = os.open(os.environ['LLM_JOURNEYS_RUN_LOCK'], os.O_RDWR)\n"
                "try:\n"
                "    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)\n"
                "    print('free')\n"
                "except BlockingIOError:\n"
                "    print('held')\n",
            ],
            0,
            "held\n",
        ),
    ],
    ids=["runs", "exit-code", "held-while-running"],
)
def test_runs_the_command_holding_the_lock(tmp_path, command, want_code, want_stdout):
    lock = tmp_path / "results" / ".run.lock"
    result = runlock(str(lock), "--", *command)
    assert result.returncode == want_code, result.stderr
    assert result.stdout == want_stdout
    assert lock.exists()
    # Released when the command exits.
    fd = os.open(lock, os.O_RDWR)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    finally:
        os.close(fd)


def test_refuses_while_another_run_holds_the_lock(tmp_path):
    lock = tmp_path / ".run.lock"
    holder = subprocess.Popen(
        [sys.executable, "-m", "llm_journeys.runlock", str(lock), "--", "sh", "-c", "echo up; read _"],
        cwd=SUITE,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        text=True,
    )
    try:
        assert holder.stdout.readline() == "up\n"
        marker = tmp_path / "ran"
        result = runlock(str(lock), "--", "touch", str(marker))
        assert result.returncode == 1
        assert not marker.exists()
        assert "another journey run" in result.stderr
        assert str(lock) in result.stderr
        assert f"pid {holder.pid}" in result.stderr
    finally:
        holder.communicate("\n", timeout=30)
    assert holder.returncode == 0
    # Free again once the holder has finished.
    assert runlock(str(lock), "--", "true").returncode == 0


@pytest.mark.parametrize(
    "args",
    [[], ["lock"], ["lock", "--"], ["lock", "true"], ["--", "true"]],
    ids=["nothing", "no-separator", "no-command", "no-separator-command", "no-lock"],
)
def test_usage_errors_exit_2_and_run_nothing(tmp_path, args):
    result = runlock(*args)
    assert result.returncode == 2
    assert "usage:" in result.stderr


def test_a_missing_command_exits_127(tmp_path):
    result = runlock(str(tmp_path / ".run.lock"), "--", str(tmp_path / "no-such-command"))
    assert result.returncode == 127
    assert "no-such-command" in result.stderr
