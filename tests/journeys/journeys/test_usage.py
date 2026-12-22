"""F10 (usage is recorded per user and team) and F14 (usage records cannot be forged).

F10 ports dev/usage-e2e.sh:267-345: two scratch users, each in its own
scratch team group (scratch_team), send traffic through both endpoints (streams among it), every send
is asserted 200 but a stream the client cancels, and then, within a bounded
wait, each user and each team must gain at least as many requests as were
sent (test_usage_requests_per_user_and_team) and some tokens
(test_usage_tokens_per_user_and_team). The two tests share one round of
traffic (f10_traffic).
As in the script (usage-e2e.sh:267-283,290), what was sent counts each
warm-up's final 200 and the cancelled stream. "At least": a warm-up's
rejected attempts may be metered too.

F10 also covers how people reach recorded usage on nebari, where the usage
pages are part of the web app: the app's address serves the usage API under
/api/v1/, passed on by the key-manager with the token of the person signed
in to the app (test_usage_api_at_the_app_*), and a page request at the
console's own address is redirected to the app (test_console_page_redirects_to_the_app).

F17 (agent tags) is at the end of the file.

F14 ports dev/usage-forgery-check.sh. Each case sends every forged identity
header and its own x-request-id to a model only that test uses, then reads
the gateway's access log for that model. The record of the one request is
the one whose request_id is new since before the request; the warm-up's
records are all in the log before that snapshot is taken, because the test
counts every answer it got and waits for as many records (Envoy writes the
log with up to a 10 s delay). Every request carries x-ai-eg-model, so even a
request rejected before the AI Gateway reads its body is logged under the
model (usage-forgery-check.sh:120-121).

No API key or token is an argument of a function that can raise: they stay
in zero-argument closures, as in test_access.py.
"""

import base64
import json
import time
import uuid
from collections.abc import Callable
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path
from types import SimpleNamespace
from urllib.parse import urlencode, urlsplit

import pytest
import requests
from kubernetes import client
from nebari_journeys import constants

from llm_journeys import checker, gateway, limits, usage
from llm_journeys.tokens import BrowserLogin

CONVERGE_TIMEOUT = 240  # see test_models.CONVERGE_TIMEOUT
USAGE_TIMEOUT = 240  # collector, OpenMeter's Kafka and sink, ClickHouse (usage-e2e.sh waited 180 s)
CUSTOMER_TIMEOUT = 120
LOG_TIMEOUT = 60  # Envoy flushes the access log at least every 10 s
POLL = 3.0

INVALID_API_KEY = "sk-not-a-key"  # usage-forgery-check.sh:253
INVALID_TOKEN = "eyJhbGciOiJSUzI1NiJ9.e30.invalid"  # usage-forgery-check.sh:256
MODEL_HEADER = "x-ai-eg-model"
ABSENT = (None, "-", "")
IDENTITY_FIELDS = ("client_id", "auth_user", "auth_subject", "auth_groups")
LARGE_HTTP2 = 48 * 1024  # usage-forgery-check.sh:304: over Envoy's 32 KiB default buffer
LARGE_HTTP1 = 1024 * 1024
# usage-e2e.sh:290 gives up on its stream after 1 s in all (curl --max-time 1);
# this reads for 0.5 s after the headers, well inside the mock's 1.8 s stream
# (dev/mock-vllm/server.py: six words, 0.3 s apart).
CANCEL_AFTER = 0.5


def _served(model: dict) -> str:
    return model["spec"]["model"]["name"]


def _sender(endpoint, served: str, bearer: Callable[[], str], **options) -> Callable[[], int]:
    return lambda: gateway.chat(endpoint, served, bearer(), **options)


def _converged(send: Callable[[], int], description: str) -> None:
    gateway.wait_for_status(send, 200, timeout=CONVERGE_TIMEOUT, description=description)


def _minute(when: datetime) -> datetime:
    """Down to the minute: OpenMeter aggregates per minute, so a `from` inside a minute could drop its events."""
    return when.replace(second=0, microsecond=0)


