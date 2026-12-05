"""llm_journeys.preflight: an incomplete profile is named once, with its cause.

No cluster: in-memory kube APIs (tests_lib/fakes.py) and injected token,
port and helper-file seams.
"""

import base64
import json

import pytest
from kubernetes import client
from kubernetes.client.rest import ApiException

from llm_journeys import preflight as pf
from llm_journeys.target import REALM_TOKEN_PATH, Endpoint
from llm_journeys import models
from llm_journeys.usage import ProbeError
from tests_lib.fakes import (
    FakeApps,
    FakeCore,
    FakeCustom,
    FakeProbeVerbs,
    fake_cluster,
    http_fake,
    make_target,
    nebari_shaped,
    record_data,
)

ISSUER = "http://keycloak.keycloak.svc.cluster.local:8080/realms/nebari"
GATEWAY_WIDE_POLICY = {
    "metadata": {"name": "nebari-gateway-client-traffic"},
    "spec": {
        "targetRefs": [{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "nebari-gateway"}],
        "connection": {"bufferLimit": "50Mi"},
    },
}
LISTENER_POLICY = {
    "metadata": {"name": "listener-only"},
    "spec": {"targetRefs": [{"kind": "Gateway", "name": "nebari-gateway", "sectionName": "llm-https"}]},
}
CTP_KEY = ("gateway.envoyproxy.io", "envoy-gateway-system", "clienttrafficpolicies")
TRACING_ENDPOINT = "http://opentelemetry-collector.monitoring.svc.cluster.local:4318"
COLLECTOR_SERVICE = ("monitoring", "opentelemetry-collector")


def envoy_pod(name="envoy-nebari-gateway-abc-1", *, extproc_env=(("OTEL_EXPORTER_OTLP_ENDPOINT", TRACING_ENDPOINT),)):
    """An Envoy pod of nebari-gateway whose native-sidecar extproc has the given env."""
    extproc = client.V1Container(
        name="ai-gateway-extproc", env=[client.V1EnvVar(name=k, value=v) for k, v in extproc_env]
    )
    return client.V1Pod(
        metadata=client.V1ObjectMeta(
            name=name,
            namespace="envoy-gateway-system",
            labels={"gateway.envoyproxy.io/owning-gateway-name": "nebari-gateway"},
        ),
        spec=client.V1PodSpec(containers=[client.V1Container(name="envoy")], init_containers=[extproc]),
    )


def token_with(iss: str) -> str:
    def part(obj):
        return base64.urlsafe_b64encode(json.dumps(obj).encode()).decode().rstrip("=")

    return f"{part({'alg': 'RS256'})}.{part({'iss': iss, 'sub': 'alice'})}.signature"


def profile(*, record=True, policies=(GATEWAY_WIDE_POLICY,), services=(COLLECTOR_SERVICE,), pods=None, **target_fields):
    """A Target whose fake cluster holds a complete kind-dev profile, unless told otherwise."""
    configmaps = {("llm-journeys", "provision"): record_data()} if record else {}
    core = FakeCore(configmaps=configmaps, services=services, pods=[envoy_pod()] if pods is None else pods)
    cluster = fake_cluster(core, FakeCustom({CTP_KEY: list(policies)}))
    return make_target(cluster=cluster, **target_fields)


def operator_env(value="nebari-gateway"):
    return FakeApps({("llm-operator-system", "llm-operator"): {"LLM_INTERNAL_GATEWAY_NAME": value}})


def never(*args, **kwargs):
    pytest.fail("called where it must not be")


def run(target, **overrides):
    seams = dict(
        apps=operator_env(),
        mint_token=lambda t: token_with(ISSUER),
        port_open=lambda host, port: True,
        helpers_json=None,
        key_manager_status=lambda t: 401,
    )
    seams.update(overrides)
    return pf.check(target, **seams)


def test_preflight_complete_profile_has_no_problems():
    assert run(profile()) == ([], [])
    seams = dict(apps=operator_env(), mint_token=lambda t: token_with(ISSUER), port_open=lambda h, p: True,
                 key_manager_status=lambda t: 401)
    assert pf.preflight(profile(), **seams) == []


