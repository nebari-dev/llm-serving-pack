"""The suite-to-cluster seam: which cluster, which endpoints, which trust.

A Target is the only thing that differs between the kind-dev and nebari
profiles. Tests and verbs read it and never look at the environment.

Kube context safety (Q47): every kube call and every kubectl names the
context given with --kube-context. The context must be a kind context
(name `kind-...`) whose API server is on a loopback address and not behind
a proxy-url, which keeps the suite off a real cluster by mistake; it is a
guard against a wrong context, not against a kubeconfig made to look local
(a port-forward or tunnel to a remote API server passes it). The kubeconfig
file is never written, so the current context never changes.
"""

import ipaddress
import json
import logging
import os
import re
import socket
import subprocess
import tempfile
import threading
import time
from collections.abc import Iterator, Mapping, Sequence
from contextlib import ExitStack, contextmanager
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Literal
from urllib.parse import urlsplit

from cryptography import x509
from cryptography.hazmat.primitives import serialization
from kubernetes import client
from kubernetes import config as kubeconfig
from kubernetes.client.rest import ApiException
from nebari_journeys import trust
from nebari_journeys.cluster import Cluster
from nebari_journeys.keycloak import Keycloak

from llm_journeys.keycloak_admin import with_admin_retries

log = logging.getLogger(__name__)

TargetName = Literal["kind-dev", "nebari"]

NOT_FOUND = 404
CONFLICT = 409

# Where the gateway is published on the host on both targets (spec, "Reaching
# the cluster"): the kind node's host ports listen on 127.0.0.1.
GATEWAY_HOST_ADDRESS = "127.0.0.1"
DEFAULT_KIND_DEV_HTTPS_PORT = 48443

# The provisioning record and the session lease live in a namespace that
# provisioning creates and owns (Q84).
JOURNEYS_NAMESPACE = "llm-journeys"
RECORD_NAME = "provision"
LEASE_NAME = "suite-run"
LEASE_DURATION_SECONDS = 15 * 60
LEASE_RENEW_SECONDS = 60.0
LEASE_REQUEST_TIMEOUT = 10  # seconds, every Lease API call

# The realm both Keycloaks serve the pack from; a password grant goes to
# Target.token_endpoint.base_url + REALM_TOKEN_PATH.
REALM = "nebari"
REALM_TOKEN_PATH = f"/realms/{REALM}/protocol/openid-connect/token"

# The operator's shared listener hostnames and their TLS secret
# (operator/internal/controller/reconcilers/common.go SharedExternalHostname,
# SharedInternalHostname; clustertls.go SharedTLSSecretName).
EXTERNAL_HOST_LABEL = "llm"
INTERNAL_HOST_LABEL = "llm-internal"
SHARED_TLS_SECRET = "nebari-llm-shared-tls"

JOURNEY_LABEL = "nebari.dev/test-journey"

# kind-dev profile values (docs/architecture/contracts.md "`kind-dev` cluster
# profile"; dev/manifests/operator.yaml, dev/integration-up.sh).
KIND_DEV_DOMAIN = "local"  # LLM_BASE_DOMAIN in dev/manifests/operator.yaml
KIND_DEV_PACK_NAMESPACE = "llm-operator-system"
KIND_DEV_KEY_MANAGER = ("llm-operator-system", "llm-key-manager", 8080)
KIND_DEV_KEYCLOAK = ("keycloak", "keycloak", 8080)
KIND_DEV_OPENMETER = ("usage-openmeter", "usage-openmeter-api", 80)
KIND_DEV_KEYCLOAK_DEPLOYMENT = ("keycloak", "keycloak")
KIND_DEV_KEYCLOAK_ADMIN_ENV = "KC_BOOTSTRAP_ADMIN_PASSWORD"
KIND_DEV_ISSUER = "http://keycloak.keycloak.svc.cluster.local:8080/realms/nebari"
KIND_DEV_PASSWORD_GRANT_CLIENT = "nebari-frontend-spa"
KIND_DEV_STORAGE_CLASS = "standard"  # kind's default StorageClass
MOCK_PROVIDER_SELECTOR = "app=mock-provider"
OPENMETER_SKIP = "openmeter"
OPENMETER_CLIENT_LABEL = ("llm.nebari.dev/openmeter-client", "true")

# nebari profile values (docs/architecture/contracts.md "`nebari` cluster
# profile" and "`Target`"; tests/journeys/install/pack-application.yaml:
# release nebari-llm-serving in nebari-llm-serving-system, the SPA on
# llm-keys.<domain>, the console on usage.<domain>; dev/nic/nic-config.yaml:
# the gateway on 127.0.0.1:443).
NEBARI_RELEASE = "nebari-llm-serving"
NEBARI_PACK_NAMESPACE = "nebari-llm-serving-system"
NEBARI_UI_HOST_LABEL = "llm-keys"
NEBARI_CONSOLE_HOST_LABEL = "usage"
NEBARI_KEYCLOAK_HOST_LABEL = "keycloak"  # Keycloak.for_cluster's host
NEBARI_LLM_GROUP = "llm"
NEBARI_USAGE_ADMIN_GROUP = "llm-usage-admins"  # the console's OIDC_GROUPS
NEBARI_STORAGE_CLASS = "standard"  # NIC's local kind cluster's default StorageClass
NEBARI_HTTPS_PORT = 443
NEBARI_ACCESS_LOG_PROXY = ("envoy-gateway-system", "nebari-proxy-config")  # NIC's EnvoyProxy (Q97)
GATEWAY_NAMESPACE = "envoy-gateway-system"
GATEWAY_NAME = "nebari-gateway"
ARGOCD_NAMESPACE = "argocd"
ARGOCD_APPLICATIONS = ("argoproj.io", "v1alpha1", "applications")
SYNCED = "Synced"
HEALTHY = "Healthy"
GIE_APPLICATION = "gateway-api-inference-extension"
# F1's pack Applications, the four make nebari-pack applies: the three of
# examples/ai-gateway-prereqs.yaml in its order, then the pack Application
# (tests/journeys/install/pack-application.yaml); a tests_lib test holds them
# equal.
PACK_APPLICATIONS = ("envoy-ai-gateway-crds", GIE_APPLICATION, "envoy-ai-gateway", NEBARI_RELEASE)
# Where the pack's own images live; a pack pod running one must be matched by a recorded selector (R6-F6).
FIRST_PARTY_REPOSITORY = "ghcr.io/nebari-dev/llm-serving-pack/"


class UnsafeContext(RuntimeError):
    """The kube context is not a local kind cluster; the suite will not use it."""


class LeaseHeld(RuntimeError):
    """Another suite run holds the session lease on this cluster."""


class LeaseLost(RuntimeError):
    """This run lost the session lease: taken over, deleted, or not renewed in time."""


