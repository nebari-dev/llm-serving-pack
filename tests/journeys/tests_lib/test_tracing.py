"""llm_journeys.tracing: reading the collector's debug-exporter output.

The fixture is real output of otel/opentelemetry-collector 0.166.0 at
verbosity detailed (two chat spans through the gateway, then the first metric
export); no cluster is involved.
"""

from pathlib import Path
from types import SimpleNamespace

import pytest
from kubernetes import client

from llm_journeys import tracing
from tests_lib.fakes import FakeCore, fake_cluster, make_target

OTHER_MODEL = (Path(__file__).parent / "fixtures" / "tracing" / "metric-other-model.txt").read_text()
SAMPLE = (Path(__file__).parent / "fixtures" / "tracing" / "debug-sample.txt").read_text()


def test_parses_trace_parent_and_attributes():
    spans = tracing.parse_debug_spans(SAMPLE)

    assert len(spans) == 2
    first = spans[0]
    assert first.trace_id == "ac7ec8af1a3e7a5576ec7a3fba44c2f4"
    assert first.span_id == "0066727f7156aaee"
    assert first.parent_id == ""
    assert first.name == "chat mock/small"
    assert first.service_name == "ai-gateway"
    assert first.attributes["gen_ai.request.model"] == "mock/small"
    assert first.attributes["gen_ai.usage.input_tokens"] == "3"
    assert first.attributes["gen_ai.usage.output_tokens"] == "6"
    assert spans[1].trace_id == "3d95c4a6fbcea71f84e572692ed5ea94"
    assert spans[1].span_id == "3711caed9acee97a"


def test_parses_status_and_duration():
    first, second = tracing.parse_debug_spans(SAMPLE)

    assert first.status == "Ok"
    assert first.duration_ns == 55_740_779  # 17.368820104 to 17.424560883
    assert second.duration_ns == 1_805_382_209  # 17.448315934 to 19.253698143


def test_parses_a_parent_id():
    text = SAMPLE.replace("    Parent ID      : \n", "    Parent ID      : 00f067aa0ba902b7\n", 1)

    assert tracing.parse_debug_spans(text)[0].parent_id == "00f067aa0ba902b7"
    assert tracing.parse_debug_spans(text)[1].parent_id == ""


def test_metric_names_with_service():
    names = tracing.parse_debug_metric_names(SAMPLE)

    assert "ai-gateway" in names["gen_ai.client.token.usage"]


def test_metric_points_carry_the_model_and_service():
    points = tracing.parse_debug_metric_points(SAMPLE)

    usage = [p for p in points if p.name == "gen_ai.client.token.usage"]
    assert len(usage) >= 2
    assert {p.service_name for p in usage} == {"ai-gateway"}
    assert {p.attributes["gen_ai.request.model"] for p in usage} == {"mock/small"}
    assert {p.attributes["gen_ai.token.type"] for p in usage} >= {"input", "cache_creation_input"}


def test_metric_points_of_another_model_do_not_name_this_one():
    points = tracing.parse_debug_metric_points(OTHER_MODEL)

    assert points
    assert {p.attributes["gen_ai.request.model"] for p in points} == {"other/model"}
    assert not tracing.has_token_usage(points, "mock/small")
    assert tracing.has_token_usage(points, "other/model")


def test_token_usage_needs_the_gateway_service_and_the_model_on_a_point():
    point = tracing.MetricPoint("gen_ai.client.token.usage", "ai-gateway", {"gen_ai.response.model": "m"})

    assert tracing.has_token_usage([point], "m")  # either model attribute names it
    assert not tracing.has_token_usage([tracing.MetricPoint("gen_ai.client.token.usage", "otelcol", point.attributes)], "m")
    assert not tracing.has_token_usage([tracing.MetricPoint("gen_ai.server.request.duration", "ai-gateway", point.attributes)], "m")


@pytest.mark.parametrize("text", ["", "\n\n", "not a collector log\n{\"json\": true}\n", "Span #0\n"])
def test_empty_and_garbage_text_give_no_spans(text):
    assert tracing.parse_debug_spans(text) == []
    assert tracing.parse_debug_metric_names(text) == {}
    assert tracing.parse_debug_metric_points(text) == []


def test_span_attributes_do_not_leak_between_spans_or_from_the_resource():
    first, second = tracing.parse_debug_spans(SAMPLE)

    assert "service.name" not in first.attributes
    assert "telemetry.sdk.name" not in first.attributes
    assert first.attributes is not second.attributes


# --- reading the collector's log ----------------------------------------------


class ServiceCore(FakeCore):
    def read_namespaced_service(self, name, namespace):
        if (namespace, name) != (tracing.COLLECTOR_NAMESPACE, tracing.COLLECTOR_SERVICE):
            raise AssertionError((namespace, name))
        return SimpleNamespace(spec=SimpleNamespace(selector={"app": "otel"}))


def collector_pod(name: str, app: str) -> client.V1Pod:
    return client.V1Pod(metadata=client.V1ObjectMeta(name=name, namespace="monitoring", labels={"app": app}))


def test_collector_log_reads_the_pods_the_service_selects():
    core = ServiceCore(
        pods=[collector_pod("otel-1", "otel"), collector_pod("other-1", "other")],
        logs={("monitoring", "otel-1", "collector"): "from otel\n", ("monitoring", "other-1", "collector"): "from other\n"},
    )
    target = make_target(cluster=fake_cluster(core=core))

    assert tracing.collector_log(target, 600) == "from otel\n"
    assert [c["since_seconds"] for c in core.log_calls] == [600]


def test_collector_log_with_no_pod_raises():
    target = make_target(cluster=fake_cluster(core=ServiceCore()))

    with pytest.raises(RuntimeError, match="no pods"):
        tracing.collector_log(target, 600)


def test_wait_for_spans_returns_matches_and_times_out(monkeypatch):
    monkeypatch.setattr(tracing, "collector_log", lambda target, since_seconds: SAMPLE)
    monkeypatch.setattr(tracing.time, "sleep", lambda s: None)

    found = tracing.wait_for_spans(None, lambda s: s.trace_id.startswith("3d95"), timeout=5)
    assert [s.span_id for s in found] == ["3711caed9acee97a"]

    clock = iter(range(0, 100, 3))
    monkeypatch.setattr(tracing.time, "monotonic", lambda: next(clock))
    with pytest.raises(TimeoutError, match="no span"):
        tracing.wait_for_spans(None, lambda s: False, timeout=5)
