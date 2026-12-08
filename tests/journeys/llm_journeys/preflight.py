"""Is the cluster profile complete? One named cause instead of N feature failures.

preflight(target) returns the profile problems, empty when the profile is
complete. A missing pack namespace is not a problem but a note, "pack not
installed: see F1" (Q84): F1 reports why, and the tests that need the pack
fail on their own.

Where the pack is installed, the session's preflight also checks every JWKS
setting that is not empty from inside the cluster (Q105, Q106), through one
probe pod it makes and deletes (Q107). Where the target names an EnvoyProxy
(`access_log_proxy`, nebari) and the mode installs the access-log entry, the
live object must hold it (Q97).

`python -m llm_journeys.preflight --target kind-dev --kube-context <ctx>` is
`make profile-check` (R5-F4): exit 0 when the profile is complete, 1 when it
is not (a note counts), 2 for a refused context or bad arguments. It leaves
the JWKS check out (Q107, option a) and so changes nothing.
"""

import argparse
import base64
import json
import logging
import sys
import tempfile
import uuid
from collections.abc import Callable, Sequence
from pathlib import Path

import requests
from kubernetes.client.rest import ApiException
from nebari_journeys import constants

from llm_journeys import models, usage
from llm_journeys import target as tgt
from llm_journeys.tokens import PasswordGrant

log = logging.getLogger(__name__)

HELPERS_JSON = Path(__file__).resolve().parent.parent / "results" / "helpers.json"
PACK_NOT_INSTALLED = "pack not installed: see F1"
INTERNAL_GATEWAY_ENV = "LLM_INTERNAL_GATEWAY_NAME"
CTP = ("gateway.envoyproxy.io", "v1alpha1", "clienttrafficpolicies")

# kind-dev demo user for the issuer check (dev/demo-users.sh keeps the
# passwords in Secret keycloak/demo-users).
DEMO_USERS_SECRET = ("keycloak", "demo-users")
DEMO_USER = "alice"

# A key-manager in dev mode (LLM_DEV_MODE=true, as make deploy leaves it)
# answers without a token; out of dev mode a request without one is 401.
KEY_MANAGER_MODELS_PATH = "/api/models"
UNAUTHORIZED = 401
REQUEST_TIMEOUT = 30

# The JWKS settings preflight checks (Q106). The operator's is read from
# target.operator_deployment in target.namespace; the key-manager's and the
# console's Deployments are named here per target. kind-dev: dev/manifests
# and the "usage" OpenMeter release; nebari: the chart's names for the
# journey Application nebari-llm-serving (Slice 10), confirmed in Slice 12.
# None for the namespace means target.namespace.
OPERATOR_JWKS_ENV = "LLM_OIDC_JWKS_URL"
KEY_MANAGER_URL_ENV = "LLM_KEYCLOAK_URL"
KEY_MANAGER_REALM_ENV = "LLM_KEYCLOAK_REALM"
KEY_MANAGER_DEFAULT_REALM = "nebari"  # key-manager/cmd/main.go:48
CONSOLE_JWKS_ENV = "OIDC_KEYS_URL"
KEY_MANAGER_DEPLOYMENT = {
    "kind-dev": (None, "llm-key-manager"),
    "nebari": (None, "nebari-llm-serving-key-manager"),
}
CONSOLE_DEPLOYMENT = {
    "kind-dev": ("usage-openmeter", "usage-openmeter-console"),
    "nebari": (None, "nebari-llm-serving-openmeter-console"),
}
JWKS_OK = 200
# Targets whose install always has the key-manager and the console, so a
# Deployment that is not found means a wrong name here or a broken install:
# logged as a WARNING there (the tests that need it fail on their own), and
# at INFO elsewhere, where it means "no setting" (kind-dev with
# WITH_OPENMETER=0).
JWKS_DEPLOYMENTS_EXPECTED = {"kind-dev": False, "nebari": True}