@dataclass(frozen=True)
class Endpoint:
    base_url: str  # scheme://host[:port], no trailing slash; host is the real hostname
    verify: str | bool  # CA bundle path, or True for the system store; never False

    def __post_init__(self):
        if self.verify is False:
            raise ValueError(f"Endpoint {self.base_url}: verify is never False")
        if self.base_url.endswith("/"):
            raise ValueError(f"Endpoint {self.base_url}: base_url has a trailing slash")


@dataclass(frozen=True)
class ImageRecord:  # one per commit-built image, as the kind node holds it after `kind load` (Q89)
    reference: str  # repository:tag as built
    image_id: str  # containerd's image id on the node; never Docker's image ID
    repo_digests: tuple[str, ...]  # the sha256:<hex> digest of every repoDigests entry on the node


@dataclass(frozen=True)
class PortForward:  # kind-dev only, for services not behind a gateway (Q58)
    namespace: str
    service: str
    remote_port: int
    local_port: int  # chosen free port; kept across a restart of the forward


@dataclass(frozen=True)
class Target:
    name: TargetName
    cluster: Cluster
    namespace: str
    external: Endpoint
    internal: Endpoint
    key_manager: Endpoint
    kube_context: str
    ui: Endpoint | None
    keycloak: Keycloak
    issuer_url: str
    token_endpoint: Endpoint
    browser_pins: tuple[str, ...]
    password_grant_client: str | None
    llm_group: str
    storage_class: str
    mock_vllm_image: str
    mock_provider_model: str
    operator_deployment: str
    internal_gateway_name: str
    operator_reconfig_allowed: bool
    expects_gateway_wide_policy: bool
    access_log_proxy: tuple[str, str] | None  # (namespace, name) of the EnvoyProxy that must hold the access-log entry
    gateway_https_port: int
    usage_console: Endpoint | None
    openmeter: Endpoint | None
    openmeter_cluster_url: str | None
    openmeter_client_label: tuple[str, str]
    usage_admin_group: str | None
    nic_tag: str | None
    deviations: tuple[str, ...]
    provision_mode: str
    chart_revision: str | None  # the pack Application's rendered targetRevision, from the record; None on kind-dev
    gie_revision: str | None  # the GIE CRDs Application's targetRevision (GIE_VERSION), from the record; None on kind-dev
    expected_images: Mapping[str, ImageRecord]
    pack_installed: bool
    # nebari only: pack hosts the Gateway has no HTTPS listener for while the
    # pack namespace exists (a half-converged install); preflight notes each (Q84).
    unserved_hosts: tuple[str, ...] = ()

    def __post_init__(self):
        if (self.ui is None) == (self.password_grant_client is None):
            raise ValueError(
                "Target: exactly one of ui and password_grant_client is set "
                "(tokens come from a browser login or from a password grant)"
            )
        if (self.usage_console is None) != (self.usage_admin_group is None):
            raise ValueError("Target: usage_console and usage_admin_group are both set or both None")
        if self.usage_console is not None and self.openmeter is not None:
            raise ValueError("Target: at most one of usage_console and openmeter is set")
        if self.operator_reconfig_allowed and self.name != "kind-dev":
            raise ValueError("Target: operator_reconfig_allowed is true only on kind-dev")


def _kubeconfig_file() -> str:
    """The kubeconfig path, read at call time (the client reads $KUBECONFIG at import)."""
    return os.environ.get("KUBECONFIG", "~/.kube/config")


def _is_loopback(host: str | None) -> bool:
    if not host:
        return False
    if host.lower() == "localhost":
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


def require_local_kind_context(kube_context: str) -> None:
    """Refuse a context that is not kind-* with a loopback API server and no proxy-url (Q47).

    Reads the kubeconfig into a fresh Configuration: nothing is written to the
    file and the process-wide default is left alone.
    """
    if not kube_context.startswith("kind-"):
        raise UnsafeContext(
            f"refusing kube context {kube_context!r}: the suite runs only on a local kind "
            "cluster (a context named kind-...)"
        )
    probe = client.Configuration()
    try:
        kubeconfig.load_kube_config(
            config_file=_kubeconfig_file(),
            context=kube_context,
            client_configuration=probe,
            persist_config=False,
        )
    except kubeconfig.ConfigException as error:
        raise UnsafeContext(f"refusing kube context {kube_context!r}: {error}") from error
    host = urlsplit(probe.host if "://" in (probe.host or "") else f"https://{probe.host}").hostname
    if not _is_loopback(host):
        raise UnsafeContext(
            f"refusing kube context {kube_context!r}: its API server {probe.host} is not on a "
            "loopback address, so it is not a local kind cluster"
        )
    if probe.proxy:
        # Through a proxy, a loopback address names whatever the proxy reaches.
        raise UnsafeContext(
            f"refusing kube context {kube_context!r}: it reaches its API server {probe.host} through "
            f"proxy {probe.proxy}, so it may not be a local kind cluster"
        )


@contextmanager
def connect_cluster(kube_context: str) -> Iterator[Cluster]:
    """A Cluster on the named context; never the current one (Q47, R5-F3).

    load_kube_config(context=...) sets the in-process default configuration,
    which Cluster.api_host() reads, and never writes the kubeconfig file.
    """
    require_local_kind_context(kube_context)
    kubeconfig.load_kube_config(
        config_file=_kubeconfig_file(),
        context=kube_context,
        persist_config=False,
    )
    api = client.ApiClient()
    try:
        yield Cluster(
            core=client.CoreV1Api(api),
            custom=client.CustomObjectsApi(api),
            storage=client.StorageV1Api(api),
        )
    finally:
        api.close()


def _apps(cluster: Cluster) -> client.AppsV1Api:
    return client.AppsV1Api(cluster.core.api_client)


def _coordination(cluster: Cluster) -> client.CoordinationV1Api:
    return client.CoordinationV1Api(cluster.core.api_client)


def deployment_env(apps, namespace: str, name: str, container_env: str) -> str | None:
    """A container env value of a Deployment, or None when no container sets it."""
    deployment = apps.read_namespaced_deployment(name=name, namespace=namespace)
    for container in deployment.spec.template.spec.containers or []:
        for env in container.env or []:
            if env.name == container_env:
                return env.value
    return None


def _namespace_exists(cluster: Cluster, name: str) -> bool:
    try:
        cluster.core.read_namespace(name=name)
    except ApiException as error:
        if error.status == NOT_FOUND:
            return False
        raise
    return True


