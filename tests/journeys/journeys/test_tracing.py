"""F15: gateway traces and the token metric reach the in-cluster collector.

The AI Gateway's extproc exports to Service opentelemetry-collector in
monitoring (NIC's collector on nebari, dev/manifests/tracing-collector.yaml on
kind-dev), whose debug exporter writes what it receives to its pod log;
llm_journeys.tracing reads and parses that log. Each case sends one request
with a prompt of its own marker to a model only that test uses, and finds its
span by a trace id or an agent-session-id header the test chose (the gateway
maps agent-session-id to the span attribute session.id), never by the model
alone: the warm-up that waits for 200 is traced too.

test_no_message_content runs last in the file and looks for every marker the
cases sent anywhere in the collector's log. It sends a marker of its own first,
so it checks something even when it runs alone.

No API key is an argument of a function that can raise: it stays in a
zero-argument closure, as in test_usage.py.
"""

import time
import uuid
from collections.abc import Callable

import pytest

from llm_journeys import gateway, tracing

CONVERGE_TIMEOUT = 240  # see test_models.CONVERGE_TIMEOUT
SPAN_TIMEOUT = 30  # extproc's batch span processor flushes within about 5 s; allow for a slow collector
METRIC_TIMEOUT = 30  # the first metric point arrives about 4.3 s after a request at OTEL_METRIC_EXPORT_INTERVAL=5000
ABSENCE_WAIT = 15  # how long a span that must not exist gets to show up
LOG_WINDOW = 600
MODEL_HEADER = "x-ai-eg-model"
SERVICE = "ai-gateway"
TOKEN_METRIC = "gen_ai.client.token.usage"
CANCEL_AFTER = 0.5  # as test_usage.CANCEL_AFTER: inside the mock's 1.8 s stream

MARKERS: list[str] = []  # the prompt marker of every request a test in this module sent


def _marker() -> str:
    marker = f"f15-{uuid.uuid4().hex}"
    MARKERS.append(marker)
    return marker


def _trace_id() -> str:
    return uuid.uuid4().hex


def _span_id() -> str:
    return uuid.uuid4().hex[:16]


def _session() -> str:
    return f"s-{uuid.uuid4().hex[:12]}"


class Case:
    """A new model, ready and warmed up, and a way to send it requests with a marker in the prompt."""

    def __init__(self, target, served: str, bearer: Callable[[], str]):
        self.target = target
        self.served = served
        self._bearer = bearer

    def send(self, *headers: tuple[str, str], **options) -> int:
        """One chat request with a fresh marker prompt and the given extra headers."""
        return gateway.chat(
            self.target.external, self.served, self._bearer(),
            extra_headers=[(MODEL_HEADER, self.served), *headers], prompt=_marker(), **options,
        )

    def spans(self, match: Callable[[tracing.Span], bool], *, timeout: float = SPAN_TIMEOUT) -> list[tracing.Span]:
        return tracing.wait_for_spans(self.target, match, timeout=timeout, window=LOG_WINDOW)


@pytest.fixture
def case(target, scratch_model, api_key):
    """factory() -> a Case on a new Ready mock model only this test uses, answering 200 through the external endpoint."""

    def make() -> Case:
        model = scratch_model()
        key = api_key(model["metadata"]["name"])
        served = model["spec"]["model"]["name"]
        bearer = lambda: key.secret  # noqa: E731
        send = lambda: gateway.chat(target.external, served, bearer(),  # noqa: E731
                                    extra_headers=[(MODEL_HEADER, served)])
        gateway.wait_for_status(send, 200, timeout=CONVERGE_TIMEOUT, description=f"{served} through the gateway")
        return Case(target, served, bearer)

    return make


def _check_gateway_span(span: tracing.Span, served: str) -> None:
    problems = []
    if span.service_name != SERVICE:
        problems.append(f"service.name {span.service_name!r}, want {SERVICE!r}")
    if span.attributes.get("gen_ai.request.model") != served:
        problems.append(f"gen_ai.request.model {span.attributes.get('gen_ai.request.model')!r}, want {served!r}")
    for name in ("gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens"):
        value = span.attributes.get(name, "")
        if not (value.isdigit() and int(value) > 0):
            problems.append(f"{name} {value!r}, want a positive integer")
    if span.status != "Ok":
        problems.append(f"status {span.status!r}, want 'Ok'")
    if span.duration_ns <= 0:
        problems.append(f"duration {span.duration_ns} ns, want more than 0")
    assert not problems, f"{problems} in {span}"