# The access-log entry identity (docs/architecture/contracts.md, NIC's
# EnvoyProxy `nebari-proxy-config`): an entry with an OpenTelemetry sink whose
# backendRefs list this collector Service by name and namespace. The same
# pair as the backendRef of examples/usage-access-log.yaml, which
# dev/nic/nebari-pack.sh hands to add-access-log.sh and refresh-access-log.sh
# (a tests_lib test keeps the two equal).
ACCESS_LOG_COLLECTOR = ("nebari-llm-serving-usage-collector", "nebari-llm-serving-system")
ENVOYPROXY = ("gateway.envoyproxy.io", "v1alpha1", "envoyproxies")

# Gateway tracing on kind-dev (#315; docs/architecture/contracts.md "`kind-dev`
# cluster profile"): a collector named like NIC's, and the AI Gateway extproc
# (the native-sidecar init container of the Envoy pods) pointed at it.
TRACING_COLLECTOR = ("monitoring", "opentelemetry-collector")
EXTPROC_CONTAINER = "ai-gateway-extproc"
EXTPROC_TRACING_ENV = "OTEL_EXPORTER_OTLP_ENDPOINT"
ENVOY_POD_SELECTOR = f"gateway.envoyproxy.io/owning-gateway-name={constants.GATEWAY_NAME}"


def _port_open(host: str, port: int) -> bool:
    return tgt._port_answers(port, host=host, timeout=3.0)


def _mint_demo_token(target: tgt.Target) -> str:
    """A password-grant token for the demo user; the password is never in a message."""
    password = target.cluster.secret_value(*DEMO_USERS_SECRET, DEMO_USER)
    return PasswordGrant(target.token_endpoint, target.password_grant_client).token(DEMO_USER, password)


def _key_manager_status(target: tgt.Target) -> int:
    """The status of one GET /api/models on the key-manager with no Authorization header."""
    return requests.get(
        f"{target.key_manager.base_url}{KEY_MANAGER_MODELS_PATH}",
        verify=target.key_manager.verify,
        timeout=REQUEST_TIMEOUT,
    ).status_code


def _issuer(token: str) -> str:
    payload = token.split(".")[1]
    return json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))["iss"]


def _helper_tag(path: Path) -> str | None:
    try:
        return json.loads(path.read_text())["tag"]
    except (OSError, ValueError, KeyError, TypeError):
        return None


def _gateway_wide(policy: dict) -> bool:
    spec = policy.get("spec") or {}
    refs = list(spec.get("targetRefs") or []) + ([spec["targetRef"]] if spec.get("targetRef") else [])
    return any(
        ref.get("kind") == "Gateway" and ref.get("name") == constants.GATEWAY_NAME and not ref.get("sectionName")
        for ref in refs
    )


def _env_or_none(apps, namespace: str, name: str, env: str, missing: list[str] | None = None) -> str | None:
    """A Deployment's env value; None when the Deployment does not exist (Q106 reading: no setting).

    With `missing` given, a Deployment that does not exist is appended to it
    as "namespace/name" (once), for the caller to report.
    """
    try:
        return tgt.deployment_env(apps, namespace, name, env)
    except ApiException as error:
        if error.status != tgt.NOT_FOUND:
            raise
        log.info("preflight: Deployment %s/%s not found, so it has no %s to check", namespace, name, env)
        if missing is not None and f"{namespace}/{name}" not in missing:
            missing.append(f"{namespace}/{name}")
        return None


