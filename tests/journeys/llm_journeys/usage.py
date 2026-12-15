"""Usage verbs: recorded usage (F10), network isolation from a pod (F12), and the gateway's access log (F14).

UsageSource is how F10 reads recorded usage, so one test body runs on both
targets (Q65): OpenMeterUsage reads OpenMeter's API through the target's
port-forward on kind-dev; ConsoleUsage reads the usage console's API through
a logged-in browser context on nebari (Q53).

reachable_from_pod returns False only for a connect timeout or a refused
connection. A DNS failure, a failed exec, a missing pod or any other error
raises ProbeError, so a broken probe can never read as "isolated" (Q67).
status_from_pod is the positive control's side: it returns the HTTP status
and raises ProbeError on anything that is not an HTTP answer.

No real API key, token or password passes through this module: OpenMeter's
API has no authentication on the pack's install, and the console is read with
the browser context's own cookies. status_from_pod's headers go on the
kubectl command line, so callers send only a deliberately invalid credential
there (F14 sends a constant invalid API key).
"""

import json
import logging
import subprocess
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from typing import Literal, Protocol, runtime_checkable
from urllib.parse import urlencode, urlsplit

import requests
from kubernetes.client.rest import ApiException
from nebari_journeys import constants
from playwright.sync_api import Error as PlaywrightError

from llm_journeys.navigation import CHROME_ERROR, RetryFailed, TransientNavigation, _bare, transient, with_one_retry
from llm_journeys.target import NOT_FOUND, Endpoint, Target

log = logging.getLogger(__name__)

By = Literal["user", "team"]
DIMENSIONS = ("user", "team")

REQUEST_TIMEOUT = 30
EXEC_MARGIN = 60  # seconds kubectl exec may take beyond the probe's own timeout

# The meters the usage collector feeds (charts/nebari-llm-serving/charts/
# nebari-openmeter/templates/config.yaml:64,77): llm_requests counts one
# llm.request event per gateway request, llm_tokens sums $.tokens.
REQUESTS_METER = "llm_requests"
TOKENS_METER = "llm_tokens"
CUSTOMERS_PAGE_SIZE = 100
TAG_GROUPS = ("subject", "surface", "agent", "instance")  # TagRow's fields; the meters' groupBy keys

# The console's API (usage-console/server/internal/openmeter/server.go:36,
# tenant "demo" from cmd/openmeter-api/main.go:43) and its fixed ranges
# (spend.go:14-17), shortest first.
CONSOLE_API = "/api/v1/demo"
CONSOLE_RANGES = (
    ("15m", timedelta(minutes=15)),
    ("1h", timedelta(hours=1)),
    ("6h", timedelta(hours=6)),
    ("24h", timedelta(hours=24)),
    ("7d", timedelta(days=7)),
    ("30d", timedelta(days=30)),
)
# Where a browser signs in at the console's address: an API path. A page
# request there (such as /) is redirected to the web app, on another host.
CONSOLE_SIGN_IN_PATH = f"{CONSOLE_API}/session"
CONSOLE_CLOCK_MARGIN = timedelta(minutes=1)  # the console's clock may lag ours
CONSOLE_BY = {"user": "person", "team": "team"}  # spend.go:30-37: person groups by the event's user field

# Where the gateway pods log the access-log records (examples/usage-access-log.yaml
# writes a copy to /dev/stdout), by Envoy Gateway's owning-gateway label.
GATEWAY_NAMESPACE = constants.GATEWAY_NAMESPACE
GATEWAY_LABEL = "gateway.envoyproxy.io/owning-gateway-name"
ENVOY_CONTAINER = "envoy"
# How far back access_log_records reads each gateway pod's log: long enough
# for one test's own requests (model Ready, warm-up, the case itself), short
# enough not to read a long-lived gateway's whole log on every poll.
ACCESS_LOG_WINDOW = 900  # seconds

# A probe pod given a CA reads it from this variable (models.run_probe_pod).
PROBE_CA_ENV = "JOURNEY_PROBE_CA"

