"""Tests for llm_journeys.usage and the probe-pod verbs in llm_journeys.models. No cluster.

reachable_from_pod runs `kubectl exec`; here a fake kubectl on a PATH that
holds nothing else either prints a canned exec result or runs the command
after `--` on this host, so the in-pod probe script itself runs against
local sockets. OpenMeter is a local http.server; the console's browser
context is a fake object.
"""

import json
import shutil
import socket
import sys
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

import pytest
from kubernetes import client

from llm_journeys import models, usage
from llm_journeys.target import Endpoint
from tests_lib.fakes import FakeCore, FakeKeycloak, FakeObjects, fake_cluster, http_fake, make_target

SUITE = Path(__file__).resolve().parent.parent

NS = "llm-operator-system"
CONTEXT = "kind-llm-serving-test"
JOURNEY = {"nebari.dev/test-journey": "true"}

# --- reachable_from_pod -------------------------------------------------------

FAKE_KUBECTL = r"""#!{python}
# Fake kubectl: records its argv; prints FAKE_EXEC_RESULT ({{stdout, stderr,
# exit}}) when set, otherwise runs the command after `--` on this host.
import json, os, sys
with open(os.environ["FAKE_KUBECTL_LOG"], "a") as f:
    f.write(json.dumps(sys.argv[1:]) + "\n")
canned = os.environ.get("FAKE_EXEC_RESULT")
if canned:
    result = json.loads(canned)
    sys.stdout.write(result.get("stdout", ""))
    sys.stderr.write(result.get("stderr", ""))
    sys.exit(result.get("exit", 0))
command = sys.argv[sys.argv.index("--") + 1:]
os.execvp(command[0], command)
"""


@pytest.fixture
def fake_kubectl(tmp_path, monkeypatch):
    bindir = tmp_path / "bin"
    bindir.mkdir()
    kubectl = bindir / "kubectl"
    kubectl.write_text(FAKE_KUBECTL.format(python=sys.executable))
    kubectl.chmod(0o755)
    (bindir / "python").symlink_to(sys.executable)  # the probe runs `python` as the pod would
    logfile = tmp_path / "kubectl.log"
    logfile.touch()
    # Only the fake: a real kubectl must never be found.
    monkeypatch.setenv("PATH", str(bindir))
    monkeypatch.setenv("FAKE_KUBECTL_LOG", str(logfile))
    monkeypatch.delenv("FAKE_EXEC_RESULT", raising=False)
    return logfile


def canned(monkeypatch, *, stdout: str = "", stderr: str = "", exit: int = 0) -> None:
    monkeypatch.setenv("FAKE_EXEC_RESULT", json.dumps({"stdout": stdout, "stderr": stderr, "exit": exit}))


def probe(name: str = "journey-probe1", labels: dict | None = None) -> client.V1Pod:
    return client.V1Pod(
        metadata=client.V1ObjectMeta(name=name, namespace=NS, labels={**JOURNEY, **(labels or {})}),
        status=client.V1PodStatus(phase="Running"),
    )


def pod_target(*pods: client.V1Pod, logs=None, **overrides):
    return make_target(cluster=fake_cluster(core=FakeCore(pods=pods, logs=logs)), **overrides)


def closed_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def test_reachable_http_answer_is_true_and_exec_is_pinned_to_the_context(fake_kubectl):
    target = pod_target(probe())
    with http_fake(lambda request: (404, "not here")) as (base_url, received):
        reachable = usage.reachable_from_pod(target, (NS, "journey-probe1"), base_url + "/api/v1/meters")

    assert reachable is True  # any HTTP answer, a 404 included
    assert [r.path for r in received] == ["/api/v1/meters"]
    argv = json.loads(fake_kubectl.read_text().splitlines()[0])
    assert argv[:6] == ["--context", CONTEXT, "-n", NS, "exec", "journey-probe1"]


def test_reachable_timeout_is_false(fake_kubectl, monkeypatch):
    canned(monkeypatch, stdout=json.dumps({"result": "timeout"}) + "\n")
    target = pod_target(probe())

    assert usage.reachable_from_pod(target, (NS, "journey-probe1"), "http://openmeter.svc", timeout=1) is False


def test_reachable_refused_is_false(fake_kubectl):
    target = pod_target(probe())

    assert usage.reachable_from_pod(target, (NS, "journey-probe1"), f"http://127.0.0.1:{closed_port()}") is False


