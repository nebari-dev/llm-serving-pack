"""Tests for llm_journeys.features. These need no cluster."""

import re
import subprocess
import sys
from datetime import date
from pathlib import Path
from typing import get_args

import pytest

from llm_journeys.features import (
    KnownFailure,
    coverage_gaps,
    known_failure_problems,
    load_features,
    load_known_failures,
    tiers_for,
)
from llm_journeys.target import TargetName

FEATURES_TOML = Path(__file__).resolve().parent.parent / "features.toml"

JOURNEY_TEST = "journeys/test_keys.py::test_ui_mint_key"
BOTH_TIERS_TEST = "journeys/test_access.py::test_external_api_key"
RELEASE_BEFORE_TEST = "journeys/test_upgrade.py::test_upgrade_before"

# node ID -> targets from its tier markers, over the full collected set.
FULL_SET = {
    JOURNEY_TEST: frozenset({"nebari"}),
    BOTH_TIERS_TEST: frozenset({"kind-dev", "nebari"}),
    RELEASE_BEFORE_TEST: frozenset({"nebari"}),
}


def _write(tmp_path: Path, text: str) -> Path:
    path = tmp_path / "features.toml"
    path.write_text(text)
    return path


def test_load_features_reads_all_fifteen():
    features = load_features(FEATURES_TOML)

    assert list(features) == [f"F{n}" for n in range(1, 16)]
    assert features["F12"].tiers == ("integration", "journey")
    assert features["F13"].tiers == ("release",)
    for feature_id, feature in features.items():
        assert feature.id == feature_id
        assert feature.title


def test_known_failures_key_is_not_a_feature(tmp_path):
    path = _write(
        tmp_path,
        """
[F1]
title = "Install converges"
tiers = ["journey"]

[[known_failures]]
test = "journeys/test_install.py::test_apps_healthy"
issue = "nebari-dev/llm-serving-pack#1"
since = "2026-11-26"
""",
    )

    assert list(load_features(path)) == ["F1"]
    assert "known_failures" not in load_features(FEATURES_TOML)


SUITE_ROOT = FEATURES_TOML.parent
ISSUE_FORM = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*")


def _collected_node_ids() -> set[str]:
    """Every test node ID of the real journey suite, collected in a subprocess.

    --feature with every ID narrows nothing but makes it a filtered run, so the
    hook does not stop on the coverage gaps of features not built yet.
    """
    every = ",".join(load_features(FEATURES_TOML))
    done = subprocess.run(
        [sys.executable, "-m", "pytest", "journeys", "--collect-only", "-q", "-p", "no:cacheprovider",
         f"--feature={every}"],
        cwd=SUITE_ROOT, capture_output=True, text=True, timeout=120, check=False,
    )
    assert done.returncode == 0, done.stdout[-2000:] + done.stderr[-2000:]
    return {line.strip() for line in done.stdout.splitlines() if line.startswith("journeys/") and "::" in line}


def test_shipped_known_failures_are_valid():
    entries = load_known_failures(FEATURES_TOML)
    collected = _collected_node_ids()
    assert "journeys/test_usage.py::test_large_body_http2" in collected  # the collection itself worked
    targets = set(get_args(TargetName))
    problems = []
    for entry in entries:
        if entry.test not in collected:
            problems.append(f"{entry.test}: not a collected test")
        if not ISSUE_FORM.fullmatch(entry.issue):
            problems.append(f"{entry.test}: issue {entry.issue!r} is not owner/repo#N")
        try:
            date.fromisoformat(entry.since)
        except ValueError:
            problems.append(f"{entry.test}: since {entry.since!r} is not an ISO date")
        if not set(entry.targets) <= targets:
            problems.append(f"{entry.test}: targets {entry.targets} outside {sorted(targets)}")
    assert not problems


F10_REQUESTS_TEST = "journeys/test_usage.py::test_usage_requests_per_user_and_team"
F10_TOKENS_TEST = "journeys/test_usage.py::test_usage_tokens_per_user_and_team"


