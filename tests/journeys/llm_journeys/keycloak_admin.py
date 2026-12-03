"""The suite's Keycloak admin session: retries only an HTTP 500 with an empty body (user decision A, 2026-12-02).

On a NIC cluster the Envoy AI Gateway puts its ext_proc filter on every
filter chain of the shared HTTPS listener, Keycloak's included, and an
ext_proc stream that fails while an LLMModel is created or deleted answers
any request with an empty 500 (product issue nebari-dev/llm-serving-pack#307). The suite's own Keycloak
setup calls (the admin token, creating and deleting users and groups,
reading the realm) go through this session and retry that one shape, at
most len(RETRY_DELAYS) times. Every retry is recorded in `retries` (method,
URL path without its query, UTC time; never a body or a header), which the
session fixtures write into run-info.json and the report warns about.
Requests a test asserts about never come through here.

An empty 500 on the response path means Keycloak already ran the request.
So after at least one retry, a retried POST that answers 409 and a retried
DELETE that answers 404 are the first attempt's success: the DELETE returns
a 204, and the POST a 201 whose Location names the object the first attempt
created, looked up by the body's `username` (users) or `name` (groups). The
retry entry gets an `outcome` saying so. A 409 or 404 with no retry before
it, or a POST whose object the lookup cannot find, is returned unchanged.
Only the nebari Target uses this session: the kind-dev Keycloak is reached
by port-forward and never through the AI Gateway's listener.
"""

import dataclasses
import time
from datetime import UTC, datetime
from urllib.parse import urlsplit

import requests

RETRY_DELAYS = (0.5, 1.0, 2.0)  # seconds before each retry: at most 3 retries, 3.5 s in all
CONFLICT = 409
NOT_FOUND = 404
FIRST_ATTEMPT = "HTTP {} after the retry: counted as the first attempt's success"
# The collections whose POST the suite makes, by the last segment of their
# path: (the body field naming the object, the lookup's query parameter).
LOOKUPS = {"users": ("username", "username"), "groups": ("name", "search")}


class KeycloakRetriesExhausted(requests.HTTPError):
    """Keycloak answered an empty HTTP 500 on every attempt."""


class KeycloakRetrySession(requests.Session):
    def __init__(self) -> None:
        super().__init__()
        self.retries: list[dict[str, str]] = []

    def request(self, method, url, *args, **kwargs):  # type: ignore[override]
        path = urlsplit(url).path
        retried = False
        for delay in (*RETRY_DELAYS, None):
            response = super().request(method, url, *args, **kwargs)
            if retried and method.upper() == "POST" and response.status_code == CONFLICT:
                return self._created_by_first_attempt(url, response, kwargs)
            if retried and method.upper() == "DELETE" and response.status_code == NOT_FOUND:
                self.retries[-1]["outcome"] = FIRST_ATTEMPT.format(NOT_FOUND)
                return _answer(response, 204)
            if response.status_code != 500 or response.content:
                return response
            if delay is None:
                # pytest's long traceback styles print this frame's arguments, and this raise is the last
                # frame: drop the body and headers (the admin or a scratch user's password, the bearer) first.
                args, kwargs = (), {}
                raise KeycloakRetriesExhausted(
                    f"Keycloak {method.upper()} {path}: HTTP 500 with an empty body {len(RETRY_DELAYS) + 1} times "
                    f"({len(RETRY_DELAYS)} retries)",
                    response=response,
                )
            self.retries.append(
                {"method": method.upper(), "path": path, "time": datetime.now(UTC).isoformat(timespec="seconds")}
            )
            time.sleep(delay)
            retried = True
        raise AssertionError("unreachable")

    def _created_by_first_attempt(self, url: str, conflict: requests.Response, kwargs: dict) -> requests.Response:
        """A 201 with the Location of the object the first POST created, or the 409 itself when it is not found."""
        entry = self.retries[-1]  # this POST's last retry; the lookup below may add its own
        parts = urlsplit(url)
        lookup = LOOKUPS.get(parts.path.rstrip("/").rsplit("/", 1)[-1])
        name = (kwargs.get("json") or {}).get(lookup[0]) if lookup else None
        if not name:
            return conflict
        found = self.request(
            "GET",
            url,
            params={lookup[1]: name, "exact": "true"},
            headers=kwargs.get("headers"),
            verify=kwargs.get("verify", True),
            timeout=kwargs.get("timeout"),
        )
        if found.status_code != 200:
            return conflict
        ids = [item.get("id") for item in found.json() if item.get(lookup[0]) == name and item.get("id")]
        if len(ids) != 1:
            return conflict
        entry["outcome"] = FIRST_ATTEMPT.format(CONFLICT)
        created = _answer(conflict, 201)
        created.headers["Location"] = f"{parts.scheme}://{parts.netloc}{parts.path.rstrip('/')}/{ids[0]}"
        return created


def _answer(response: requests.Response, status: int) -> requests.Response:
    """`response` turned into an empty answer with `status`, for the caller's raise_for_status and Location."""
    answer = requests.Response()
    answer.status_code = status
    answer._content = b""
    answer.url = response.url
    answer.request = response.request
    answer.reason = {201: "Created", 204: "No Content"}[status]
    return answer


def with_admin_retries(keycloak):
    """A copy of a nebari_journeys Keycloak whose admin calls go through a KeycloakRetrySession."""
    return dataclasses.replace(keycloak, _session=KeycloakRetrySession())


def admin_retries(keycloak) -> list[dict[str, str]]:
    """The retries recorded so far on keycloak's session (the live list); [] when it has no retry session."""
    session = getattr(keycloak, "session", None)
    return session.retries if isinstance(session, KeycloakRetrySession) else []