# Runs inside the probe pod (python:3.11-slim): resolves, connects, then
# makes one request, and prints one JSON verdict. It always exits 0 after a
# verdict, so a non-zero exit means the exec itself failed. TLS is verified
# against the system store plus the CA in JOURNEY_PROBE_CA, for the URL's
# host; never CERT_NONE. An optional third argument, JSON, gives the method,
# headers and body, and `connect`, an address to connect to instead of the
# URL's host (the Host header and the TLS name stay the URL's); without it
# the request is a plain GET.
PROBE_SCRIPT = r"""
import http.client, json, os, socket, ssl, sys, urllib.parse
url, timeout = sys.argv[1], float(sys.argv[2])
spec = json.loads(sys.argv[3]) if len(sys.argv) > 3 else {}
parts = urllib.parse.urlsplit(url)
host = parts.hostname
port = parts.port or (443 if parts.scheme == "https" else 80)
address = spec.get("connect") or host
def verdict(**v):
    print(json.dumps(v), flush=True)
    sys.exit(0)
try:
    socket.getaddrinfo(address, port, type=socket.SOCK_STREAM)
except socket.gaierror as e:
    verdict(result="dns", error=str(e))
try:
    sock = socket.create_connection((address, port), timeout=timeout)
except TimeoutError:
    verdict(result="timeout")
except ConnectionRefusedError:
    verdict(result="refused")
except OSError as e:
    verdict(result="error", error="connect: %s: %s" % (type(e).__name__, e))
try:
    if parts.scheme == "https":
        ctx = ssl.create_default_context()
        if os.environ.get("JOURNEY_PROBE_CA"):
            ctx.load_verify_locations(cadata=os.environ["JOURNEY_PROBE_CA"])
        sock = ctx.wrap_socket(sock, server_hostname=host)
    conn = http.client.HTTPConnection(host, port, timeout=timeout)
    conn.sock = sock
    body = spec.get("body")
    conn.request(spec.get("method", "GET"), (parts.path or "/") + ("?" + parts.query if parts.query else ""),
                 body=body.encode() if body is not None else None, headers=dict(spec.get("headers", [])))
    status = conn.getresponse().status
except Exception as e:
    verdict(result="error", error="after connecting: %s: %s" % (type(e).__name__, e))
verdict(result="http", status=status)
"""


class ProbeError(RuntimeError):
    """A probe could not decide reachability: DNS failure, failed exec, missing pod or another error."""


@dataclass(frozen=True)
class Usage:
    requests: int
    tokens: int


@runtime_checkable
class UsageSource(Protocol):  # how F10 reads recorded usage (Q65; plan P2)
    def usage(self, *, by: By, key: str, since: datetime) -> Usage: ...


def _check_by(by: str) -> None:
    if by not in DIMENSIONS:
        raise ValueError(f"usage by {by!r}: want one of {', '.join(DIMENSIONS)}")


def _check_since(since: datetime) -> None:
    if since.tzinfo is None:
        raise ValueError(f"since {since.isoformat()} has no timezone")


# --- reachability from a pod ---------------------------------------------------


def _pod_exists(target: Target, namespace: str, name: str) -> bool:
    try:
        target.cluster.core.read_namespaced_pod(name=name, namespace=namespace)
    except ApiException as error:
        if error.status == NOT_FOUND:
            return False
        raise
    return True


def _probe(target: Target, pod: tuple[str, str], url: str, timeout: float,
           spec: dict | None = None) -> tuple[dict, str]:
    """Run PROBE_SCRIPT in `pod`; (verdict, where). Raises ProbeError when the exec or the probe gave no verdict."""
    namespace, name = pod
    where = f"probe from pod {namespace}/{name} to {url}"
    argv = ["kubectl", "--context", target.kube_context, "-n", namespace, "exec", name, "--",
            "python", "-c", PROBE_SCRIPT, url, str(timeout)]
    if spec:
        argv.append(json.dumps(spec))
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=timeout + EXEC_MARGIN, check=False)
    except subprocess.TimeoutExpired:
        raise ProbeError(f"{where}: kubectl exec did not return in {timeout + EXEC_MARGIN:g}s") from None
    if done.returncode != 0:
        if not _pod_exists(target, namespace, name):
            raise ProbeError(f"{where}: pod {namespace}/{name} does not exist")
        raise ProbeError(f"{where}: kubectl exec failed with exit {done.returncode}: {done.stderr.strip()[-500:]}")
    try:
        verdict = json.loads(done.stdout.strip().splitlines()[-1])
        verdict["result"]
    except (IndexError, ValueError, KeyError, TypeError):
        raise ProbeError(f"{where}: the probe gave no verdict: {done.stdout.strip()[-500:]!r}") from None
    return verdict, where