def _collected_for(target: str, feature: str) -> list[str]:
    """The node IDs the real suite collects for one target and one feature, in run order."""
    done = subprocess.run(
        [sys.executable, "-m", "pytest", "journeys", "--collect-only", "-q", "-p", "no:cacheprovider",
         f"--target={target}", f"--feature={feature}"],
        cwd=SUITE_ROOT, capture_output=True, text=True, timeout=120, check=False,
    )
    assert done.returncode == 0, done.stdout[-2000:] + done.stderr[-2000:]
    return [line.strip() for line in done.stdout.splitlines() if line.startswith("journeys/") and "::" in line]


@pytest.mark.parametrize("target", ["kind-dev", "nebari"])
def test_f10_request_counts_and_tokens_are_separate_tests(target):
    """Request counts have a test of their own that no known failure covers; only the token test carries #308."""
    collected = _collected_for(target, "F10")
    assert F10_REQUESTS_TEST in collected and F10_TOKENS_TEST in collected
    assert "journeys/test_usage.py::test_usage_recorded_per_user_and_team" not in collected
    listed = {entry.test for entry in load_known_failures(FEATURES_TOML)}
    assert F10_REQUESTS_TEST not in listed
    assert F10_TOKENS_TEST in listed


def test_shipped_known_failures_are_exactly_the_accepted_ones():
    assert load_known_failures(FEATURES_TOML) == [
        KnownFailure(  # HTTP/2 not negotiated on the shared-certificate listeners (user decision 2026-11-27)
            test="journeys/test_usage.py::test_large_body_http2",
            issue="nebari-dev/llm-serving-pack#286",
            since="2026-11-27",
            targets=(),
        ),
        KnownFailure(  # bodies over 32 KiB get 413 on NIC (Q88; user decision 2026-12-02: http1 only, http2 keeps #286)
            test="journeys/test_usage.py::test_large_body_http1",
            issue="nebari-dev/llm-serving-pack#278",
            since="2026-11-26",
            targets=("nebari",),
        ),
        KnownFailure(  # console counts no tokens for unpriced model resources (user decision 2026-12-02)
            test="journeys/test_usage.py::test_usage_tokens_per_user_and_team",
            issue="nebari-dev/llm-serving-pack#308",
            since="2026-12-02",
            targets=("nebari",),
        ),
        KnownFailure(  # AI Gateway v1.1.0 never ends the span of a client-cancelled stream (user decision 2026-12-04)
            test="journeys/test_tracing.py::test_cancelled_stream_still_traced",
            issue="theagentrouter/agent-router#2753",
            since="2026-12-04",
            targets=(),
        ),
    ]


def test_load_known_failures_reads_entries(tmp_path):
    path = _write(
        tmp_path,
        """
[[known_failures]]
test = "journeys/test_usage.py::test_large_body_http2"
issue = "nebari-dev/llm-serving-pack#278"
since = "2026-11-26"
targets = ["nebari"]

[[known_failures]]
test = "journeys/test_usage.py::test_large_body_http1"
issue = "nebari-dev/llm-serving-pack#278"
since = "2026-11-26"
""",
    )

    assert load_known_failures(path) == [
        KnownFailure(
            test="journeys/test_usage.py::test_large_body_http2",
            issue="nebari-dev/llm-serving-pack#278",
            since="2026-11-26",
            targets=("nebari",),
        ),
        KnownFailure(
            test="journeys/test_usage.py::test_large_body_http1",
            issue="nebari-dev/llm-serving-pack#278",
            since="2026-11-26",
            targets=(),
        ),
    ]


def test_known_failure_without_issue_rejected(tmp_path):
    path = _write(
        tmp_path,
        f"""
[[known_failures]]
test = "{JOURNEY_TEST}"
since = "2026-11-26"
""",
    )

    problems = known_failure_problems(load_known_failures(path), FULL_SET)

    assert len(problems) == 1
    assert JOURNEY_TEST in problems[0]
    assert "issue" in problems[0]