def _jwks_requests(target: tgt.Target, apps, missing: list[str] | None = None) -> list[tuple[str, str]]:
    """(what, url) for every JWKS setting that is not empty; `what` names the setting and its Deployment.

    The key-manager and console Deployments that do not exist are appended
    to `missing` when it is given; the operator's is reported by check().
    """
    found = []

    def where(pair):
        namespace, name = pair
        return namespace or target.namespace, name

    operator = (target.namespace, target.operator_deployment)
    url = _env_or_none(apps, *operator, OPERATOR_JWKS_ENV)
    if url:
        found.append((f"{OPERATOR_JWKS_ENV} of Deployment {operator[0]}/{operator[1]}", url))

    key_manager = where(KEY_MANAGER_DEPLOYMENT[target.name])
    base = _env_or_none(apps, *key_manager, KEY_MANAGER_URL_ENV, missing)
    if base:
        realm = _env_or_none(apps, *key_manager, KEY_MANAGER_REALM_ENV) or KEY_MANAGER_DEFAULT_REALM
        # As the key-manager builds its keys URL (key-manager/cmd/main.go:155).
        url = base.removesuffix("/") + "/realms/" + realm + "/protocol/openid-connect/certs"
        found.append((f"{KEY_MANAGER_URL_ENV} of Deployment {key_manager[0]}/{key_manager[1]}", url))

    console = where(CONSOLE_DEPLOYMENT[target.name])
    url = _env_or_none(apps, *console, CONSOLE_JWKS_ENV, missing)
    if url:
        found.append((f"{CONSOLE_JWKS_ENV} of Deployment {console[0]}/{console[1]}", url))
    return found


def _check_jwks(target: tgt.Target, apps, run_probe_pod, status_from_pod, delete_probe_pod) -> list[str]:
    """Problems with the JWKS URLs, each GET sent from one probe pod made for them (Q105, Q106, Q107).

    No setting means no pod. The pod is deleted in a finally whatever the
    checks found; a failed delete is logged and left to the session sweep.
    On a target in JWKS_DEPLOYMENTS_EXPECTED, a key-manager or console
    Deployment that does not exist is logged as a WARNING.
    """
    missing: list[str] = []
    wanted = _jwks_requests(target, apps, missing)
    if JWKS_DEPLOYMENTS_EXPECTED.get(target.name, False):
        for where in missing:
            log.warning(
                "preflight: JWKS check: Deployment %s not found, so its JWKS setting is not checked; the %s "
                "profile installs it, so its name in llm_journeys/preflight.py or the pack install is wrong",
                where, target.name,
            )
    if not wanted:
        return []
    problems = []
    name = f"{models.JOURNEY_PREFIX}{uuid.uuid4().hex[:8]}"
    where = f"{target.namespace}/{name}"
    try:
        try:
            pod = run_probe_pod(target, name, {})
        except (ApiException, RuntimeError, TimeoutError, ValueError) as error:
            cause = f"ApiException {error.status} {error.reason}" if isinstance(error, ApiException) else str(error)
            return [
                f"JWKS check: probe pod {where} was not made or did not become Ready, so no JWKS URL "
                f"was requested: {cause}"
            ]
        for what, url in wanted:
            try:
                status = status_from_pod(target, pod, url)
            except usage.ProbeError as error:
                problems.append(f"JWKS check: {what}: GET {url} from probe pod {where} got no HTTP answer: {error}")
                continue
            if status != JWKS_OK:
                problems.append(
                    f"JWKS check: {what}: GET {url} from probe pod {where} answered HTTP {status}, want {JWKS_OK} "
                    "(if the cluster's Keycloak serves under a base path, such as /auth, the setting must include it)"
                )
    finally:
        try:
            delete_probe_pod(target, name)
        except (ApiException, TimeoutError) as error:
            log.warning("preflight: could not delete JWKS probe pod %s (%s); the next session sweep removes it",
                        where, error)
    return problems


def _has_access_log_entry(proxy: dict, collector: tuple[str, str]) -> bool:
    """True when the EnvoyProxy holds an entry with the collector's identity (see ACCESS_LOG_COLLECTOR)."""
    name, namespace = collector
    settings = (((proxy.get("spec") or {}).get("telemetry") or {}).get("accessLog") or {}).get("settings") or []
    return any(
        sink.get("type") == "OpenTelemetry"
        and any(
            ref.get("name") == name and ref.get("namespace") == namespace
            for ref in ((sink.get("openTelemetry") or {}).get("backendRefs") or [])
        )
        for entry in settings
        for sink in entry.get("sinks") or []
    )


