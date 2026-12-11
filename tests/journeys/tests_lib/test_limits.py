"""llm_journeys.limits and llm_journeys.checker: the F16 and F17 helpers. No cluster.

The limits API fake answers with the shapes key-manager/internal/limits/handler.go
writes; the metric text is the shape the collector's debug exporter prints
(see the checker module's docstring).
"""

import json
from decimal import Decimal

import pytest

from llm_journeys import checker, limits, usage
from llm_journeys.target import Endpoint
from tests_lib.fakes import http_fake

REFUSAL_BODY = {"error": {"message": "spend limit reached", "type": "spend_limit_exceeded", "code": "spend_limit_exceeded"}}


def reply(status=200, headers=None, body=""):
    return limits.Reply(status, {k.lower(): v for k, v in (headers or {}).items()}, body)


# --- replies -----------------------------------------------------------------------


@pytest.mark.parametrize(
    "answer, refused, passed, problems",
    [
        pytest.param(reply(200), False, True, ["status 200, want 429", "no x-llm-limit: exceeded header",
                                               "body is not the OpenAI error shape"], id="ok"),
        pytest.param(reply(429, {"x-llm-limit": "exceeded"}, json.dumps(REFUSAL_BODY)), True, False, [], id="refusal"),
        pytest.param(reply(429, {"X-LLM-Limit": "exceeded"}, json.dumps(REFUSAL_BODY)), True, False, [],
                     id="header name in any case"),
        pytest.param(reply(429, {}, json.dumps(REFUSAL_BODY)), False, False, ["no x-llm-limit: exceeded header"],
                     id="a provider's own 429 has no header"),
        pytest.param(reply(429, {"x-llm-limit": "exceeded", "retry-after": "5"}, json.dumps(REFUSAL_BODY)), True, False,
                     ["a Retry-After header: a limit that resets next month is not retryable"], id="retry-after"),
        pytest.param(reply(429, {"x-llm-limit": "exceeded"}, "not json"), True, False,
                     ["body is not the OpenAI error shape"], id="body not json"),
        pytest.param(reply(429, {"x-llm-limit": "exceeded"}, json.dumps({"error": {"type": "rate_limit"}})), True, False,
                     ["error type 'rate_limit', want 'spend_limit_exceeded'"], id="wrong type"),
        pytest.param(reply(403, {"x-llm-limit": "exceeded"}, json.dumps(REFUSAL_BODY)), False, False,
                     ["status 403, want 429"], id="header on another status"),
    ],
)
def test_reply_classification(answer, refused, passed, problems):
    assert limits.refused(answer) is refused
    assert limits.passed(answer) is passed
    assert limits.refusal_problems(answer) == problems


def test_a_failure_names_status_and_header_never_the_request():
    text = limits.describe(reply(500, {"x-llm-limit": "exceeded", "authorization": "Bearer secret-token"}, "boom"))
    assert "500" in text and "exceeded" in text
    assert "secret-token" not in text


def test_wait_for_returns_the_first_accepted_reply_and_times_out_with_the_last():
    answers = iter([reply(200), reply(200), reply(429, {"x-llm-limit": "exceeded"}, json.dumps(REFUSAL_BODY))])
    assert limits.wait_for(lambda: next(answers), limits.refused, timeout=5, description="x", interval=0).status == 429

    with pytest.raises(TimeoutError, match=r"over: .*status 200"):
        limits.wait_for(lambda: reply(200), limits.refused, timeout=0, description="over", interval=0)


def test_wait_for_retries_connection_errors_only():
    import httpx

    calls = []

    def call():
        calls.append(1)
        if len(calls) == 1:
            raise httpx.ConnectError("not up yet")
        return reply(200)

    assert limits.wait_for(call, limits.passed, timeout=5, description="x", interval=0).status == 200
    with pytest.raises(ValueError):
        limits.wait_for(lambda: (_ for _ in ()).throw(ValueError("bug")), limits.passed, timeout=5, description="x", interval=0)


# --- the limits API -------------------------------------------------------------------