def test_known_failure_unknown_node_rejected():
    entry = KnownFailure(
        test="journeys/test_keys.py::test_gone",
        issue="nebari-dev/llm-serving-pack#1",
        since="2026-11-26",
        targets=(),
    )

    problems = known_failure_problems([entry], FULL_SET)

    assert len(problems) == 1
    assert "journeys/test_keys.py::test_gone" in problems[0]
    assert "no collected test" in problems[0]


def test_known_failure_wrong_target_rejected():
    entry = KnownFailure(
        test=JOURNEY_TEST,
        issue="nebari-dev/llm-serving-pack#1",
        since="2026-11-26",
        targets=("kind-dev",),
    )

    problems = known_failure_problems([entry], FULL_SET)

    assert len(problems) == 1
    assert JOURNEY_TEST in problems[0]
    assert "kind-dev" in problems[0]


@pytest.mark.parametrize("test_id", [JOURNEY_TEST, BOTH_TIERS_TEST])
def test_known_failure_targets_default_to_test_tiers(tmp_path, test_id):
    path = _write(
        tmp_path,
        f"""
[[known_failures]]
test = "{test_id}"
issue = "nebari-dev/llm-serving-pack#1"
since = "2026-11-26"
""",
    )

    known = load_known_failures(path)

    assert known[0].targets == ()
    assert known_failure_problems(known, FULL_SET) == []


def test_known_failure_checked_against_full_set():
    # A --feature F4 run on nebari selects only JOURNEY_TEST; a
    # --release-stage=after run selects none of these. The check is given the
    # full collected set, so entries for tests outside either selection pass.
    known = [
        KnownFailure(
            test=BOTH_TIERS_TEST,
            issue="nebari-dev/llm-serving-pack#1",
            since="2026-11-26",
            targets=("nebari",),
        ),
        KnownFailure(
            test=RELEASE_BEFORE_TEST,
            issue="nebari-dev/llm-serving-pack#2",
            since="2026-11-26",
            targets=("nebari",),
        ),
    ]

    assert known_failure_problems(known, FULL_SET) == []


@pytest.mark.parametrize(
    "target,stage,expected",
    [
        ("kind-dev", None, {"integration"}),
        ("nebari", None, {"journey"}),
        ("nebari", "before", {"release"}),
        ("nebari", "after", {"release"}),
    ],
)
def test_tiers_for(target, stage, expected):
    assert tiers_for(target, stage) == frozenset(expected)


def test_tiers_for_rejects_stage_on_kind_dev():
    with pytest.raises(ValueError, match="nebari"):
        tiers_for("kind-dev", "before")


def test_coverage_gap_names_feature_and_tier():
    features = load_features(FEATURES_TOML)
    collected = [
        (feature_id, frozenset(feature.tiers), frozenset(feature.release_stages))
        for feature_id, feature in features.items()
        if feature_id != "F12"
    ]
    collected.append(("F12", frozenset({"integration"}), frozenset()))

    gaps = coverage_gaps(features, collected)

    assert len(gaps) == 1
    assert "F12" in gaps[0]
    assert "journey" in gaps[0]


def test_coverage_gaps_empty_when_every_tier_has_a_test():
    features = load_features(FEATURES_TOML)
    collected = [
        (feature_id, frozenset({tier}), frozenset(feature.release_stages if tier == "release" else ()))
        for feature_id, feature in features.items()
        for tier in feature.tiers
    ]

    assert coverage_gaps(features, collected) == []


# release_stages (Q96).


def test_release_stages_default_and_shipped_values():
    features = load_features(FEATURES_TOML)

    assert features["F1"].tiers == ("journey", "release")
    assert features["F1"].release_stages == ("after",)
    assert features["F13"].release_stages == ("before", "after")  # no key: both stages
    assert features["F5"].release_stages == ()  # tiers lack release