def endpoint_from_secret(
    cluster: Cluster, base_url: str, tls_secret: tuple[str, str], workdir: Path
) -> Endpoint:
    """An Endpoint verified against the CA in its own TLS secret (Q44).

    `tls_secret` is (namespace, name). ca.crt is preferred; a self-signed leaf
    with no ca.crt is its own anchor, so tls.crt is the fallback, as in
    nebari_journeys.trust.trust_anchor_pem. A missing secret raises: there is
    no silent fallback to the system store.

    kind-dev also pins this PEM in Chromium (browser_pins). A pin matches only
    a key in the chain the server sends, so it works because the kind-dev
    secret's ca.crt is the self-signed leaf it serves. A ca.crt holding a root
    CA the server does not send, as on a NIC v0.19.0 self-signed cluster, would
    need the served certificate instead (nebari_journeys.trust.gateway_certificate_pem).
    """
    namespace, name = tls_secret
    pem = None
    for key in ("ca.crt", "tls.crt"):
        try:
            value = cluster.secret_value(namespace, name, key)
        except KeyError:
            continue
        except ApiException as error:
            raise RuntimeError(
                f"cannot read TLS secret {namespace}/{name} for {base_url}: {error.status} {error.reason}"
            ) from error
        if value.strip():
            pem = value
            break
    if pem is None:
        raise RuntimeError(f"TLS secret {namespace}/{name} for {base_url} has neither ca.crt nor tls.crt")
    path = Path(workdir) / f"ca-{namespace}-{name}.pem"
    path.write_text(pem)
    return Endpoint(base_url=base_url, verify=str(path))


def _domain(target: Target) -> str:
    """The platform domain: the external host is llm.<domain> on both targets."""
    host = urlsplit(target.external.base_url).hostname or ""
    return host.split(".", 1)[1] if "." in host else host


def chromium_args(target: Target) -> list[str]:
    """Chromium flags for the target: the name mapping and one SPKI flag with every pin (Q44).

    nebari_journeys.trust.chromium_args pins one certificate (gateway_cert_pem);
    it is called without one for the resolver rules, and the pins go in a
    single comma-separated --ignore-certificate-errors-spki-list, each hash once.
    """
    args = trust.chromium_args(_domain(target), GATEWAY_HOST_ADDRESS, True)
    hashes = list(dict.fromkeys(trust.spki_sha256_b64(pem) for pem in target.browser_pins))
    if hashes:
        args.append(f"--ignore-certificate-errors-spki-list={','.join(hashes)}")
    return args


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind((GATEWAY_HOST_ADDRESS, 0))
        return sock.getsockname()[1]


def _port_answers(port: int, *, host: str = GATEWAY_HOST_ADDRESS, timeout: float = 1.0) -> bool:
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return True
    except OSError:
        return False


class _Forward:
    """One kubectl port-forward, restarted on the same local port when it exits."""

    def __init__(self, context: str, forward: PortForward, logdir: str):
        self.forward = forward
        self.argv = [
            "kubectl",
            "--context",
            context,
            "-n",
            forward.namespace,
            "port-forward",
            "--address",
            GATEWAY_HOST_ADDRESS,
            f"svc/{forward.service}",
            f"{forward.local_port}:{forward.remote_port}",
        ]
        self.logpath = Path(logdir) / f"{forward.namespace}-{forward.service}.log"
        self.proc: subprocess.Popen | None = None
        self.started_at = 0.0
        self.delay = 0.0  # restart backoff, set by port_forwards

    def start(self) -> None:
        self.started_at = time.monotonic()
        with self.logpath.open("ab") as out:
            self.proc = subprocess.Popen(self.argv, stdout=out, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL)

    def exited(self) -> bool:
        return self.proc is not None and self.proc.poll() is not None

    def stop(self) -> None:
        if self.proc is None or self.proc.poll() is not None:
            return
        self.proc.terminate()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()

    def log_tail(self) -> str:
        try:
            return " | ".join(self.logpath.read_text(errors="replace").strip().splitlines()[-3:])
        except OSError:
            return ""


@contextmanager
def port_forwards(
    context: str,
    wanted: Sequence[tuple[str, str, int]],
    *,
    ready_timeout: float = 30.0,
    restart_delay: float = 1.0,
    restart_delay_cap: float = 30.0,
) -> Iterator[list[PortForward]]:
    """kubectl port-forwards pinned to `context`, one per (namespace, service, port).

    A forward that exits is restarted on the same local port, after a delay
    that doubles up to `restart_delay_cap` while it keeps exiting quickly. A
    restart that cannot start kubectl is logged and retried. Every forward is
    stopped when the block ends, also when it raises.
    """
    stopping = threading.Event()
    with ExitStack() as stack:
        logdir = stack.enter_context(tempfile.TemporaryDirectory(prefix="llm-journeys-pf-"))
        forwards = [_Forward(context, PortForward(ns, svc, port, _free_port()), logdir) for ns, svc, port in wanted]
        stack.callback(lambda: [fwd.stop() for fwd in forwards])

        for fwd in forwards:
            fwd.start()

        for fwd in forwards:
            fwd.delay = restart_delay

        def supervise():
            while not stopping.wait(0.1):
                for fwd in forwards:
                    if stopping.is_set():
                        return
                    if not fwd.exited():
                        continue
                    if time.monotonic() - fwd.started_at > restart_delay_cap:
                        fwd.delay = restart_delay  # it ran a while: not a crash loop
                    log.warning(
                        "port-forward %s exited; restarting in %gs: %s", fwd.argv, fwd.delay, fwd.log_tail()
                    )
                    if stopping.wait(fwd.delay):
                        return
                    fwd.delay = min(fwd.delay * 2, restart_delay_cap)
                    try:
                        fwd.start()
                    except Exception as error:  # noqa: BLE001 - keep supervising; retried on the next pass
                        log.warning("starting port-forward %s failed: %s", fwd.argv, error)

        supervisor = threading.Thread(target=supervise, name="port-forwards", daemon=True)
        supervisor.start()
        # Exit runs callbacks last-in first-out: stop the supervisor, wait for
        # it (so it cannot restart a forward), then stop every forward.
        stack.callback(supervisor.join)
        stack.callback(stopping.set)

        deadline = time.monotonic() + ready_timeout
        for fwd in forwards:
            while not _port_answers(fwd.forward.local_port):
                if time.monotonic() > deadline:
                    raise RuntimeError(
                        f"port-forward to svc/{fwd.forward.service} in {fwd.forward.namespace} "
                        f"(context {context}) not answering on {GATEWAY_HOST_ADDRESS}:{fwd.forward.local_port} "
                        f"after {ready_timeout:g}s: {fwd.log_tail()}"
                    )
                time.sleep(0.1)
        yield [fwd.forward for fwd in forwards]