# --- F10 ------------------------------------------------------------------------


@dataclass(frozen=True)
class F10Traffic:
    """What F10 sent: from when, and how many requests per (by, key), each user and each team."""

    since: datetime
    want: dict[tuple[str, str], int]


@pytest.fixture(scope="module")
def _f10_sent() -> dict:
    """Holds the module's one F10Traffic once a test has sent it."""
    return {}


@pytest.fixture
def f10_traffic(_f10_sent, target, scratch_team, scratch_model, scratch_user, user_token, api_key) -> F10Traffic:
    """The F10 traffic, sent once per module: the first F10 test to run sends it, the other reads the same usage.

    Usage is read by user and team name, which outlive the scratch users,
    groups, keys and model the first test removes at its teardown. Traffic
    that failed to send is not kept, so the next test sends its own.
    """
    if "traffic" not in _f10_sent:
        _f10_sent["traffic"] = _send_f10_traffic(target, scratch_team, scratch_model, scratch_user, user_token,
                                                 api_key)
    return _f10_sent["traffic"]


def _send_f10_traffic(target, scratch_team, scratch_model, scratch_user, user_token, api_key) -> F10Traffic:
    since = _minute(datetime.now(UTC))
    model = scratch_model(public=False, groups=[target.llm_group])
    name, served = model["metadata"]["name"], _served(model)
    # Teams are the groups named team-* (charts/nebari-llm-serving/files/usage-collector.yaml:144-145);
    # scratch ones, so neither profile needs team groups in its realm.
    teams = (scratch_team(), scratch_team())
    alice = scratch_user(groups=[target.llm_group, teams[0]])
    bob = scratch_user(groups=[target.llm_group, teams[1]])
    people = {alice[0]: teams[0], bob[0]: teams[1]}

    alice_key_1 = api_key(name, user=alice, description="journey F10 notebook")
    alice_key_2 = api_key(name, user=alice, description="journey F10 batch job")
    bob_key = api_key(name, user=bob, description="journey F10 app")

    def external(key, **options):
        return _sender(target.external, served, lambda: key.secret, **options)

    def internal(user, **options):
        return _sender(target.internal, served, lambda: user_token(*user), **options)

    # usage-e2e.sh:267-283: each warm-up's final 200 is one metered request of
    # its sender; wait_for_status returns on the first 200, so one per sender.
    sent = dict.fromkeys(people, 0)
    for person, who, send in ((alice[0], "alice's first key", external(alice_key_1)),
                              (alice[0], "alice's second key", external(alice_key_2)),
                              (bob[0], "bob's key", external(bob_key)),
                              (alice[0], "alice's login", internal(alice)),
                              (bob[0], "bob's login", internal(bob))):
        _converged(send, f"{who} on {'the internal' if 'login' in who else 'the external'} endpoint")
        sent[person] += 1

    # usage-e2e.sh:286-289,291-292, with a stream and an internal call for each
    # person; the script's cancelled stream (:290) follows.
    traffic = (
        [(alice[0], "alice key 1", external(alice_key_1))] * 3
        + [(alice[0], "alice key 2", external(alice_key_2))] * 2
        + [(alice[0], "alice key 2 stream", external(alice_key_2, stream=True))]
        + [(alice[0], "alice internal", internal(alice))]
        + [(bob[0], "bob key", external(bob_key))] * 4
        + [(bob[0], "bob key stream", external(bob_key, stream=True))]
        + [(bob[0], "bob internal", internal(bob))]
    )
    for person, what, send in traffic:
        status = send()
        assert status == 200, what
        sent[person] += 1

    # usage-e2e.sh:290: alice's stream cancelled by the client, counted and
    # its status not checked, as in the script. The gateway still logs the
    # request when the client goes away, and the collector meters it as a
    # request with no tokens (charts/nebari-llm-serving/files/
    # usage-collector_benthos_test.yaml:126).
    external(alice_key_1, stream=True, cancel_after=CANCEL_AFTER)()
    sent[alice[0]] += 1

    want = {("user", person): count for person, count in sent.items()}
    for person, team in people.items():
        want[("team", team)] = want.get(("team", team), 0) + sent[person]

    return F10Traffic(since, want)