@pytest.mark.parametrize(
    "table,message",
    [
        ('tiers = ["journey"]\nrelease_stages = ["after"]', "release tier"),
        ('tiers = ["journey", "release"]\nrelease_stages = []', "empty"),
        ('tiers = ["release"]\nrelease_stages = ["during"]', "during"),
    ],
    ids=["without-release-tier", "empty", "unknown-stage"],
)
def test_release_stages_rejected_on_load(tmp_path, table, message):
    path = _write(tmp_path, f'[F1]\ntitle = "Install converges"\n{table}\n')

    with pytest.raises(ValueError, match=message) as error:
        load_features(path)
    assert "F1" in str(error.value)


def _release_features(tmp_path: Path):
    return load_features(_write(
        tmp_path,
        """
[F1]
title = "Install converges"
tiers = ["journey", "release"]
release_stages = ["after"]

[F13]
title = "Upgrade"
tiers = ["release"]
""",
    ))


def test_coverage_gaps_per_release_stage(tmp_path):
    features = _release_features(tmp_path)
    collected = [
        ("F1", frozenset({"journey", "release"}), frozenset({"after"})),
        ("F13", frozenset({"release"}), frozenset({"after"})),
    ]

    gaps = coverage_gaps(features, collected)

    assert len(gaps) == 1
    assert "F13" in gaps[0] and "before" in gaps[0]


def test_coverage_gaps_release_feature_with_one_stage_needs_only_that_stage(tmp_path):
    features = _release_features(tmp_path)
    collected = [
        ("F1", frozenset({"journey", "release"}), frozenset({"after"})),
        ("F13", frozenset({"release"}), frozenset({"before"})),
        ("F13", frozenset({"release"}), frozenset({"after"})),
    ]

    assert coverage_gaps(features, collected) == []


def test_coverage_gaps_reports_a_stage_the_feature_does_not_list(tmp_path):
    features = _release_features(tmp_path)
    collected = [
        ("F1", frozenset({"journey", "release"}), frozenset({"after"})),
        ("F1", frozenset({"release"}), frozenset({"before"})),
        ("F13", frozenset({"release"}), frozenset({"before"})),
        ("F13", frozenset({"release"}), frozenset({"after"})),
    ]

    gaps = coverage_gaps(features, collected)

    assert len(gaps) == 1
    assert "F1" in gaps[0] and "before" in gaps[0]


def test_coverage_gaps_release_feature_without_journey_test(tmp_path):
    features = _release_features(tmp_path)
    collected = [
        ("F1", frozenset({"release"}), frozenset({"after"})),
        ("F13", frozenset({"release"}), frozenset({"before"})),
        ("F13", frozenset({"release"}), frozenset({"after"})),
    ]

    gaps = coverage_gaps(features, collected)

    assert len(gaps) == 1
    assert "F1" in gaps[0] and "journey" in gaps[0]


F1_TESTS = [
    "journeys/test_install.py::test_pack_applications_healthy_and_synced",
    "journeys/test_install.py::test_pack_pods_run_recorded_images",
    "journeys/test_install.py::test_applications_at_recorded_revisions",
]


@pytest.mark.parametrize("stage", ["before", "after"])
def test_real_suite_runs_f1_in_the_after_stage_only(tmp_path, stage):
    """Design Risks row 40: --release-stage=after lists F1's tests, --release-stage=before lists none of them."""
    done = subprocess.run(
        [sys.executable, "-m", "pytest", "journeys", "--collect-only", "-q", "-p", "no:cacheprovider",
         "--target=nebari", f"--release-stage={stage}", f"--state={tmp_path / 'state.json'}"],
        cwd=SUITE_ROOT, capture_output=True, text=True, timeout=120, check=False,
    )
    assert done.returncode in (0, 5), done.stdout[-2000:] + done.stderr[-2000:]  # 5: nothing selected
    collected = [line.strip() for line in done.stdout.splitlines() if line.startswith("journeys/") and "::" in line]
    f1 = [node for node in collected if node.startswith("journeys/test_install.py::")]
    assert f1 == (F1_TESTS if stage == "after" else [])
    assert _collected_for("nebari", "F1") == F1_TESTS  # and the journey run still selects them