def test_preflight_missing_record():
    problems, _ = run(profile(record=False))
    assert len(problems) == 1
    assert "provisioning record llm-journeys/provision is missing" in problems[0]
    assert "make -C dev integration-up" in problems[0]


def test_preflight_missing_pack_namespace_is_info(caplog):
    caplog.set_level("INFO")
    target = profile(pack_installed=False)
    problems, notes = run(target, apps=FakeApps())
    assert problems == []
    assert notes == ["pack not installed: see F1"]
    assert pf.preflight(target, apps=FakeApps(), mint_token=lambda t: token_with(ISSUER), port_open=lambda h, p: True,
                        key_manager_status=lambda t: 401) == []
    assert "pack not installed: see F1" in caplog.text


def test_preflight_notes_each_unserved_pack_host(caplog):
    """A pack host no listener serves is a note naming it (Q84): F1 reports the install, the other tests fail."""
    caplog.set_level("INFO")
    target = profile(unserved_hosts=("usage.nebari.test", "llm-keys.nebari.test"))
    problems, notes = run(target)
    assert problems == []
    assert notes == [
        "no HTTPS listener on Gateway envoy-gateway-system/nebari-gateway serves usage.nebari.test: see F1",
        "no HTTPS listener on Gateway envoy-gateway-system/nebari-gateway serves llm-keys.nebari.test: see F1",
    ]
    pf.preflight(target, apps=operator_env(), mint_token=lambda t: token_with(ISSUER), port_open=lambda h, p: True,
                 key_manager_status=lambda t: 401)
    assert "serves usage.nebari.test: see F1" in caplog.text


def test_preflight_names_missing_port_mapping():
    seen = []

    def closed(host, port):
        seen.append((host, port))
        return False

    problems, _ = run(profile(gateway_https_port=48555), port_open=closed)
    assert seen == [("127.0.0.1", 48555)]
    assert len(problems) == 1
    assert "\n" not in problems[0]
    assert "127.0.0.1:48555" in problems[0]
    assert "recreate the cluster" in problems[0]


def test_preflight_names_nebari_gateway_port_fix():
    """On nebari nothing on 127.0.0.1:443 means NIC's cluster is not up: its fix, not kind-dev's (checkpoint C4)."""
    problems, _ = run(nebari_shaped(cluster=profile().cluster, gateway_https_port=443),
                      port_open=lambda host, port: False)
    assert len(problems) == 1
    assert "127.0.0.1:443" in problems[0]
    assert "make -C dev nebari-up" in problems[0]
    assert "kind-config.yaml" not in problems[0] and "teardown setup" not in problems[0]


def test_preflight_issuer_check_only_with_password_grant():
    problems, _ = run(profile(), mint_token=lambda t: token_with("http://localhost:8180/realms/nebari"))
    assert problems == [
        f"a token minted by password grant has iss http://localhost:8180/realms/nebari, not {ISSUER} "
        "(Keycloak's KC_HOSTNAME pin is missing: run make -C dev integration-up)"
    ]

    nebari = nebari_shaped(cluster=profile().cluster, issuer_url="https://keycloak.nebari.test/realms/nebari")
    problems, _ = run(nebari, mint_token=never)
    assert not [p for p in problems if "iss" in p]


def test_preflight_internal_gateway_setting_mismatch():
    problems, _ = run(profile(), apps=operator_env("journey-no-such-gateway"))
    assert problems == [
        "operator Deployment llm-operator-system/llm-operator has LLM_INTERNAL_GATEWAY_NAME=journey-no-such-gateway, "
        "want nebari-gateway (an interrupted F11 run, or make deploy: run make -C dev integration-up)"
    ]
    problems, _ = run(profile(), apps=FakeApps())
    assert problems == ["operator Deployment llm-operator-system/llm-operator not found"]


def test_preflight_release_mode_only_with_before_stage():
    release = profile(provision_mode="release:0.2.0")
    problems, _ = run(release)
    assert problems == [
        "the profile was provisioned in mode release:0.2.0, which is valid only with --release-stage=before"
    ]
    assert run(release, release_stage="before") == ([], [])
    assert run(release, release_stage="after")[0] == problems
    assert run(profile(), release_stage="before") == ([], [])


