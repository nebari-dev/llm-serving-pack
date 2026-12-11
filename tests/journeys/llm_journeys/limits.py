"""F16 and F17: spend limits and agent tags, seen from outside.

Reply and chat: one chat request, answered with its status, headers and body,
so a test can tell the limit checker's refusal (429 with `x-llm-limit:
exceeded` and an OpenAI error of type `spend_limit_exceeded`, no Retry-After)
from a provider's own 429. refused and passed are the predicates wait_for takes.

LimitsClient speaks the key manager's limits routes
(key-manager/internal/limits/handler.go):

  GET    /api/limits/me                                    anyone signed in
  GET    /api/limits                                       admin: {"default", "groups", "people"}
  PUT    /api/limits/default {"limit"}                     admin; "limit" is a decimal string or null (no limit)
  PUT    /api/limits/groups  {"group", "limit"}            admin
  PUT    /api/limits/people  {"subject", "name", "limit"}  admin
  DELETE /api/limits/default | groups?group= | people?subject=

It remembers what a test wrote, so restore() can put the cluster's limits back
(limits are cluster-wide: a default left behind would limit every later test).

trusted_entry builds the auth.trustedClients entry a token matches.

No token or API key appears in a message: a token is a zero-argument callable
and an API key goes only into a request's Authorization header.
"""

import json
import time
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass, field

import httpx
import requests

from llm_journeys import gateway
from llm_journeys.target import Endpoint

LIMIT_HEADER = "x-llm-limit"
REFUSAL_TYPE = "spend_limit_exceeded"
REQUEST_TIMEOUT = 30
POLL_INTERVAL = 2.0


@dataclass(frozen=True)
class Reply:
    status: int
    headers: Mapping[str, str]  # names in lower case
    body: str

    def error_type(self) -> str | None:
        """The OpenAI error body's type, or None when the body is not that shape."""
        try:
            error = json.loads(self.body)["error"]
            kind = error["type"]
        except (ValueError, KeyError, TypeError):
            return None
        return kind if isinstance(kind, str) else None


def chat(endpoint: Endpoint, model: str, bearer: str, *, extra_headers: Sequence[tuple[str, str]] = (),
         stream: bool = False) -> Reply:
    """POST one chat completion and return the whole answer; it never retries."""
    body = gateway._chat_body(model, None, stream)
    headers = [("Authorization", f"Bearer {bearer}"), ("Content-Type", "application/json"), *extra_headers]
    with httpx.Client(http1=True, verify=gateway._verify(endpoint), timeout=gateway.REQUEST_TIMEOUT) as http:
        response = http.post(f"{endpoint.base_url}{gateway.CHAT_PATH}", headers=headers, content=body)
    return Reply(response.status_code, {k.lower(): v for k, v in response.headers.items()}, response.text)


def refused(reply: Reply) -> bool:
    """The limit checker's refusal: 429 with the header (a provider's own 429 has none)."""
    return reply.status == 429 and reply.headers.get(LIMIT_HEADER) == "exceeded"


def passed(reply: Reply) -> bool:
    return reply.status == 200


def refusal_problems(reply: Reply) -> list[str]:
    """What is wrong with `reply` as the checker's refusal; empty when it is exactly that."""
    problems = []
    if reply.status != 429:
        problems.append(f"status {reply.status}, want 429")
    if reply.headers.get(LIMIT_HEADER) != "exceeded":
        problems.append(f"no {LIMIT_HEADER}: exceeded header")
    if "retry-after" in reply.headers:
        problems.append("a Retry-After header: a limit that resets next month is not retryable")
    kind = reply.error_type()
    if kind is None:
        problems.append("body is not the OpenAI error shape")
    elif kind != REFUSAL_TYPE:
        problems.append(f"error type {kind!r}, want {REFUSAL_TYPE!r}")
    return problems


def describe(reply: Reply) -> str:
    """The status, the limit header and the error type: nothing a caller sent."""
    return f"status {reply.status}, {LIMIT_HEADER} {reply.headers.get(LIMIT_HEADER)!r}, error type {reply.error_type()!r}"


def wait_for(call: Callable[[], Reply], accept: Callable[[Reply], bool], *, timeout: float, description: str,
             interval: float = POLL_INTERVAL) -> Reply:
    """Call until `accept` takes the reply; retries other answers and connection errors, nothing else."""
    deadline = time.monotonic() + timeout
    while True:
        try:
            answer = call()
            last = describe(answer)
            if accept(answer):
                return answer
        except gateway.CONNECTION_ERRORS as error:
            last = f"{type(error).__name__}: {error}"
        if time.monotonic() >= deadline:
            raise TimeoutError(f"{description}: last {last} after {timeout:g} s")
        time.sleep(interval)


