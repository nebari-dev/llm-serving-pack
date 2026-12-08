"""Gateway tracing verbs (F15): read what the in-cluster collector received.

The collector (Service opentelemetry-collector in monitoring: NIC's on nebari,
dev/manifests/tracing-collector.yaml on kind-dev) has the debug exporter at
verbosity detailed, so everything it receives lands in its pod log. This
module parses that log. Line shapes, from otel/opentelemetry-collector
0.166.0 (tests_lib/fixtures/tracing/debug-sample.txt):

    ResourceSpans #0 / ResourceMetrics #0   start of a resource's data
    Resource attributes:                    then `     -> service.name: Str(ai-gateway)`
    Span #0                                 start of a span
        Trace ID       : <32 hex>
        Parent ID      : <16 hex>           empty without a parent
        Name           : chat mock/small
        Start time     : 2026-12-04 14:42:17.368820104 +0000 UTC
        Status code    : Ok
    Attributes:                             then `     -> key: Type(value)`
         -> Name: gen_ai.client.token.usage a metric, under `Descriptor:`

No key or token passes through this module.
"""

import re
import time
from calendar import timegm
from collections.abc import Callable
from dataclasses import dataclass

from llm_journeys.target import Target

COLLECTOR_NAMESPACE = "monitoring"
COLLECTOR_SERVICE = "opentelemetry-collector"
POLL = 2.0

_ATTRIBUTE = re.compile(r"^\s+-> ([^:]+): (\w+)\((.*)\)$")
_FIELD = re.compile(r"^\s+(Trace ID|Parent ID|ID|Name|Start time|End time|Status code)\s*: ?(.*)$")
_TIME = re.compile(r"^(\d{4})-(\d\d)-(\d\d) (\d\d):(\d\d):(\d\d)(?:\.(\d+))? ")


@dataclass(frozen=True)
class Span:
    trace_id: str
    span_id: str
    parent_id: str
    name: str
    attributes: dict[str, str]
    status: str  # "Ok", "Error" or "Unset"
    duration_ns: int
    service_name: str


def _epoch_ns(text: str) -> int | None:
    """`2026-12-04 14:42:17.368820104 +0000 UTC` as nanoseconds since the epoch (UTC), exact."""
    match = _TIME.match(text.strip() + " ")
    if not match:
        return None
    year, month, day, hour, minute, second, fraction = match.groups()
    seconds = timegm((int(year), int(month), int(day), int(hour), int(minute), int(second)))
    return seconds * 1_000_000_000 + int((fraction or "0").ljust(9, "0")[:9])


def _span(fields: dict, attributes: dict, service: str) -> Span:
    start, end = _epoch_ns(fields.get("Start time", "")), _epoch_ns(fields.get("End time", ""))
    return Span(
        trace_id=fields.get("Trace ID", ""),
        span_id=fields.get("ID", ""),
        parent_id=fields.get("Parent ID", ""),
        name=fields.get("Name", ""),
        attributes=attributes,
        status=fields.get("Status code", "") or "Unset",
        duration_ns=end - start if start is not None and end is not None else 0,
        service_name=service,
    )


def parse_debug_spans(text: str) -> list[Span]:
    """Every span the debug exporter printed in `text`, in order; garbage lines are ignored."""
    spans: list[Span] = []
    service = ""
    section = None  # "resource", "attributes" or None
    fields: dict | None = None
    attributes: dict[str, str] = {}

    def close() -> None:
        nonlocal fields
        if fields is not None and fields.get("Trace ID"):
            spans.append(_span(fields, attributes, service))
        fields = None

    for line in text.splitlines():
        if line.startswith(("ResourceSpans #", "ResourceMetrics #")):
            close()
            service, section = "", None
        elif line.startswith("Resource attributes:"):
            section = "resource"
        elif line.startswith("Span #"):
            close()
            fields, attributes, section = {}, {}, None
        elif line.startswith("Attributes:"):
            section = "attributes" if fields is not None else None
        elif line.startswith(("Events:", "Links:", "ScopeSpans", "InstrumentationScope")):
            section = None
        elif section is not None and (m := _ATTRIBUTE.match(line)):
            if section == "resource" and m.group(1) == "service.name":
                service = m.group(3)
            elif section == "attributes":
                attributes[m.group(1)] = m.group(3)
        elif fields is not None and (m := _FIELD.match(line)):
            fields.setdefault(m.group(1), m.group(2).strip())
    close()
    return spans


