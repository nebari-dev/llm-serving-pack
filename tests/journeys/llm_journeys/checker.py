"""F16 and F17: changing the limit checker and the usage collector on kind-dev, and reading the checker's metrics.

Every verb here that changes the cluster is a context manager that puts back
what it read before the change, also when the block raises, and waits for the
rollout both ways (as llm_journeys.operator does for F11). A run killed inside
a block skips the restore; `make -C dev integration-up` puts the profile back.

  env_changed        set or remove environment variables on a Deployment's container
  restarted          roll a Deployment's pods without changing what they run
  scaled_to_zero     scale a Deployment to no replicas
  egress_blocked     a NetworkPolicy that stops the selected pods reaching some addresses

The checker's telemetry is read from the in-cluster collector's pod log
(llm_journeys.tracing.collector_log): parse_number_points reads the debug
exporter's Sum and Gauge data points. Line shapes, from otel/opentelemetry-collector
0.166.0:

    Metric #0
    Descriptor:
         -> Name: llm.limit.fail_open
         -> DataType: Sum
    NumberDataPoints #0
    Data point attributes:
         -> reason: Str(spend_not_loaded)
    StartTimestamp: 2026-12-11 10:00:00.000000000 +0000 UTC
    Timestamp: 2026-12-11 10:00:05.000000000 +0000 UTC
    Value: 3

No key or token passes through this module.
"""

import logging
import re
import time
import uuid
from collections.abc import Iterator, Mapping, Sequence
from contextlib import contextmanager
from dataclasses import dataclass
from urllib.parse import urlsplit

from kubernetes import client
from kubernetes.client.rest import ApiException

from llm_journeys import tracing
from llm_journeys.operator import STRATEGIC_MERGE, _rollout_state
from llm_journeys.models import networking_api
from llm_journeys.target import NOT_FOUND, Target

log = logging.getLogger(__name__)

CHECKER_SUFFIX = "-limit-checker"
COLLECTOR_SUFFIX = "-usage-collector"
CHECKER_CONTAINER = "limit-checker"
COLLECTOR_CONTAINER = "collector"
POLL_INTERVAL = 2.0
ROLLOUT_TIMEOUT = 360  # a loaded kind host: image pull is local, but two replicas start one after the other
RESTART_ANNOTATION = "journeys.nebari.dev/restarted-at"

CHECKER_SERVICE = "nebari-llm-limit-checker"  # service.name of the checker's telemetry
METRIC_CHECKS = "llm.limit.checks"
METRIC_REFUSALS = "llm.limit.refusals"
METRIC_FAIL_OPEN = "llm.limit.fail_open"
METRIC_SPEND_AGE = "llm.limit.spend_age"


# --- metrics ---------------------------------------------------------------------

_ATTRIBUTE = re.compile(r"^\s+-> ([^:]+): (\w+)\((.*)\)$")


@dataclass(frozen=True)
class NumberPoint:
    name: str
    service_name: str
    attributes: dict[str, str]
    value: float


def parse_number_points(text: str) -> list[NumberPoint]:
    """Every Sum or Gauge data point the debug exporter printed in `text`, in order; other lines are ignored."""
    points: list[NumberPoint] = []
    service, name = "", ""
    section = None  # "resource", "point" or None
    attributes: dict[str, str] | None = None

    def close(value: float | None = None) -> None:
        nonlocal attributes
        if attributes is not None and name and value is not None:
            points.append(NumberPoint(name, service, attributes, value))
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
        elif line.startswith("NumberDataPoints #"):
            close()
            attributes, section = {}, None
        elif line.startswith(("HistogramDataPoints #", "ExponentialHistogramDataPoints #", "SummaryDataPoints #")):
            close()
            section = None
        elif line.startswith("Data point attributes:"):
            section = "point"
        elif line.startswith(("ScopeMetrics", "Descriptor:")):
            close()
            section = None
        elif line.startswith("Value:") and attributes is not None:
            try:
                close(float(line.partition(":")[2]))
            except ValueError:
                close()
            section = None
        elif (m := re.match(r"^\s+-> Name: (\S+)$", line)):
            name = m.group(1)
        elif section is not None and (m := _ATTRIBUTE.match(line)):
            if section == "resource" and m.group(1) == "service.name":
                service = m.group(3)
            elif section == "point" and attributes is not None:
                attributes[m.group(1)] = m.group(3)
        elif section == "point" and not line.startswith(" "):
            section = None
    close()
    return points