def test_preflight_policy_only_where_expected():
    problems, _ = run(profile(policies=[LISTENER_POLICY]))
    assert problems == [
        "no Gateway-wide ClientTrafficPolicy on envoy-gateway-system/nebari-gateway "
        "(the kind-dev profile installs one: run make -C dev integration-up)"
    ]


def test_profile_incomplete_without_tracing_collector():
    problems, _ = run(profile(services=()))
    assert len(problems) == 1, problems
    assert "monitoring/opentelemetry-collector" in problems[0]
    assert "make integration-up" in problems[0]


@pytest.mark.parametrize(
    "pods",
    [
        [envoy_pod(extproc_env=())],
        [envoy_pod(extproc_env=(("AI_GATEWAY_TRACING_SEMCONV", "gen_ai"),))],
        [envoy_pod("old", extproc_env=()), envoy_pod("new")],
        [],
    ],
    ids=["no-env", "other-env-only", "one-of-two-pods", "no-envoy-pod"],
)
def test_profile_incomplete_without_extproc_tracing_env(pods):
    problems, _ = run(profile(pods=pods))
    assert len(problems) == 1, problems
    assert "ai-gateway-extproc" in problems[0]
    assert "OTEL_EXPORTER_OTLP_ENDPOINT" in problems[0]
    assert "make integration-up" in problems[0]


def test_profile_complete_with_tracing():
    problems, notes = run(profile(pods=[envoy_pod("a"), envoy_pod("b")]))
    assert (problems, notes) == ([], [])


def test_tracing_collector_identity_constant():
    assert pf.TRACING_COLLECTOR == COLLECTOR_SERVICE


def test_tracing_not_required_on_nebari():
    target = nebari_shaped(cluster=profile(services=(), pods=[]).cluster)
    problems, _ = run(target, mint_token=never)
    assert not [p for p in problems if "opentelemetry-collector" in p or "extproc" in p]


def test_preflight_policy_not_required_on_nebari():
    target = nebari_shaped(cluster=profile(policies=[]).cluster)
    problems, _ = run(target, mint_token=never)
    assert not [p for p in problems if "ClientTrafficPolicy" in p]


def test_preflight_helper_tag_mismatch(tmp_path):
    helpers = tmp_path / "helpers.json"
    helpers.write_text(json.dumps({"tag": "v0.17.0", "commit": "c" * 40}))
    problems, _ = run(profile(nic_tag="v0.18.0"), helpers_json=helpers)
    assert problems == [
        "nebari_journeys is installed at v0.17.0 but the cluster runs NIC v0.18.0: "
        "run tests/journeys/install-helpers.sh v0.18.0"
    ]

    helpers.write_text(json.dumps({"tag": "v0.18.0", "commit": "c" * 40}))
    assert run(profile(nic_tag="v0.18.0"), helpers_json=helpers) == ([], [])

    problems, _ = run(profile(nic_tag="v0.18.0"), helpers_json=tmp_path / "absent.json")
    assert problems == [
        f"cannot tell which nebari_journeys tag is installed: {tmp_path / 'absent.json'} is missing or "
        "unreadable; run tests/journeys/install-helpers.sh v0.18.0"
    ]

    assert run(profile(nic_tag=None), helpers_json=tmp_path / "absent.json") == ([], [])  # kind-dev: no NIC


def test_main_refuses_non_kind_context(tmp_path, monkeypatch, capsys):
    monkeypatch.setenv("KUBECONFIG", str(tmp_path / "none"))
    assert pf.main(["--target", "kind-dev", "--kube-context", "prod"]) == 2
    assert "refusing kube context 'prod'" in capsys.readouterr().err


# --- fix round 1 (M1, M7) ---------------------------------------------------


