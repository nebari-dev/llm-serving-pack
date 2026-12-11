"""F16: spend limits, on kind-dev with `make integration-up WITH_LIMITS=1`.

A person with a limit of 0 is over it from the first call (Over is
spent >= limit), so the cases need no spend: the limit alone decides. The
checker (limit-checker/) answers 429 with `x-llm-limit: exceeded` for that
person on the internal endpoint with their token and on the external endpoint
with their API key; another person on the same model keeps getting 200.

  test_effective_limit_follows_the_rule     journey 5, through the limits API as an admin
  test_over_limit_refused_on_both_paths     journey 6, pack half
  test_checker_scaled_to_zero_fails_open    journey 9: the checker itself unreachable
  test_openmeter_outage_fails_open          journey 9: OpenMeter blocked from the checker
  test_telemetry_is_optional                journey 11, pack half: no, unreachable and reachable collector

Limits are cluster-wide state: LimitsClient puts back what a test changed
(its restore), and the checker, which two tests change, comes back through
the llm_journeys.checker context managers.

No API key or token is an argument of a function that can raise: they stay in
zero-argument closures, as in test_usage.py.
"""

import time
from collections.abc import Callable
from dataclasses import dataclass
from decimal import Decimal

import pytest
from kubernetes import client

from llm_journeys import checker, groups, limits, tracing
from llm_journeys.tokens import token_claims

CONVERGE_TIMEOUT = 240  # see test_models.CONVERGE_TIMEOUT
LIMIT_TIMEOUT = 240  # the checker's watch, its first spend load and the owner lookup, on a loaded host
ADMIN_GROUP = "llm-usage-admins"  # LLM_LIMITS_ADMIN_GROUPS' default
# The outage case sets LLM_SPEND_REFRESH to OUTAGE_REFRESH. A policy does not cut a
# connection that is already open, and the checker keeps its OpenMeter connection
# alive while it refreshes every 30 s; with a refresh slower than Go's 90 s idle
# connection timeout the connection is gone before the next refresh, which then
# has to dial, and the dial is what the policy stops. A healthy checker's spend_age
# never passes OUTAGE_REFRESH, so a value above OUTAGE_AGE is a refresh that failed.
OUTAGE_REFRESH = "100s"
OUTAGE_AGE = 125
OUTAGE_TIMEOUT = 360
TELEMETRY_TIMEOUT = 90
COLLECTOR_HTTP = "http://opentelemetry-collector.monitoring.svc:4318"
OTEL_FAST = {"OTEL_METRIC_EXPORT_INTERVAL": "5000", "OTEL_BSP_SCHEDULE_DELAY": "1000"}


@pytest.fixture
def admin_group(target, request):
    """The limits admin group, made when the realm has none and removed again then (kind-dev's realm has none)."""
    keycloak_groups = groups.KeycloakGroups(target.keycloak)
    made = None
    if not any(g.get("name") == ADMIN_GROUP for g in keycloak_groups.list(ADMIN_GROUP)):
        made = keycloak_groups.create(ADMIN_GROUP)
    yield ADMIN_GROUP
    if made is not None and not request.config.getoption("--keep"):
        keycloak_groups.delete(made)


@pytest.fixture
def limits_api(target, request, admin_group, scratch_user, user_token):
    """A LimitsClient for a scratch admin; what a test wrote is removed and the default put back at teardown."""
    admin = scratch_user(groups=[target.llm_group, admin_group])
    api = limits.LimitsClient(target.key_manager, lambda: user_token(*admin))
    api.snapshot()
    yield api
    if request.config.getoption("--keep"):
        return
    api.restore()


@dataclass
class Caller:
    user: tuple[str, str]
    sub: str
    key: object  # ApiKey


@pytest.fixture
def callers(target, scratch_model, scratch_user, user_token, api_key):
    """factory(n) -> (served model name, n callers, each a member of the model's group with a key of their own)."""

    def make(count: int):
        model = scratch_model(public=False, groups=[target.llm_group])
        served = model["spec"]["model"]["name"]
        people = []
        for _ in range(count):
            user = scratch_user(groups=[target.llm_group])
            key = api_key(model["metadata"]["name"], user=user, description="journey F16")
            people.append(Caller(user, token_claims(user_token(*user))["sub"], key))
        return served, people

    return make