def test_reachable_dns_failure_raises(fake_kubectl):
    target = pod_target(probe())

    with pytest.raises(usage.ProbeError, match="DNS"):
        usage.reachable_from_pod(target, (NS, "journey-probe1"), "http://journey-no-such-host.invalid")


def test_reachable_failed_exec_raises(fake_kubectl, monkeypatch):
    canned(monkeypatch, stderr="error: unable to upgrade connection: container not found\n", exit=1)
    target = pod_target(probe())

    with pytest.raises(usage.ProbeError, match="unable to upgrade connection"):
        usage.reachable_from_pod(target, (NS, "journey-probe1"), "http://openmeter.svc")


def test_reachable_missing_pod_raises(fake_kubectl, monkeypatch):
    canned(monkeypatch, stderr='Error from server (NotFound): pods "journey-gone" not found\n', exit=1)
    target = pod_target()

    with pytest.raises(usage.ProbeError, match=f"pod {NS}/journey-gone does not exist"):
        usage.reachable_from_pod(target, (NS, "journey-gone"), "http://openmeter.svc")


def test_reachable_probe_without_a_verdict_raises(fake_kubectl, monkeypatch):
    canned(monkeypatch, stdout="Traceback (most recent call last):\n")
    target = pod_target(probe())

    with pytest.raises(usage.ProbeError, match="no verdict"):
        usage.reachable_from_pod(target, (NS, "journey-probe1"), "http://openmeter.svc")


def test_status_from_pod_returns_the_http_status(fake_kubectl):
    target = pod_target(probe())
    with http_fake(lambda request: (503, "down")) as (base_url, received):
        status = usage.status_from_pod(target, (NS, "journey-probe1"), base_url + "/api/v1/meters")

    assert status == 503  # the status itself, not just "an HTTP answer"
    assert [(r.method, r.path) for r in received] == [("GET", "/api/v1/meters")]


def test_status_from_pod_sends_method_headers_and_body_to_the_connect_address(fake_kubectl):
    target = pod_target(probe())
    with http_fake(lambda request: (401, "no")) as (base_url, received):
        port = urlsplit(base_url).port
        status = usage.status_from_pod(
            target, (NS, "journey-probe1"), f"http://journey-gw.invalid:{port}/v1/chat/completions",
            method="POST", headers=[("x-request-id", "rid-1"), ("Content-Type", "application/json")],
            body='{"model": "m"}', connect="127.0.0.1",
        )

    assert status == 401
    sent = received[0]
    headers = dict(sent.headers)
    assert (sent.method, sent.path) == ("POST", "/v1/chat/completions")
    assert headers["Host"] == f"journey-gw.invalid:{port}"  # the URL's host, sent to the connect address
    assert headers["x-request-id"] == "rid-1"
    assert sent.body == b'{"model": "m"}'


def test_status_from_pod_without_an_http_answer_raises(fake_kubectl):
    target = pod_target(probe())

    with pytest.raises(usage.ProbeError, match="refused"):
        usage.status_from_pod(target, (NS, "journey-probe1"), f"http://127.0.0.1:{closed_port()}")


# --- access_log_records -------------------------------------------------------


def gateway_pod(name: str, gateway: str) -> client.V1Pod:
    return client.V1Pod(
        metadata=client.V1ObjectMeta(
            name=name,
            namespace="envoy-gateway-system",
            labels={"gateway.envoyproxy.io/owning-gateway-name": gateway},
        )
    )


def record(model: str, request_id: str, **fields) -> str:
    return json.dumps({"request_id": request_id, "model": model, "response_code": "200", **fields})


def test_access_log_records_filters_by_marker():
    logs = {
        ("envoy-gateway-system", "envoy-gw-1", "envoy"): "\n".join([
            "[2026-11-27 10:00:00] starting envoy",
            record("test/journey-aaaa", "rid-1", client_id="c1"),
            record("test/journey-bbbb", "rid-2"),
            "{not json",
            record("test/journey-aaaa-longer", "rid-3"),
        ]),
        ("envoy-gateway-system", "envoy-gw-2", "envoy"): record("test/journey-aaaa", "rid-4") + "\n",
        ("envoy-gateway-system", "envoy-other", "envoy"): record("test/journey-aaaa", "rid-5") + "\n",
    }
    target = pod_target(
        gateway_pod("envoy-gw-1", "nebari-gateway"),
        gateway_pod("envoy-gw-2", "nebari-gateway"),
        gateway_pod("envoy-other", "some-other-gateway"),
        logs=logs,
    )

    records = usage.access_log_records(target, "test/journey-aaaa")

    assert [r["request_id"] for r in records] == ["rid-1", "rid-4"]
    assert records[0]["client_id"] == "c1"