def _json_field(data: Mapping[str, str], key: str, kind: type):
    if key not in data:
        # A record from an older provisioning script lacks the keys added since (chart_revision, gie_revision).
        raise ValueError(
            f"provisioning record {JOURNEYS_NAMESPACE}/{RECORD_NAME} has no key {key!r}; rewrite the record: "
            "re-run `make -C dev integration-up` (kind-dev) or `make -C dev nebari-pack` (nebari)"
        )
    value = data[key] if kind is str else json.loads(data[key])
    if not isinstance(value, kind):
        raise ValueError(
            f"provisioning record {JOURNEYS_NAMESPACE}/{RECORD_NAME} key {key!r}: "
            f"want {kind.__name__}, got {type(value).__name__}"
        )
    return value


def _digest(repo_digest: str) -> str:
    return repo_digest.split("@", 1)[1] if "@" in repo_digest else repo_digest


def read_provision_record(cluster: Cluster) -> dict:
    """The provisioning record, parsed; {} when the ConfigMap does not exist (Q84).

    Keys: mode, nic_tag, chart_revision, gie_revision, deviations, skipped,
    images (selector -> ImageRecord).
    A missing record is a preflight problem, not an error here.
    """
    try:
        configmap = cluster.core.read_namespaced_config_map(name=RECORD_NAME, namespace=JOURNEYS_NAMESPACE)
    except ApiException as error:
        if error.status == NOT_FOUND:
            return {}
        raise
    data = configmap.data or {}
    images = {
        selector: ImageRecord(
            reference=image["reference"],
            image_id=image["id"],
            repo_digests=tuple(_digest(d) for d in image["repo_digests"]),
        )
        for selector, image in _json_field(data, "images", dict).items()
    }
    return {
        "mode": _json_field(data, "mode", str),
        "nic_tag": _json_field(data, "nic_tag", str),
        "chart_revision": _json_field(data, "chart_revision", str),
        "gie_revision": _json_field(data, "gie_revision", str),
        "deviations": tuple(_json_field(data, "deviations", list)),
        "skipped": tuple(_json_field(data, "skipped", list)),
        "images": images,
    }


def pod_images(target: Target) -> dict[str, tuple[str, str]]:
    """Selector -> (image reference, imageID) of a Running pod it matches (Q78, Q81).

    Test-owned pods are left out. The container is the one whose spec image is
    the recorded reference, in full or after a registry path ("/" + reference);
    the status image is not used (it can be a bare sha256). A Running pod with
    no such container raises, naming the selector. A selector with no Running
    pod is absent from the result.
    """
    running = {}
    for selector, record in target.expected_images.items():
        pods = target.cluster.core.list_pod_for_all_namespaces(label_selector=selector).items
        pods = sorted(
            (
                p
                for p in pods
                if p.status.phase == "Running" and (p.metadata.labels or {}).get(JOURNEY_LABEL) != "true"
            ),
            key=lambda p: (p.metadata.namespace, p.metadata.name),
        )
        for pod in pods:
            spec_images = {c.name: c.image for c in pod.spec.containers}
            matching = {
                name
                for name, image in spec_images.items()
                if image == record.reference or image.endswith("/" + record.reference)
            }
            if not matching:
                raise RuntimeError(
                    f"pod {pod.metadata.namespace}/{pod.metadata.name} matched by {selector} runs no container "
                    f"with image {record.reference} (containers: {sorted(spec_images.values())})"
                )
            statuses = [s for s in pod.status.container_statuses or [] if s.name in matching and s.image_id]
            if statuses:
                running[selector] = (spec_images[statuses[0].name], statuses[0].image_id)
                break
    return running


def kind_dev_target(
    kube_context: str,
    cluster: Cluster,
    workdir: Path,
    forwards: Sequence[PortForward],
    *,
    gateway_https_port: int = DEFAULT_KIND_DEV_HTTPS_PORT,
    record: dict | None = None,
) -> Target:
    """The kind-dev Target: gateway on 127.0.0.1, the rest through `forwards`.

    `record` is the provisioning record when the caller has read it already.
    The gateway endpoints are verified against the shared TLS secret's CA,
    except when the pack is not installed (see gateway_endpoint below).
    """
    by_service = {(f.namespace, f.service): f for f in forwards}
    key_manager = by_service[KIND_DEV_KEY_MANAGER[:2]]
    keycloak = by_service[KIND_DEV_KEYCLOAK[:2]]
    openmeter = by_service.get(KIND_DEV_OPENMETER[:2])
    if record is None:
        record = read_provision_record(cluster)
    images = record.get("images", {})
    pack_installed = _namespace_exists(cluster, KIND_DEV_PACK_NAMESPACE)

    def gateway_endpoint(label: str) -> Endpoint:
        url = f"https://{label}.{KIND_DEV_DOMAIN}:{gateway_https_port}"
        if not pack_installed:
            # The one deliberate exception to per-endpoint trust (Q44): with
            # no pack there is no shared TLS secret, so the endpoint falls
            # back to the system store (still verified, never verify=False).
            # Nothing behind it can pass: the tests that need the pack fail
            # on their own, and preflight notes "pack not installed" (Q84).
            return Endpoint(url, True)
        return endpoint_from_secret(cluster, url, (KIND_DEV_PACK_NAMESPACE, SHARED_TLS_SECRET), workdir)

    external = gateway_endpoint(EXTERNAL_HOST_LABEL)
    internal = gateway_endpoint(INTERNAL_HOST_LABEL)
    pins = tuple(
        dict.fromkeys(Path(e.verify).read_text() for e in (external, internal) if isinstance(e.verify, str))
    )
    keycloak_url = f"http://{GATEWAY_HOST_ADDRESS}:{keycloak.local_port}"
    admin_password = deployment_env(_apps(cluster), *KIND_DEV_KEYCLOAK_DEPLOYMENT, KIND_DEV_KEYCLOAK_ADMIN_ENV)
    if not admin_password:
        raise RuntimeError(
            f"Deployment keycloak/keycloak sets no {KIND_DEV_KEYCLOAK_ADMIN_ENV}; run make -C dev integration-up"
        )
    mock = images.get(MOCK_PROVIDER_SELECTOR)
    return Target(
        name="kind-dev",
        cluster=cluster,
        namespace=KIND_DEV_PACK_NAMESPACE,
        external=external,
        internal=internal,
        key_manager=Endpoint(f"http://{GATEWAY_HOST_ADDRESS}:{key_manager.local_port}", True),
        kube_context=kube_context,
        ui=None,
        # Port-forwarded, never behind the AI Gateway's listener: no #307 retries (keycloak_admin).
        keycloak=Keycloak(base_url=keycloak_url, password=admin_password),
        issuer_url=KIND_DEV_ISSUER,
        token_endpoint=Endpoint(keycloak_url, True),
        browser_pins=pins,
        password_grant_client=KIND_DEV_PASSWORD_GRANT_CLIENT,
        llm_group="llm-users",
        storage_class=KIND_DEV_STORAGE_CLASS,
        mock_vllm_image=mock.reference if mock else "",
        mock_provider_model="mock-provider",
        operator_deployment="llm-operator",
        internal_gateway_name="nebari-gateway",
        operator_reconfig_allowed=True,
        expects_gateway_wide_policy=True,
        access_log_proxy=None,
        gateway_https_port=gateway_https_port,
        usage_console=None,
        openmeter=Endpoint(f"http://{GATEWAY_HOST_ADDRESS}:{openmeter.local_port}", True) if openmeter else None,
        openmeter_cluster_url=f"http://{KIND_DEV_OPENMETER[1]}.{KIND_DEV_OPENMETER[0]}.svc" if openmeter else None,
        openmeter_client_label=OPENMETER_CLIENT_LABEL,
        usage_admin_group=None,
        nic_tag=record.get("nic_tag") or None,
        deviations=record.get("deviations", ()),
        provision_mode=record.get("mode", ""),
        chart_revision=None,
        gie_revision=None,
        expected_images=images,
        pack_installed=pack_installed,
    )