def _access_log_problem(target: tgt.Target) -> str | None:
    """The problem with the access-log entry on the live EnvoyProxy, or None when it holds it (Q97, Q88)."""
    namespace, name = target.access_log_proxy
    group, version, plural = ENVOYPROXY
    collector = f"{ACCESS_LOG_COLLECTOR[0]}.{ACCESS_LOG_COLLECTOR[1]}"
    fix = (
        "run make nebari-pack in dev/, which adds it to the GitOps repo and waits for it on the cluster "
        "(nic deploy --regen-apps rewrites the EnvoyProxy and erases it; without it there are no usage records)"
    )
    try:
        proxy = target.cluster.custom.get_namespaced_custom_object(
            group=group, version=version, namespace=namespace, plural=plural, name=name
        )
    except ApiException as error:
        if error.status != tgt.NOT_FOUND:
            raise
        return f"EnvoyProxy {namespace}/{name} not found, so it has no access-log entry for {collector}: {fix}"
    if _has_access_log_entry(proxy, ACCESS_LOG_COLLECTOR):
        return None
    return f"EnvoyProxy {namespace}/{name} has no access-log entry for the usage collector {collector}: {fix}"


def _tracing_problems(target: tgt.Target) -> list[str]:
    """Problems with the kind-dev gateway tracing pieces: the collector Service and the extproc env."""
    namespace, name = TRACING_COLLECTOR
    fix = "the kind-dev profile installs it: run make integration-up"
    core = target.cluster.core
    problems = []
    try:
        core.read_namespaced_service(name, namespace)
    except ApiException as error:
        if error.status != tgt.NOT_FOUND:
            raise
        problems.append(f"the tracing collector Service {namespace}/{name} is not found ({fix})")
    pods = [
        pod
        for pod in core.list_namespaced_pod(constants.GATEWAY_NAMESPACE, label_selector=ENVOY_POD_SELECTOR).items
        if not pod.metadata.deletion_timestamp
    ]
    where = f"{constants.GATEWAY_NAMESPACE}/{constants.GATEWAY_NAME}"
    if not pods:
        problems.append(f"no Envoy pod of Gateway {where} to check for {EXTPROC_TRACING_ENV} on {EXTPROC_CONTAINER} ({fix})")
    lacking = [
        pod.metadata.name
        for pod in pods
        if not any(
            c.name == EXTPROC_CONTAINER and any(e.name == EXTPROC_TRACING_ENV for e in c.env or [])
            for c in pod.spec.init_containers or []
        )
    ]
    if lacking:
        problems.append(
            f"{EXTPROC_CONTAINER} of Envoy pod {', '.join(lacking)} has no {EXTPROC_TRACING_ENV}, "
            f"so the gateway exports no traces ({fix})"
        )
    return problems


