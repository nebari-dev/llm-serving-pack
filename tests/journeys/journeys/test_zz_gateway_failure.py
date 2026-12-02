"""F11: endpoint conditions report a broken internal gateway, and heal.

The one test that changes provisioning state (Q37): it points the operator's
LLM_INTERNAL_GATEWAY_NAME at a Gateway that does not exist and puts the read
value back on exit. The file name sorts last and the collection hook orders
F11 after every other feature, so no other test runs while the setting is
wrong. With one shared Gateway on kind-dev (Q61) the external gateway name is
untouched, so only the internal endpoint breaks.
"""

import pytest
from kubernetes import client

from llm_journeys import models, operator

MISSING_GATEWAY = "journey-no-such-gateway"
INTERNAL = "InternalEndpointReady"
EXTERNAL = "ExternalEndpointReady"
HEALTHY = ("True", "Applied")

CONDITION_TIMEOUT = 120  # a fresh model's endpoint condition turns True once the gateway accepts the route
# The new operator pod reconciles every model when it starts; the route then
# names the missing Gateway, which never reports on it.
PENDING_TIMEOUT = 120
# The operator keeps RoutePending for its 2 minute window (routePendingWindow,
# operator/internal/controller/route_acceptance.go) and re-checks every 5 s.
NOT_ACCEPTED_TIMEOUT = 2 * 60 + 60
HEAL_TIMEOUT = 180  # after the restore's rollout: the operator re-points the route and the Gateway accepts it


def assert_external_healthy(model: dict, when: str) -> None:
    conditions = models.endpoint_conditions(model)
    assert conditions.get(EXTERNAL) == HEALTHY, f"{EXTERNAL} {when}: {conditions.get(EXTERNAL)}"


@pytest.mark.feature("F11")
@pytest.mark.integration
def test_missing_internal_gateway_reported_and_heals(target, scratch_model):
    made = scratch_model()
    name, generation = made["metadata"]["name"], made["metadata"]["generation"]
    for condition in (INTERNAL, EXTERNAL):
        models.wait_condition(target, "LLMModel", name, condition, status="True", reason="Applied",
                              timeout=CONDITION_TIMEOUT)

    apps = client.AppsV1Api(target.cluster.core.api_client)
    with operator.internal_gateway_name(target, apps, MISSING_GATEWAY):
        model = models.wait_condition(target, "LLMModel", name, INTERNAL, status="Unknown", reason="RoutePending",
                                      timeout=PENDING_TIMEOUT)
        assert_external_healthy(model, "while the internal route is pending")
        model = models.wait_condition(target, "LLMModel", name, INTERNAL, status="False",
                                      reason="RouteNotAccepted", timeout=NOT_ACCEPTED_TIMEOUT)
        assert_external_healthy(model, "once the internal route is not accepted")

    # Healed by the restored setting alone: the model was never edited.
    model = models.wait_condition(target, "LLMModel", name, INTERNAL, status="True", reason="Applied",
                                  timeout=HEAL_TIMEOUT)
    assert_external_healthy(model, "after the heal")
    assert models.endpoint_conditions(model).get(INTERNAL) == HEALTHY
    assert model["metadata"]["generation"] == generation, "the model's spec changed during F11"