class Paths:
    """What a caller sends: the internal endpoint with their token, the external endpoint with their key."""

    def __init__(self, target, served: str, user_token):
        self._target, self._served, self._user_token = target, served, user_token

    def internal(self, who: Caller) -> Callable[[], limits.Reply]:
        return lambda: limits.chat(self._target.internal, self._served, self._user_token(*who.user))

    def external(self, who: Caller) -> Callable[[], limits.Reply]:
        return lambda: limits.chat(self._target.external, self._served, who.key.secret)


def _warm(paths: Paths, who: Caller) -> None:
    """Both of the caller's paths answer 200, with no limit anywhere that applies to them."""
    limits.wait_for(paths.internal(who), limits.passed, timeout=CONVERGE_TIMEOUT, description="the token path")
    limits.wait_for(paths.external(who), limits.passed, timeout=CONVERGE_TIMEOUT, description="the key path")


@pytest.mark.feature("F16")
@pytest.mark.integration
def test_effective_limit_follows_the_rule(target, scratch_team, limits_api, scratch_user, user_token):
    g1, g2, g3 = scratch_team(), scratch_team(), scratch_team()
    in_g1 = scratch_user(groups=[target.llm_group, g1])
    override = scratch_user(groups=[target.llm_group, g1])
    in_g1_g2 = scratch_user(groups=[target.llm_group, g1, g2])
    in_g1_g3 = scratch_user(groups=[target.llm_group, g1, g3])
    in_none = scratch_user(groups=[target.llm_group])
    subject = lambda user: token_claims(user_token(*user))["sub"]  # noqa: E731
    group_in_token = lambda user, name: next(g for g in token_claims(user_token(*user))["groups"]  # noqa: E731
                                              if g.rstrip("/").endswith(name))

    limits_api.put_default("100")
    limits_api.put_group(group_in_token(in_g1, g1), "200")
    limits_api.put_group(group_in_token(in_g1_g2, g2), "300")
    limits_api.put_group(group_in_token(in_g1_g3, g3), None)  # no limit: higher than any amount
    limits_api.put_person(subject(override), "50", name=override[0])

    def mine(user):
        return limits.LimitsClient(target.key_manager, lambda: user_token(*user)).me()

    cases = {
        "a person with an override": (override, "50", "person"),
        "a member of one group": (in_g1, "200", "group"),
        "a member of two groups: the higher wins": (in_g1_g2, "300", "group"),
        "a member of a group with no limit: no limit is higher than any amount": (in_g1_g3, None, "group"),
        "a person in no group gets the default": (in_none, "100", "default"),
    }
    got = {name: mine(user) for name, (user, _, _) in cases.items()}
    problems = []
    for name, (_, want_limit, want_source) in cases.items():
        answer = got[name]
        if answer["source"] != want_source:
            problems.append(f"{name}: source {answer['source']!r}, want {want_source!r}")
        have = answer["limit"]
        if (have is None) != (want_limit is None) or (have is not None and Decimal(have) != Decimal(want_limit)):
            problems.append(f"{name}: limit {have!r}, want {want_limit!r}")
    assert not problems, problems

    # The admin's own view lists what was written.
    listed = limits_api.list()
    assert Decimal(listed["default"]["limit"]) == Decimal("100")
    assert {p["subject"] for p in listed["people"]} >= {subject(override)}


@pytest.mark.feature("F16")
@pytest.mark.integration
def test_limits_api_is_admin_only_and_takes_decimal_strings(target, limits_api, scratch_user, user_token):
    outsider = scratch_user(groups=[target.llm_group])
    api = limits.LimitsClient(target.key_manager, lambda: user_token(*outsider))
    limits_api.track("default")  # so a regression that lets these PUTs through is still undone at teardown
    assert api.raw("PUT", "/api/limits/default", {"limit": "5"}).status == 403, "a person outside the admin group"
    assert api.raw("GET", "/api/limits").status == 403, "listing, outside the admin group"
    assert limits_api.raw("PUT", "/api/limits/default", {"limit": 10}).status == 400, "a JSON number"
    assert limits_api.raw("PUT", "/api/limits/default", {"limit": "-1"}).status == 400, "a negative amount"
    assert limits_api.raw("PUT", "/api/limits/default", {}).status == 400, "no limit at all"