class FakeLimits:
    """The key manager's limits routes over an in-memory set."""

    def __init__(self, default=None, groups=None, people=None):
        self.default, self.groups, self.people = default, dict(groups or {}), dict(people or {})
        self.admin = True

    def __call__(self, request):
        path, _, query = request.path.partition("?")
        if path == "/api/limits/me":
            return 200, {"subject": "s", "spent": "0.00", "limit": self.default, "source": "default", "over": False}
        if not self.admin:
            return 403, "forbidden: not a limits admin"
        body = json.loads(request.body) if request.body else {}
        key = (request.method, path)
        if key == ("GET", "/api/limits"):
            return 200, {
                "default": None if self.default is None else {"limit": self.default},
                "groups": [{"group": g, "limit": v} for g, v in sorted(self.groups.items())],
                "people": [{"subject": s, "username": "", "limit": v} for s, v in sorted(self.people.items())],
            }
        if key == ("PUT", "/api/limits/default"):
            self.default = body["limit"]
            return 200, {"limit": self.default}
        if key == ("PUT", "/api/limits/groups"):
            self.groups[body["group"]] = body["limit"]
            return 200, body
        if key == ("PUT", "/api/limits/people"):
            self.people[body["subject"]] = body["limit"]
            return 200, body
        if key == ("DELETE", "/api/limits/default"):
            self.default = None
            return 204, ""
        if key == ("DELETE", "/api/limits/groups"):
            self.groups.pop(query.removeprefix("group=").replace("%2F", "/"), None)
            return 204, ""
        if key == ("DELETE", "/api/limits/people"):
            self.people.pop(query.removeprefix("subject="), None)
            return 204, ""
        return 404, "not found"


def api_for(base_url, token=lambda: "tok"):
    return limits.LimitsClient(Endpoint(base_url, True), token)


def test_put_bodies_carry_decimal_strings_and_null_means_no_limit():
    fake = FakeLimits()
    with http_fake(fake) as (base_url, received):
        api = api_for(base_url)
        api.put_default("100")
        api.put_group("/team-a", None)
        api.put_person("sub-1", "0", name="alice")
    bodies = [json.loads(r.body) for r in received]
    assert bodies == [{"limit": "100"}, {"group": "/team-a", "limit": None}, {"subject": "sub-1", "name": "alice", "limit": "0"}]
    assert [r.header_values("Authorization") for r in received] == [["Bearer tok"]] * 3


def test_restore_removes_what_a_test_added_and_puts_back_what_it_changed():
    fake = FakeLimits(default="10", groups={"/old": "5"}, people={"keep": "7"})
    with http_fake(fake) as (base_url, _):
        api = api_for(base_url)
        api.snapshot()
        api.put_default("100")
        api.put_group("/old", "999")
        api.put_group("/new", "1")
        api.put_person("fresh", "0")
        api.delete_person("keep")
        api.restore()
    assert Decimal(fake.default) == Decimal("10")
    assert fake.groups == {"/old": "5"}
    assert fake.people == {"keep": "7"}


def test_restore_removes_a_default_the_test_added():
    fake = FakeLimits()
    with http_fake(fake) as (base_url, _):
        api = api_for(base_url)
        api.snapshot()
        api.put_default("100")
        api.restore()
    assert fake.default is None


def test_restore_without_a_snapshot_is_refused():
    with pytest.raises(RuntimeError, match="snapshot"):
        api_for("http://127.0.0.1:1").restore()


def test_a_refusal_from_the_api_raises_with_status_and_text_only():
    fake = FakeLimits()
    fake.admin = False
    with http_fake(fake) as (base_url, _):
        api = api_for(base_url, token=lambda: "secret-token")
        with pytest.raises(limits.LimitsError, match="403") as error:
            api.put_default("5")
        raw = api.raw("PUT", "/api/limits/default", {"limit": "5"})
    assert "secret-token" not in str(error.value)
    assert raw.status == 403


def test_me_and_list_return_the_answers():
    with http_fake(FakeLimits(default="10")) as (base_url, _):
        api = api_for(base_url)
        assert api.me()["source"] == "default"
        assert api.list()["default"] == {"limit": "10"}


# --- OpenMeter rows by tags ----------------------------------------------------------------