def served_certificate_pem(cluster: Cluster, tls_secret: tuple[str, str]) -> str:
    """The first certificate of a TLS secret's tls.crt: what the host serves, and what Chromium pins (Q102).

    Never the root: on NIC v0.19.0 tls.crt is the leaf followed by the root,
    and ca.crt is the root, which the server does not send. A missing secret
    or key raises.
    """
    namespace, name = tls_secret
    try:
        pem = cluster.secret_value(namespace, name, "tls.crt")
    except KeyError as error:
        raise RuntimeError(f"TLS secret {namespace}/{name} has no tls.crt") from error
    except ApiException as error:
        raise RuntimeError(f"cannot read TLS secret {namespace}/{name}: {error.status} {error.reason}") from error
    try:
        first = x509.load_pem_x509_certificates(pem.encode())[0]
    except (ValueError, IndexError) as error:
        raise RuntimeError(f"tls.crt of TLS secret {namespace}/{name} holds no PEM certificate") from error
    return first.public_bytes(serialization.Encoding.PEM).decode()


def _listener_secret(gateway: Mapping | None, host: str, *, catch_all: bool) -> tuple[str, str] | None:
    """(namespace, name) of the TLS secret the Gateway serves `host` with, or None when no listener serves it.

    An HTTPS listener whose hostname is `host` wins; else one whose wildcard
    hostname covers it; else, with `catch_all`, a listener with no hostname
    (it serves every host, as NIC's `https` listener serves keycloak.<domain>).
    A pack host is looked up without `catch_all`: the gateway certificate
    does not name it, so falling back to it would only fail later. A ref
    with no namespace is in the Gateway's own namespace (Gateway API).
    """
    listeners = [
        entry
        for entry in ((gateway or {}).get("spec") or {}).get("listeners") or []
        if entry.get("protocol") == "HTTPS" and ((entry.get("tls") or {}).get("certificateRefs"))
    ]

    def covers(entry) -> int:
        hostname = (entry.get("hostname") or "").lower()
        if hostname == host:
            return 3
        if hostname.startswith("*.") and host.endswith(hostname[1:]) and "." not in host[: -len(hostname) + 1]:
            return 2
        return 1 if catch_all and not hostname else 0

    ranked = sorted((covers(e), i) for i, e in enumerate(listeners) if covers(e))
    if not ranked:
        return None
    best = max(rank for rank, _ in ranked)
    entry = listeners[next(i for rank, i in ranked if rank == best)]
    ref = entry["tls"]["certificateRefs"][0]
    namespace = ref.get("namespace") or ((gateway or {}).get("metadata") or {}).get("namespace") or GATEWAY_NAMESPACE
    return namespace, ref["name"]


def nebari_target(
    kube_context: str,
    cluster: Cluster,
    workdir: Path,
    *,
    domain: str | None = None,
    record: dict | None = None,
) -> Target:
    """The nebari Target: every host behind NIC's gateway on 127.0.0.1:443, no port-forward.

    One Endpoint per host, verified against the ca.crt of the TLS secret the
    Gateway serves that host with (the gateway certificate for Keycloak, the
    NebariApp certificates for the key-manager UI and the usage console, the
    pack's shared certificate for llm and llm-internal; Q44). The browser pins
    are the served certificates of the hosts a browser visits (Q102). The
    secret names are read from the Gateway's listeners, not assumed.

    With no pack namespace the pack's hosts have no listener and fall back to
    the system store (still verified), as on kind-dev; `pack_installed` is
    False and preflight notes it (Q84). With the pack installed, a pack host
    no listener serves (a half-converged install) falls back the same way and
    is named in `unserved_hosts`, which preflight notes, so F1 reports the
    Applications and the tests that need the host fail on their own (Q84).
    Keycloak with no listener is an error naming the host. `domain` and
    `record` are for a caller that has read them already.
    """
    domain = domain or cluster.domain()
    if record is None:
        record = read_provision_record(cluster)
    images = record.get("images", {})
    pack_installed = _namespace_exists(cluster, NEBARI_PACK_NAMESPACE)
    gateway = cluster.gateway()
    unserved: list[str] = []

    def endpoint(label: str, *, pack_host: bool) -> tuple[Endpoint, tuple[str, str] | None]:
        host = f"{label}.{domain}"
        url = f"https://{host}"
        secret = _listener_secret(gateway, host, catch_all=not pack_host)
        if secret is None:
            if pack_host:
                if pack_installed:
                    unserved.append(host)
                return Endpoint(url, True), None  # the Q44 exception, as in kind_dev_target
            raise RuntimeError(
                f"no HTTPS listener on Gateway {GATEWAY_NAMESPACE}/{GATEWAY_NAME} serves {host}, "
                "so there is no TLS secret to verify it against"
            )
        return endpoint_from_secret(cluster, url, secret, workdir), secret

    external, _ = endpoint(EXTERNAL_HOST_LABEL, pack_host=True)
    internal, _ = endpoint(INTERNAL_HOST_LABEL, pack_host=True)
    ui, ui_secret = endpoint(NEBARI_UI_HOST_LABEL, pack_host=True)
    console, console_secret = endpoint(NEBARI_CONSOLE_HOST_LABEL, pack_host=True)
    keycloak_endpoint, keycloak_secret = endpoint(NEBARI_KEYCLOAK_HOST_LABEL, pack_host=False)
    pins = tuple(
        dict.fromkeys(
            served_certificate_pem(cluster, secret)
            for secret in (ui_secret, console_secret, keycloak_secret)
            if secret is not None
        )
    )
    mock = images.get(MOCK_PROVIDER_SELECTOR)
    return Target(
        name="nebari",
        cluster=cluster,
        namespace=NEBARI_PACK_NAMESPACE,
        external=external,
        internal=internal,
        key_manager=ui,  # the SPA's host serves the key-manager API under /api
        kube_context=kube_context,
        ui=ui,
        keycloak=with_admin_retries(Keycloak.for_cluster(cluster, domain, verify=keycloak_endpoint.verify)),
        issuer_url=f"{keycloak_endpoint.base_url}/realms/{REALM}",
        token_endpoint=keycloak_endpoint,
        browser_pins=pins,
        password_grant_client=None,
        llm_group=NEBARI_LLM_GROUP,
        storage_class=NEBARI_STORAGE_CLASS,
        mock_vllm_image=mock.reference if mock else "",
        mock_provider_model="mock-provider",
        operator_deployment=f"{NEBARI_RELEASE}-operator",
        internal_gateway_name=GATEWAY_NAME,
        operator_reconfig_allowed=False,
        expects_gateway_wide_policy=False,
        access_log_proxy=NEBARI_ACCESS_LOG_PROXY,
        gateway_https_port=NEBARI_HTTPS_PORT,
        usage_console=console,
        openmeter=None,
        openmeter_cluster_url=f"http://{NEBARI_RELEASE}-openmeter-api.{NEBARI_PACK_NAMESPACE}.svc",
        openmeter_client_label=OPENMETER_CLIENT_LABEL,
        usage_admin_group=NEBARI_USAGE_ADMIN_GROUP,
        nic_tag=record.get("nic_tag") or None,
        deviations=record.get("deviations", ()),
        provision_mode=record.get("mode", ""),
        chart_revision=record.get("chart_revision") or None,
        gie_revision=record.get("gie_revision") or None,
        expected_images=images,
        pack_installed=pack_installed,
        unserved_hosts=tuple(unserved),
    )