def check(
    target: tgt.Target,
    *,
    release_stage: str | None = None,
    apps=None,
    mint_token: Callable[[tgt.Target], str] | None = None,
    port_open: Callable[[str, int], bool] | None = None,
    helpers_json: Path | None = None,
    key_manager_status: Callable[[tgt.Target], int] | None = None,
    jwks: bool = True,
    run_probe_pod: Callable[..., tuple[str, str]] = models.run_probe_pod,
    status_from_pod: Callable[..., int] = usage.status_from_pod,
    delete_probe_pod: Callable[..., None] = models.delete_probe_pod,
) -> tuple[list[str], list[str]]:
    """(problems, notes) for the target's profile; checks only what its mode installs (Q79).

    `jwks=False` leaves out the JWKS check and its probe pod (make
    profile-check, Q107 option a); the three probe verbs are its seams.
    """
    problems: list[str] = []
    notes: list[str] = []

    record = tgt.read_provision_record(target.cluster)
    if not record:
        problems.append(
            f"provisioning record {tgt.JOURNEYS_NAMESPACE}/{tgt.RECORD_NAME} is missing: "
            "run make -C dev integration-up (kind-dev) or make -C dev nebari-pack (nebari)"
        )
    elif not target.mock_vllm_image:
        problems.append(f"the provisioning record has no image for {tgt.MOCK_PROVIDER_SELECTOR}")

    if target.provision_mode.startswith("release:") and release_stage != "before":
        problems.append(
            f"the profile was provisioned in mode {target.provision_mode}, "
            "which is valid only with --release-stage=before"
        )

    if target.nic_tag:
        path = helpers_json or HELPERS_JSON
        installed = _helper_tag(path)
        fix = f"run tests/journeys/install-helpers.sh {target.nic_tag}"
        if installed is None:
            problems.append(
                f"cannot tell which nebari_journeys tag is installed: {path} is missing or unreadable; {fix}"
            )
        elif installed != target.nic_tag:
            problems.append(
                f"nebari_journeys is installed at {installed} but the cluster runs NIC {target.nic_tag}: {fix}"
            )

    port = target.gateway_https_port
    if not (port_open or _port_open)(tgt.GATEWAY_HOST_ADDRESS, port):
        if target.name == "nebari":
            fix = "bring up the NIC cluster: make -C dev nebari-up"
        else:
            fix = ("if the cluster was created before dev/kind-config.yaml (no host port mapping), "
                   "recreate the cluster: make -C dev teardown setup")
        problems.append(f"nothing answers on {tgt.GATEWAY_HOST_ADDRESS}:{port}, the gateway's host port: {fix}")

    notes.extend(
        f"no HTTPS listener on Gateway {constants.GATEWAY_NAMESPACE}/{constants.GATEWAY_NAME} serves {host}: see F1"
        for host in target.unserved_hosts
    )
    if not target.pack_installed:
        notes.append(PACK_NOT_INSTALLED)
    else:
        apps = apps if apps is not None else tgt._apps(target.cluster)
        where = f"{target.namespace}/{target.operator_deployment}"
        try:
            setting = tgt.deployment_env(apps, target.namespace, target.operator_deployment, INTERNAL_GATEWAY_ENV)
        except ApiException as error:
            if error.status != tgt.NOT_FOUND:
                raise
            problems.append(f"operator Deployment {where} not found")
        else:
            if setting != target.internal_gateway_name:
                problems.append(
                    f"operator Deployment {where} has {INTERNAL_GATEWAY_ENV}={setting}, "
                    f"want {target.internal_gateway_name} "
                    "(an interrupted F11 run, or make deploy: run make -C dev integration-up)"
                )
        # A record with no mock vLLM image is a problem above already; the
        # JWKS check needs that image for its probe pod, so it is left out.
        if jwks and target.mock_vllm_image:
            problems.extend(_check_jwks(target, apps, run_probe_pod, status_from_pod, delete_probe_pod))

    # Q97: only where the target names the EnvoyProxy and the mode installs
    # the entry; PACK_RELEASE (release:<version>) skips the access-log step.
    if target.access_log_proxy is not None and not target.provision_mode.startswith("release:"):
        problem = _access_log_problem(target)
        if problem:
            problems.append(problem)

    if target.expects_gateway_wide_policy:
        group, version, plural = CTP
        try:
            policies = target.cluster.custom.list_namespaced_custom_object(
                group=group, version=version, namespace=constants.GATEWAY_NAMESPACE, plural=plural
            ).get("items", [])
        except ApiException as error:
            if error.status != tgt.NOT_FOUND:
                raise
            policies = None
            problems.append(
                f"the ClientTrafficPolicy CRD ({group}/{version}) is not installed, so there is no Gateway-wide "
                f"policy on {constants.GATEWAY_NAMESPACE}/{constants.GATEWAY_NAME} (run make -C dev integration-up)"
            )
        if policies is not None and not any(_gateway_wide(p) for p in policies):
            problems.append(
                f"no Gateway-wide ClientTrafficPolicy on {constants.GATEWAY_NAMESPACE}/{constants.GATEWAY_NAME} "
                "(the kind-dev profile installs one: run make -C dev integration-up)"
            )

    if target.name == "kind-dev":
        problems.extend(_tracing_problems(target))

    # R6-F7: only where tokens come from a password grant; on a browser-login
    # target F3 checks the captured token's iss instead. The same targets get
    # the key-manager from make -C dev, so it may be left in dev mode.
    if target.password_grant_client is not None:
        try:
            iss = _issuer((mint_token or _mint_demo_token)(target))
        except (RuntimeError, requests.RequestException, ApiException, KeyError, ValueError, IndexError) as error:
            # The message names the cause only; it never carries the password.
            cause = f"ApiException {error.status} {error.reason}" if isinstance(error, ApiException) else str(error)
            problems.append(f"cannot mint a token by password grant to check the issuer: {cause}")
            iss = None
        if iss is not None and iss != target.issuer_url:
            problems.append(
                f"a token minted by password grant has iss {iss}, not {target.issuer_url} "
                "(Keycloak's KC_HOSTNAME pin is missing: run make -C dev integration-up)"
            )
        try:
            status = (key_manager_status or _key_manager_status)(target)
        except requests.RequestException as error:
            problems.append(
                f"cannot reach the key-manager at {target.key_manager.base_url} to check that it requires a token: "
                f"{type(error).__name__}: {error}"
            )
        else:
            if status != UNAUTHORIZED:
                problems.append(
                    f"key-manager accepts requests without a token (dev mode; GET {KEY_MANAGER_MODELS_PATH} "
                    f"answered HTTP {status}, want {UNAUTHORIZED}): run make -C dev integration-up"
                )

    return problems, notes