def test_tag_rows_read_each_group_by_key_and_value():
    body = {"data": [
        {"value": 2, "subject": "s1", "groupBy": {"surface": "app", "agent": "pi", "instance": "i1"}},
        {"value": 1, "subject": "s1", "groupBy": {"surface": None, "agent": None, "instance": None}},
        {"value": 3.0, "subject": "s2", "groupBy": {}},
        {"value": 4, "groupBy": {}},
    ]}
    assert usage.tag_rows(body) == [
        usage.TagRow("s1", "app", "pi", "i1", 2),
        usage.TagRow("s1", "", "", "", 1),
        usage.TagRow("s2", "", "", "", 3),
        usage.TagRow("", "", "", "", 4),
    ]


@pytest.mark.parametrize("body", [[], {}, {"data": "x"}, {"data": [{"groupBy": {}}]}, {"data": [{"value": "1", "groupBy": {}}]}])
def test_tag_rows_refuse_a_body_that_is_not_rows(body):
    with pytest.raises(RuntimeError):
        usage.tag_rows(body)


def test_openmeter_asks_for_the_four_group_bys_once_each():
    seen = []

    def respond(request):
        seen.append(request.path)
        return 200, {"data": []}

    from datetime import UTC, datetime

    with http_fake(respond) as (base_url, _):
        usage.OpenMeterUsage(Endpoint(base_url, True)).tag_rows(datetime(2026, 12, 11, 10, 30, 45, tzinfo=UTC))
    [path] = seen
    assert path.startswith("/api/v1/meters/llm_requests/query?")
    assert "from=2026-12-11T10%3A30%3A45Z" in path
    for key in ("subject", "surface", "agent", "instance"):
        assert path.count(f"groupBy={key}") == 1


def test_trusted_entry_names_the_token_client_and_an_audience():
    assert limits.trusted_entry({"azp": "tapas", "aud": ["account", "llm-models"]}) == {"clientId": "tapas", "audience": "account"}
    assert limits.trusted_entry({"azp": "tapas", "aud": "llm-models"}) == {"clientId": "tapas", "audience": "llm-models"}
    for claims in ({"aud": "x"}, {"azp": "tapas"}, {"azp": "tapas", "aud": []}, {"azp": "", "aud": "x"}):
        with pytest.raises(ValueError, match="azp|aud"):
            limits.trusted_entry(claims)


# --- patches and policies -------------------------------------------------------------------


def test_env_patch_sets_and_deletes_by_name():
    body = checker.env_patch("limit-checker", {"A": "1", "B": None})
    assert body == {"spec": {"template": {"spec": {"containers": [
        {"name": "limit-checker", "env": [{"name": "A", "value": "1"}, {"name": "B", "$patch": "delete"}]}]}}}}


def test_restart_patch_changes_only_a_template_annotation():
    body = checker.restart_patch("abc")
    assert body == {"spec": {"template": {"metadata": {"annotations": {checker.RESTART_ANNOTATION: "abc"}}}}}


def test_egress_block_policy_selects_the_pods_and_excepts_the_addresses():
    policy = checker.egress_block_policy("p", {"app": "x"}, ["10.96.0.5", "10.244.0.7"])
    assert policy["spec"]["podSelector"] == {"matchLabels": {"app": "x"}}
    assert policy["spec"]["policyTypes"] == ["Egress"]
    assert policy["spec"]["egress"] == [{"to": [{"ipBlock": {"cidr": "0.0.0.0/0", "except": ["10.96.0.5/32", "10.244.0.7/32"]}}]}]
    with pytest.raises(ValueError):
        checker.egress_block_policy("p", {"app": "x"}, [])


# --- metrics -------------------------------------------------------------------------------------

METRICS = """\
ResourceMetrics #0
Resource attributes:
     -> service.name: Str(nebari-llm-limit-checker)
ScopeMetrics #0
Metric #0
Descriptor:
     -> Name: llm.limit.fail_open
     -> DataType: Sum
NumberDataPoints #0
Data point attributes:
     -> reason: Str(spend_not_loaded)
StartTimestamp: 2026-12-11 10:00:00.000000000 +0000 UTC
Timestamp: 2026-12-11 10:00:05.000000000 +0000 UTC
Value: 2
NumberDataPoints #1
Data point attributes:
     -> reason: Str(owner_lookup)
Value: 1
Metric #1
Descriptor:
     -> Name: llm.limit.spend_age
     -> DataType: Gauge
NumberDataPoints #0
StartTimestamp: 1970-01-01 00:00:00 +0000 UTC
Timestamp: 2026-12-11 10:00:05.000000000 +0000 UTC
Value: 61.500000
Metric #2
Descriptor:
     -> Name: gen_ai.client.token.usage
     -> DataType: Histogram
HistogramDataPoints #0
Data point attributes:
     -> gen_ai.token.type: Str(input)
Count: 2
ResourceMetrics #1
Resource attributes:
     -> service.name: Str(other)
Metric #0
Descriptor:
     -> Name: llm.limit.fail_open
NumberDataPoints #0
Data point attributes:
     -> reason: Str(spend_not_loaded)
Value: 50
"""