def test_preflight_missing_ctp_crd_is_a_problem():
    class NoCrd(FakeCustom):
        def list_namespaced_custom_object(self, group, version, namespace, plural):
            raise ApiException(status=404, reason="Not Found")

    core = FakeCore(
        configmaps={("llm-journeys", "provision"): record_data()}, services=[COLLECTOR_SERVICE], pods=[envoy_pod()]
    )
    target = make_target(cluster=fake_cluster(core, NoCrd()))
    problems, _ = run(target)
    assert problems == [
        "the ClientTrafficPolicy CRD (gateway.envoyproxy.io/v1alpha1) is not installed, so there is no Gateway-wide "
        "policy on envoy-gateway-system/nebari-gateway (run make -C dev integration-up)"
    ]


def test_preflight_mint_failure_is_a_problem():
    def cannot(target):
        raise RuntimeError("password grant for alice returned HTTP 401")

    problems, _ = run(profile(), mint_token=cannot)
    assert problems == [
        "cannot mint a token by password grant to check the issuer: password grant for alice returned HTTP 401"
    ]


def test_preflight_default_mint_is_password_grant_and_hides_password():
    """No mint_token seam: the demo user's password grant runs against a fake token endpoint."""
    password = "demo-alice-pa55"
    configmaps = {("llm-journeys", "provision"): record_data()}
    secrets = {("keycloak", "demo-users"): {"alice": password}}
    core = FakeCore(configmaps=configmaps, secrets=secrets, services=[COLLECTOR_SERVICE], pods=[envoy_pod()])
    cluster = fake_cluster(core, FakeCustom({CTP_KEY: [GATEWAY_WIDE_POLICY]}))
    with http_fake(lambda request: (401, {"error": "invalid_grant"})) as (base_url, received):
        problems, _ = run(make_target(cluster=cluster, token_endpoint=Endpoint(base_url, True)), mint_token=None)
    assert [r.path for r in received] == [REALM_TOKEN_PATH]
    assert password.encode() in received[0].body
    [problem] = problems
    assert problem.startswith("cannot mint a token by password grant to check the issuer: ")
    assert "HTTP 401" in problem
    assert password not in problem


def test_preflight_port_check_reuses_port_answers(monkeypatch):
    seen = []
    monkeypatch.setattr(pf.tgt, "_port_answers", lambda port, **kw: seen.append(port) or True)
    problems, _ = pf.check(
        profile(gateway_https_port=48777), apps=operator_env(), mint_token=lambda t: token_with(ISSUER),
        key_manager_status=lambda t: 401,
    )
    assert problems == []
    assert seen == [48777]


# --- Slice 6 checkpoint fix (C4): a key-manager in dev mode ------------------


@pytest.mark.parametrize(
    ("status", "want"),
    [
        (401, []),
        (200, ["key-manager accepts requests without a token (dev mode; GET /api/models answered HTTP 200, "
               "want 401): run make -C dev integration-up"]),
    ],
    ids=["auth-on", "dev-mode"],
)
def test_preflight_key_manager_must_refuse_a_missing_token(status, want):
    """No key_manager_status seam: one unauthenticated GET /api/models against a fake key-manager."""
    with http_fake(lambda request: (status, {"models": []})) as (base_url, received):
        problems, _ = run(profile(key_manager=Endpoint(base_url, True)), key_manager_status=None)
    assert [(r.method, r.path, r.header_values("Authorization")) for r in received] == [("GET", "/api/models", [])]
    assert problems == want


def test_preflight_key_manager_check_only_with_password_grant():
    nebari = nebari_shaped(cluster=profile().cluster)
    problems, _ = run(nebari, mint_token=never, key_manager_status=never)
    assert not [p for p in problems if "key-manager" in p]


def test_preflight_unreachable_key_manager_is_a_problem():
    with http_fake(lambda request: (200, {})) as (base_url, _):
        pass  # closed again: nothing listens on base_url now
    problems, _ = run(profile(key_manager=Endpoint(base_url, True)), key_manager_status=None)
    [problem] = problems
    assert problem.startswith(f"cannot reach the key-manager at {base_url} to check that it requires a token: ")


# --- Task 25: the JWKS URLs, checked from one probe pod (Q105, Q106, Q107) ---

