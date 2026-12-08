"""The one retry for a page load that meets a transient network change (Q42).

A browser login (BrowserLogin._visit) or a usage-console page load
(ConsoleUsage.usage) whose first attempt hits `net::ERR_NETWORK_CHANGED`, or
whose page is left at a `chrome-error://` URL, is run once more in a new page.
Each retry is recorded as {username, url, time} so the report can warn about
it. Any other first failure passes through untouched; a second failure of any
kind raises RetryFailed naming both attempts.

This module imports neither tokens nor usage: they import it.
"""

from collections.abc import Callable
from datetime import datetime
from urllib.parse import urlsplit

NETWORK_CHANGED = "net::ERR_NETWORK_CHANGED"  # in a Playwright error's text
CHROME_ERROR = "chrome-error://"  # the start of a stuck page's URL


class TransientNavigation(Exception):
    """One attempt met a transient network change; str() is where the page was and the error's first line."""


class RetryFailed(Exception):
    """The attempt after a transient one failed too."""

    def __init__(self, first: str, second: str) -> None:
        super().__init__(f"first attempt: {first}; second attempt: {second}")
        self.first = first  # the first attempt, as TransientNavigation described it
        self.second = second  # the second attempt's failure, first line only


def _bare(url: str) -> str:
    """url without its query and fragment, which can hold a login's state, session code or auth code."""
    parts = urlsplit(url)
    return f"{parts.scheme}://{parts.netloc}{parts.path}"


def _first_line(text: str) -> str:
    return text.splitlines()[0] if text else ""


def _describe(error: Exception) -> str:
    """A TransientNavigation as it describes itself; anything else as its type and first line."""
    if isinstance(error, TransientNavigation):
        return _first_line(str(error))
    return f"{type(error).__name__}: {_first_line(str(error))}"


def transient(error: BaseException | None, page) -> bool:
    """True for an error holding NETWORK_CHANGED, or a page whose url starts with CHROME_ERROR."""
    if error is not None and NETWORK_CHANGED in str(error):
        return True
    return page is not None and str(page.url).startswith(CHROME_ERROR)


def with_one_retry[T](
    attempt: Callable[[], T],
    *,
    username: str,
    url: str,
    retries: list[dict[str, str]],
    now: Callable[[], datetime],
    reset: Callable[[], None] = lambda: None,
) -> T:
    """attempt() once; on TransientNavigation record, reset() and call it once more.

    `attempt` opens its own page, closes it, and raises TransientNavigation
    when transient(...). `url` is recorded without query or fragment, `now`
    is UTC. A second failure of any kind raises RetryFailed; any other
    exception of the first attempt passes through untouched.
    """
    try:
        return attempt()
    except TransientNavigation as error:
        first = _describe(error)
    retries.append({"username": username, "url": _bare(url), "time": now().isoformat(timespec="seconds")})
    reset()
    try:
        return attempt()
    except Exception as error:  # noqa: BLE001 - any second failure is reported with the first
        raise RetryFailed(first, _describe(error)) from None