def parse_debug_metric_names(text: str) -> dict[str, set[str]]:
    """metric name -> the service.names of the resources that exported it."""
    found: dict[str, set[str]] = {}
    service = ""
    resource = False
    for line in text.splitlines():
        if line.startswith("ResourceMetrics #"):
            service, resource = "", False
        elif line.startswith("Resource attributes:"):
            resource = True
        elif line.startswith("ScopeMetrics"):
            resource = False
        elif resource and (m := _ATTRIBUTE.match(line)) and m.group(1) == "service.name":
            service = m.group(3)
        elif (m := re.match(r"^\s+-> Name: (\S+)$", line)):
            found.setdefault(m.group(1), set()).add(service)
    return found


@dataclass(frozen=True)
class MetricPoint:
    name: str
    service_name: str
    attributes: dict[str, str]  # the data point's attributes, such as gen_ai.request.model


def parse_debug_metric_points(text: str) -> list[MetricPoint]:
    """Every metric data point the debug exporter printed in `text`, with the metric's name and the point's attributes."""
    points: list[MetricPoint] = []
    service, name = "", ""
    section = None  # "resource", "point" or None
    attributes: dict[str, str] | None = None

    def close() -> None:
        nonlocal attributes
        if attributes is not None and name:
            points.append(MetricPoint(name, service, attributes))
        attributes = None

    for line in text.splitlines():
        if line.startswith("ResourceMetrics #"):
            close()
            service, name, section = "", "", None
        elif line.startswith("Resource attributes:"):
            section = "resource"
        elif line.startswith("Metric #"):
            close()
            name, section = "", None
        elif line.startswith("Data point attributes:"):
            close()
            attributes, section = {}, "point"
        elif line.startswith(("ScopeMetrics", "Descriptor:")) or re.match(r"^\w*DataPoints #", line):
            close()
            section = None
        elif (m := re.match(r"^\s+-> Name: (\S+)$", line)):
            name = m.group(1)
        elif section is not None and (m := _ATTRIBUTE.match(line)):
            if section == "resource" and m.group(1) == "service.name":
                service = m.group(3)
            elif section == "point" and attributes is not None:
                attributes[m.group(1)] = m.group(3)
        else:
            section = None if section == "point" else section
    close()
    return points


TOKEN_METRIC = "gen_ai.client.token.usage"
GATEWAY_SERVICE = "ai-gateway"
MODEL_ATTRIBUTES = ("gen_ai.request.model", "gen_ai.response.model")


def has_token_usage(points: list[MetricPoint], model: str) -> bool:
    """True when the gateway exported a token-usage data point for `model` (its request or response model)."""
    return any(
        p.name == TOKEN_METRIC and p.service_name == GATEWAY_SERVICE and any(p.attributes.get(a) == model for a in MODEL_ATTRIBUTES)
        for p in points
    )


def collector_log(target: Target, since_seconds: int) -> str:
    """The last `since_seconds` of the log of every pod the collector Service selects."""
    core = target.cluster.core
    service = core.read_namespaced_service(name=COLLECTOR_SERVICE, namespace=COLLECTOR_NAMESPACE)
    selector = ",".join(f"{k}={v}" for k, v in sorted((service.spec.selector or {}).items()))
    pods = core.list_namespaced_pod(namespace=COLLECTOR_NAMESPACE, label_selector=selector).items
    if not pods:
        raise RuntimeError(f"no pods in {COLLECTOR_NAMESPACE} for Service {COLLECTOR_SERVICE} ({selector}): no collector log")
    return "".join(
        core.read_namespaced_pod_log(
            name=pod.metadata.name, namespace=COLLECTOR_NAMESPACE, container=_container(pod), since_seconds=since_seconds
        )
        for pod in pods
    )


def _container(pod) -> str | None:
    containers = getattr(getattr(pod, "spec", None), "containers", None) or []
    return containers[0].name if len(containers) == 1 else "collector"


def wait_for_spans(target: Target, match: Callable[[Span], bool], *, timeout: float, window: int = 600) -> list[Span]:
    """The spans in the collector's log that `match`, once there is at least one (bounded by `timeout` seconds)."""
    deadline = time.monotonic() + timeout
    while True:
        found = [s for s in parse_debug_spans(collector_log(target, window)) if match(s)]
        if found:
            return found
        if time.monotonic() >= deadline:
            raise TimeoutError(f"no span matched in the collector's log after {timeout} s")
        time.sleep(POLL)