def reachable_from_pod(target: Target, pod: tuple[str, str], url: str, *, timeout: float = 5) -> bool:
    """True when `url` gave an HTTP answer from inside `pod` (namespace, name); False on connect timeout or refusal.

    Anything else raises ProbeError: a DNS failure, a failed exec, a missing
    pod, a TLS failure or an error after the connection was made.
    """
    verdict, where = _probe(target, pod, url, timeout)
    result = verdict["result"]
    if result == "http":
        return True
    if result in ("timeout", "refused"):
        return False
    if result == "dns":
        raise ProbeError(f"{where}: DNS lookup failed: {verdict.get('error')}")
    raise ProbeError(f"{where}: {verdict.get('error') or result}")


def status_from_pod(
    target: Target,
    pod: tuple[str, str],
    url: str,
    *,
    timeout: float = 5,
    method: str = "GET",
    headers: Sequence[tuple[str, str]] = (),
    body: str | None = None,
    connect: str | None = None,
) -> int:
    """The HTTP status `url` answered from inside `pod`; a positive control's check (Q67).

    `connect` is an address to connect to instead of the URL's host; the
    Host header and the TLS name stay the URL's. Anything but an HTTP answer
    raises ProbeError, a connect timeout and a refusal included. Never pass
    a real credential in `headers`: they go on the kubectl command line.
    """
    spec = {"method": method, "headers": [list(h) for h in headers], "body": body, "connect": connect}
    verdict, where = _probe(target, pod, url, timeout, spec)
    result = verdict["result"]
    if result == "http":
        return int(verdict["status"])
    if result == "dns":
        raise ProbeError(f"{where}: DNS lookup failed: {verdict.get('error')}")
    raise ProbeError(f"{where}: no HTTP answer: {verdict.get('error') or result}")


# --- the gateway's access log --------------------------------------------------


def access_log_records(target: Target, request_marker: str, *, since_seconds: int = ACCESS_LOG_WINDOW) -> list[dict]:
    """The access-log records the gateway pods logged for model `request_marker` in the last `since_seconds`.

    A record matches when its `model` field (the x-ai-eg-model header, which
    the AI Gateway sets from the request body's model) equals the marker. The
    caller cannot choose any other recorded field (the identity headers are
    removed and request_id is generated), so a test that needs one request's
    record names a served model only it uses, and compares request_ids before
    and after its request. Records come from the envoy container of every
    pod of the external and internal gateways, in pod and log order.
    """
    gateways = sorted({constants.GATEWAY_NAME, target.internal_gateway_name})
    found = []
    pods = 0
    for gateway in gateways:
        listed = target.cluster.core.list_namespaced_pod(
            namespace=GATEWAY_NAMESPACE, label_selector=f"{GATEWAY_LABEL}={gateway}"
        )
        for pod in listed.items:
            pods += 1
            text = target.cluster.core.read_namespaced_pod_log(
                name=pod.metadata.name, namespace=GATEWAY_NAMESPACE, container=ENVOY_CONTAINER,
                since_seconds=since_seconds,
            )
            for line in text.splitlines():
                if not line.startswith("{"):
                    continue
                try:
                    entry = json.loads(line)
                except ValueError:
                    continue
                if isinstance(entry, dict) and entry.get("model") == request_marker:
                    found.append(entry)
    if not pods:
        raise RuntimeError(f"no gateway pods in {GATEWAY_NAMESPACE} for {', '.join(gateways)}: no access log to read")
    return found