NS = "llm-operator-system"
OPERATOR = (NS, "llm-operator")
KEY_MANAGER = (NS, "llm-key-manager")
CONSOLE = ("usage-openmeter", "usage-openmeter-console")
OPERATOR_JWKS = "http://keycloak-keycloakx-http.keycloak.svc.cluster.local:8080/realms/nebari/protocol/openid-connect/certs"
KEYCLOAK_BASE = "http://keycloak.keycloak.svc.cluster.local:8080"
KEY_MANAGER_JWKS = f"{KEYCLOAK_BASE}/realms/nebari/protocol/openid-connect/certs"
CONSOLE_JWKS = "http://keycloak-keycloakx-http.keycloak.svc.cluster.local:8080/auth/realms/nebari/protocol/openid-connect/certs"


def jwks_apps(*, operator=None, key_manager=None, console=None, realm=None):
    """FakeApps for the three Deployments; a None setting is left unset, a None Deployment dict is absent."""
    env = {OPERATOR: {"LLM_INTERNAL_GATEWAY_NAME": "nebari-gateway"}, KEY_MANAGER: {}, CONSOLE: {}}
    if operator is not None:
        env[OPERATOR]["LLM_OIDC_JWKS_URL"] = operator
    if key_manager is not None:
        env[KEY_MANAGER]["LLM_KEYCLOAK_URL"] = key_manager
    if realm is not None:
        env[KEY_MANAGER]["LLM_KEYCLOAK_REALM"] = realm
    if console is not None:
        env[CONSOLE]["OIDC_KEYS_URL"] = console
    return FakeApps(env)


def all_three():
    return jwks_apps(operator=OPERATOR_JWKS, key_manager=KEYCLOAK_BASE, console=CONSOLE_JWKS)


def jwks_problems(problems):
    return [p for p in problems if "JWKS" in p]


def test_jwks_no_setting_makes_no_pod():
    verbs = FakeProbeVerbs()
    # Unset on the operator, empty on the key-manager, and no console Deployment at all (Q106 reading).
    apps = jwks_apps(key_manager="")
    del apps.env[CONSOLE]
    assert run(profile(), apps=apps, **verbs.seams()) == ([], [])
    assert verbs.calls == []


def test_jwks_pack_missing_makes_no_pod():
    verbs = FakeProbeVerbs()
    problems, notes = run(profile(pack_installed=False), apps=all_three(), **verbs.seams())
    assert (problems, notes) == ([], ["pack not installed: see F1"])
    assert verbs.calls == []


def test_jwks_three_settings_one_pod_three_gets():
    verbs = FakeProbeVerbs()
    assert run(profile(), apps=all_three(), **verbs.seams()) == ([], [])
    assert verbs.kinds() == ["run", "get", "get", "get", "delete"]
    name = verbs.calls[0][1]
    pod = (NS, name)
    assert sorted(call[2] for call in verbs.calls if call[0] == "get") == sorted(
        [OPERATOR_JWKS, KEY_MANAGER_JWKS, CONSOLE_JWKS]
    )
    assert all(call[1] == pod for call in verbs.calls if call[0] == "get")
    assert verbs.calls[-1] == ("delete", name)


def test_jwks_one_setting_one_get():
    verbs = FakeProbeVerbs()
    apps = jwks_apps(key_manager="http://kc.example.svc:8080/auth/", realm="demo")
    assert run(profile(), apps=apps, **verbs.seams()) == ([], [])
    assert verbs.kinds() == ["run", "get", "delete"]
    # As key-manager/cmd/main.go:155 builds it: one trailing slash trimmed, then the realm certs path.
    assert verbs.calls[1][2] == "http://kc.example.svc:8080/auth/realms/demo/protocol/openid-connect/certs"


def probe_pods(core):
    """The pods that are not the gateway's Envoy pod the tracing check reads."""
    return [p for p in core.pods if p.metadata.name != envoy_pod().metadata.name]