def test_number_points_are_read_with_name_service_attributes_and_value():
    points = checker.parse_number_points(METRICS)
    assert points == [
        checker.NumberPoint("llm.limit.fail_open", "nebari-llm-limit-checker", {"reason": "spend_not_loaded"}, 2.0),
        checker.NumberPoint("llm.limit.fail_open", "nebari-llm-limit-checker", {"reason": "owner_lookup"}, 1.0),
        checker.NumberPoint("llm.limit.spend_age", "nebari-llm-limit-checker", {}, 61.5),
        checker.NumberPoint("llm.limit.fail_open", "other", {"reason": "spend_not_loaded"}, 50.0),
    ]


def test_counter_total_takes_each_series_latest_value_for_the_checker_only():
    points = checker.parse_number_points(METRICS) + [
        checker.NumberPoint("llm.limit.fail_open", checker.CHECKER_SERVICE, {"reason": "spend_not_loaded"}, 5.0)
    ]
    assert checker.counter_total(points, checker.METRIC_FAIL_OPEN, reason="spend_not_loaded") == 5.0
    assert checker.counter_total(points, checker.METRIC_FAIL_OPEN) == 6.0  # 5 + owner_lookup's 1
    assert checker.counter_total(points, checker.METRIC_REFUSALS) == 0.0


def test_gauge_max_is_none_without_a_point():
    points = checker.parse_number_points(METRICS)
    assert checker.gauge_max(points, checker.METRIC_SPEND_AGE) == 61.5
    assert checker.gauge_max(points, "llm.limit.nothing") is None


def test_egress_blocked_deletes_its_policy_and_tolerates_one_already_gone():
    from kubernetes import client as k8s
    from kubernetes.client.rest import ApiException

    from tests_lib.fakes import FakeNetworking, fake_cluster, make_target

    class Networking(FakeNetworking):
        def create_namespaced_network_policy(self, namespace, body):
            self.policies[(namespace, body["metadata"]["name"])] = body["metadata"]["labels"]

    deployment = k8s.V1Deployment(spec=k8s.V1DeploymentSpec(
        selector=k8s.V1LabelSelector(match_labels={"app": "x"}), template=k8s.V1PodTemplateSpec()))
    networking = Networking()
    target = make_target(cluster=fake_cluster(networking=networking))
    with checker.egress_blocked(target, "ns", deployment, ["10.0.0.1"]) as name:
        assert ("ns", name) in networking.policies
        assert name.startswith("journey-")
    assert networking.policies == {}

    with checker.egress_blocked(target, "ns", deployment, ["10.0.0.1"]) as name:
        del networking.policies[("ns", name)]  # the session sweep got there first
    networking.delete_errors = {}

    with pytest.raises(ApiException):
        with checker.egress_blocked(target, "ns", deployment, ["10.0.0.1"]) as name:
            networking.delete_errors[name] = ApiException(status=500, reason="boom")


def test_clear_restart_removes_the_annotation_by_null_and_keeps_the_env():
    body = checker.clear_restart(checker.env_patch("c", {"A": "1"}))
    assert body["spec"]["template"]["metadata"]["annotations"] == {checker.RESTART_ANNOTATION: None}
    assert body["spec"]["template"]["spec"]["containers"][0]["env"] == [{"name": "A", "value": "1"}]


def test_track_makes_restore_undo_a_write_someone_else_made():
    fake = FakeLimits()
    with http_fake(fake) as (base_url, _):
        api = api_for(base_url)
        api.snapshot()
        api.track("default")
        fake.default = "5"  # written by another client
        api.restore()
    assert fake.default is None