@pytest.mark.feature("F15")
@pytest.mark.integration
def test_gateway_span_non_streaming(case):
    c = case()
    session = _session()

    assert c.send(("agent-session-id", session)) == 200

    [span] = c.spans(lambda s: s.attributes.get("session.id") == session)
    _check_gateway_span(span, c.served)


@pytest.mark.feature("F15")
@pytest.mark.integration
def test_gateway_span_streaming(case):
    c = case()
    session = _session()

    assert c.send(("agent-session-id", session), stream=True) == 200

    [span] = c.spans(lambda s: s.attributes.get("session.id") == session)
    _check_gateway_span(span, c.served)


@pytest.mark.feature("F15")
@pytest.mark.integration
def test_token_usage_metric(case, target):
    c = case()

    assert c.send() == 200

    deadline = time.monotonic() + METRIC_TIMEOUT
    while True:
        points = tracing.parse_debug_metric_points(tracing.collector_log(target, LOG_WINDOW))
        if tracing.has_token_usage(points, c.served):
            return
        seen = sorted({(p.name, p.service_name, p.attributes.get("gen_ai.request.model", "")) for p in points})
        assert time.monotonic() < deadline, (
            f"no {TOKEN_METRIC} data point from service.name {SERVICE!r} for model {c.served!r} in the collector's "
            f"log after {METRIC_TIMEOUT} s; data points seen (name, service, model): {seen}"
        )
        time.sleep(tracing.POLL)


@pytest.mark.feature("F15")
@pytest.mark.integration
def test_caller_trace_and_session_continue(case):
    c = case()
    trace, parent = _trace_id(), _span_id()

    status = c.send(("traceparent", f"00-{trace}-{parent}-01"), ("agent-session-id", "s-123"))
    assert status == 200

    [span] = c.spans(lambda s: s.trace_id == trace)
    assert span.service_name == SERVICE
    assert span.parent_id == parent, f"parent {span.parent_id!r}, want the caller's span {parent!r}"
    assert span.attributes.get("session.id") == "s-123"


@pytest.mark.feature("F15")
@pytest.mark.integration
def test_not_sampled_parent_has_no_gateway_span(case, target):
    c = case()
    trace = _trace_id()
    control = _session()

    assert c.send(("traceparent", f"00-{trace}-{_span_id()}-00")) == 200
    # A traced request after it shows the export path works, so the absence below is not a broken pipeline.
    assert c.send(("agent-session-id", control)) == 200
    c.spans(lambda s: s.attributes.get("session.id") == control)
    time.sleep(ABSENCE_WAIT)

    seen = [s for s in tracing.parse_debug_spans(tracing.collector_log(target, LOG_WINDOW)) if s.trace_id == trace]
    assert not seen, f"a span for the not-sampled trace {trace}: {seen}"


@pytest.mark.feature("F15")
@pytest.mark.integration
@pytest.mark.parametrize(
    "sent_trace",
    ["zz", "00000000000000000000000000000000"],
    ids=["unparsable", "all-zero-trace-id"],
)
def test_malformed_traceparent_starts_new_trace(case, sent_trace):
    c = case()
    session = _session()
    header = "ff-zzz" if sent_trace == "zz" else f"00-{sent_trace}-{_span_id()}-01"

    assert c.send(("traceparent", header), ("agent-session-id", session)) == 200

    [span] = c.spans(lambda s: s.attributes.get("session.id") == session)
    assert span.service_name == SERVICE
    assert span.attributes.get("gen_ai.request.model") == c.served
    assert span.trace_id != sent_trace
    assert set(span.trace_id) != {"0"}, "a trace id of all zeros is not a trace"


@pytest.mark.feature("F15")
@pytest.mark.integration
def test_cancelled_stream_still_traced(case):
    c = case()
    session = _session()

    assert c.send(("agent-session-id", session), stream=True, cancel_after=CANCEL_AFTER) == 200

    [span] = c.spans(lambda s: s.attributes.get("session.id") == session)
    assert span.attributes.get("gen_ai.request.model") == c.served


@pytest.mark.feature("F15")
@pytest.mark.integration
def test_no_message_content(case, target):
    c = case()
    session = _session()
    assert c.send(("agent-session-id", session)) == 200
    c.spans(lambda s: s.attributes.get("session.id") == session)  # this request's export has arrived

    log = tracing.collector_log(target, LOG_WINDOW)

    leaked = [marker for marker in MARKERS if marker in log]
    assert MARKERS and not leaked, f"prompt markers in the collector's log: {leaked}"