def test_jwks_pod_name_and_labels():
    """The real run_probe_pod and delete_probe_pod against the fake core: what the pod looked like while it ran."""
    core = FakeCore(configmaps={("llm-journeys", "provision"): record_data()}, services=[COLLECTOR_SERVICE], pods=[envoy_pod()])
    target = make_target(cluster=fake_cluster(core, FakeCustom({CTP_KEY: [GATEWAY_WIDE_POLICY]})))
    seen = []

    def status(target, pod, url, **kwargs):
        seen.append(core.read_namespaced_pod(name=pod[1], namespace=pod[0]))
        return 200

    problems, _ = run(target, apps=jwks_apps(key_manager=KEYCLOAK_BASE), status_from_pod=status)
    assert problems == []
    [pod] = seen
    assert pod.metadata.name.startswith(models.JOURNEY_PREFIX) and pod.metadata.name != models.JOURNEY_PREFIX
    assert pod.metadata.namespace == target.namespace
    assert pod.metadata.labels == {"nebari.dev/test-journey": "true"}
    assert [c.image for c in pod.spec.containers] == [target.mock_vllm_image]


def test_jwks_delete_called_before_check_returns():
    core = FakeCore(configmaps={("llm-journeys", "provision"): record_data()}, services=[COLLECTOR_SERVICE], pods=[envoy_pod()])
    target = make_target(cluster=fake_cluster(core, FakeCustom({CTP_KEY: [GATEWAY_WIDE_POLICY]})))
    during = []

    def status(target, pod, url, **kwargs):
        during.append(len(probe_pods(core)))
        return 200

    assert run(target, apps=all_three(), status_from_pod=status) == ([], [])
    assert during == [1, 1, 1]
    assert probe_pods(core) == []


def test_jwks_non_200_names_setting_url_status():
    verbs = FakeProbeVerbs({CONSOLE_JWKS: 404})
    problems, _ = run(profile(), apps=all_three(), **verbs.seams())
    [problem] = problems
    assert "OIDC_KEYS_URL" in problem
    assert "usage-openmeter/usage-openmeter-console" in problem
    assert CONSOLE_JWKS in problem
    assert "HTTP 404" in problem
    assert "base path" in problem
    assert "\n" not in problem
    assert verbs.kinds() == ["run", "get", "get", "get", "delete"]


def test_jwks_probe_error_names_setting_url_error():
    verbs = FakeProbeVerbs({KEY_MANAGER_JWKS: ProbeError("llm-operator-system/journey-x: DNS lookup failed: no such host")})
    problems, _ = run(profile(), apps=all_three(), **verbs.seams())
    [problem] = problems
    assert "LLM_KEYCLOAK_URL" in problem
    assert KEY_MANAGER_JWKS in problem
    assert "no HTTP answer" in problem
    assert "DNS lookup failed: no such host" in problem
    assert "HTTP 4" not in problem and "base path" not in problem


def test_jwks_pod_not_ready_names_pod_no_url_no_get():
    error = TimeoutError("timed out after 120s waiting for probe pod llm-operator-system/journey-x to be Ready: "
                         "phase Pending, waiting (probe: ErrImagePull)")
    verbs = FakeProbeVerbs(run_error=error)
    problems, _ = run(profile(), apps=all_three(), **verbs.seams())
    [problem] = problems
    name = verbs.calls[0][1]
    assert f"{NS}/{name}" in problem
    assert "ErrImagePull" in problem
    for url in (OPERATOR_JWKS, KEY_MANAGER_JWKS, CONSOLE_JWKS):
        assert url not in problem
    assert verbs.kinds() == ["run", "delete"]  # a pod that never got Ready may still exist


def test_jwks_pod_deleted_when_get_raises():
    verbs = FakeProbeVerbs({OPERATOR_JWKS: ValueError("unexpected")})
    with pytest.raises(ValueError, match="unexpected"):
        run(profile(), apps=all_three(), **verbs.seams())
    assert verbs.kinds()[0] == "run" and verbs.kinds()[-1] == "delete"


def test_jwks_no_mock_image_leaves_check_out():
    verbs = FakeProbeVerbs()
    problems, _ = run(profile(mock_vllm_image=""), apps=all_three(), **verbs.seams())
    assert problems == ["the provisioning record has no image for app=mock-provider"]
    assert verbs.calls == []