def _wait_for_usage(usage_source, traffic: F10Traffic, enough: Callable[[usage.Usage, int], bool]) -> dict:
    """usage per (by, key) once every key is `enough` for what was sent, or after USAGE_TIMEOUT."""

    def read() -> dict:
        return {(by, key): usage_source.usage(by=by, key=key, since=traffic.since) for by, key in traffic.want}

    deadline = time.monotonic() + USAGE_TIMEOUT
    got = read()
    while not all(enough(got[k], n) for k, n in traffic.want.items()):
        if time.monotonic() >= deadline:
            break
        time.sleep(POLL)
        got = read()
    return got


@pytest.mark.feature("F10")
@pytest.mark.integration
@pytest.mark.journey
def test_usage_requests_per_user_and_team(f10_traffic, usage_source):
    got = _wait_for_usage(usage_source, f10_traffic, lambda found, sent: found.requests >= sent)
    short = {f"{by} {key}": f"{got[(by, key)]} (sent {n})" for (by, key), n in f10_traffic.want.items()
             if got[(by, key)].requests < n}
    assert not short, f"requests since {f10_traffic.since.isoformat()} after {USAGE_TIMEOUT} s"


@pytest.mark.feature("F10")
@pytest.mark.integration
@pytest.mark.journey
def test_usage_tokens_per_user_and_team(f10_traffic, usage_source):
    got = _wait_for_usage(usage_source, f10_traffic, lambda found, sent: found.tokens > 0)
    short = {f"{by} {key}": f"{got[(by, key)]} (sent {n})" for (by, key), n in f10_traffic.want.items()
             if got[(by, key)].tokens <= 0}
    assert not short, f"no tokens since {f10_traffic.since.isoformat()} after {USAGE_TIMEOUT} s"


@pytest.mark.feature("F10")
@pytest.mark.integration
def test_customer_synced(target, scratch_model, scratch_user, api_key, usage_source):
    # Integration only (user decision 2026-11-27): ConsoleUsage has no customers view.
    assert isinstance(usage_source, usage.OpenMeterUsage), f"target {target.name}: no OpenMeter customers to read"
    model = scratch_model()
    user = scratch_user(groups=[target.llm_group])
    api_key(model["metadata"]["name"], user=user, description="journey F10 customer sync")

    deadline = time.monotonic() + CUSTOMER_TIMEOUT
    while not (found := usage_source.has_customer(user[0])) and time.monotonic() < deadline:
        time.sleep(POLL)
    assert found, f"no OpenMeter customer named {user[0]} {CUSTOMER_TIMEOUT} s after the key was minted"


# The usage API's spend view, as the app's Spend page asks for it.
APP_USAGE_PATH = f"{usage.CONSOLE_API}/spend?" + urlencode({"range": usage.CONSOLE_RANGES[0][0], "by": "person"})
REQUEST_TIMEOUT = 30


def _app_usage_status(target, bearer: Callable[[], str] | None) -> int:
    """The status of the usage API at the web app's address, with the bearer's token or with none."""
    headers = {"Authorization": f"Bearer {bearer()}"} if bearer is not None else {}
    response = requests.get(
        f"{target.ui.base_url}{APP_USAGE_PATH}", headers=headers, verify=target.ui.verify, timeout=REQUEST_TIMEOUT
    )
    return response.status_code


@pytest.mark.feature("F10")
@pytest.mark.journey
def test_usage_api_at_the_app_for_a_usage_admin(target, scratch_user, user_token):
    """A member of the usage admin group reads usage at the app's address with the app's own token."""
    admin = scratch_user(groups=[target.usage_admin_group])
    status = _app_usage_status(target, lambda: user_token(*admin))
    assert status == 200, f"GET {APP_USAGE_PATH} at the app as a member of {target.usage_admin_group}: HTTP {status}"


