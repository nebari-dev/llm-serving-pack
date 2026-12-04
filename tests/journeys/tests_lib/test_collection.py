"""Tests for the collection hook in journeys/conftest.py. These need no cluster.

Each test builds a small copy of tests/journeys/ with pytester: the real root
conftest.py, pytest.ini and journeys/conftest.py, plus its own features.toml
and test modules.
"""

import json
import shutil
import textwrap
import xml.etree.ElementTree as ET
from pathlib import Path

import pytest

SUITE = Path(__file__).resolve().parent.parent

# Every feature tier below has a test in FULL_TREE, so an unfiltered run of
# FULL_TREE has no coverage gap.
FEATURES = """
known_failures = []

[F1]
title = "journey only"
tiers = ["journey"]

[F2]
title = "both tiers"
tiers = ["integration", "journey"]

[F8]
title = "integration only"
tiers = ["integration"]

[F11]
title = "broken gateway"
tiers = ["integration"]

[F13]
title = "upgrade"
tiers = ["release"]
"""

FULL_TREE = {
    "journeys/test_install.py": """
        import pytest

        @pytest.mark.feature("F1")
        @pytest.mark.journey
        def test_converges():
            pass
    """,
    "journeys/test_models.py": """
        import pytest

        @pytest.mark.feature("F2")
        @pytest.mark.integration
        @pytest.mark.journey
        def test_model_ready():
            pass
    """,
    "journeys/test_scoping.py": """
        import pytest

        @pytest.mark.feature("F8")
        @pytest.mark.integration
        def test_spoofing_rejected():
            pass
    """,
    "journeys/test_zz_gateway_failure.py": """
        import pytest

        @pytest.mark.feature("F11")
        @pytest.mark.integration
        def test_gateway_failure_heals():
            pass
    """,
    "journeys/test_upgrade.py": """
        import pytest

        @pytest.mark.feature("F13")
        @pytest.mark.release("before")
        def test_upgrade_before():
            pass

        @pytest.mark.feature("F13")
        @pytest.mark.release("after")
        def test_upgrade_after():
            pass
    """,
}

JOURNEY_ONLY_TEST = "journeys/test_install.py::test_converges"
F8_TEST = "journeys/test_scoping.py::test_spoofing_rejected"


def _suite(pytester: pytest.Pytester, tree: dict[str, str], features: str = FEATURES) -> None:
    for name in ("conftest.py", "pytest.ini", "journeys/__init__.py", "journeys/conftest.py"):
        dest = pytester.path / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(SUITE / name, dest)
    (pytester.path / "features.toml").write_text(textwrap.dedent(features))
    for name, body in tree.items():
        (pytester.path / name).write_text(textwrap.dedent(body))


def _with_known_failure(entry: str) -> str:
    return FEATURES.replace("known_failures = []", f"known_failures = [{entry}]")


def _run(pytester: pytest.Pytester, *args: str) -> pytest.RunResult:
    return pytester.runpytest_subprocess("journeys", "-p", "no:cacheprovider", *args)


def _collected(result: pytest.RunResult) -> list[str]:
    return [line for line in result.outlines if line.startswith("journeys/") and "::" in line]


def _single(tree_body: str) -> dict[str, str]:
    return {"journeys/test_one.py": tree_body}


def _junit_cases(path: Path) -> dict[str, dict]:
    cases = {}
    for case in ET.parse(path).getroot().iter("testcase"):
        props = {p.get("name"): p.get("value") for p in case.iter("property")}
        errors = [e.get("message", "") + (e.text or "") for e in case.iter("error")]
        cases[props.get("nodeid")] = {"props": props, "errors": errors}
    return cases


# Marker rules.


def test_full_tree_collects_cleanly(pytester):
    _suite(pytester, FULL_TREE)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str() + result.stderr.str()


def test_missing_feature_marker_fails_collection(pytester):
    tree = dict(FULL_TREE)
    tree["journeys/test_one.py"] = """
        import pytest

        @pytest.mark.journey
        def test_no_feature():
            pass
    """
    _suite(pytester, tree)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*journeys/test_one.py::test_no_feature*no feature marker*"])


def test_unknown_feature_id_fails(pytester):
    tree = dict(FULL_TREE)
    tree["journeys/test_one.py"] = """
        import pytest

        @pytest.mark.feature("F99")
        @pytest.mark.journey
        def test_unknown():
            pass
    """
    _suite(pytester, tree)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*journeys/test_one.py::test_unknown*F99*not in features.toml*"])