def image_matches(record: ImageRecord, pod_image_id: str) -> bool:
    """True when a pod's imageID is the recorded build (Q89).

    It matches when it equals the recorded containerd image id, or when it is
    a `<repo>@sha256:<hex>` whose digest is one of the recorded repo digests.
    A Docker image ID, or any other digest, does not match.
    """
    if not pod_image_id:
        return False
    if pod_image_id == record.image_id:
        return True
    return "@" in pod_image_id and _digest(pod_image_id) in record.repo_digests


def application_revision(target: Target, name: str) -> tuple[str, str, str]:
    """(spec.source.targetRevision, status.sync.status, status.sync.revision) of Application argocd/<name>.

    A field that is not set reads as "". A missing Application raises,
    naming it.
    """
    app = _application(target, name)
    source = (app.get("spec") or {}).get("source") or {}
    sync = (app.get("status") or {}).get("sync") or {}
    return source.get("targetRevision") or "", sync.get("status") or "", sync.get("revision") or ""


def application_tag_revision(target: Target, name: str) -> tuple[str, str, str, str]:
    """application_revision of argocd/<name>, plus status.sync.comparedTo.source.targetRevision.

    The fourth field is the targetRevision Argo CD last compared, so a spec
    changed by `kubectl apply` but not compared yet shows. A field that is not
    set reads as "". A missing Application raises, naming it.
    """
    app = _application(target, name)
    source = (app.get("spec") or {}).get("source") or {}
    sync = (app.get("status") or {}).get("sync") or {}
    compared = ((sync.get("comparedTo") or {}).get("source") or {}).get("targetRevision") or ""
    return source.get("targetRevision") or "", sync.get("status") or "", sync.get("revision") or "", compared


def _application(target: Target, name: str) -> dict:
    group, version, plural = ARGOCD_APPLICATIONS
    try:
        return target.cluster.custom.get_namespaced_custom_object(
            group=group, version=version, namespace=ARGOCD_NAMESPACE, plural=plural, name=name
        )
    except ApiException as error:
        if error.status == NOT_FOUND:
            raise RuntimeError(f"Application {ARGOCD_NAMESPACE}/{name} not found") from error
        raise


def application_problems(target: Target, names: Sequence[str]) -> list[str]:
    """One message per named Application in argocd that is missing, or not both Synced and Healthy (F1).

    Each message names the Application, its sync and health status, its
    last operation's phase and message, and every one of its conditions.
    """
    group, version, plural = ARGOCD_APPLICATIONS
    problems: list[str] = []
    for name in names:
        try:
            app = target.cluster.custom.get_namespaced_custom_object(
                group=group, version=version, namespace=ARGOCD_NAMESPACE, plural=plural, name=name
            )
        except ApiException as error:
            if error.status == NOT_FOUND:
                problems.append(f"Application {ARGOCD_NAMESPACE}/{name}: not found")
                continue
            raise
        status = app.get("status") or {}
        sync = (status.get("sync") or {}).get("status") or "(unset)"
        health = (status.get("health") or {}).get("status") or "(unset)"
        if sync == SYNCED and health == HEALTHY:
            continue
        operation = status.get("operationState") or {}
        conditions = [f"{c.get('type')}: {c.get('message')}" for c in status.get("conditions") or []]
        message = f"Application {ARGOCD_NAMESPACE}/{name}: sync {sync}, health {health}"
        if operation:
            message += f", last operation {operation.get('phase')}: {operation.get('message')}"
        message += "; conditions: " + ("; ".join(conditions) if conditions else "none")
        problems.append(message)
    return problems


def _runs_reference(image: str, reference: str) -> bool:
    return image == reference or image.endswith("/" + reference)


def _pod_name(pod) -> str:
    return f"{pod.metadata.namespace}/{pod.metadata.name}"


def _not_test_owned(pods) -> list:
    return sorted(
        (p for p in pods if (p.metadata.labels or {}).get(JOURNEY_LABEL) != "true"),
        key=lambda p: (p.metadata.namespace, p.metadata.name),
    )