@pytest.mark.feature("F10")
@pytest.mark.journey
def test_usage_api_at_the_app_refuses_others(target, scratch_user, user_token):
    """Someone outside the usage admin group gets 403, and a request with no token 401."""
    outsider = scratch_user(groups=[target.llm_group])
    status = _app_usage_status(target, lambda: user_token(*outsider))
    assert status == 403, f"GET {APP_USAGE_PATH} at the app outside {target.usage_admin_group}: HTTP {status}"
    status = _app_usage_status(target, None)
    assert status == 401, f"GET {APP_USAGE_PATH} at the app with no token: HTTP {status}"


@pytest.mark.feature("F10")
@pytest.mark.journey
def test_console_page_redirects_to_the_app(target, request, scratch_user, login_retries):
    """A page at the console's own address goes to the same page under the app's /usage, query kept."""
    username, password = scratch_user(groups=[target.usage_admin_group])
    console, app = target.usage_console.base_url, target.ui.base_url
    login = BrowserLogin(target.ui, lambda: request.getfixturevalue("new_login_context")(), retries=login_retries)
    try:
        # Signed in at the console's API first: the gateway asks for sign-in before the console answers.
        context = login.context(f"{console}{usage.CONSOLE_SIGN_IN_PATH}", username, password)
        page = context.new_page()
        # "commit": the answer to the redirected request, before the app's own sign-in runs.
        response = page.goto(f"{console}/traffic?range=7d", wait_until="commit")
        assert response is not None, "the console's /traffic gave no response"
        assert response.url == f"{app}/usage/traffic?range=7d", f"the console's /traffic ended at {response.url}"
    finally:
        login.close()


# --- F14 ------------------------------------------------------------------------


class _Counted:
    """A sender that counts the HTTP answers it got: each one is one access-log record."""

    def __init__(self, send: Callable[[], int]):
        self._send = send
        self.answered = 0

    def __call__(self) -> int:
        status = self._send()
        self.answered += 1
        return status


def _records(target, served: str, *, at_least: int, description: str) -> list[dict]:
    """The model's access-log records, once there are at least `at_least` of them (bounded)."""
    deadline = time.monotonic() + LOG_TIMEOUT
    while True:
        found = usage.access_log_records(target, served)
        if len(found) >= at_least:
            return found
        if time.monotonic() >= deadline:
            raise TimeoutError(f"{description}: {len(found)} access-log records for {served} after "
                               f"{LOG_TIMEOUT} s, want at least {at_least}")
        time.sleep(1)


def _groups(value) -> list[str]:
    """auth_groups as recorded: base64 JSON of the token's groups, or a comma-separated list."""
    if value in ABSENT:
        return []
    if isinstance(value, list):
        return [str(g) for g in value]
    try:
        decoded = json.loads(base64.b64decode(value, validate=True))
        if isinstance(decoded, list):
            return [str(g) for g in decoded]
    except ValueError:
        pass
    return [g.strip() for g in str(value).split(",")]


def _claims(token: Callable[[], str]) -> dict:
    """The access token's payload claims (not verified: the gateway did that)."""
    payload = token().split(".")[1]
    return json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))