# --- OpenMeter ------------------------------------------------------------------


def _rfc3339(when: datetime) -> str:
    return when.astimezone(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


class OpenMeterUsage:
    """UsageSource on kind-dev: OpenMeter's API through the target's port-forward (Q65).

    Reads the meters as dev/usage-e2e.sh did (lines 205-217): one query per
    meter grouped by the dimension, summed over the rows for `key`.
    """

    def __init__(self, openmeter: Endpoint) -> None:
        self._openmeter = openmeter

    def _get(self, path: str, params: dict) -> dict:
        url = f"{self._openmeter.base_url}{path}"
        try:
            response = requests.get(url, params=params, verify=self._openmeter.verify, timeout=REQUEST_TIMEOUT)
        except requests.RequestException as error:
            raise RuntimeError(f"OpenMeter GET {url} failed: {type(error).__name__}: {error}") from None
        if response.status_code != 200:
            raise RuntimeError(f"OpenMeter GET {url} returned HTTP {response.status_code}: {response.text[:300]}")
        try:
            return response.json()
        except ValueError:
            raise RuntimeError(f"OpenMeter GET {url} returned HTTP 200 without JSON") from None

    def _meter_total(self, slug: str, by: By, key: str, since: datetime) -> int:
        path = f"/api/v1/meters/{slug}/query"
        body = self._get(path, {"from": _rfc3339(since), "groupBy": by})
        rows = body.get("data") if isinstance(body, dict) else None
        if not isinstance(rows, list):
            raise RuntimeError(f"OpenMeter GET {self._openmeter.base_url}{path} returned no data list: {str(body)[:300]}")
        total = 0
        for row in rows:
            if not isinstance(row, dict) or not isinstance(row.get("value"), (int, float)):
                raise RuntimeError(f"OpenMeter GET {self._openmeter.base_url}{path} returned a row without a value: "
                                   f"{str(row)[:300]}")
            if (row.get("groupBy") or {}).get(by) == key:
                total += row["value"]
        return round(total)

    def usage(self, *, by: By, key: str, since: datetime) -> Usage:
        """Requests and tokens recorded since `since` for the user or team `key`."""
        _check_by(by)
        _check_since(since)
        return Usage(
            requests=self._meter_total(REQUESTS_METER, by, key, since),
            tokens=self._meter_total(TOKENS_METER, by, key, since),
        )

    def tag_rows(self, since: datetime) -> list[TagRow]:
        """Requests recorded since `since`, by the subject they were billed to and their surface, agent and instance."""
        _check_since(since)
        path = f"/api/v1/meters/{REQUESTS_METER}/query"
        return tag_rows(self._get(path, {"from": _rfc3339(since), "groupBy": list(TAG_GROUPS)}))

    def has_customer(self, user: str) -> bool:
        """True when OpenMeter has a customer named `user` (the key-manager's customer sync names them so)."""
        page = 1
        while True:
            body = self._get("/api/v1/customers", {"page": page, "pageSize": CUSTOMERS_PAGE_SIZE})
            items = body.get("items") or []
            if any(item.get("name") == user for item in items):
                return True
            size = body.get("pageSize") or CUSTOMERS_PAGE_SIZE
            if not items or page * size >= body.get("totalCount", 0):
                return False
            page += 1


@dataclass(frozen=True)
class TagRow:
    """One row of a meter query grouped by who the event was billed to and its three tags; "" is untagged."""

    subject: str
    surface: str
    agent: str
    instance: str
    value: int


def tag_rows(body) -> list[TagRow]:
    """The rows of an OpenMeter query grouped by subject, surface, agent and instance (null and absent are "").

    The subject is the row's own `subject` field; the other three are in `groupBy`.
    """
    rows = body.get("data") if isinstance(body, dict) else None
    if not isinstance(rows, list):
        raise RuntimeError(f"OpenMeter returned no data list: {str(body)[:300]}")
    found = []
    for row in rows:
        if not isinstance(row, dict) or not isinstance(row.get("value"), (int, float)) or isinstance(row.get("value"), bool):
            raise RuntimeError(f"OpenMeter returned a row without a value: {str(row)[:300]}")
        group = row.get("groupBy") or {}
        # OpenMeter answers the subject beside groupBy, not inside it (verified against v1.0.0-beta.234-nebari.1).
        found.append(TagRow(row.get("subject") or "", *(group.get(k) or "" for k in TAG_GROUPS[1:]), round(row["value"])))
    return found


# --- the usage console ------------------------------------------------------------


class ConsoleUsage:
    """UsageSource on nebari: the usage console's API, as a signed-in user sees it (Q53).

    Each read opens a page of `context` (a Playwright BrowserContext already
    signed in at the console), so it goes through Chromium with the
    context's cookies and certificate pins, and closes it again. The console
    answers per fixed range, so a read asks for the shortest range that
    covers `since`; its counts can include usage from before `since`.
    There is no has_customer: the console groups people by the event's user
    field and has no customers view.

    A page load that meets a transient network change (Q42) is run once more
    in a new page and recorded in `retries` ({username, url, time}, the URL
    without its query): the list given, or a new one. `username` is whose
    sign-in the context holds, for that record.
    """

    def __init__(
        self,
        console: Endpoint,
        context,
        *,
        clock: Callable[[], datetime] = lambda: datetime.now(UTC),
        username: str = "",
        retries: list[dict[str, str]] | None = None,
    ) -> None:
        self._console = console
        self._context = context
        self._clock = clock
        self._username = username
        self.retries: list[dict[str, str]] = [] if retries is None else retries

    def _range(self, since: datetime) -> str:
        span = self._clock() - since + CONSOLE_CLOCK_MARGIN
        for name, length in CONSOLE_RANGES:
            if span <= length:
                return name
        raise ValueError(f"since {since.isoformat()} is older than the console's longest range, 30d")

    def usage(self, *, by: By, key: str, since: datetime) -> Usage:
        """Requests and tokens in the console's spend view for the person or team `key`."""
        _check_by(by)
        _check_since(since)
        url = f"{self._console.base_url}{CONSOLE_API}/spend?" + urlencode(
            {"range": self._range(since), "by": CONSOLE_BY[by]}
        )
        try:
            rows = with_one_retry(
                lambda: self._attempt(url), username=self._username, url=url, retries=self.retries, now=self._clock
            )
        except RetryFailed as error:
            raise RuntimeError(f"console GET {_bare(url)} failed twice: first {error.first}; then {error.second}") from None
        for row in rows:
            if row.get("id") == key:
                return Usage(requests=int(row["requests"]), tokens=int(row["tokens"]))
        return Usage(requests=0, tokens=0)

    def _attempt(self, url: str) -> list[dict]:
        """One attempt of the page load in its own page; TransientNavigation when transient(...), else RuntimeError."""
        bare = _bare(url)
        page = None
        try:
            page = self._context.new_page()
            try:
                response = page.goto(url)
            except PlaywrightError as error:
                if transient(error, None):
                    raise TransientNavigation(f"{bare}: {str(error).splitlines()[0]}") from None
                raise
            if transient(None, page):
                raise TransientNavigation(f"{bare}: the page was left at {CHROME_ERROR}")
            if response is None:
                raise RuntimeError(f"console GET {bare} gave no response")
            if urlsplit(response.url).netloc != urlsplit(self._console.base_url).netloc:
                raise RuntimeError(f"console GET {bare} ended at {_bare(response.url)}: the context is not signed in")
            if response.status != 200:
                raise RuntimeError(f"console GET {bare} returned HTTP {response.status}")
            try:
                return response.json()["rows"]
            except (ValueError, KeyError, TypeError):
                raise RuntimeError(f"console GET {bare} returned no spend rows") from None
        finally:
            if page is not None:
                try:
                    page.close()
                except PlaywrightError as error:  # never replaces the result or the error above
                    log.warning("console GET %s: closing the page failed: %s", bare, str(error).splitlines()[0])