def pack_image_problems(target: Target) -> list[str]:
    """Why the pack's pods do not run the recorded builds, or [] when they do (F1; R6-F6, Q89).

    Three rules, over every pod in any phase except test-owned ones (the
    nebari.dev/test-journey label), containers and init containers alike:
    each recorded selector matches at least one pod whose container of the
    recorded reference has run (an imageID); every container of a matched pod
    that runs the recorded reference has the recorded build (image_matches),
    and a matched pod with no such container is named; and every pod with
    the release's app.kubernetes.io/instance label that runs a first-party
    image (FIRST_PARTY_REPOSITORY) is matched by some recorded selector.
    A Completed Job pod counts like a Running one: openmeter-setup runs only
    in Jobs, so its selector matches the bootstrap and ensure-secret Job pods.
    """
    problems: list[str] = []
    covered: set[tuple[str, str]] = set()
    for selector, record in sorted(target.expected_images.items()):
        pods = _not_test_owned(target.cluster.core.list_pod_for_all_namespaces(label_selector=selector).items)
        ran: list[str] = []
        for pod in pods:
            covered.add((pod.metadata.namespace, pod.metadata.name))
            spec_images = {c.name: c.image for c in [*pod.spec.containers, *(pod.spec.init_containers or [])]}
            matching = {name for name, image in spec_images.items() if _runs_reference(image, record.reference)}
            if not matching:
                problems.append(
                    f"pod {_pod_name(pod)} matched by {selector} runs no container with image {record.reference} "
                    f"(images: {sorted(spec_images.values())})"
                )
                continue
            statuses = [
                s for s in [*(pod.status.container_statuses or []), *(pod.status.init_container_statuses or [])]
                if s.name in matching and s.image_id
            ]
            for status in statuses:
                if not image_matches(record, status.image_id):
                    problems.append(
                        f"pod {_pod_name(pod)} ({pod.status.phase}) container {status.name}, matched by {selector}: "
                        f"imageID {status.image_id} is not the recorded build of {record.reference} "
                        f"(id {record.image_id}, repo digests {list(record.repo_digests)})"
                    )
            if statuses:
                ran.append(_pod_name(pod))
        if not ran:
            seen = ", ".join(f"{_pod_name(p)} ({p.status.phase})" for p in pods) or "none"
            problems.append(f"{selector}: no pod has run {record.reference} (pods matched: {seen})")

    instance = f"app.kubernetes.io/instance={NEBARI_RELEASE}"
    for pod in _not_test_owned(target.cluster.core.list_pod_for_all_namespaces(label_selector=instance).items):
        if (pod.metadata.namespace, pod.metadata.name) in covered:
            continue
        first_party = sorted(
            {c.image for c in [*pod.spec.containers, *(pod.spec.init_containers or [])]
             if c.image.startswith(FIRST_PARTY_REPOSITORY)}
        )
        if first_party:
            problems.append(
                f"pod {_pod_name(pod)} ({pod.status.phase}) has {instance} and runs first-party "
                f"{', '.join(first_party)}, but no recorded selector matches it"
            )
    return problems


def revision_mismatch(name: str, observed: tuple[str, str, str], want: str | None) -> str | None:
    """Why Application `name` is not Synced at exactly the recorded revision, or None when it is (Q94, Q95).

    `observed` is what application_revision returned. A branch name in
    targetRevision, a sync at another revision, and a status other than
    Synced each fail it; so does an empty recorded revision.
    """
    target_revision, status, revision = observed
    seen = f"targetRevision {target_revision or '(unset)'}, status {status or '(unset)'}, " \
           f"status.sync.revision {revision or '(unset)'}"
    if not want:
        return f"Application {ARGOCD_NAMESPACE}/{name}: no recorded revision to compare with ({seen})"
    if target_revision == want and revision == want and status == SYNCED:
        return None
    return f"Application {ARGOCD_NAMESPACE}/{name}: want Synced at {want}, got {seen}"


_COMMIT_SHA = re.compile(r"[0-9a-f]{40}")


def tag_revision_mismatch(name: str, observed: tuple[str, str, str, str], want: str | None) -> str | None:
    """Why Application `name` is not Synced at the recorded Git tag, or None when it is.

    `observed` is what application_tag_revision returned. Argo CD resolves a
    tag in targetRevision to the commit it names and reports that commit in
    status.sync.revision, so the tag is compared with targetRevision and with
    status.sync.comparedTo.source.targetRevision (after `kubectl apply` moves
    the tag, status still reads Synced for the old one until Argo CD compares
    again), and the revision must be a full commit SHA. Any of those off, or a
    status other than Synced, fails it; so does an empty recorded tag.
    """
    target_revision, status, revision, compared = observed
    seen = f"targetRevision {target_revision or '(unset)'}, status {status or '(unset)'}, " \
           f"status.sync.revision {revision or '(unset)'}, " \
           f"status.sync.comparedTo.source.targetRevision {compared or '(unset)'}"
    if not want:
        return f"Application {ARGOCD_NAMESPACE}/{name}: no recorded revision to compare with ({seen})"
    if target_revision == want and compared == want and status == SYNCED and _COMMIT_SHA.fullmatch(revision):
        return None
    return f"Application {ARGOCD_NAMESPACE}/{name}: want Synced at tag {want} (a commit SHA), got {seen}"


@contextmanager
def open_target(
    name: TargetName,
    kube_context: str,
    cluster: Cluster,
    workdir: Path,
    *,
    gateway_https_port: int | None = None,
) -> Iterator[Target]:
    """The Target for `name`; on kind-dev it owns the port-forwards and the name mapping.

    Opening a target never changes the cluster.
    """
    if name == "nebari":
        # No port-forward: every host is behind the gateway. The domain is
        # mapped to the gateway's address in-process, as on kind-dev.
        domain = cluster.domain()
        undo = trust.install_dns_mapping(domain, cluster.gateway_address(), exempt_hosts=[cluster.api_host() or ""])
        try:
            yield nebari_target(kube_context, cluster, workdir, domain=domain)
        finally:
            undo()
        return
    if name != "kind-dev":
        raise ValueError(f"unknown target {name!r}")
    port = gateway_https_port or DEFAULT_KIND_DEV_HTTPS_PORT
    address = cluster.gateway_address()
    undo = trust.install_dns_mapping(KIND_DEV_DOMAIN, address, exempt_hosts=[cluster.api_host() or ""])
    try:
        record = read_provision_record(cluster)
        wanted = [KIND_DEV_KEY_MANAGER, KIND_DEV_KEYCLOAK]
        if OPENMETER_SKIP not in record.get("skipped", ()):
            wanted.append(KIND_DEV_OPENMETER)
        with port_forwards(kube_context, wanted) as forwards:
            yield kind_dev_target(
                kube_context, cluster, workdir, forwards, gateway_https_port=port, record=record
            )
    finally:
        undo()


def _holder() -> str:
    return f"{socket.gethostname()}/{os.getpid()}"


def _now() -> datetime:
    return datetime.now(UTC)


def _lease_body(holder: str, now: datetime, resource_version: str | None = None) -> client.V1Lease:
    return client.V1Lease(
        metadata=client.V1ObjectMeta(name=LEASE_NAME, namespace=JOURNEYS_NAMESPACE, resource_version=resource_version),
        spec=client.V1LeaseSpec(
            holder_identity=holder,
            lease_duration_seconds=LEASE_DURATION_SECONDS,
            acquire_time=now,
            renew_time=now,
        ),
    )


def _held_by_other(lease: client.V1Lease, holder: str, now: datetime) -> bool:
    spec = lease.spec
    if spec is None or not spec.holder_identity or spec.holder_identity == holder:
        return False
    last = spec.renew_time or spec.acquire_time
    if last is None:
        return False
    return last + timedelta(seconds=spec.lease_duration_seconds or LEASE_DURATION_SECONDS) > now