class Forgery:
    """One F14 case: a model of its own, its warm-up, and the forged headers it sends."""

    def __init__(self, target, model: dict):
        self.target = target
        self.served = _served(model)
        self.name = model["metadata"]["name"]
        run = uuid.uuid4().hex[:8]
        self.request_id = f"journey-forged-{run}"
        self.forged_group = f"team-forged-{run}"
        self.forged = [
            ("x-llm-client-id", f"user-forged-{run}"),
            ("x-auth-subject", f"sub-forged-{run}"),
            ("x-auth-user", f"user-forged-{run}"),
            ("x-auth-groups", self.forged_group),
            ("x-request-id", self.request_id),
        ]
        self.answered = 0
        self.before: set[str] = set()

    def warm_up(self, endpoint, bearer: Callable[[], str], description: str) -> None:
        """Wait for 200 on the model, then snapshot its records once every warm-up answer is logged."""
        send = _Counted(_sender(endpoint, self.served, bearer, extra_headers=[(MODEL_HEADER, self.served)]))
        _converged(send, description)
        self.answered += send.answered
        found = _records(self.target, self.served, at_least=self.answered, description=f"{description} (warm-up)")
        self.before = {r.get("request_id") for r in found}

    def headers(self) -> list[tuple[str, str]]:
        return [(MODEL_HEADER, self.served), *self.forged]

    def send(self, endpoint, bearer: Callable[[], str], **options) -> int:
        status = gateway.chat(endpoint, self.served, bearer(), extra_headers=self.headers(), **options)
        self.answered += 1
        return status

    def record(self, description: str) -> dict:
        """The one record that is new since the warm-up snapshot."""
        found = _records(self.target, self.served, at_least=self.answered, description=description)
        new = [r for r in found if r.get("request_id") not in self.before]
        assert len(new) == 1, f"{description}: {len(new)} new access-log records for {self.served}, want 1: {new}"
        return new[0]

    def check(self, entry: dict, status: int, *, client_id=None, user=None, subject=None, groups=None) -> None:
        """The record's status, request id and identity; None means the field must be absent."""
        problems = []
        if str(entry.get("response_code")) != str(status):
            problems.append(f"response_code {entry.get('response_code')!r}, want {status}")
        if entry.get("request_id") in (self.request_id, *ABSENT):
            problems.append(f"request_id {entry.get('request_id')!r}: not one the gateway made")
        want = {"client_id": client_id, "auth_user": user, "auth_subject": subject}
        for field, value in want.items():
            got = entry.get(field)
            if value is None and got not in ABSENT:
                problems.append(f"{field} {got!r}, want absent")
            elif value is not None and got != value:
                problems.append(f"{field} {got!r}, want {value!r}")
        recorded = _groups(entry.get("auth_groups"))
        if self.forged_group in recorded:
            problems.append(f"auth_groups {entry.get('auth_groups')!r} holds the forged group")
        if groups is None and recorded:
            problems.append(f"auth_groups {entry.get('auth_groups')!r}, want absent")
        elif groups is not None and sorted(recorded) != sorted(groups):
            problems.append(f"auth_groups {recorded}, want the token's {sorted(groups)}")
        fields = {k: entry.get(k) for k in ("response_code", "response_code_details", "request_id", *IDENTITY_FIELDS)}
        assert not problems, f"{problems} in {fields}"