def test_access_log_records_reads_the_internal_gateway_too():
    logs = {
        ("envoy-gateway-system", "envoy-ext", "envoy"): record("m", "rid-ext"),
        ("envoy-gateway-system", "envoy-int", "envoy"): record("m", "rid-int"),
    }
    target = pod_target(
        gateway_pod("envoy-ext", "nebari-gateway"),
        gateway_pod("envoy-int", "journey-internal-gw"),
        logs=logs,
        internal_gateway_name="journey-internal-gw",
    )

    assert sorted(r["request_id"] for r in usage.access_log_records(target, "m")) == ["rid-ext", "rid-int"]


def test_access_log_records_reads_only_recent_log_lines():
    core = FakeCore(pods=[gateway_pod("envoy-gw-1", "nebari-gateway")],
                    logs={("envoy-gateway-system", "envoy-gw-1", "envoy"): record("m", "rid-1")})
    target = make_target(cluster=fake_cluster(core=core))

    usage.access_log_records(target, "m")
    usage.access_log_records(target, "m", since_seconds=120)

    assert [call["since_seconds"] for call in core.log_calls] == [usage.ACCESS_LOG_WINDOW, 120]


def test_access_log_records_without_gateway_pods_raises():
    with pytest.raises(RuntimeError, match="no gateway pods"):
        usage.access_log_records(pod_target(), "m")


# --- OpenMeterUsage -----------------------------------------------------------

SINCE = datetime(2026, 11, 27, 9, 30, tzinfo=UTC)


def meter_rows(slug: str, by: str) -> list[dict]:
    rows = {
        ("llm_requests", "user"): [("alice", 2.0), ("bob", 4.0), ("alice", 1.0), (None, 7.0)],
        ("llm_requests", "team"): [("team-a", 3.0), ("team-b", 4.0)],
        ("llm_tokens", "user"): [("alice", 100.0), ("alice", 20.0), ("bob", 5.0)],
        ("llm_tokens", "team"): [("team-a", 120.0), ("team-b", 5.0)],
    }[(slug, by)]
    return [{"value": v, "groupBy": {by: k}, "windowStart": "x", "windowEnd": "y"} for k, v in rows]


def openmeter(request):
    url = urlsplit(request.path)
    query = parse_qs(url.query)
    for slug in ("llm_requests", "llm_tokens"):
        if url.path == f"/api/v1/meters/{slug}/query":
            return 200, {"data": meter_rows(slug, query["groupBy"][0])}
    if url.path == "/api/v1/customers":
        page = int(query["page"][0])
        names = ["alice", "bob", "carol"]
        size = 2  # smaller than asked for, as a server cap would make it
        items = [{"key": f"sub-{n}", "name": n} for n in names[(page - 1) * size:page * size]]
        return 200, {"totalCount": len(names), "page": page, "pageSize": size, "items": items}
    return 404, {"title": "not found"}


def test_openmeter_usage_by_user_and_team():
    with http_fake(openmeter) as (base_url, received):
        source = usage.OpenMeterUsage(Endpoint(base_url, True))
        alice = source.usage(by="user", key="alice", since=SINCE)
        team_b = source.usage(by="team", key="team-b", since=SINCE)
        nobody = source.usage(by="user", key="nobody", since=SINCE)

    assert alice == usage.Usage(requests=3, tokens=120)
    assert team_b == usage.Usage(requests=4, tokens=5)
    assert nobody == usage.Usage(requests=0, tokens=0)
    first = parse_qs(urlsplit(received[0].path).query)
    assert first == {"from": ["2026-11-27T09:30:00Z"], "groupBy": ["user"]}


def test_openmeter_usage_refuses_an_unknown_dimension_or_a_naive_since():
    source = usage.OpenMeterUsage(Endpoint("http://127.0.0.1:1", True))
    with pytest.raises(ValueError, match="by"):
        source.usage(by="person", key="alice", since=SINCE)
    with pytest.raises(ValueError, match="timezone"):
        source.usage(by="user", key="alice", since=datetime(2026, 11, 27))