def preflight(target: tgt.Target, **seams) -> list[str]:
    """Profile problems, empty when the profile is complete; notes are logged, not returned."""
    problems, notes = check(target, **seams)
    for note in notes:
        log.warning("preflight: %s", note)
    return problems


def main(argv: Sequence[str]) -> int:
    parser = argparse.ArgumentParser(prog="python -m llm_journeys.preflight", description=__doc__.splitlines()[0])
    parser.add_argument("--target", choices=("kind-dev", "nebari"), required=True)
    parser.add_argument("--kube-context", required=True)
    parser.add_argument("--gateway-https-port", type=int, default=None)
    args = parser.parse_args(argv)
    try:
        tgt.require_local_kind_context(args.kube_context)
    except tgt.UnsafeContext as error:
        print(f"profile-check: {error}", file=sys.stderr)
        return 2
    try:
        with (
            tgt.connect_cluster(args.kube_context) as cluster,
            tempfile.TemporaryDirectory(prefix="llm-journeys-preflight-") as workdir,
            tgt.open_target(
                args.target, args.kube_context, cluster, Path(workdir), gateway_https_port=args.gateway_https_port
            ) as target,
        ):
            # Read-only (Q107, option a): no JWKS check, so no probe pod; the
            # session's preflight reports a broken JWKS URL before any test runs.
            problems, notes = check(target, jwks=False)
    except Exception as error:  # noqa: BLE001 - any failure to open the target means the profile is not up
        print(f"profile-check: cannot open target {args.target} on {args.kube_context}: {error}", file=sys.stderr)
        return 1
    for line in problems:
        print(f"PROBLEM: {line}", file=sys.stderr)
    for line in notes:
        print(f"NOTE: {line}", file=sys.stderr)
    if problems or notes:
        return 1
    print(f"profile-check: {args.target} profile on {args.kube_context} is complete")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