class LimitsError(RuntimeError):
    """The limits API answered with an unexpected status."""


@dataclass(frozen=True)
class Raw:
    status: int
    text: str


@dataclass
class LimitsClient:
    endpoint: Endpoint
    token: Callable[[], str]  # asked at each request
    _before: dict | None = field(default=None, init=False, repr=False)
    _touched: list[tuple[str, str]] = field(default_factory=list, init=False, repr=False)  # ("default"|"group"|"person", key)

    def raw(self, method: str, path: str, body: dict | None = None) -> Raw:
        response = requests.request(
            method, f"{self.endpoint.base_url}{path}", headers={"Authorization": f"Bearer {self.token()}"}, json=body,
            verify=self.endpoint.verify, timeout=REQUEST_TIMEOUT,
        )
        return Raw(response.status_code, response.text)

    def _call(self, method: str, path: str, body: dict | None = None, want: tuple[int, ...] = (200, 204)) -> Raw:
        answer = self.raw(method, path, body)
        if answer.status not in want:
            raise LimitsError(f"{method} {path.split('?')[0]} returned HTTP {answer.status}: {answer.text.strip()[:200]}")
        return answer

    def me(self) -> dict:
        return json.loads(self._call("GET", "/api/limits/me").text)

    def list(self) -> dict:
        return json.loads(self._call("GET", "/api/limits").text)

    def put_default(self, limit: str | None) -> None:
        self._touched.append(("default", ""))
        self._call("PUT", "/api/limits/default", {"limit": limit})

    def put_group(self, group: str, limit: str | None) -> None:
        self._touched.append(("group", group))
        self._call("PUT", "/api/limits/groups", {"group": group, "limit": limit})

    def put_person(self, subject: str, limit: str | None, name: str = "") -> None:
        self._touched.append(("person", subject))
        body = {"subject": subject, "limit": limit}
        if name:
            body["name"] = name
        self._call("PUT", "/api/limits/people", body)

    def delete_person(self, subject: str) -> None:
        self._touched.append(("person", subject))
        self._call("DELETE", "/api/limits/people?" + _query("subject", subject))

    def delete_group(self, group: str) -> None:
        self._touched.append(("group", group))
        self._call("DELETE", "/api/limits/groups?" + _query("group", group))

    def delete_default(self) -> None:
        self._touched.append(("default", ""))
        self._call("DELETE", "/api/limits/default")

    def track(self, kind: str, key: str = "") -> None:
        """Count a limit as this client's to restore although someone else is about to write it ("default", "group" or "person")."""
        self._touched.append((kind, key))

    def snapshot(self) -> None:
        """Remember the limits as they are, for restore()."""
        self._before = self.list()

    def restore(self) -> None:
        """Put every limit this client wrote or deleted back as the snapshot had it: removed if it had none."""
        if self._before is None:
            raise RuntimeError("restore() without a snapshot()")
        before = self._before
        groups = {g["group"]: g["limit"] for g in before.get("groups") or []}
        people = {p["subject"]: p for p in before.get("people") or []}
        for kind, key in dict.fromkeys(self._touched):
            if kind == "default":
                if before.get("default") is None:
                    self._call("DELETE", "/api/limits/default")
                else:
                    self._call("PUT", "/api/limits/default", {"limit": before["default"]["limit"]})
            elif kind == "group":
                if key in groups:
                    self._call("PUT", "/api/limits/groups", {"group": key, "limit": groups[key]})
                else:
                    self._call("DELETE", "/api/limits/groups?" + _query("group", key))
            elif kind == "person":
                if key in people:
                    kept = people[key]
                    self._call("PUT", "/api/limits/people",
                               {"subject": key, "limit": kept["limit"], "name": kept.get("username") or ""})
                else:
                    self._call("DELETE", "/api/limits/people?" + _query("subject", key))
        self._touched.clear()


def _query(key: str, value: str) -> str:
    from urllib.parse import urlencode

    return urlencode({key: value})


def trusted_entry(claims: Mapping) -> dict:
    """The auth.trustedClients entry that matches a token with these claims: its azp and one of its audiences."""
    client_id = claims.get("azp")
    if not isinstance(client_id, str) or not client_id:
        raise ValueError("the token has no azp claim, so no trusted client can match it")
    aud = claims.get("aud")
    audiences = [aud] if isinstance(aud, str) else [a for a in (aud or []) if isinstance(a, str)]
    audiences = [a for a in audiences if a]
    if not audiences:
        raise ValueError("the token has no aud claim, so no trusted client can match it")
    return {"clientId": client_id, "audience": audiences[0]}