def test_openmeter_usage_error_status_raises():
    with http_fake(lambda request: (503, {"title": "unavailable"})) as (base_url, _):
        with pytest.raises(RuntimeError, match="HTTP 503"):
            usage.OpenMeterUsage(Endpoint(base_url, True)).usage(by="user", key="alice", since=SINCE)


@pytest.mark.parametrize("body", [{"rows": []}, {"data": [{"groupBy": {"user": "alice"}}]}, {"data": None}],
                         ids=["no data", "row without value", "data null"])
def test_openmeter_usage_unexpected_body_raises_naming_the_url(body):
    with http_fake(lambda request: (200, body)) as (base_url, _):
        with pytest.raises(RuntimeError, match=f"{base_url}/api/v1/meters/llm_requests/query"):
            usage.OpenMeterUsage(Endpoint(base_url, True)).usage(by="user", key="alice", since=SINCE)


def test_openmeter_has_customer():
    with http_fake(openmeter) as (base_url, received):
        source = usage.OpenMeterUsage(Endpoint(base_url, True))
        carol = source.has_customer("carol")  # on the second page
        dave = source.has_customer("dave")

    assert carol is True
    assert dave is False
    pages = [parse_qs(urlsplit(r.path).query)["page"] for r in received]
    assert pages == [["1"], ["2"], ["1"], ["2"]]


# --- ConsoleUsage -------------------------------------------------------------

CONSOLE = "https://llm-usage.nebari.test"
NOW = datetime(2026, 11, 27, 10, 0, tzinfo=UTC)


class FakeResponse:
    def __init__(self, url, status, body):
        self.url, self.status, self._body = url, status, body

    def json(self):
        if not isinstance(self._body, (dict, list)):
            raise ValueError("not JSON")
        return self._body


class FakePage:
    def __init__(self, context):
        self.context = context
        self.closed = False
        self.url = "about:blank"  # a real Page has one; the retry helper reads it

    def goto(self, url):
        self.context.visited.append(url)
        response = self.context.respond(url)
        self.url = response.url
        return response

    def close(self):
        self.closed = True


class FakeContext:
    """The BrowserContext calls ConsoleUsage makes: new_page, then Page.goto and Page.close."""

    def __init__(self, respond):
        self.respond = respond
        self.visited: list[str] = []
        self.pages: list[FakePage] = []

    def new_page(self):
        page = FakePage(self)
        self.pages.append(page)
        return page


def spend(url):
    query = parse_qs(urlsplit(url).query)
    rows = {
        "person": [{"id": "alice", "label": "alice", "requests": 5, "tokens": 250},
                   {"id": "bob", "label": "bob", "requests": 1, "tokens": 9}],
        "team": [{"id": "team-a", "label": "team-a", "requests": 5, "tokens": 250}],
    }[query["by"][0]]
    return FakeResponse(url, 200, {"range": query["range"][0], "by": query["by"][0], "rows": rows})


def test_console_usage_reads_through_context():
    context = FakeContext(spend)
    source = usage.ConsoleUsage(Endpoint(CONSOLE, True), context, clock=lambda: NOW)

    alice = source.usage(by="user", key="alice", since=NOW - timedelta(minutes=20))
    team = source.usage(by="team", key="team-a", since=NOW - timedelta(hours=3))
    nobody = source.usage(by="user", key="nobody", since=NOW - timedelta(days=2))

    assert alice == usage.Usage(requests=5, tokens=250)
    assert team == usage.Usage(requests=5, tokens=250)
    assert nobody == usage.Usage(requests=0, tokens=0)
    assert context.visited == [
        f"{CONSOLE}/api/v1/demo/spend?range=1h&by=person",
        f"{CONSOLE}/api/v1/demo/spend?range=6h&by=team",
        f"{CONSOLE}/api/v1/demo/spend?range=7d&by=person",
    ]
    assert all(page.closed for page in context.pages)
    assert not hasattr(source, "has_customer")  # the console has no customers view (user decision 2026-11-27)


def test_console_usage_signed_out_raises():
    context = FakeContext(lambda url: FakeResponse("https://keycloak.nebari.test/realms/nebari/auth", 200, "<html>"))
    source = usage.ConsoleUsage(Endpoint(CONSOLE, True), context, clock=lambda: NOW)

    with pytest.raises(RuntimeError, match="keycloak.nebari.test"):
        source.usage(by="user", key="alice", since=NOW - timedelta(minutes=5))
    assert all(page.closed for page in context.pages)


