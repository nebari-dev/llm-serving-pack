"""run-suite.sh puts the kube context through the suite's real context guard
(llm_journeys.target.require_local_kind_context) before it collects
diagnostics; a refused context gets no kubectl call (Q47, Q106).

No cluster: a copy of run-suite.sh and collect-diagnostics.sh in a temp
directory, a fake kubeconfig, and stub pytest and kubectl on PATH. `python -c`
(the guard) runs this interpreter; any other python call is the report, stubbed.
"""

import os
import shutil
import stat
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

SUITE = Path(__file__).resolve().parent.parent

CONTEXTS = {
    # name: API server
    "kind-local": "https://127.0.0.1:6443",
    "kind-remote": "https://10.20.30.40:6443",
    "prod-eks": "https://127.0.0.1:7443",
}


def _stub(path: Path, body: str) -> None:
    path.write_text("#!/usr/bin/env bash\n" + body)
    path.chmod(path.stat().st_mode | stat.S_IXUSR)


@pytest.fixture
def run_suite(tmp_path):
    copy = tmp_path / "tests" / "journeys"
    copy.mkdir(parents=True)
    for name in ("run-suite.sh", "collect-diagnostics.sh"):
        shutil.copy2(SUITE / name, copy / name)
    kubeconfig = tmp_path / "kubeconfig"
    kubeconfig.write_text(
        yaml.safe_dump(
            {
                "apiVersion": "v1",
                "kind": "Config",
                "current-context": "kind-local",
                "clusters": [{"name": n, "cluster": {"server": s}} for n, s in CONTEXTS.items()],
                "users": [{"name": n, "user": {"token": f"token-{n}"}} for n in CONTEXTS],
                "contexts": [{"name": n, "context": {"cluster": n, "user": n}} for n in CONTEXTS],
            }
        )
    )
    stubs = tmp_path / "bin"
    stubs.mkdir()
    log = tmp_path / "log"
    log.mkdir()
    _stub(stubs / "pytest", 'exit "$STUB_PYTEST_CODE"\n')
    _stub(stubs / "kubectl", 'printf \'%s\\n\' "$*" >>"$STUB_LOG/kubectl.args"\n')
    _stub(
        stubs / "python",
        'if [ "${1:-}" = "-c" ]; then exec "$REAL_PYTHON" "$@"; fi\n'
        'echo report >>"$STUB_LOG/order"\n'
        "exit 0\n",
    )

    def run(kube_context: str | None, pytest_code: int = 1) -> subprocess.CompletedProcess:
        env = {
            **os.environ,
            "PATH": f"{stubs}{os.pathsep}{os.environ['PATH']}",
            "PYTHONPATH": str(SUITE),
            "REAL_PYTHON": sys.executable,
            "KUBECONFIG": str(kubeconfig),
            "STUB_LOG": str(log),
            "STUB_PYTEST_CODE": str(pytest_code),
            "COLLECT_DIAGNOSTICS_TIMEOUT": "5",
            "PINS_FILE": str(tmp_path / "no-such-versions.env"),
        }
        args = ["journeys", "--target=kind-dev"]
        if kube_context is not None:
            args.append(f"--kube-context={kube_context}")
        return subprocess.run(
            [str(copy / "run-suite.sh"), "--tier", "integration", "--", *args],
            env=env,
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )

    run.log = log
    run.diagnostics = copy / "results" / "diagnostics"
    return run


@pytest.mark.parametrize(
    ("kube_context", "reason"),
    [
        ("prod-eks", "the suite runs only on a local kind cluster"),
        ("kind-remote", "is not on a loopback address"),
        ("kind-missing", "kind-missing"),
    ],
)
def test_refused_context_gets_no_kubectl_call(run_suite, kube_context, reason):
    result = run_suite(kube_context)
    assert not (run_suite.log / "kubectl.args").exists(), (run_suite.log / "kubectl.args").read_text()
    note = (run_suite.diagnostics / "not-collected.txt").read_text()
    assert kube_context in note
    assert reason in note
    assert f"diagnostics not collected for kube context {kube_context}" in result.stderr
    assert (run_suite.log / "order").read_text() == "report\n"


@pytest.mark.parametrize("pytest_code", [1, 2, 5])
def test_refused_context_leaves_the_status_unchanged(run_suite, pytest_code):
    refused = run_suite("prod-eks", pytest_code)
    no_context = run_suite(None, pytest_code)
    assert refused.returncode == no_context.returncode == (0 if pytest_code == 1 else pytest_code)


def test_accepted_context_is_collected(run_suite):
    run_suite("kind-local")
    calls = (run_suite.log / "kubectl.args").read_text().splitlines()
    assert calls
    assert all(call.startswith("--context kind-local ") for call in calls), calls
    assert not (run_suite.diagnostics / "not-collected.txt").exists()
    assert (run_suite.diagnostics / "index.txt").exists()