def counter_total(points: Sequence[NumberPoint], name: str, **attributes: str) -> float:
    """The largest value of the counter `name` among points with those attributes, summed over the other attributes.

    A cumulative counter is exported again at every interval, so the largest
    value of each attribute set is its latest. 0 when there is none.
    """
    latest: dict[tuple, float] = {}
    for p in points:
        if p.name == name and p.service_name == CHECKER_SERVICE and all(p.attributes.get(k) == v for k, v in attributes.items()):
            key = tuple(sorted(p.attributes.items()))
            latest[key] = max(latest.get(key, 0.0), p.value)
    return sum(latest.values())


def gauge_max(points: Sequence[NumberPoint], name: str) -> float | None:
    """The largest value any data point of the gauge `name` held, or None when there is no point."""
    values = [p.value for p in points if p.name == name and p.service_name == CHECKER_SERVICE]
    return max(values) if values else None


def checker_points(target: Target, window: int) -> list[NumberPoint]:
    """The checker's metric points in the last `window` seconds of the collector's log."""
    return parse_number_points(tracing.collector_log(target, window))


# --- patches -----------------------------------------------------------------------


def env_patch(container: str, changes: Mapping[str, str | None]) -> dict:
    """A strategic merge setting each variable to its value, and removing those whose value is None."""
    env = [{"name": k, "$patch": "delete"} if v is None else {"name": k, "value": v} for k, v in changes.items()]
    return {"spec": {"template": {"spec": {"containers": [{"name": container, "env": env}]}}}}


def restart_patch(stamp: str) -> dict:
    """A pod template annotation nothing reads: changing it rolls every pod, as kubectl rollout restart does."""
    return {"spec": {"template": {"metadata": {"annotations": {RESTART_ANNOTATION: stamp}}}}}


def clear_restart(body: dict) -> dict:
    """`body` that also removes the restart annotation, if a restart() left it (null deletes a key in a merge)."""
    template = body.setdefault("spec", {}).setdefault("template", {})
    template.setdefault("metadata", {}).setdefault("annotations", {})[RESTART_ANNOTATION] = None
    return body


def egress_block_policy(name: str, pod_labels: Mapping[str, str], blocked: Sequence[str]) -> dict:
    """A NetworkPolicy: the selected pods may send to any address except `blocked` (single IPv4 addresses).

    Policies only add what is allowed, so this takes nothing from the pack's
    own policies; it narrows the selected pods' egress, which no other policy
    selects them for.
    """
    if not blocked:
        raise ValueError("egress_block_policy: nothing to block")
    return {
        "apiVersion": "networking.k8s.io/v1",
        "kind": "NetworkPolicy",
        "metadata": {"name": name},
        "spec": {
            "podSelector": {"matchLabels": dict(pod_labels)},
            "policyTypes": ["Egress"],
            "egress": [{"to": [{"ipBlock": {"cidr": "0.0.0.0/0", "except": [f"{ip}/32" for ip in blocked]}}]}],
        },
    }


def env_values(deployment, container: str) -> dict[str, str | None]:
    """name -> value of the container's env entries that set a value; refuses one that reads from a source."""
    for c in deployment.spec.template.spec.containers or []:
        if c.name != container:
            continue
        values: dict[str, str | None] = {}
        for env in c.env or []:
            if env.value_from is not None:
                values[env.name] = _FROM_SOURCE
            else:
                values[env.name] = env.value or ""
        return values
    raise RuntimeError(f"Deployment {deployment.metadata.name}: no container {container}")


_FROM_SOURCE = "<from a source>"


# --- cluster verbs -------------------------------------------------------------------


def named(apps: client.AppsV1Api, namespace: str, suffix: str):
    """The one Deployment in `namespace` whose name ends in `suffix`."""
    found = [d for d in apps.list_namespaced_deployment(namespace=namespace).items if d.metadata.name.endswith(suffix)]
    if len(found) != 1:
        raise RuntimeError(f"want one Deployment named *{suffix} in {namespace}, found {[d.metadata.name for d in found]}; "
                           "is the profile up with WITH_LIMITS=1?")
    return found[0]


def patch_and_wait(apps: client.AppsV1Api, namespace: str, name: str, body: dict, *, timeout: float = ROLLOUT_TIMEOUT,
                   interval: float = POLL_INTERVAL) -> None:
    patched = apps.patch_namespaced_deployment(name=name, namespace=namespace, body=body, _content_type=STRATEGIC_MERGE)
    generation = patched.metadata.generation
    deadline = time.monotonic() + timeout
    while True:
        waiting = _rollout_state(apps.read_namespaced_deployment(name=name, namespace=namespace), generation)
        if waiting is None:
            return
        if time.monotonic() >= deadline:
            raise TimeoutError(f"Deployment {namespace}/{name}: rollout not complete after {timeout:g} s: {waiting}")
        time.sleep(interval)