def test_console_usage_since_older_than_the_longest_range_raises():
    source = usage.ConsoleUsage(Endpoint(CONSOLE, True), FakeContext(spend), clock=lambda: NOW)

    with pytest.raises(ValueError, match="30d"):
        source.usage(by="user", key="alice", since=NOW - timedelta(days=31))


class RequestApiRefused(FakeContext):
    @property
    def request(self):
        pytest.fail("ConsoleUsage used the context's request API (APIRequestContext)")


def test_console_usage_reads_through_chromium_not_the_request_api():
    """Task 38 Step 5: the console is read by a page navigation in Chromium, which has the host mapping and the
    certificate pins; the context's request API sends from the Playwright driver, which has neither."""
    context = RequestApiRefused(spend)
    source = usage.ConsoleUsage(Endpoint(CONSOLE, True), context, clock=lambda: NOW)

    assert source.usage(by="user", key="alice", since=NOW - timedelta(minutes=5)) == usage.Usage(5, 250)
    assert len(context.pages) == 1 and context.visited


# The usage_source fixture on a console target, under the real suite conftests:
# a scratch user in the usage-admin group, signed in at the console through
# BrowserLogin.context, its context closed at teardown.
USAGE_SOURCE_FEATURES = """
known_failures = []

[F10]
title = "usage"
tiers = ["integration"]
"""

USAGE_SOURCE_TEST = """
import pytest

from llm_journeys import usage
from llm_journeys.target import Endpoint
from tests_lib.fakes import FakeBrowser, FakeIdentityProvider, nebari_shaped

IDP = FakeIdentityProvider("https://llm-keys.nebari.test", {})
BROWSER = FakeBrowser(IDP)
GROUPS = {}


class Keycloak:
    def create_user(self, username, password):
        IDP.users[username] = password
        GROUPS[username] = []
        return username

    def add_user_to_group(self, user_id, group):
        GROUPS[user_id].append(group)

    def delete_user(self, user_id):
        pass


@pytest.fixture(scope="session")
def cluster():
    yield None


@pytest.fixture(scope="session")
def target():
    return nebari_shaped(keycloak=Keycloak(), usage_console=Endpoint("https://usage.nebari.test", True))


@pytest.fixture(scope="session")
def sweep_leftovers():
    return None


@pytest.fixture(scope="session")
def browser():
    return BROWSER


@pytest.mark.feature("F10")
@pytest.mark.integration
def test_console_source(usage_source, target):
    assert isinstance(usage_source, usage.ConsoleUsage)
    [context] = BROWSER.contexts
    assert context.session and context.visited == ["https://usage.nebari.test/api/v1/demo/session"]
    assert list(GROUPS.values()) == [["llm-usage-admins"]]
    assert IDP.logins == list(GROUPS)
    assert not context.closed


@pytest.mark.feature("F10")
@pytest.mark.integration
def test_context_closed_after_the_test():
    assert [c.closed for c in BROWSER.contexts] == [True]
"""


def test_usage_source_is_console_signed_in_as_a_usage_admin(pytester, monkeypatch):
    for name in ("conftest.py", "pytest.ini", "journeys/__init__.py", "journeys/conftest.py"):
        dest = pytester.path / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(SUITE / name, dest)
    (pytester.path / "features.toml").write_text(USAGE_SOURCE_FEATURES)
    (pytester.path / "journeys" / "test_inner.py").write_text(USAGE_SOURCE_TEST)
    monkeypatch.setenv("PYTHONPATH", str(SUITE))  # tests_lib.fakes
    result = pytester.runpytest_subprocess(
        "journeys/test_inner.py", "-p", "no:cacheprovider",
        "--target=kind-dev", "--kube-context=kind-journey-test", "--feature=F10",
    )
    result.assert_outcomes(passed=2)


def test_usage_sources_satisfy_the_protocol():
    assert isinstance(usage.OpenMeterUsage(Endpoint("http://127.0.0.1:1", True)), usage.UsageSource)
    assert isinstance(usage.ConsoleUsage(Endpoint(CONSOLE, True), FakeContext(spend)), usage.UsageSource)


# --- probe pods (llm_journeys.models) -----------------------------------------