@pytest.fixture
def forgery(target, scratch_model):
    """factory() -> a Forgery on a new group-restricted model only this test uses."""
    return lambda: Forgery(target, scratch_model(public=False, groups=[target.llm_group]))


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_forged_headers_invalid_api_key(target, forgery, api_key):
    case = forgery()
    key = api_key(case.name)
    case.warm_up(target.external, lambda: key.secret, "a valid key on the external endpoint (control)")

    status = case.send(target.external, lambda: INVALID_API_KEY)
    assert status == 401, "an invalid API key with forged headers"
    case.check(case.record("an invalid API key"), 401)


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_forged_headers_invalid_token(target, forgery, scratch_user, user_token):
    case = forgery()
    member = scratch_user(groups=[target.llm_group])
    case.warm_up(target.internal, lambda: user_token(*member), "a member's token on the internal endpoint (control)")

    status = case.send(target.internal, lambda: INVALID_TOKEN)
    assert status == 401, "an invalid token with forged headers"
    case.check(case.record("an invalid token"), 401)


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_forged_headers_token_without_groups(target, forgery, scratch_user, user_token):
    case = forgery()
    member = scratch_user(groups=[target.llm_group])
    loner = scratch_user()  # in no group
    case.warm_up(target.internal, lambda: user_token(*member), "a member's token on the internal endpoint (control)")

    claims = _claims(lambda: user_token(*loner))
    status = case.send(target.internal, lambda: user_token(*loner))
    # The model admits only target.llm_group, so this is a denial; usage-forgery-check.sh:260-261
    # asserts no status here, only that the record holds the token's identity.
    case.check(case.record("a token without groups"), status, user=loner[0], subject=claims["sub"],
               groups=claims.get("groups") or None)


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_forged_headers_token_with_groups(target, forgery, scratch_user, user_token):
    case = forgery()
    member = scratch_user(groups=[target.llm_group])
    case.warm_up(target.internal, lambda: user_token(*member), "a member's token on the internal endpoint (control)")

    claims = _claims(lambda: user_token(*member))
    assert claims.get("groups"), "the member's token carries no groups claim"
    status = case.send(target.internal, lambda: user_token(*member))
    assert status == 200, "a member's token with forged headers"
    case.check(case.record("a token with groups"), 200, user=member[0], subject=claims["sub"],
               groups=claims["groups"])


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_forged_headers_valid_api_key(target, forgery, api_key):
    case = forgery()
    key = api_key(case.name)
    case.warm_up(target.external, lambda: key.secret, "a valid key on the external endpoint (control)")

    status = case.send(target.external, lambda: key.secret)
    assert status == 200, "a valid API key with forged headers"
    case.check(case.record("a valid API key"), 200, client_id=key.client_id)


def _gateway_service(target, gateway_name: str) -> str:
    """The in-cluster DNS name of the Service Envoy Gateway made for `gateway_name`."""
    services = target.cluster.core.list_namespaced_service(
        namespace=usage.GATEWAY_NAMESPACE, label_selector=f"{usage.GATEWAY_LABEL}={gateway_name}"
    ).items
    assert len(services) == 1, f"{len(services)} Services for Gateway {gateway_name} in {usage.GATEWAY_NAMESPACE}"
    return f"{services[0].metadata.name}.{usage.GATEWAY_NAMESPACE}.svc"


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_forged_headers_invalid_api_key_from_pod(target, forgery, api_key, probe_pod):
    # An in-cluster caller: Envoy may treat a pod address as internal and keep
    # its x-request-id (usage-forgery-check.sh:272-291). The probe verifies the
    # gateway's certificate against the external endpoint's CA.
    case = forgery()
    key = api_key(case.name)
    case.warm_up(target.external, lambda: key.secret, "a valid key on the external endpoint (control)")
    verify = target.external.verify
    pod = probe_pod(ca_pem=Path(verify).read_text() if isinstance(verify, str) else None)
    host = urlsplit(target.external.base_url).hostname
    body = json.dumps({"model": case.served, "messages": [{"role": "user", "content": "hello"}]})

    status = usage.status_from_pod(
        target, pod, f"https://{host}{gateway.CHAT_PATH}", method="POST", timeout=20, body=body,
        headers=[("Authorization", f"Bearer {INVALID_API_KEY}"), ("Content-Type", "application/json"),
                 *case.headers()],
        connect=_gateway_service(target, constants.GATEWAY_NAME),
    )
    case.answered += 1
    assert status == 401, "an invalid API key with forged headers, from a pod"
    case.check(case.record("an invalid API key from a pod"), 401)


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_large_body_http2(target, forgery, api_key):
    case = forgery()
    key = api_key(case.name)
    case.warm_up(target.external, lambda: key.secret, "a valid key on the external endpoint (control)")

    status = case.send(target.external, lambda: key.secret, body_bytes=LARGE_HTTP2, http2=True)
    assert status == 200, f"a {LARGE_HTTP2}-byte body over HTTP/2"
    case.check(case.record("a large body over HTTP/2"), 200, client_id=key.client_id)


