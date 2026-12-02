"""F11 only (Q37): the operator Deployment's internal gateway setting.

This is the one place the suite patches a Deployment. internal_gateway_name
sets LLM_INTERNAL_GATEWAY_NAME on the operator Deployment for the length of
a with block and puts back the value it read before the change, also when
the block raises. It refuses a target whose operator_reconfig_allowed is
false before it reads or changes anything. A run killed inside the block
skips the restore; preflight then fails the next session naming the setting,
and make -C dev integration-up puts the profile's value back.
"""

import logging
import time
from collections.abc import Iterator
from contextlib import contextmanager

from kubernetes import client

from llm_journeys.target import Target

log = logging.getLogger(__name__)

INTERNAL_GATEWAY_ENV = "LLM_INTERNAL_GATEWAY_NAME"
# The generated patch API defaults to JSON Patch, and kubernetes client
# 37.0.3's rest.py swaps that to strategic merge only for a dict body; naming
# the type keeps the merge of containers and env by name explicit.
STRATEGIC_MERGE = "application/strategic-merge-patch+json"
POLL_INTERVAL = 2.0


def _where(target: Target) -> str:
    return f"{target.namespace}/{target.operator_deployment}"


def _read_setting(target: Target, apps: client.AppsV1Api) -> tuple[str, str]:
    """(container name, value) of the container that sets LLM_INTERNAL_GATEWAY_NAME."""
    deployment = apps.read_namespaced_deployment(name=target.operator_deployment, namespace=target.namespace)
    for container in deployment.spec.template.spec.containers or []:
        for env in container.env or []:
            if env.name == INTERNAL_GATEWAY_ENV:
                if env.value is None:
                    raise RuntimeError(
                        f"operator Deployment {_where(target)} sets {INTERNAL_GATEWAY_ENV} from a source, not a value"
                    )
                return container.name, env.value
    raise RuntimeError(f"operator Deployment {_where(target)}: no container sets {INTERNAL_GATEWAY_ENV}")


def internal_gateway_setting(target: Target, apps: client.AppsV1Api) -> str:
    """The operator Deployment's current LLM_INTERNAL_GATEWAY_NAME, read from the live object."""
    return _read_setting(target, apps)[1]


def _rollout_state(deployment, generation: int) -> str | None:
    """None when the rollout of `generation` is complete, else what it is waiting for.

    The checks of kubectl rollout status for a Deployment
    (k8s.io/kubectl/pkg/polymorphichelpers/rollout_status.go, DeploymentStatusViewer).
    """
    status = deployment.status
    if status is None or (status.observed_generation or 0) < generation:
        return f"generation {generation} not yet observed"
    for condition in status.conditions or []:
        if condition.type == "Progressing" and condition.reason == "ProgressDeadlineExceeded":
            raise RuntimeError(f"rollout exceeded its progress deadline: {condition.message}")
    want = deployment.spec.replicas if deployment.spec.replicas is not None else 1
    updated = status.updated_replicas or 0
    if updated < want:
        return f"{updated} of {want} replicas updated"
    if (status.replicas or 0) > updated:
        return f"{(status.replicas or 0) - updated} old replicas pending termination"
    if (status.available_replicas or 0) < updated:
        return f"{status.available_replicas or 0} of {updated} updated replicas available"
    return None


def _set(target: Target, apps: client.AppsV1Api, container: str, value: str, *, timeout: float,
         interval: float) -> None:
    """Patch the setting to `value` and wait until the rollout completes."""
    log.info("F11: setting %s=%s on operator Deployment %s", INTERNAL_GATEWAY_ENV, value, _where(target))
    body = {"spec": {"template": {"spec": {"containers": [
        {"name": container, "env": [{"name": INTERNAL_GATEWAY_ENV, "value": value}]}]}}}}
    patched = apps.patch_namespaced_deployment(
        name=target.operator_deployment, namespace=target.namespace, body=body, _content_type=STRATEGIC_MERGE
    )
    generation = patched.metadata.generation
    deadline = time.monotonic() + timeout
    while True:
        waiting = _rollout_state(
            apps.read_namespaced_deployment(name=target.operator_deployment, namespace=target.namespace), generation
        )
        if waiting is None:
            return
        if time.monotonic() >= deadline:
            raise TimeoutError(
                f"timed out after {timeout:g}s waiting for operator Deployment {_where(target)} to roll out "
                f"{INTERNAL_GATEWAY_ENV}={value}: {waiting}"
            )
        time.sleep(interval)


@contextmanager
def internal_gateway_name(target: Target, apps: client.AppsV1Api, name: str, *, timeout: float = 180,
                          interval: float = POLL_INTERVAL) -> Iterator[None]:
    """Run the block with the operator's LLM_INTERNAL_GATEWAY_NAME set to `name`, rolled out.

    Raises before any read or change when target.operator_reconfig_allowed
    is false. On exit, also on error, patches back the value read before the
    change and waits for that rollout.
    """
    if not target.operator_reconfig_allowed:
        raise RuntimeError(
            f"target {target.name}: operator_reconfig_allowed is false, so the operator's "
            f"{INTERNAL_GATEWAY_ENV} may not be changed (F11 runs on kind-dev only, Q37)"
        )
    container, original = _read_setting(target, apps)
    try:
        _set(target, apps, container, name, timeout=timeout, interval=interval)
        yield
    finally:
        _set(target, apps, container, original, timeout=timeout, interval=interval)