@contextmanager
def env_changed(apps: client.AppsV1Api, namespace: str, name: str, container: str, changes: Mapping[str, str | None],
                *, timeout: float = ROLLOUT_TIMEOUT, interval: float = POLL_INTERVAL) -> Iterator[None]:
    """Run the block with the variables changed and rolled out; put back what was there, rolled out, on exit."""
    before = env_values(apps.read_namespaced_deployment(name=name, namespace=namespace), container)
    sourced = [k for k in changes if before.get(k) == _FROM_SOURCE]
    if sourced:
        raise RuntimeError(f"Deployment {namespace}/{name}: {', '.join(sourced)} reads from a source; not changed")
    original = {k: before.get(k) for k in changes}  # None: absent before
    log.info("F16/F17: changing %s on %s/%s", ", ".join(changes), namespace, name)
    try:
        patch_and_wait(apps, namespace, name, env_patch(container, changes), timeout=timeout, interval=interval)
        yield
    finally:
        # The restore rolls the pods anyway, so it also drops the annotation restart() left.
        patch_and_wait(apps, namespace, name, clear_restart(env_patch(container, original)), timeout=timeout,
                       interval=interval)


def restart(apps: client.AppsV1Api, namespace: str, name: str, *, timeout: float = ROLLOUT_TIMEOUT,
            interval: float = POLL_INTERVAL) -> None:
    """Roll every pod of the Deployment and wait for the new ones.

    Leaves RESTART_ANNOTATION on the pod template; env_changed's restore removes it.
    """
    patch_and_wait(apps, namespace, name, restart_patch(uuid.uuid4().hex), timeout=timeout, interval=interval)


@contextmanager
def scaled_to_zero(apps: client.AppsV1Api, namespace: str, name: str, *, timeout: float = ROLLOUT_TIMEOUT,
                   interval: float = POLL_INTERVAL) -> Iterator[None]:
    """Run the block with no replicas; scale back to the replica count read before, also on error."""
    replicas = apps.read_namespaced_deployment(name=name, namespace=namespace).spec.replicas
    replicas = 1 if replicas is None else replicas
    if replicas == 0:
        raise RuntimeError(f"Deployment {namespace}/{name} already has no replicas")
    try:
        patch_and_wait(apps, namespace, name, {"spec": {"replicas": 0}}, timeout=timeout, interval=interval)
        yield
    finally:
        patch_and_wait(apps, namespace, name, {"spec": {"replicas": replicas}}, timeout=timeout, interval=interval)


def addresses_of(target: Target, url: str) -> list[str]:
    """The Service's cluster IP and its ready endpoint addresses, for the Service a cluster URL names (name.namespace.svc)."""
    host = urlsplit(url).hostname or ""
    parts = host.split(".")
    if len(parts) < 2:
        raise ValueError(f"{url}: not a name.namespace.svc address")
    name, namespace = parts[0], parts[1]
    core = target.cluster.core
    found = []
    ip = core.read_namespaced_service(name=name, namespace=namespace).spec.cluster_ip
    if ip and ip != "None":
        found.append(ip)
    endpoints = core.read_namespaced_endpoints(name=name, namespace=namespace)
    for subset in endpoints.subsets or []:
        found += [a.ip for a in subset.addresses or []]
    if not found:
        raise RuntimeError(f"Service {namespace}/{name} has no address to block")
    return sorted(set(found))


@contextmanager
def egress_blocked(target: Target, namespace: str, deployment, blocked: Sequence[str]) -> Iterator[str]:
    """Run the block with the Deployment's pods unable to reach `blocked`; the policy is deleted on exit. Yields its name."""
    labels = dict(deployment.spec.selector.match_labels)
    name = f"journey-block-{uuid.uuid4().hex[:8]}"
    body = egress_block_policy(name, labels, blocked)
    body["metadata"]["labels"] = {"nebari.dev/test-journey": "true"}
    api = networking_api(target)
    api.create_namespaced_network_policy(namespace=namespace, body=body)
    try:
        yield name
    finally:
        try:
            api.delete_namespaced_network_policy(name=name, namespace=namespace)
        except ApiException as error:
            if error.status != NOT_FOUND:  # the session sweep may have removed it first
                raise