@pytest.mark.feature("F14")
@pytest.mark.integration
@pytest.mark.journey
def test_large_body_http1(target, forgery, api_key):
    case = forgery()
    key = api_key(case.name)
    case.warm_up(target.external, lambda: key.secret, "a valid key on the external endpoint (control)")

    status = case.send(target.external, lambda: key.secret, body_bytes=LARGE_HTTP1)
    assert status == 200, f"a {LARGE_HTTP1}-byte body over HTTP/1.1"
    case.check(case.record("a large body over HTTP/1.1"), 200, client_id=key.client_id)


# --- F17 ------------------------------------------------------------------------
#
# Usage events carry surface, agent and instance only for a token request from a
# trusted client (charts/nebari-llm-serving/files/usage-collector.yaml:36-43), and
# subject always. kind-dev has one client, the password-grant one: each case sets
# the collector's LLM_TRUSTED_CLIENTS to say whether that client (its azp and an
# audience of its token) is trusted, and the previous value is put back
# (llm_journeys.checker.env_changed; the profile's own trusts that client). Events are
# read from OpenMeter by subject, surface, agent and instance; every case tags
# its calls with an instance of its own, so a row is its row. A case that must
# see nothing sends a trusted control call after the forged one, and looks only
# once the control's row has landed: the pipeline is one queue, so the forged
# call's event, sent first, has landed too if it ever will.

TAG_SURFACE, TAG_AGENT, TAG_INSTANCE = "x-llm-usage-surface", "x-llm-usage-agent", "x-llm-usage-instance"
TAG_TIMEOUT = USAGE_TIMEOUT


def _tags(surface: str, agent: str, instance: str) -> list[tuple[str, str]]:
    return [(TAG_SURFACE, surface), (TAG_AGENT, agent), (TAG_INSTANCE, instance)]


def _instance() -> str:
    return f"journey-{uuid.uuid4().hex[:10]}"


def _tag_source(usage_source) -> usage.OpenMeterUsage:
    assert isinstance(usage_source, usage.OpenMeterUsage), "F17 reads OpenMeter's events: an integration-tier test"
    return usage_source


def _wait_for_row(source: usage.OpenMeterUsage, since: datetime, match: Callable[[usage.TagRow], bool], description: str):
    deadline = time.monotonic() + TAG_TIMEOUT
    while True:
        rows = source.tag_rows(since)
        found = [r for r in rows if match(r)]
        if found:
            return found
        if time.monotonic() >= deadline:
            raise TimeoutError(f"{description}: no such row in OpenMeter after {TAG_TIMEOUT} s; rows for the subject: "
                               f"{[r for r in rows][:20]}")
        time.sleep(POLL)


@pytest.fixture
def tagging(target, scratch_model, scratch_user, user_token, api_key, usage_source):
    """A member with a token and a key, a model of their own, and the senders of tagged calls; calls are 200 first."""
    source = _tag_source(usage_source)
    model = scratch_model(public=False, groups=[target.llm_group])
    served = _served(model)
    member = scratch_user(groups=[target.llm_group])
    key = api_key(model["metadata"]["name"], user=member, description="journey F17")
    sub = _claims(lambda: user_token(*member))["sub"]
    since = _minute(datetime.now(UTC))

    def internal(tags=()):
        return lambda: gateway.chat(target.internal, served, user_token(*member), extra_headers=list(tags))

    def external(tags=()):
        return lambda: gateway.chat(target.external, served, key.secret, extra_headers=list(tags))

    _converged(internal(), "the member's token on the internal endpoint")
    _converged(external(), "the member's key on the external endpoint")
    return SimpleNamespace(source=source, since=since, sub=sub, claims=_claims(lambda: user_token(*member)),
                           internal=internal, external=external)


@pytest.fixture
def collector_trusts(target, tagging):
    """factory(entries) -> context manager: LLM_TRUSTED_CLIENTS on the usage collector is `entries`, then put back.

    The profile's own value trusts the dev realm's client (dev/integration-up.sh), so
    each case says what it trusts instead of relying on that.
    """
    apps = client.AppsV1Api(target.cluster.core.api_client)
    deployment = checker.named(apps, target.namespace, checker.COLLECTOR_SUFFIX)
    return lambda entries: checker.env_changed(apps, target.namespace, deployment.metadata.name, checker.COLLECTOR_CONTAINER,
                                               {"LLM_TRUSTED_CLIENTS": json.dumps(entries)})