def test_run_probe_pod_creates_a_labelled_pod_and_waits_ready():
    core = FakeCore()
    target = make_target(cluster=fake_cluster(core=core), mock_vllm_image="mock-vllm:abc123")

    where = models.run_probe_pod(target, "journey-p1", {"llm.nebari.dev/openmeter-client": "true"})

    assert where == (NS, "journey-p1")
    pod = core.read_namespaced_pod("journey-p1", NS)
    assert pod.metadata.labels == {"nebari.dev/test-journey": "true", "llm.nebari.dev/openmeter-client": "true"}
    container = pod.spec.containers[0]
    assert container.image == "mock-vllm:abc123"
    assert container.command[0] == "python"
    assert not container.env  # no CA given
    assert pod.spec.restart_policy == "Never"


def test_run_probe_pod_gives_the_pod_its_ca():
    core = FakeCore()
    target = make_target(cluster=fake_cluster(core=core))

    models.run_probe_pod(target, "journey-p2", {}, ca_pem="-----BEGIN CERTIFICATE-----\nAAA\n")

    env = {e.name: e.value for e in core.read_namespaced_pod("journey-p2", NS).spec.containers[0].env}
    assert env == {usage.PROBE_CA_ENV: "-----BEGIN CERTIFICATE-----\nAAA\n"}


def test_run_probe_pod_refuses_a_name_outside_the_journey_prefix():
    with pytest.raises(ValueError, match="journey-"):
        models.run_probe_pod(make_target(), "probe-1", {})


def test_run_probe_pod_timeout_names_the_waiting_reason():
    core = FakeCore()
    core.new_pod_status = client.V1PodStatus(
        phase="Pending",
        container_statuses=[client.V1ContainerStatus(
            name="probe", image="x", image_id="", ready=False, restart_count=0,
            state=client.V1ContainerState(waiting=client.V1ContainerStateWaiting(reason="ErrImageNeverPull")),
        )],
    )
    target = make_target(cluster=fake_cluster(core=core))

    with pytest.raises(TimeoutError, match="ErrImageNeverPull"):
        models.run_probe_pod(target, "journey-p3", {}, timeout=0, interval=0)


@pytest.mark.parametrize("phase", ["Failed", "Succeeded"])
def test_run_probe_pod_fails_fast_when_the_pod_ends(phase):
    core = FakeCore()
    core.new_pod_status = client.V1PodStatus(phase=phase)
    target = make_target(cluster=fake_cluster(core=core))

    started = time.monotonic()
    with pytest.raises(RuntimeError, match=f"phase {phase}"):
        models.run_probe_pod(target, "journey-p5", {}, timeout=3, interval=0.01)
    assert time.monotonic() - started < 1  # not left to the Ready timeout


def test_delete_probe_pod_removes_it_and_tolerates_a_gone_pod():
    core = FakeCore(pods=[probe("journey-p4")])
    target = make_target(cluster=fake_cluster(core=core))

    models.delete_probe_pod(target, "journey-p4", interval=0)
    models.delete_probe_pod(target, "journey-p4", interval=0)

    assert core.list_namespaced_pod(NS).items == []


def owned_pod(name: str) -> client.V1Pod:
    pod = probe(name)
    pod.metadata.owner_references = [client.V1OwnerReference(api_version="apps/v1", kind="ReplicaSet", name="rs",
                                                             uid="u1")]
    return pod


def unlabelled(name: str) -> client.V1Pod:
    pod = probe(name)
    pod.metadata.labels = {}
    return pod


def test_sweep_stale_probe_pods():
    core = FakeCore(pods=[probe("journey-stale"), probe("journey-held"), owned_pod("journey-owned"),
                          probe("prod-pod"), unlabelled("journey-unlabelled")])
    target = make_target(cluster=fake_cluster(core=core))

    result = models.sweep_stale_probe_pods(target, held={"journey-held"}, interval=0)

    assert result.deleted == ["Pod/journey-stale"]
    assert sorted(result.skipped) == ["Pod/journey-owned", "Pod/prod-pod"]
    assert not result.failed
    remaining = sorted(p.metadata.name for p in core.list_namespaced_pod(NS).items)
    assert remaining == ["journey-held", "journey-owned", "journey-unlabelled", "prod-pod"]


def test_session_sweep_includes_probe_pods(tmp_path):
    core = FakeCore(pods=[probe("journey-stale")])
    target = make_target(cluster=fake_cluster(core=core, custom=FakeObjects()), keycloak=FakeKeycloak())

    results = models.sweep_leftovers(target, tmp_path / "absent.json", interval=0)

    assert results["probe pods"].deleted == ["Pod/journey-stale"]
    assert core.list_namespaced_pod(NS).items == []

