"""Tests for llm_journeys.operator: F11's change to the operator's internal gateway setting. No cluster."""

import pytest
from kubernetes.client.rest import ApiException

from llm_journeys import operator
from tests_lib.fakes import FakeApps, make_target

NS = "llm-operator-system"
DEPLOYMENT = (NS, "llm-operator")
ENV = "LLM_INTERNAL_GATEWAY_NAME"
MISSING = "journey-no-such-gateway"


def operator_apps(value="nebari-gateway", **kwargs) -> FakeApps:
    return FakeApps({DEPLOYMENT: {"LLM_EXTERNAL_GATEWAY_NAME": "nebari-gateway", ENV: value}}, **kwargs)


def patched_values(apps: FakeApps) -> list[str]:
    """The LLM_INTERNAL_GATEWAY_NAME value each patch set, in order."""
    values = []
    for _, _, body, _ in apps.patches:
        for container in body["spec"]["template"]["spec"]["containers"]:
            values += [env["value"] for env in container["env"] if env["name"] == ENV]
    return values


def test_setting_reads_the_operator_deployment():
    apps = operator_apps("some-gateway")
    assert operator.internal_gateway_setting(make_target(), apps) == "some-gateway"
    assert apps.reads == [DEPLOYMENT]


def test_setting_raises_when_no_container_sets_it():
    apps = FakeApps({DEPLOYMENT: {"LLM_EXTERNAL_GATEWAY_NAME": "nebari-gateway"}})
    with pytest.raises(RuntimeError, match=f"{NS}/llm-operator.*{ENV}"):
        operator.internal_gateway_setting(make_target(), apps)


def test_refuses_when_reconfig_not_allowed():
    apps = operator_apps()
    target = make_target(operator_reconfig_allowed=False)
    entered = False
    with pytest.raises(RuntimeError, match="operator_reconfig_allowed"):
        with operator.internal_gateway_name(target, apps, MISSING, interval=0):
            entered = True
    assert not entered
    assert apps.patches == []
    assert apps.env[DEPLOYMENT][ENV] == "nebari-gateway"


def test_sets_the_name_inside_and_restores_on_exit():
    apps = operator_apps()
    target = make_target()
    with operator.internal_gateway_name(target, apps, MISSING, interval=0):
        assert apps.env[DEPLOYMENT][ENV] == MISSING
    assert apps.env[DEPLOYMENT][ENV] == "nebari-gateway"
    assert patched_values(apps) == [MISSING, "nebari-gateway"]
    # A strategic merge of the one env entry, on the container that sets it.
    _, _, body, content_type = apps.patches[0]
    assert content_type == "application/strategic-merge-patch+json"
    assert body == {"spec": {"template": {"spec": {"containers": [
        {"name": "main", "env": [{"name": ENV, "value": MISSING}]}]}}}}


def test_reads_value_before_change():
    # The restored value is what the Deployment held, not the target's expected one.
    apps = operator_apps("a-gateway-the-profile-did-not-set")
    target = make_target(internal_gateway_name="nebari-gateway")
    with operator.internal_gateway_name(target, apps, MISSING, interval=0):
        pass
    assert patched_values(apps) == [MISSING, "a-gateway-the-profile-did-not-set"]
    assert apps.env[DEPLOYMENT][ENV] == "a-gateway-the-profile-did-not-set"


def test_restores_read_value_when_body_raises():
    apps = operator_apps()
    with pytest.raises(ValueError, match="body failed"):
        with operator.internal_gateway_name(make_target(), apps, MISSING, interval=0):
            raise ValueError("body failed")
    assert patched_values(apps) == [MISSING, "nebari-gateway"]
    assert apps.env[DEPLOYMENT][ENV] == "nebari-gateway"


def test_restores_when_the_rollout_never_completes():
    # The first patch lands but its rollout is never observed: the read value
    # is still put back before the timeout is raised.
    apps = operator_apps(rollout_reads=10_000)
    with pytest.raises(TimeoutError, match=f"{NS}/llm-operator"):
        with operator.internal_gateway_name(make_target(), apps, MISSING, timeout=0, interval=0):
            pytest.fail("the body must not run before the rollout completes")
    assert patched_values(apps)[-1] == "nebari-gateway"
    assert apps.env[DEPLOYMENT][ENV] == "nebari-gateway"


def test_waits_for_the_rollout_before_the_body():
    apps = operator_apps(rollout_reads=3)
    with operator.internal_gateway_name(make_target(), apps, MISSING, interval=0):
        reads_inside = len(apps.reads)
    # One read of the setting, then reads until the new generation is observed.
    assert reads_inside >= 1 + 3


def test_a_failed_first_patch_changes_nothing_and_raises():
    apps = operator_apps()
    apps.patch_errors.append(ApiException(status=403, reason="Forbidden"))
    with pytest.raises(ApiException):
        with operator.internal_gateway_name(make_target(), apps, MISSING, interval=0):
            pytest.fail("the body must not run when the change failed")
    assert apps.env[DEPLOYMENT][ENV] == "nebari-gateway"