def test_two_feature_markers_fail(pytester):
    tree = dict(FULL_TREE)
    tree["journeys/test_one.py"] = """
        import pytest

        @pytest.mark.feature("F1")
        @pytest.mark.feature("F2")
        @pytest.mark.journey
        def test_two():
            pass
    """
    _suite(pytester, tree)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*journeys/test_one.py::test_two*2 feature markers*"])


def test_missing_tier_marker_fails(pytester):
    tree = dict(FULL_TREE)
    tree["journeys/test_one.py"] = """
        import pytest

        @pytest.mark.feature("F1")
        def test_no_tier():
            pass
    """
    _suite(pytester, tree)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*journeys/test_one.py::test_no_tier*no tier marker*"])


def test_release_marker_needs_a_stage(pytester):
    tree = dict(FULL_TREE)
    tree["journeys/test_one.py"] = """
        import pytest

        @pytest.mark.feature("F13")
        @pytest.mark.release
        def test_no_stage():
            pass
    """
    _suite(pytester, tree)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*journeys/test_one.py::test_no_stage*release marker*"])


def test_coverage_gap_fails_only_an_unfiltered_run(pytester):
    tree = {k: v for k, v in FULL_TREE.items() if k != "journeys/test_scoping.py"}
    _suite(pytester, tree)
    unfiltered = _run(pytester, "--collect-only", "-q", "--target=kind-dev")
    assert unfiltered.ret == pytest.ExitCode.INTERRUPTED
    unfiltered.stdout.fnmatch_lines(["*F8 (integration only) has no test in tier integration*"])

    narrowed = _run(pytester, "--collect-only", "-q", "--target=kind-dev", "--feature=F2")
    assert narrowed.ret == 0, narrowed.stdout.str() + narrowed.stderr.str()


# Selection.


def test_kind_dev_deselects_journey_tests(pytester):
    _suite(pytester, FULL_TREE)
    result = _run(pytester, "--target=kind-dev")
    outcomes = result.parseoutcomes()
    assert result.ret == 0, result.stdout.str()
    assert outcomes == {"passed": 3, "deselected": 3}
    assert "skipped" not in outcomes


