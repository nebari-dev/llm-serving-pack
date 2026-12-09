"""Tests for llm_journeys.navigation, the one retry helper. These need no cluster."""

from datetime import UTC, datetime
from types import SimpleNamespace

import pytest

from llm_journeys.navigation import RetryFailed, TransientNavigation, transient, with_one_retry

NOW = datetime(2026, 12, 4, tzinfo=UTC)
URL = "https://h/p?code=x#f"
RETRY = {"username": "u", "url": "https://h/p", "time": "2026-12-04T00:00:00+00:00"}
BOOM = ValueError("boom")


def _scripted(outcomes: list[str], events: list[str]):
    """An attempt that plays `outcomes` in order: "ok" returns a value, "transient" and "other" raise."""
    calls = iter(enumerate(outcomes))

    def attempt() -> str:
        n, outcome = next(calls)
        events.append(f"attempt{n}")
        if outcome == "transient":
            raise TransientNavigation("https://h/p: net::ERR_NETWORK_CHANGED")
        if outcome == "other":
            raise BOOM
        return f"value{n}"

    return attempt


@pytest.mark.parametrize(
    ("name", "outcomes", "expect"),
    [
        ("ok", ["ok"], {"value": "value0", "retries": [], "events": ["attempt0"]}),
        ("transient then ok", ["transient", "ok"],
         {"value": "value1", "retries": [RETRY], "events": ["attempt0", "reset", "attempt1"]}),
        ("transient twice", ["transient", "transient"],
         {"raises": RetryFailed, "second": "https://h/p: net::ERR_NETWORK_CHANGED", "retries": [RETRY],
          "events": ["attempt0", "reset", "attempt1"]}),
        ("transient then other", ["transient", "other"],
         {"raises": RetryFailed, "second": "ValueError: boom", "retries": [RETRY],
          "events": ["attempt0", "reset", "attempt1"]}),
        ("other", ["other"], {"raises": ValueError, "retries": [], "events": ["attempt0"]}),
    ],
)
def test_with_one_retry(name: str, outcomes: list[str], expect: dict) -> None:
    events: list[str] = []
    retries: list[dict[str, str]] = []

    def run() -> str:
        return with_one_retry(_scripted(outcomes, events), username="u", url=URL, retries=retries,
                              now=lambda: NOW, reset=lambda: events.append("reset"))

    if "raises" not in expect:
        assert run() == expect["value"], name
    elif expect["raises"] is RetryFailed:
        with pytest.raises(RetryFailed) as caught:
            run()
        error = caught.value
        assert error.first == "https://h/p: net::ERR_NETWORK_CHANGED", name
        assert error.second == expect["second"], name
        assert error.first in str(error) and error.second in str(error), name
    else:
        with pytest.raises(ValueError) as caught:
            run()
        assert caught.value is BOOM, name
    assert retries == expect["retries"], name
    assert events == expect["events"], name


def test_with_one_retry_default_reset() -> None:
    """reset is optional: a caller that captures nothing passes none."""
    events: list[str] = []
    retries: list[dict[str, str]] = []
    value = with_one_retry(_scripted(["transient", "ok"], events), username="u", url=URL, retries=retries,
                           now=lambda: NOW)
    assert value == "value1"
    assert retries == [RETRY]


@pytest.mark.parametrize(
    ("name", "error", "page", "expect"),
    [
        ("network changed error", Exception("Page.goto: net::ERR_NETWORK_CHANGED at https://h/"), None, True),
        ("page stuck at chrome-error", None, SimpleNamespace(url="chrome-error://chromewebdata/"), True),
        ("other network error", Exception("net::ERR_NAME_NOT_RESOLVED"), SimpleNamespace(url="https://h/"), False),
        ("nothing wrong", None, SimpleNamespace(url="https://h/"), False),
        ("no error no page", None, None, False),
    ],
)
def test_transient(name: str, error: BaseException | None, page: object, expect: bool) -> None:
    assert transient(error, page) is expect, name