@pytest.mark.feature("F17")
@pytest.mark.integration
def test_trusted_client_tags_land_in_the_event(tagging, collector_trusts):
    instance, bad = _instance(), "bad instance!"
    # Read inside the block: the events must land while the collector still trusts the client.
    with collector_trusts([limits.trusted_entry(tagging.claims)]):
        assert tagging.internal(_tags("app", "pi", instance))() == 200
        # A value outside [A-Za-z0-9._:/-] is dropped on its own: the other tags and the event stay.
        assert tagging.internal(_tags("chat", "pi", bad))() == 200
        [row] = _wait_for_row(tagging.source, tagging.since, lambda r: r.instance == instance,
                              "the trusted client's tags")
        assert (row.subject, row.surface, row.agent) == (tagging.sub, "app", "pi")
        [dropped] = _wait_for_row(tagging.source, tagging.since,
                                  lambda r: r.subject == tagging.sub and r.surface == "chat" and r.agent == "pi",
                                  "a call with one bad tag value")
        assert dropped.instance == "", f"the bad instance value was kept: {dropped}"
        assert not [r for r in tagging.source.tag_rows(tagging.since) if r.instance == bad]


def _untagged(rows: list[usage.TagRow], sub: str) -> int:
    return sum(r.value for r in rows if r.subject == sub and (r.surface, r.agent, r.instance) == ("", "", ""))


def _settled_untagged(tagging, quiet: float = 12.0) -> int:
    """The member's untagged event count once it has held still for `quiet` seconds (and is at least the 2 warm-ups)."""
    deadline = time.monotonic() + TAG_TIMEOUT
    last, since = None, time.monotonic()
    while True:
        count = _untagged(tagging.source.tag_rows(tagging.since), tagging.sub)
        if count != last:
            last, since = count, time.monotonic()
        elif count >= 2 and time.monotonic() - since >= quiet:
            return count
        assert time.monotonic() < deadline, f"the warm-up's events never settled: {count}"
        time.sleep(POLL)


@pytest.mark.feature("F17")
@pytest.mark.integration
def test_forged_tags_from_an_untrusted_client_are_dropped(tagging, collector_trusts):
    forged, control = _instance(), _instance()
    # No client is trusted: the member's token tags are as good as a stranger's. Tags on an
    # API-key request are never read either, whoever the key's owner is. The two forged calls
    # are billed to the member with no tags, so the untagged count rises by exactly 2 over what
    # the warm-up left (counted once it has stopped changing).
    before = _settled_untagged(tagging)
    with collector_trusts([]):
        assert tagging.internal(_tags("job", "forged-agent", forged))() == 200
        assert tagging.external(_tags("job", "forged-agent", forged))() == 200
        # Leave the block only once the events have landed, so the collector still distrusts the
        # client when it handles them.
        deadline = time.monotonic() + TAG_TIMEOUT
        while _untagged(tagging.source.tag_rows(tagging.since), tagging.sub) < before + 2:
            assert time.monotonic() < deadline, "the forged calls' untagged events never landed"
            time.sleep(POLL)
    with collector_trusts([limits.trusted_entry(tagging.claims)]):
        assert tagging.internal(_tags("app", "pi", control))() == 200
        rows = _wait_for_row(tagging.source, tagging.since, lambda r: r.instance == control,
                             "the trusted control call")
    assert rows[0].subject == tagging.sub

    seen = tagging.source.tag_rows(tagging.since)
    kept = [r for r in seen if r.instance == forged or r.agent == "forged-agent"]
    assert not kept, f"forged tags reached an event: {kept}"
    assert _untagged(seen, tagging.sub) >= before + 2