def test_nebari_runs_journey_tests(pytester):
    _suite(pytester, FULL_TREE)
    result = _run(pytester, "--target=nebari", "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str()
    assert _collected(result) == [
        "journeys/test_install.py::test_converges",
        "journeys/test_models.py::test_model_ready",
    ]


def test_feature_narrows_the_run(pytester):
    _suite(pytester, FULL_TREE)
    result = _run(pytester, "--target=kind-dev", "--feature=F8, F2", "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str()
    assert _collected(result) == [
        "journeys/test_models.py::test_model_ready",
        "journeys/test_scoping.py::test_spoofing_rejected",
    ]


def test_feature_outside_tier_is_usage_error(pytester):
    _suite(pytester, FULL_TREE)
    result = _run(pytester, "--target=nebari", "--feature=F8")
    assert result.ret == pytest.ExitCode.USAGE_ERROR
    result.stderr.fnmatch_lines(["*F8*not in the journey tier*"])


def test_unknown_feature_option_is_usage_error(pytester):
    _suite(pytester, FULL_TREE)
    result = _run(pytester, "--target=kind-dev", "--feature=F99")
    assert result.ret == pytest.ExitCode.USAGE_ERROR
    result.stderr.fnmatch_lines(["*F99*not in features.toml*"])


def test_release_stage_selects_only_that_stage(pytester, tmp_path):
    _suite(pytester, FULL_TREE)
    junit = tmp_path / "junit.xml"
    result = _run(
        pytester,
        "--target=nebari",
        "--release-stage=before",
        f"--state={tmp_path / 'state.json'}",
        f"--junitxml={junit}",
    )
    assert result.ret == 0, result.stdout.str()
    assert result.parseoutcomes() == {"passed": 1, "deselected": 5}
    cases = _junit_cases(junit)
    assert list(cases) == ["journeys/test_upgrade.py::test_upgrade_before"]
    assert cases["journeys/test_upgrade.py::test_upgrade_before"]["props"] == {
        "nodeid": "journeys/test_upgrade.py::test_upgrade_before",
        "feature": "F13",
        "tiers": "release",
        "stage": "before",
    }


@pytest.mark.parametrize(
    "args",
    [
        ("--target=nebari", "--release-stage=after"),
        ("--target=kind-dev", "--release-stage=after", "--state=state.json"),
        ("--release-stage=after", "--state=state.json"),
    ],
    ids=["no-state", "kind-dev", "no-target"],
)
def test_release_stage_requires_state_and_nebari(pytester, args):
    _suite(pytester, FULL_TREE)
    result = _run(pytester, *args)
    assert result.ret == pytest.ExitCode.USAGE_ERROR
    result.stderr.fnmatch_lines(["*--release-stage needs --target=nebari and --state*"])


def test_f11_collected_last(pytester):
    tree = dict(FULL_TREE)
    # Sorts after test_zz_gateway_failure.py, so only the hook puts F11 last.
    tree["journeys/test_zzz_later.py"] = """
        import pytest

        @pytest.mark.feature("F8")
        @pytest.mark.integration
        def test_later():
            pass
    """
    _suite(pytester, tree)
    result = _run(pytester, "--target=kind-dev", "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str()
    collected = _collected(result)
    assert collected[-1] == "journeys/test_zz_gateway_failure.py::test_gateway_failure_heals"
    assert "journeys/test_zzz_later.py::test_later" in collected[:-1]


# Feature properties (Q69).


def test_session_fixture_error_keeps_properties(pytester, tmp_path):
    tree = dict(FULL_TREE)
    tree["journeys/test_models.py"] = """
        import pytest

        @pytest.fixture(scope="session")
        def target():
            raise RuntimeError("profile broken")

        @pytest.mark.feature("F2")
        @pytest.mark.integration
        @pytest.mark.journey
        def test_model_ready(target):
            pass

        @pytest.mark.feature("F8")
        @pytest.mark.integration
        def test_scoped(target):
            pass
    """
    _suite(pytester, tree)
    junit = tmp_path / "junit.xml"
    result = _run(pytester, "--target=kind-dev", "--feature=F2,F8", f"--junitxml={junit}")
    assert result.ret == pytest.ExitCode.TESTS_FAILED
    cases = _junit_cases(junit)
    assert sorted(cases) == [
        "journeys/test_models.py::test_model_ready",
        "journeys/test_models.py::test_scoped",
        F8_TEST,
    ]
    ready = cases["journeys/test_models.py::test_model_ready"]
    assert ready["props"] == {
        "nodeid": "journeys/test_models.py::test_model_ready",
        "feature": "F2",
        "tiers": "integration,journey",
    }
    assert cases["journeys/test_models.py::test_scoped"]["props"]["feature"] == "F8"
    for node_id in ("journeys/test_models.py::test_model_ready", "journeys/test_models.py::test_scoped"):
        assert any("profile broken" in e for e in cases[node_id]["errors"]), cases[node_id]


# Session fixtures and run-info.json.


def test_run_info_written_when_target_fails(pytester, monkeypatch):
    monkeypatch.delenv("NIC_VERSION", raising=False)
    tree = dict(FULL_TREE)
    tree["journeys/test_models.py"] = """
        import pytest

        @pytest.fixture(scope="session")
        def target():
            raise RuntimeError("profile broken")

        @pytest.mark.feature("F2")
        @pytest.mark.integration
        @pytest.mark.journey
        def test_model_ready(target):
            pass
    """
    _suite(pytester, tree)
    result = _run(pytester, "--target=kind-dev", "--kube-context=kind-journey-test", "--feature=F2")
    assert result.ret == pytest.ExitCode.TESTS_FAILED, result.stdout.str()
    info = json.loads((pytester.path / "results" / "run-info.json").read_text())
    assert info["target"] == "kind-dev"
    assert info["kube_context"] == "kind-journey-test"
    assert "profile broken" in info["error"]
    assert info["nic_tag"] is None
    assert info["helper"] is None  # no results/helpers.json in this tree
    assert info["deviations"] == []
    assert info["chart_revision"] is None
    assert info["gie_revision"] is None


# The target fixture with its collaborators replaced: open_target yields a
# stand-in, preflight reports one problem, and session_lease either raises
# LeaseHeld (LEASE_HELD) or is taken and released. Each call is appended to
# events.txt in the run's directory.
LEASE_ORDER_TEST = """
    import contextlib
    import os
    from pathlib import Path
    from types import SimpleNamespace

    import pytest

    from journeys import conftest as suite
    from llm_journeys.keycloak_admin import KeycloakRetrySession
    from llm_journeys.target import LeaseHeld

    EVENTS = Path("events.txt")


    def event(what):
        with EVENTS.open("a") as events:
            events.write(what + "\\n")


    @contextlib.contextmanager
    def open_target(*args, **kwargs):
        session = KeycloakRetrySession()
        if os.environ.get("KEYCLOAK_RETRY_PATH"):
            session.retries.append({"method": "POST", "path": os.environ["KEYCLOAK_RETRY_PATH"],
                                    "time": "2026-12-02T15:37:18+00:00"})
        yield SimpleNamespace(name="kind-dev", kube_context="kind-journey-test", nic_tag=None, deviations=(),
                              chart_revision=os.environ.get("CHART_REVISION") or None,
                              gie_revision=os.environ.get("GIE_REVISION") or None,
                              keycloak=SimpleNamespace(session=session),
                              cluster=SimpleNamespace(core=SimpleNamespace(api_client=None)))


    @contextlib.contextmanager
    def session_lease(target):
        if os.environ.get("LEASE_HELD"):
            event("lease held")
            raise LeaseHeld("Lease llm-journeys/suite-run is held by other-run/1")
        event("lease taken")
        try:
            yield SimpleNamespace(check=lambda: None)
        finally:
            event("lease released")


    def preflight(target, **kwargs):
        event("preflight")
        return ["provisioning record is missing: run make -C dev integration-up (kind-dev)"]


    suite.open_target = open_target
    suite.session_lease = session_lease
    suite.preflight = preflight
    suite._component_versions = lambda apps: {}


    @pytest.fixture(scope="session")
    def cluster():
        yield None


    @pytest.mark.feature("F2")
    @pytest.mark.integration
    @pytest.mark.journey
    def test_model_ready(target):
        raise AssertionError("the test body ran")
"""


@pytest.mark.parametrize(
    ("held", "events", "error"),
    [
        (True, ["lease held"], "target fixture: LeaseHeld: Lease llm-journeys/suite-run is held by other-run/1"),
        (False, ["lease taken", "preflight", "lease released"],
         "target fixture: RuntimeError: the kind-dev profile on kind-journey-test is incomplete:"),
    ],
    ids=["lease-held", "lease-free"],
)
def test_target_takes_the_lease_before_preflight(pytester, monkeypatch, held, events, error):
    monkeypatch.setenv("LEASE_HELD", "1" if held else "")
    tree = dict(FULL_TREE)
    tree["journeys/test_models.py"] = LEASE_ORDER_TEST
    _suite(pytester, tree)
    result = _run(pytester, "--target=kind-dev", "--kube-context=kind-journey-test", "--feature=F2")
    assert result.ret == pytest.ExitCode.TESTS_FAILED, result.stdout.str()
    result.stdout.no_fnmatch_line("*the test body ran*")
    assert (pytester.path / "events.txt").read_text().splitlines() == events
    info = json.loads((pytester.path / "results" / "run-info.json").read_text())
    assert info["error"].startswith(error), info["error"]


def test_run_info_records_the_revisions_the_target_opened_with(pytester, monkeypatch):
    """run-info.json carries chart_revision and gie_revision from the opened target (Task 37)."""
    monkeypatch.setenv("LEASE_HELD", "")
    monkeypatch.setenv("CHART_REVISION", "a" * 40)
    monkeypatch.setenv("GIE_REVISION", "b" * 40)
    tree = dict(FULL_TREE)
    tree["journeys/test_models.py"] = LEASE_ORDER_TEST
    _suite(pytester, tree)
    _run(pytester, "--target=kind-dev", "--kube-context=kind-journey-test", "--feature=F2")
    info = json.loads((pytester.path / "results" / "run-info.json").read_text())
    assert info["chart_revision"] == "a" * 40
    assert info["gie_revision"] == "b" * 40


def test_run_info_records_keycloak_admin_retries(pytester, monkeypatch):
    """User decision A: every retried empty Keycloak 500 reaches run-info.json (method, path, time)."""
    monkeypatch.setenv("LEASE_HELD", "")
    monkeypatch.setenv("KEYCLOAK_RETRY_PATH", "/admin/realms/nebari/users")
    tree = dict(FULL_TREE)
    tree["journeys/test_models.py"] = LEASE_ORDER_TEST
    _suite(pytester, tree)
    _run(pytester, "--target=kind-dev", "--kube-context=kind-journey-test", "--feature=F2")
    info = json.loads((pytester.path / "results" / "run-info.json").read_text())
    assert info["keycloak_admin_retries"] == [
        {"method": "POST", "path": "/admin/realms/nebari/users", "time": "2026-12-02T15:37:18+00:00"}
    ]


def test_run_info_without_retries_has_an_empty_list(pytester, monkeypatch):
    monkeypatch.setenv("LEASE_HELD", "")
    tree = dict(FULL_TREE)
    tree["journeys/test_models.py"] = LEASE_ORDER_TEST
    _suite(pytester, tree)
    _run(pytester, "--target=kind-dev", "--kube-context=kind-journey-test", "--feature=F2")
    assert json.loads((pytester.path / "results" / "run-info.json").read_text())["keycloak_admin_retries"] == []


def test_run_info_on_nebari_takes_the_nic_version_deviation_from_the_record_only(pytester, monkeypatch):
    """On nebari the override reaches run-info.json only through run.env and the record (Q98, Q99):
    the suite's own NIC_VERSION is not read there."""
    monkeypatch.setenv("NIC_VERSION", "v0.17.2")
    _suite(pytester, FULL_TREE)
    result = _run(pytester, "--target=nebari", "--kube-context=kind-journey-test", "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str()
    info = json.loads((pytester.path / "results" / "run-info.json").read_text())
    assert info["deviations"] == []


def test_run_info_records_a_nic_version_override(pytester, monkeypatch):
    monkeypatch.setenv("NIC_VERSION", "v0.17.2")
    _suite(pytester, FULL_TREE)
    (pytester.path / "results").mkdir()
    (pytester.path / "results" / "helpers.json").write_text('{"tag": "v0.17.2", "commit": "0123abc"}')
    result = _run(pytester, "--target=kind-dev", "--kube-context=kind-journey-test", "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str()
    info = json.loads((pytester.path / "results" / "run-info.json").read_text())
    assert info["helper"] == {"tag": "v0.17.2", "commit": "0123abc"}
    assert info["deviations"] == ["NIC_VERSION=v0.17.2 (override of the latest NIC release)"]
    assert info["error"] is None


@pytest.mark.parametrize("stage", ["before", "after"])
def test_run_info_of_a_release_stage_goes_under_its_stage(pytester, tmp_path, stage):
    """R12-F3: a --release-stage run writes results/<stage>/run-info.json, so the after
    stage keeps the before stage's; results/run-info.json is left to unstaged runs."""
    _suite(pytester, FULL_TREE)
    other = "after" if stage == "before" else "before"
    (pytester.path / "results" / other).mkdir(parents=True)
    (pytester.path / "results" / other / "run-info.json").write_text('{"target": "nebari", "kept": true}')
    result = _run(pytester, "--target=nebari", "--kube-context=kind-journey-test", f"--release-stage={stage}",
                  f"--state={tmp_path / 'state.json'}", "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str()
    info = json.loads((pytester.path / "results" / stage / "run-info.json").read_text())
    assert info["target"] == "nebari"
    assert info["kube_context"] == "kind-journey-test"
    assert not (pytester.path / "results" / "run-info.json").exists()
    assert json.loads((pytester.path / "results" / other / "run-info.json").read_text())["kept"] is True


# An after stage with the target fixture's collaborators replaced (open_target
# yields a nebari stand-in, preflight finds nothing, the lease is taken), whose
# test deletes the state file as test_upgrade_after does.
AFTER_STAGE_TEST = """
    import contextlib
    import os
    from pathlib import Path
    from types import SimpleNamespace

    import pytest

    from journeys import conftest as suite


    @contextlib.contextmanager
    def open_target(*args, **kwargs):
        yield SimpleNamespace(name="nebari", kube_context="kind-journey-test", nic_tag="v0.20.0", deviations=(),
                              chart_revision=None, gie_revision=None, keycloak=None,
                              cluster=SimpleNamespace(core=SimpleNamespace(api_client=None)))


    @contextlib.contextmanager
    def session_lease(target):
        yield SimpleNamespace(check=lambda: None)


    suite.open_target = open_target
    suite.session_lease = session_lease
    suite.preflight = lambda target, **kwargs: []
    suite._component_versions = lambda apps: {}


    @pytest.fixture(scope="session")
    def cluster():
        yield None


    @pytest.mark.feature("F13")
    @pytest.mark.release("after")
    def test_upgrade_after(target, release_state_path):
        Path(release_state_path).unlink()
"""


def _state_file(path: Path, nic_tag: str) -> None:
    from llm_journeys.keys import ApiKey
    from llm_journeys.release import ReleaseState, write_state

    write_state(path, ReleaseState(model_kind="LLMModel", model_name="journey-0", served_name="test/journey-0",
                                   username="journey-u", password="pw", nic_tag=nic_tag,
                                   key=ApiKey(namespace="ns", model="journey-0", client_id="c", secret="s")))


def test_after_stage_keeps_the_before_nic_tag_when_the_test_deletes_the_state_file(pytester, tmp_path):
    """Q91: the after run's run-info.json holds the before run's NIC tag, read at session start,
    although test_upgrade_after deletes the state file before the session ends."""
    _suite(pytester, {"journeys/test_upgrade.py": AFTER_STAGE_TEST})
    state = tmp_path / "state.json"
    _state_file(state, "v0.19.0")
    result = _run(pytester, "--target=nebari", "--kube-context=kind-journey-test", "--release-stage=after",
                  f"--state={state}")
    assert result.ret == 0, result.stdout.str()
    assert not state.exists()
    info = json.loads((pytester.path / "results" / "after" / "run-info.json").read_text())
    assert info["nic_tag"] == "v0.20.0"
    assert info["before_nic_tag"] == "v0.19.0"
    assert info["error"] is None


@pytest.mark.parametrize("bad", ["missing", "malformed"])
def test_after_stage_without_a_readable_state_file_fails_the_session(pytester, tmp_path, bad):
    """The state file is the after stage's prerequisite: a missing or malformed one fails the target fixture
    (recorded in run-info.json), not a silent null before_nic_tag; collect-only runs never read it."""
    _suite(pytester, {"journeys/test_upgrade.py": AFTER_STAGE_TEST})
    state = tmp_path / "state.json"
    if bad == "malformed":
        state.write_text("{")
    result = _run(pytester, "--target=nebari", "--kube-context=kind-journey-test", "--release-stage=after",
                  f"--state={state}")
    assert result.ret == pytest.ExitCode.TESTS_FAILED, result.stdout.str()
    info = json.loads((pytester.path / "results" / "after" / "run-info.json").read_text())
    assert info["before_nic_tag"] is None
    assert str(state) in info["error"], info["error"]
    collect = _run(pytester, "--target=nebari", "--kube-context=kind-journey-test", "--release-stage=after",
                   f"--state={state}", "--collect-only", "-q")
    assert collect.ret == 0, collect.stdout.str()


@pytest.mark.parametrize(
    "args",
    [("--kube-context=kind-journey-test",), ("--target=kind-dev",)],
    ids=["no-target", "no-kube-context"],
)
def test_cluster_requires_target_and_kube_context(pytester, args):
    tree = dict(FULL_TREE)
    tree["journeys/test_models.py"] = """
        import pytest

        @pytest.mark.feature("F2")
        @pytest.mark.integration
        @pytest.mark.journey
        def test_model_ready(cluster):
            raise AssertionError("the test body ran")
    """
    _suite(pytester, tree)
    result = _run(pytester, *args, "--feature=F2")
    assert result.ret == pytest.ExitCode.TESTS_FAILED, result.stdout.str()
    result.stdout.fnmatch_lines(["*UsageError*--target and --kube-context are required*"])
    result.stdout.no_fnmatch_line("*the test body ran*")


def test_component_versions_never_fail_the_session():
    """run-info.json component versions: an unreadable Deployment is null, never an error."""
    from types import SimpleNamespace

    import urllib3
    from kubernetes import client

    from journeys import conftest as suite

    class Apps:
        def read_namespaced_deployment(self, name, namespace):
            if name == "cert-manager":
                raise urllib3.exceptions.ProtocolError("connection reset")
            if name == "envoy-gateway":
                return SimpleNamespace(spec=client.V1DeploymentSpec(
                    selector=client.V1LabelSelector(),
                    template=client.V1PodTemplateSpec(spec=client.V1PodSpec(containers=[])),
                ))
            raise AssertionError(name)

    assert suite._component_versions(Apps()) == {"envoy-gateway": None, "cert-manager": None}


# Known failures (Q62, Q72).


def test_known_failure_without_issue_fails(pytester):
    _suite(pytester, FULL_TREE, _with_known_failure(f'{{ test = "{JOURNEY_ONLY_TEST}", since = "2026-11-25" }}'))
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines([f"*known failure {JOURNEY_ONLY_TEST}: has no issue*"])


def test_known_failure_for_unknown_test_fails(pytester):
    _suite(
        pytester,
        FULL_TREE,
        _with_known_failure('{ test = "journeys/test_gone.py::test_x", issue = "#1", since = "2026-11-25" }'),
    )
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*known failure journeys/test_gone.py::test_x: matches no collected test*"])


def test_known_failure_without_targets_on_journey_test_is_accepted(pytester):
    _suite(
        pytester,
        FULL_TREE,
        _with_known_failure(f'{{ test = "{JOURNEY_ONLY_TEST}", issue = "#1", since = "2026-11-25" }}'),
    )
    result = _run(pytester, "--collect-only", "-q", "--target=nebari")
    assert result.ret == 0, result.stdout.str() + result.stderr.str()


def test_known_failure_naming_kind_dev_for_journey_test_fails(pytester):
    _suite(
        pytester,
        FULL_TREE,
        _with_known_failure(
            f'{{ test = "{JOURNEY_ONLY_TEST}", issue = "#1", since = "2026-11-25", targets = ["kind-dev"] }}'
        ),
    )
    result = _run(pytester, "--collect-only", "-q", "--target=nebari")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(
        [f"*known failure {JOURNEY_ONLY_TEST}: lists target kind-dev, but the test runs on nebari*"]
    )


def test_known_failure_outside_feature_selection_is_accepted(pytester):
    _suite(
        pytester,
        FULL_TREE,
        _with_known_failure(f'{{ test = "{F8_TEST}", issue = "#1", since = "2026-11-25", targets = ["kind-dev"] }}'),
    )
    result = _run(pytester, "--collect-only", "-q", "--target=kind-dev", "--feature=F2")
    assert result.ret == 0, result.stdout.str() + result.stderr.str()
    assert _collected(result) == ["journeys/test_models.py::test_model_ready"]


def test_known_failure_outside_release_stage_is_accepted(pytester, tmp_path):
    _suite(
        pytester,
        FULL_TREE,
        _with_known_failure(
            f'{{ test = "{JOURNEY_ONLY_TEST}", issue = "#1", since = "2026-11-25", targets = ["nebari"] }}'
        ),
    )
    result = _run(
        pytester,
        "--collect-only",
        "-q",
        "--target=nebari",
        "--release-stage=before",
        f"--state={tmp_path / 'state.json'}",
    )
    assert result.ret == 0, result.stdout.str() + result.stderr.str()
    assert _collected(result) == ["journeys/test_upgrade.py::test_upgrade_before"]


def test_release_stage_run_skips_coverage_check(pytester, tmp_path):
    tree = {k: v for k, v in FULL_TREE.items() if k != "journeys/test_scoping.py"}  # F8 has a gap
    _suite(pytester, tree)
    result = _run(
        pytester,
        "--collect-only",
        "-q",
        "--target=nebari",
        "--release-stage=before",
        f"--state={tmp_path / 'state.json'}",
    )
    assert result.ret == 0, result.stdout.str() + result.stderr.str()
    assert _collected(result) == ["journeys/test_upgrade.py::test_upgrade_before"]


# release_stages (Q96): F1 in the after stage by marker.

F1_AFTER_FEATURES = FEATURES.replace(
    '[F1]\ntitle = "journey only"\ntiers = ["journey"]\n',
    '[F1]\ntitle = "journey and after"\ntiers = ["journey", "release"]\nrelease_stages = ["after"]\n',
)

F1_AFTER_TREE = dict(FULL_TREE)
F1_AFTER_TREE["journeys/test_install.py"] = """
    import pytest

    @pytest.mark.feature("F1")
    @pytest.mark.journey
    @pytest.mark.release("after")
    def test_converges():
        pass
"""


def test_f1_after_tree_collects_cleanly(pytester):
    assert F1_AFTER_FEATURES != FEATURES
    _suite(pytester, F1_AFTER_TREE, F1_AFTER_FEATURES)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str() + result.stderr.str()


def test_journey_and_after_test_selected_by_journey_run(pytester, tmp_path):
    _suite(pytester, F1_AFTER_TREE, F1_AFTER_FEATURES)
    junit = tmp_path / "junit.xml"
    result = _run(pytester, "--target=nebari", f"--junitxml={junit}")
    assert result.ret == 0, result.stdout.str()
    cases = _junit_cases(junit)
    assert sorted(cases) == [JOURNEY_ONLY_TEST, "journeys/test_models.py::test_model_ready"]
    # A journey run is not a release stage, so its results carry no stage.
    assert cases[JOURNEY_ONLY_TEST]["props"] == {
        "nodeid": JOURNEY_ONLY_TEST,
        "feature": "F1",
        "tiers": "journey,release",
    }


def test_journey_and_after_test_selected_by_after_run(pytester, tmp_path):
    _suite(pytester, F1_AFTER_TREE, F1_AFTER_FEATURES)
    junit = tmp_path / "junit.xml"
    result = _run(
        pytester,
        "--target=nebari",
        "--release-stage=after",
        f"--state={tmp_path / 'state.json'}",
        f"--junitxml={junit}",
    )
    assert result.ret == 0, result.stdout.str()
    cases = _junit_cases(junit)
    assert sorted(cases) == [JOURNEY_ONLY_TEST, "journeys/test_upgrade.py::test_upgrade_after"]
    assert cases[JOURNEY_ONLY_TEST]["props"] == {
        "nodeid": JOURNEY_ONLY_TEST,
        "feature": "F1",
        "tiers": "journey,release",
        "stage": "after",
    }


def test_journey_and_after_test_not_selected_by_before_run(pytester, tmp_path):
    _suite(pytester, F1_AFTER_TREE, F1_AFTER_FEATURES)
    result = _run(
        pytester,
        "--collect-only",
        "-q",
        "--target=nebari",
        "--release-stage=before",
        f"--state={tmp_path / 'state.json'}",
    )
    assert result.ret == 0, result.stdout.str() + result.stderr.str()
    assert _collected(result) == ["journeys/test_upgrade.py::test_upgrade_before"]


def test_feature_outside_the_release_stage_is_usage_error(pytester, tmp_path):
    """Q54, Q65: --feature naming a release feature whose release_stages lack the run's stage is a usage
    error, as one outside the tier is, not a run that deselects everything (exit 5)."""
    _suite(pytester, F1_AFTER_TREE, F1_AFTER_FEATURES)
    result = _run(pytester, "--target=nebari", "--release-stage=before", f"--state={tmp_path / 'state.json'}",
                  "--feature=F1", "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.USAGE_ERROR, result.stdout.str() + result.stderr.str()
    result.stderr.fnmatch_lines(["*--feature F1 is not in the before stage this run selects; its release_stages are after*"])


def test_feature_in_the_release_stage_is_accepted(pytester, tmp_path):
    _suite(pytester, F1_AFTER_TREE, F1_AFTER_FEATURES)
    result = _run(pytester, "--target=nebari", "--release-stage=after", f"--state={tmp_path / 'state.json'}",
                  "--feature=F1", "--collect-only", "-q")
    assert result.ret == 0, result.stdout.str() + result.stderr.str()
    assert _collected(result) == [JOURNEY_ONLY_TEST]


def test_release_feature_without_a_test_for_one_of_its_stages_fails(pytester):
    tree = dict(F1_AFTER_TREE)
    tree["journeys/test_upgrade.py"] = """
        import pytest

        @pytest.mark.feature("F13")
        @pytest.mark.release("before")
        def test_upgrade_before():
            pass
    """
    _suite(pytester, tree, F1_AFTER_FEATURES)
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*F13 (upgrade) has no test in tier release for stage after*"])


def test_f1_without_an_after_test_fails(pytester):
    _suite(pytester, FULL_TREE, F1_AFTER_FEATURES)  # F1's test is journey only
    result = _run(pytester, "--collect-only", "-q")
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(["*F1 (journey and after) has no test in tier release for stage after*"])


@pytest.mark.parametrize("filtered", [(), ("--target=nebari", "--feature=F1")], ids=["unfiltered", "feature"])
def test_test_marked_for_a_stage_its_feature_does_not_list_fails(pytester, filtered):
    tree = dict(F1_AFTER_TREE)
    tree["journeys/test_one.py"] = """
        import pytest

        @pytest.mark.feature("F1")
        @pytest.mark.release("before")
        def test_before():
            pass
    """
    _suite(pytester, tree, F1_AFTER_FEATURES)
    result = _run(pytester, "--collect-only", "-q", *filtered)
    assert result.ret == pytest.ExitCode.INTERRUPTED
    result.stdout.fnmatch_lines(
        ['*journeys/test_one.py::test_before*release("before")*F1*release_stages*after*']
    )