def _held_message(lease: client.V1Lease) -> str:
    spec = lease.spec
    duration = spec.lease_duration_seconds or LEASE_DURATION_SECONDS
    last = spec.renew_time or spec.acquire_time
    message = (
        f"another suite run holds Lease {JOURNEYS_NAMESPACE}/{LEASE_NAME} on this cluster: "
        f"holder {spec.holder_identity}, last renewed {last}, "
        f"expires after {duration}s without renewal."
    )
    if last is not None:
        expiry = (last + timedelta(seconds=duration)).astimezone(UTC).isoformat()
        message += (
            f" If the holder was killed it cannot renew the Lease, and the Lease frees itself at {expiry}"
            " (UTC); run again after that."
        )
    else:
        message += " If the holder was killed it cannot renew the Lease, and the Lease frees itself once it expires."
    message += (
        " On kind-dev, a run killed inside F11 also leaves the operator's LLM_INTERNAL_GATEWAY_NAME changed;"
        " `make -C dev integration-up` puts it back."
    )
    return message


LEASE = f"Lease {JOURNEYS_NAMESPACE}/{LEASE_NAME}"
_CALL = {"name": LEASE_NAME, "namespace": JOURNEYS_NAMESPACE, "_request_timeout": LEASE_REQUEST_TIMEOUT}


def _acquire(api, holder: str, now: datetime, *, retry: bool = True) -> None:
    try:
        current = api.read_namespaced_lease(**_CALL)
    except ApiException as error:
        if error.status != NOT_FOUND:
            raise
        current = None
    try:
        if current is None:
            api.create_namespaced_lease(
                namespace=JOURNEYS_NAMESPACE, body=_lease_body(holder, now), _request_timeout=LEASE_REQUEST_TIMEOUT
            )
            return
        if _held_by_other(current, holder, now):
            raise LeaseHeld(_held_message(current))
        api.replace_namespaced_lease(body=_lease_body(holder, now, current.metadata.resource_version), **_CALL)
    except ApiException as error:
        if error.status == CONFLICT:
            # Another run created or took the lease between our read and write.
            try:
                winner = api.read_namespaced_lease(**_CALL)
            except ApiException as again:
                if again.status != NOT_FOUND:
                    raise
                # ...and it is gone again: try once more from the start.
                if retry:
                    return _acquire(api, holder, now, retry=False)
                raise LeaseHeld(
                    f"{LEASE} changed hands twice while this run tried to take it; another run is starting "
                    "or ending on this cluster"
                ) from error
            raise LeaseHeld(_held_message(winner)) from error
        if error.status == NOT_FOUND:
            raise RuntimeError(
                f"namespace {JOURNEYS_NAMESPACE} does not exist, so the session lease cannot be taken; "
                "the profile is not provisioned (make -C dev integration-up)"
            ) from error
        raise


def _renew(api, holder: str, now: datetime) -> str | None:
    """Renew the lease; the reason it is lost, or None when it was renewed."""
    try:
        lease = api.read_namespaced_lease(**_CALL)
    except ApiException as error:
        if error.status == NOT_FOUND:
            return f"{LEASE} was deleted while this run ({holder}) held it"
        raise
    if lease.spec is None or lease.spec.holder_identity != holder:
        other = lease.spec.holder_identity if lease.spec else None
        return f"{LEASE} was taken over by {other} while this run ({holder}) held it"
    lease.spec.renew_time = now
    api.replace_namespaced_lease(body=lease, **_CALL)
    return None


def _release(api, holder: str) -> None:
    try:
        lease = api.read_namespaced_lease(**_CALL)
    except ApiException as error:
        if error.status == NOT_FOUND:
            return
        raise
    if lease.spec is None or lease.spec.holder_identity != holder:
        return
    api.delete_namespaced_lease(
        body=client.V1DeleteOptions(
            preconditions=client.V1Preconditions(resource_version=lease.metadata.resource_version)
        ),
        **_CALL,
    )


def _describe(error: BaseException) -> str:
    """A short, secret-free description of a kube call failure."""
    if isinstance(error, ApiException):
        return f"ApiException {error.status} {error.reason}"
    return f"{type(error).__name__}: {error}"


class SessionLease:
    """What session_lease yields: `lost` is the reason this run lost the lease, or None."""

    def __init__(self):
        self.lost: str | None = None

    def check(self) -> None:
        """Raise LeaseLost now if the lease is lost."""
        if self.lost is not None:
            raise LeaseLost(self.lost)


@contextmanager
def session_lease(
    target: Target,
    *,
    api=None,
    now=_now,
    holder: str | None = None,
    renew_every: float = LEASE_RENEW_SECONDS,
) -> Iterator[SessionLease]:
    """Hold Lease llm-journeys/suite-run for the session (R6-F9).

    A lease another run holds and renewed within its 15 minute duration fails
    fast, naming the holder; an expired one is taken over. Renewed every 60 s;
    a failed renewal is logged and retried on the next tick. If the lease is
    taken over, deleted, or not renewed before its own expiry, the session
    fails: LeaseLost is raised from `check()` and when the block ends. It is
    released at the end; a failed release does not mask an error the block
    already raised.
    """
    api = api if api is not None else _coordination(target.cluster)
    holder = holder or _holder()
    acquired_at = now()
    _acquire(api, holder, acquired_at)
    held = SessionLease()
    stop = threading.Event()

    def renew_loop():
        last = acquired_at
        while not stop.wait(renew_every):
            tick = now()
            try:
                reason = _renew(api, holder, tick)
            except Exception as error:  # noqa: BLE001 - any failure is retried until the lease expires
                log.warning("renewing session %s failed, retrying: %s", LEASE, _describe(error))
                if tick - last < timedelta(seconds=LEASE_DURATION_SECONDS):
                    continue
                reason = (
                    f"{LEASE} was not renewed since {last}, past its {LEASE_DURATION_SECONDS}s duration, "
                    f"so another run may have taken it (last error: {_describe(error)})"
                )
            if reason is None:
                last = tick
                continue
            held.lost = reason
            log.error("session lease lost: %s", reason)
            return

    renewer = threading.Thread(target=renew_loop, name="session-lease", daemon=True)
    renewer.start()
    failed = False
    try:
        yield held
    except BaseException:
        failed = True
        raise
    finally:
        stop.set()
        renewer.join(timeout=3 * LEASE_REQUEST_TIMEOUT)
        if held.lost is None:
            try:
                _release(api, holder)
            except Exception as error:
                if not failed:
                    raise
                log.error("releasing session %s failed: %s", LEASE, _describe(error))
        if held.lost is not None:
            if not failed:
                raise LeaseLost(held.lost)
            log.error("session lease lost: %s", held.lost)