@pytest.mark.feature("F16")
@pytest.mark.integration
def test_over_limit_refused_on_both_paths_while_others_pass(target, limits_api, callers, user_token):
    served, (over, other) = callers(2)
    paths = Paths(target, served, user_token)
    for who in (over, other):
        _warm(paths, who)

    limits_api.put_person(over.sub, "0", name=over.user[0])
    limits.wait_for(paths.internal(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, token on llm-internal")
    limits.wait_for(paths.external(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, key on llm")
    # Every other caller of the same model is untouched.
    assert paths.internal(other)().status == 200, "another person's token"
    assert paths.external(other)().status == 200, "another person's key"
    problems = limits.refusal_problems(paths.internal(over)()) + limits.refusal_problems(paths.external(over)())
    assert not problems, problems

    # Taking the limit away lets the person through again.
    limits_api.delete_person(over.sub)
    limits.wait_for(paths.internal(over), limits.passed, timeout=LIMIT_TIMEOUT, description="after the limit was removed")
    limits.wait_for(paths.external(over), limits.passed, timeout=LIMIT_TIMEOUT, description="after the limit was removed, key")


@pytest.fixture
def over_and_under(target, limits_api, callers, user_token):
    """(paths, over, under): `over` has a limit of 0 and is refused, `under` has a limit nobody reaches and passes."""
    served, (over, under) = callers(2)
    paths = Paths(target, served, user_token)
    for who in (over, under):
        _warm(paths, who)
    limits_api.put_person(over.sub, "0", name=over.user[0])
    limits_api.put_person(under.sub, "1000000", name=under.user[0])
    limits.wait_for(paths.internal(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, token")
    limits.wait_for(paths.external(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, key")
    return paths, over, under


@pytest.fixture
def apps(target):
    return client.AppsV1Api(target.cluster.core.api_client)


def _checker(target, apps):
    return checker.named(apps, target.namespace, checker.CHECKER_SUFFIX)


@pytest.mark.feature("F16")
@pytest.mark.integration
def test_checker_scaled_to_zero_fails_open(target, apps, over_and_under):
    paths, over, under = over_and_under
    deployment = _checker(target, apps)
    with checker.scaled_to_zero(apps, target.namespace, deployment.metadata.name):
        limits.wait_for(paths.internal(over), limits.passed, timeout=CONVERGE_TIMEOUT,
                        description="over, token, checker at zero")
        limits.wait_for(paths.external(over), limits.passed, timeout=CONVERGE_TIMEOUT,
                        description="over, key, checker at zero")
        assert paths.internal(under)().status == 200
    limits.wait_for(paths.internal(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, checker back")


@pytest.mark.feature("F16")
@pytest.mark.integration
def test_openmeter_outage_fails_open(target, apps, over_and_under):
    paths, over, under = over_and_under
    deployment = _checker(target, apps)
    name = deployment.metadata.name
    openmeter = checker.addresses_of(target, target.openmeter_cluster_url)
    telemetry = {"OTEL_EXPORTER_OTLP_ENDPOINT": COLLECTOR_HTTP, "LLM_SPEND_REFRESH": OUTAGE_REFRESH, **OTEL_FAST}
    with checker.env_changed(apps, target.namespace, name, checker.CHECKER_CONTAINER, telemetry):
        limits.wait_for(paths.internal(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, spend loaded")
        limits.wait_for(paths.internal(under), limits.passed, timeout=LIMIT_TIMEOUT, description="under, spend loaded")
        with checker.egress_blocked(target, target.namespace, deployment, openmeter):
            blocked_at = time.monotonic()
            age = _wait_for(lambda: checker.gauge_max(
                checker.checker_points(target, int(time.monotonic() - blocked_at) + 15), checker.METRIC_SPEND_AGE),
                lambda value: value is not None and value > OUTAGE_AGE, OUTAGE_TIMEOUT,
                f"{checker.METRIC_SPEND_AGE} above {OUTAGE_AGE} s with OpenMeter blocked")
            assert age > OUTAGE_AGE
            # The last totals are kept: the person under the limit passes, the one over stays refused.
            assert paths.internal(under)().status == 200, "under, token, OpenMeter blocked"
            assert paths.external(under)().status == 200, "under, key, OpenMeter blocked"
            problems = limits.refusal_problems(paths.internal(over)()) + limits.refusal_problems(paths.external(over)())
            assert not problems, f"over, OpenMeter blocked: {problems}"

            # After a restart the checker has no totals at all: everyone passes, and the counter says why.
            restarted_at = time.monotonic()
            checker.restart(apps, target.namespace, name)
            limits.wait_for(paths.internal(over), limits.passed, timeout=LIMIT_TIMEOUT,
                            description="over, token, checker restarted with OpenMeter blocked")
            limits.wait_for(paths.external(over), limits.passed, timeout=LIMIT_TIMEOUT,
                            description="over, key, checker restarted with OpenMeter blocked")
            total = _wait_for(lambda: checker.counter_total(
                checker.checker_points(target, int(time.monotonic() - restarted_at) + 15), checker.METRIC_FAIL_OPEN,
                reason="spend_not_loaded"), lambda value: value > 0, TELEMETRY_TIMEOUT,
                f"{checker.METRIC_FAIL_OPEN}{{reason=spend_not_loaded}} above 0")
            assert total > 0
        # OpenMeter reachable again: the next refresh brings the totals back and the person is refused.
        limits.wait_for(paths.internal(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, OpenMeter back")


def _wait_for(read, accept, timeout: float, description: str):
    deadline = time.monotonic() + timeout
    while True:
        value = read()
        if accept(value):
            return value
        if time.monotonic() >= deadline:
            raise TimeoutError(f"{description}: last value {value!r} after {timeout:g} s")
        time.sleep(checker.POLL_INTERVAL)


@pytest.mark.feature("F16")
@pytest.mark.integration
@pytest.mark.parametrize("collector", ["none", "unreachable", "reachable"])
def test_telemetry_is_optional(target, apps, over_and_under, collector):
    paths, over, under = over_and_under
    deployment = _checker(target, apps)
    changes = {
        "none": {"OTEL_EXPORTER_OTLP_ENDPOINT": None, "OTEL_SDK_DISABLED": None},
        "unreachable": {"OTEL_EXPORTER_OTLP_ENDPOINT": "http://journey-no-such-collector.invalid:4318", **OTEL_FAST},
        "reachable": {"OTEL_EXPORTER_OTLP_ENDPOINT": COLLECTOR_HTTP, **OTEL_FAST},
    }[collector]
    started = time.monotonic()
    with checker.env_changed(apps, target.namespace, deployment.metadata.name, checker.CHECKER_CONTAINER, changes):
        # Journeys 2 and 6 still hold: the limit is enforced, the others pass.
        limits.wait_for(paths.internal(over), limits.refused, timeout=LIMIT_TIMEOUT, description=f"over, collector {collector}")
        limits.wait_for(paths.external(over), limits.refused, timeout=LIMIT_TIMEOUT, description=f"over, key, collector {collector}")
        assert paths.internal(under)().status == 200
        assert paths.external(under)().status == 200
        if collector == "reachable":
            window = int(time.monotonic() - started) + 30
            checks = _wait_for(lambda: checker.counter_total(checker.checker_points(target, window), checker.METRIC_CHECKS),
                               lambda value: value > 0, TELEMETRY_TIMEOUT, f"{checker.METRIC_CHECKS} above 0")
            refusals = _wait_for(
                lambda: checker.counter_total(checker.checker_points(target, window), checker.METRIC_REFUSALS),
                lambda value: value > 0, TELEMETRY_TIMEOUT, f"{checker.METRIC_REFUSALS} above 0")
            assert checks >= refusals > 0
            tracing.wait_for_spans(target, lambda s: s.service_name == checker.CHECKER_SERVICE, timeout=TELEMETRY_TIMEOUT,
                                   window=window)
    # The block's exit restored the checker; it is Ready again with the profile's own settings.
    limits.wait_for(paths.internal(over), limits.refused, timeout=LIMIT_TIMEOUT, description="over, profile settings back")