def test_jwks_delete_failure_logged_not_a_problem(caplog):
    caplog.set_level("WARNING")
    verbs = FakeProbeVerbs(delete_error=TimeoutError("timed out after 60s waiting for probe pod to be gone"))
    assert run(profile(), apps=all_three(), **verbs.seams()) == ([], [])
    name = verbs.calls[0][1]
    assert f"{NS}/{name}" in caplog.text
    assert "sweep" in caplog.text


def test_jwks_check_can_be_left_out():
    verbs = FakeProbeVerbs()
    assert run(profile(), apps=all_three(), jwks=False, **verbs.seams()) == ([], [])
    assert verbs.calls == []


def test_main_profile_check_leaves_jwks_out(monkeypatch, capsys):
    """make profile-check stays read-only (Q107, option a): it never asks check() for the JWKS probe pod."""
    from contextlib import nullcontext

    seen = {}
    monkeypatch.setattr(pf.tgt, "require_local_kind_context", lambda context: None)
    monkeypatch.setattr(pf.tgt, "connect_cluster", lambda context: nullcontext("cluster"))
    monkeypatch.setattr(pf.tgt, "open_target", lambda *args, **kwargs: nullcontext("target"))
    monkeypatch.setattr(pf, "check", lambda target, **kwargs: seen.update(kwargs) or ([], []))
    assert pf.main(["--target", "kind-dev", "--kube-context", "kind-llm-serving-test"]) == 0
    assert seen == {"jwks": False}


def test_jwks_missing_deployment_on_nebari_is_a_warning(caplog):
    """On nebari the journey install always has the key-manager and the console, so a 404 names a wrong
    Deployment name or a broken install: a WARNING, never a silent no-op (Task 25 minor, Task 37)."""
    caplog.set_level("INFO")
    verbs = FakeProbeVerbs()
    operator = ("llm-operator-system", "llm-operator")
    key_manager = ("llm-operator-system", "nebari-llm-serving-key-manager")
    apps = FakeApps({
        operator: {"LLM_INTERNAL_GATEWAY_NAME": "nebari-gateway", "LLM_OIDC_JWKS_URL": OPERATOR_JWKS},
        key_manager: {"LLM_KEYCLOAK_URL": KEYCLOAK_BASE},
    })
    problems, _ = run(nebari_shaped(cluster=profile().cluster), apps=apps, **verbs.seams())
    assert problems == []
    warnings = [r.getMessage() for r in caplog.records if r.levelname == "WARNING"]
    assert warnings == [
        "preflight: JWKS check: Deployment llm-operator-system/nebari-llm-serving-openmeter-console not found, "
        "so its JWKS setting is not checked; the nebari profile installs it, so its name in "
        "llm_journeys/preflight.py or the pack install is wrong"
    ]
    # The settings that were found are still checked, from one pod.
    assert verbs.kinds() == ["run", "get", "get", "delete"]


def test_jwks_missing_console_on_kind_dev_is_not_a_warning(caplog):
    """kind-dev with WITH_OPENMETER=0 has no console Deployment: no setting, no request, no warning (Q106)."""
    caplog.set_level("INFO")
    verbs = FakeProbeVerbs()
    apps = jwks_apps(key_manager=KEYCLOAK_BASE)
    del apps.env[CONSOLE]
    assert run(profile(), apps=apps, **verbs.seams()) == ([], [])
    assert verbs.kinds() == ["run", "get", "delete"]
    assert not [r for r in caplog.records if r.levelname == "WARNING"]


# --- Task 37: the access-log entry on the live EnvoyProxy (Q97) ---------------

ENVOYPROXY_KEY = ("gateway.envoyproxy.io", "envoy-gateway-system", "envoyproxies")
PROXY = ("envoy-gateway-system", "nebari-proxy-config")
COLLECTOR = ("nebari-llm-serving-usage-collector", "nebari-llm-serving-system")


def access_log_entry(name=COLLECTOR[0], namespace=COLLECTOR[1]):
    return {
        "format": {"type": "JSON", "json": {"request_id": "%REQ(X-REQUEST-ID)%"}},
        "sinks": [
            {"type": "OpenTelemetry", "openTelemetry": {"backendRefs": [{"name": name, "namespace": namespace, "port": 4317}]}},
            {"type": "File", "file": {"path": "/dev/stdout"}},
        ],
    }


def envoyproxy(*settings):
    obj = {"metadata": {"name": "nebari-proxy-config", "namespace": "envoy-gateway-system"}, "spec": {"provider": {}}}
    if settings:
        obj["spec"]["telemetry"] = {"accessLog": {"settings": list(settings)}}
    return obj


def proxy_target(*proxies, **fields):
    custom = FakeCustom({ENVOYPROXY_KEY: list(proxies)})
    cluster = fake_cluster(FakeCore(configmaps={("llm-journeys", "provision"): record_data()}), custom)
    return nebari_shaped(cluster=cluster, **fields)


def proxy_gets(target):
    return [g for g in target.cluster.custom.gets if g[2] == "envoyproxies"]


def test_access_log_collector_identity_is_the_examples():
    """preflight's identity is the backendRef of examples/usage-access-log.yaml, which nebari-pack.sh writes."""
    import yaml
    from pathlib import Path

    example = Path(__file__).resolve().parents[3] / "examples" / "usage-access-log.yaml"
    refs = [
        ref
        for doc in yaml.safe_load_all(example.read_text())
        for entry in (((doc or {}).get("spec") or {}).get("telemetry") or {}).get("accessLog", {}).get("settings", [])
        for sink in entry["sinks"]
        if sink["type"] == "OpenTelemetry"
        for ref in sink["openTelemetry"]["backendRefs"]
    ]
    assert [(r["name"], r["namespace"]) for r in refs] == [pf.ACCESS_LOG_COLLECTOR]
    assert pf.ACCESS_LOG_COLLECTOR == COLLECTOR


def test_access_log_not_read_without_proxy():
    target = proxy_target(access_log_proxy=None)
    problems, _ = run(target, jwks=False)
    assert problems == []
    assert proxy_gets(target) == []


def test_access_log_not_read_in_release_mode():
    """PACK_RELEASE skips the access-log step, so its preflight check is skipped too (Q79, Q98)."""
    target = proxy_target(access_log_proxy=PROXY, provision_mode="release:0.2.0")
    problems, _ = run(target, jwks=False, release_stage="before")
    assert problems == []
    assert proxy_gets(target) == []


@pytest.mark.parametrize(
    "proxies",
    [
        (envoyproxy(),),  # NIC's own object, no spec.telemetry (as after nic deploy --regen-apps)
        (envoyproxy(access_log_entry(name="some-other-collector")),),  # someone else's entry only
        (envoyproxy(access_log_entry(namespace="elsewhere")),),  # both name and namespace must match
        (envoyproxy({"sinks": [{"type": "File", "file": {"path": "/dev/stdout"}}]}),),
        (),  # no EnvoyProxy at all
    ],
    ids=["no-telemetry", "other-collector", "other-namespace", "file-sink-only", "no-envoyproxy"],
)
def test_access_log_missing_entry_is_one_problem(proxies):
    target = proxy_target(*proxies, access_log_proxy=PROXY)
    problems, _ = run(target, jwks=False)
    assert len(problems) == 1, problems
    assert "\n" not in problems[0]
    assert "envoy-gateway-system/nebari-proxy-config" in problems[0]
    assert "nebari-llm-serving-usage-collector" in problems[0]
    assert "make nebari-pack" in problems[0]
    assert "nic deploy --regen-apps" in problems[0]
    assert proxy_gets(target) == [ENVOYPROXY_KEY[:1] + (PROXY[0], "envoyproxies", PROXY[1])]


def test_access_log_entry_present_no_problem():
    other = access_log_entry(name="users-own-collector")
    target = proxy_target(envoyproxy(other, access_log_entry()), access_log_proxy=PROXY)
    assert run(target, jwks=False) == ([], [])
    assert len(proxy_gets(target)) == 1
