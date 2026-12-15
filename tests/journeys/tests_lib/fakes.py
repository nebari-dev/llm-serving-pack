"""In-memory stand-ins for the kube APIs llm_journeys.target and preflight call,
and local HTTP servers for the HTTP verbs.

Only the methods those modules use exist; anything else raises AttributeError,
so a test notices when the code under test starts calling something new.
"""

import base64
import json
import ssl
import threading
from collections.abc import Callable
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace
from urllib.parse import urlsplit

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import NameOID
import requests
from kubernetes import client
from kubernetes.client.rest import ApiException
from nebari_journeys.cluster import Cluster
from nebari_journeys.keycloak import Keycloak
from playwright._impl._errors import TargetClosedError
from playwright.sync_api import Error as PlaywrightError

from llm_journeys.target import Endpoint, ImageRecord, Target


def not_found():
    return ApiException(status=404, reason="Not Found")


def selector_matches(selector: str, labels: dict) -> bool:
    """The API server's label selector match, for the forms the suite uses: k=v and `k in (a,b)`, comma-joined."""
    requirements, depth, current = [], 0, ""
    for char in selector:
        depth += {"(": 1, ")": -1}.get(char, 0)
        if char == "," and depth == 0:
            requirements.append(current)
            current = ""
        else:
            current += char
    requirements.append(current)
    for requirement in (r.strip() for r in requirements if r.strip()):
        if " in (" in requirement:
            key, _, values = requirement.partition(" in (")
            if labels.get(key.strip()) not in {v.strip() for v in values.rstrip(")").split(",")}:
                return False
        else:
            key, _, value = requirement.partition("=")
            if labels.get(key) != value:
                return False
    return True


class FakeCore:
    def __init__(self, *, secrets=None, configmaps=None, namespaces=(), pods=(), logs=None, services=()):
        self.secrets = secrets or {}  # (namespace, name) -> {key: str}
        self.configmaps = configmaps or {}  # (namespace, name) -> {key: str}
        self.namespaces = set(namespaces)
        self.services = set(services)  # (namespace, name)
        self.pods = list(pods)
        self.logs = logs or {}  # (namespace, pod, container) -> log text
        self.log_calls: list[dict] = []  # the keyword arguments of each read_namespaced_pod_log
        self.api_client = None

    def read_namespaced_secret(self, name, namespace):
        if (namespace, name) not in self.secrets:
            raise not_found()
        data = {k: base64.b64encode(v.encode()).decode() for k, v in self.secrets[(namespace, name)].items()}
        return client.V1Secret(data=data)

    def read_namespaced_config_map(self, name, namespace):
        if (namespace, name) not in self.configmaps:
            raise not_found()
        return client.V1ConfigMap(data=dict(self.configmaps[(namespace, name)]))

    def read_namespaced_service(self, name, namespace):
        if (namespace, name) not in self.services:
            raise not_found()
        return client.V1Service(metadata=client.V1ObjectMeta(name=name, namespace=namespace))

    def read_namespace(self, name):
        if name not in self.namespaces:
            raise not_found()
        return client.V1Namespace(metadata=client.V1ObjectMeta(name=name))

    def patch_namespaced_secret(self, name, namespace, body):
        if (namespace, name) not in self.secrets:
            raise not_found()
        self.secrets[(namespace, name)].update(body.get("stringData") or {})
        return client.V1Secret()

    def list_pod_for_all_namespaces(self, label_selector):
        items = [p for p in self.pods if selector_matches(label_selector, p.metadata.labels or {})]
        return SimpleNamespace(items=items)

    # Namespaced pods (probe pods, gateway logs). A created pod gets
    # `new_pod_status`, Running and Ready unless a test sets another.
    new_pod_status = client.V1PodStatus(
        phase="Running", conditions=[client.V1PodCondition(type="Ready", status="True")]
    )

    def _pod(self, namespace, name):
        return next((p for p in self.pods if (p.metadata.namespace, p.metadata.name) == (namespace, name)), None)

    def list_namespaced_pod(self, namespace, label_selector=""):
        wanted = dict(kv.split("=", 1) for kv in label_selector.split(",") if kv)
        items = [
            p for p in self.pods
            if p.metadata.namespace == namespace and wanted.items() <= (p.metadata.labels or {}).items()
        ]
        return client.V1PodList(items=items)

    def create_namespaced_pod(self, namespace, body):
        if self._pod(namespace, body.metadata.name) is not None:
            raise ApiException(status=409, reason="Conflict")
        body.metadata.namespace = namespace
        body.status = self.new_pod_status
        self.pods.append(body)
        return body

    def read_namespaced_pod(self, name, namespace):
        pod = self._pod(namespace, name)
        if pod is None:
            raise not_found()
        return pod

    def delete_namespaced_pod(self, name, namespace, grace_period_seconds=None):
        pod = self._pod(namespace, name)
        if pod is None:
            raise not_found()
        self.pods.remove(pod)
        return client.V1Status()

    def read_namespaced_pod_log(self, name, namespace, container, **kwargs):
        self.log_calls.append(kwargs)
        if (namespace, name, container) not in self.logs:
            raise not_found()
        return self.logs[(namespace, name, container)]


class FakeCustom:
    def __init__(self, objects=None):
        self.objects = objects or {}  # (group, namespace, plural) -> [dict]
        self.gets: list[tuple[str, str, str, str]] = []  # (group, namespace, plural, name) of each get

    def list_namespaced_custom_object(self, group, version, namespace, plural):
        return {"items": list(self.objects.get((group, namespace, plural), []))}

    def get_namespaced_custom_object(self, group, version, namespace, plural, name):
        self.gets.append((group, namespace, plural, name))
        for obj in self.objects.get((group, namespace, plural), []):
            if obj.get("metadata", {}).get("name") == name:
                return obj
        raise not_found()


class FakeApps:
    """Deployments with one container, "main". A patch is a strategic merge of
    container env values; it bumps the generation, and the rollout is complete
    at once unless `rollout_reads` is set: then that many reads after a patch
    show the old generation still observed."""

    CONTAINER = "main"

    def __init__(self, env=None, *, rollout_reads=0):
        self.env = env or {}  # (namespace, name) -> {container env name: value}
        self.reads = []
        self.patches: list[tuple[str, str, dict, str | None]] = []  # (namespace, name, body, content type)
        self.patch_errors: list[Exception] = []  # raised by patch, one per call, before anything changes
        self.generation = {}  # (namespace, name) -> metadata.generation
        self.rollout_reads = rollout_reads
        self._pending = {}  # (namespace, name) -> reads left before the rollout is observed

    def _deployment(self, namespace, name, *, pending=False):
        key = (namespace, name)
        generation = self.generation.setdefault(key, 1)
        env = [client.V1EnvVar(name=k, value=v) for k, v in self.env[key].items()]
        return client.V1Deployment(
            metadata=client.V1ObjectMeta(name=name, namespace=namespace, generation=generation),
            spec=client.V1DeploymentSpec(
                replicas=1,
                selector=client.V1LabelSelector(),
                template=client.V1PodTemplateSpec(
                    spec=client.V1PodSpec(containers=[client.V1Container(name=self.CONTAINER, env=env)])
                ),
            ),
            status=client.V1DeploymentStatus(
                observed_generation=generation - 1 if pending else generation,
                replicas=1, updated_replicas=1, available_replicas=1, ready_replicas=1,
            ),
        )

    def read_namespaced_deployment(self, name, namespace):
        self.reads.append((namespace, name))
        key = (namespace, name)
        if key not in self.env:
            raise not_found()
        pending = self._pending.get(key, 0)
        if pending:
            self._pending[key] = pending - 1
        return self._deployment(namespace, name, pending=bool(pending))

    def patch_namespaced_deployment(self, name, namespace, body, _content_type=None):
        self.patches.append((namespace, name, body, _content_type))
        if self.patch_errors:
            raise self.patch_errors.pop(0)
        key = (namespace, name)
        if key not in self.env:
            raise not_found()
        for container in body["spec"]["template"]["spec"]["containers"]:
            if container["name"] != self.CONTAINER:
                raise ApiException(status=422, reason=f"no container {container['name']}")
            for env in container.get("env", []):
                self.env[key][env["name"]] = env["value"]
        self.generation[key] = self.generation.setdefault(key, 1) + 1
        self._pending[key] = self.rollout_reads
        return self._deployment(namespace, name, pending=True)


class FakeProbeVerbs:
    """The three probe-pod verbs preflight's JWKS check calls (Q107), recorded in call order.

    `statuses` maps a URL to the status status_from_pod returns, or to an
    exception it raises; an unlisted URL answers 200. `run_error` and
    `delete_error` are raised by run_probe_pod and delete_probe_pod.
    """

    def __init__(self, statuses=None, *, run_error=None, delete_error=None):
        self.statuses = statuses or {}
        self.run_error = run_error
        self.delete_error = delete_error
        self.calls: list[tuple] = []  # ("run", name, labels), ("get", pod, url), ("delete", name)

    def run_probe_pod(self, target, name, labels, **kwargs):
        self.calls.append(("run", name, dict(labels)))
        if self.run_error is not None:
            raise self.run_error
        return target.namespace, name

    def status_from_pod(self, target, pod, url, **kwargs):
        self.calls.append(("get", pod, url))
        answer = self.statuses.get(url, 200)
        if isinstance(answer, BaseException):
            raise answer
        return answer

    def delete_probe_pod(self, target, name, **kwargs):
        self.calls.append(("delete", name))
        if self.delete_error is not None:
            raise self.delete_error

    def seams(self) -> dict:
        return dict(
            run_probe_pod=self.run_probe_pod,
            status_from_pod=self.status_from_pod,
            delete_probe_pod=self.delete_probe_pod,
        )

    def kinds(self) -> list[str]:
        return [call[0] for call in self.calls]


class FakeObjects:
    """CustomObjectsApi for llm_journeys.models: objects keyed by (group, plural, namespace, name).

    `create_errors` are raised by create, one per call, before an object is
    stored. Delete removes the object at once.
    """

    def __init__(self):
        self.objects: dict[tuple[str, str, str, str], dict] = {}
        self.create_errors: list[Exception] = []
        self.creates = 0
        self.list_errors: dict[str, Exception] = {}  # plural -> raised by every list of it

    def add(self, group, plural, namespace, obj):
        obj.setdefault("metadata", {}).setdefault("namespace", namespace)
        self.objects[(group, plural, namespace, obj["metadata"]["name"])] = obj
        return obj

    def names(self, group, plural, namespace):
        return sorted(n for (g, p, ns, n) in self.objects if (g, p, ns) == (group, plural, namespace))

    def create_namespaced_custom_object(self, group, version, namespace, plural, body):
        self.creates += 1
        if self.create_errors:
            raise self.create_errors.pop(0)
        return self.add(group, plural, namespace, json.loads(json.dumps(body)))

    def get_namespaced_custom_object(self, group, version, namespace, plural, name):
        if (group, plural, namespace, name) not in self.objects:
            raise not_found()
        return self.objects[(group, plural, namespace, name)]

    def list_namespaced_custom_object(self, group, version, namespace, plural, label_selector=None):
        if plural in self.list_errors:
            raise self.list_errors[plural]
        def matches(obj):
            labels = obj.get("metadata", {}).get("labels") or {}
            for term in (label_selector or "").split(","):
                if not term:
                    continue
                key, sep, value = term.partition("=")
                if key not in labels or (sep and labels[key] != value):
                    return False
            return True

        items = [o for (g, p, ns, _), o in sorted(self.objects.items()) if (g, p, ns) == (group, plural, namespace)]
        return {"items": [o for o in items if matches(o)]}

    def delete_namespaced_custom_object(self, group, version, namespace, plural, name):
        if self.objects.pop((group, plural, namespace, name), None) is None:
            raise not_found()
        return {}


class FakeGroupsSession:
    """requests.Session.request for the realm's /groups admin API, over an in-memory list of groups."""

    def __init__(self, groups=(), *, fail_on=None):
        self.groups = [dict(g) for g in groups]
        self.fail_on = fail_on  # (method, id or None): answer that call with 500
        self.calls: list[tuple[str, str, dict]] = []  # (method, url, keyword arguments)

    def request(self, method, url, **kwargs):
        self.calls.append((method, url, kwargs))
        path = urlsplit(url).path
        base = "/admin/realms/nebari/groups"
        assert path.startswith(base), path
        group_id = path[len(base):].strip("/") or None
        response = requests.Response()
        response.status_code = 200
        if self.fail_on == (method, group_id):
            response.status_code = 500
        elif method == "GET" and group_id is None:
            search = (kwargs.get("params") or {}).get("search", "")
            response._content = json.dumps([g for g in self.groups if search in g["name"]]).encode()
        elif method == "POST" and group_id is None:
            body = kwargs["json"]
            if any(g["name"] == body["name"] for g in self.groups):
                response.status_code = 409
            else:
                new = {"id": f"id-{body['name']}", **body}
                self.groups.append(new)
                response.status_code = 201
                response.headers["Location"] = f"{url}/{new['id']}"
        elif method == "DELETE" and group_id is not None:
            before = len(self.groups)
            self.groups = [g for g in self.groups if g["id"] != group_id]
            response.status_code = 204 if len(self.groups) < before else 404
        else:
            response.status_code = 405
        response.url = url
        return response

    def names(self):
        return sorted(g["name"] for g in self.groups)


class FakeKeycloak:
    """The Keycloak admin calls the sweep and the scratch_user fixture make, and the /groups API through `session`."""

    base_url = "https://keycloak.nebari.test"
    verify = True

    def __init__(self, users=(), groups=()):
        self.by_id = {u["id"]: dict(u) for u in users}
        self.session = FakeGroupsSession(groups)

    def token(self):
        return "admin-token"

    def users(self, search):
        return [u for u in self.by_id.values() if search in u["username"]]

    def delete_user(self, user_id):
        del self.by_id[user_id]

    def usernames(self):
        return sorted(u["username"] for u in self.by_id.values())


def record_data(
    *, mode="working-tree", nic_tag="", chart_revision="", gie_revision="", deviations=(), skipped=(), images=None
):
    """ConfigMap data as dev/write-provision-record.sh writes it."""
    if images is None:
        images = {
            "app=mock-provider": {
                "reference": "mock-vllm:dev",
                "id": "sha256:" + "a" * 64,
                "repo_digests": ["docker.io/library/import-2026-11-26@sha256:" + "b" * 64],
            }
        }
    return {
        "mode": mode,
        "nic_tag": nic_tag,
        "chart_revision": chart_revision,
        "gie_revision": gie_revision,
        "deviations": json.dumps(list(deviations)),
        "skipped": json.dumps(list(skipped)),
        "images": json.dumps(images),
    }


class FakeNetworking:
    """NetworkPolicies by (namespace, name) -> labels; only the calls the sweep and checker.egress_blocked make."""

    def __init__(self, policies=None):
        self.policies = dict(policies or {})
        self.delete_errors: dict[str, Exception] = {}

    def list_namespaced_network_policy(self, namespace, label_selector=""):
        items = [
            client.V1NetworkPolicy(metadata=client.V1ObjectMeta(name=name, namespace=ns, labels=labels))
            for (ns, name), labels in sorted(self.policies.items())
            if ns == namespace and selector_matches(label_selector, labels)
        ]
        return client.V1NetworkPolicyList(items=items)

    def delete_namespaced_network_policy(self, name, namespace):
        if name in self.delete_errors:
            raise self.delete_errors[name]
        if (namespace, name) not in self.policies:
            raise not_found()
        del self.policies[(namespace, name)]


def fake_cluster(core=None, custom=None, networking=None):
    cluster = Cluster(core=core or FakeCore(), custom=custom or FakeCustom())
    cluster.networking = networking or FakeNetworking()  # not a Cluster field: models.networking_api reads it when present
    return cluster


def make_target(**overrides) -> Target:
    """A kind-dev Target with no cluster behind it; override any field."""
    fields = dict(
        name="kind-dev",
        cluster=fake_cluster(),
        namespace="llm-operator-system",
        external=Endpoint("https://llm.local:48443", True),
        internal=Endpoint("https://llm-internal.local:48443", True),
        key_manager=Endpoint("http://127.0.0.1:40001", True),
        kube_context="kind-llm-serving-test",
        ui=None,
        keycloak=Keycloak(base_url="http://127.0.0.1:40002", password="admin-secret"),
        issuer_url="http://keycloak.keycloak.svc.cluster.local:8080/realms/nebari",
        token_endpoint=Endpoint("http://127.0.0.1:40002", True),
        browser_pins=(),
        password_grant_client="nebari-frontend-spa",
        llm_group="llm-users",
        storage_class="standard",
        mock_vllm_image="mock-vllm:dev",
        mock_provider_model="mock-provider",
        operator_deployment="llm-operator",
        internal_gateway_name="nebari-gateway",
        operator_reconfig_allowed=True,
        expects_gateway_wide_policy=True,
        access_log_proxy=None,
        gateway_https_port=48443,
        usage_console=None,
        openmeter=Endpoint("http://127.0.0.1:40003", True),
        openmeter_cluster_url="http://usage-openmeter-api.usage-openmeter.svc",
        openmeter_client_label=("llm.nebari.dev/openmeter-client", "true"),
        usage_admin_group=None,
        nic_tag=None,
        deviations=(),
        provision_mode="working-tree",
        chart_revision=None,
        gie_revision=None,
        expected_images={"app=mock-provider": ImageRecord("mock-vllm:dev", "sha256:" + "a" * 64, ())},
        pack_installed=True,
    )
    fields.update(overrides)
    return Target(**fields)


def nebari_shaped(**overrides) -> Target:
    """A Target shaped like nebari: browser login, console, no reconfig, no policy."""
    fields = dict(
        name="nebari",
        ui=Endpoint("https://llm-keys.nebari.test", True),
        password_grant_client=None,
        operator_reconfig_allowed=False,
        expects_gateway_wide_policy=False,
        usage_console=Endpoint("https://llm-usage.nebari.test", True),
        usage_admin_group="llm-usage-admins",
        openmeter=None,
        openmeter_cluster_url=None,
        llm_group="llm",
    )
    fields.update(overrides)
    return make_target(**fields)


# --- local HTTP servers for the HTTP verbs (tokens, keys, gateway) ---------


@dataclass(frozen=True)
class Received:
    method: str
    path: str
    headers: tuple[tuple[str, str], ...]  # in the order sent; a repeated header is several entries
    body: bytes

    def header_values(self, name: str) -> list[str]:
        return [v for k, v in self.headers if k.lower() == name.lower()]


Reply = tuple[int, object]  # (status, body); a dict or list body is sent as JSON


@contextmanager
def http_fake(respond: Callable[[Received], Reply], *, tls: tuple[Path, Path] | None = None):
    """A local HTTP/1.1 server; yields (base_url, received requests).

    With tls=(cert, key) it serves HTTPS as https://localhost:<port>.
    """
    received: list[Received] = []

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def _any(self):
            length = int(self.headers.get("Content-Length") or 0)
            request = Received(self.command, self.path, tuple(self.headers.items()), self.rfile.read(length))
            received.append(request)
            status, body = respond(request)
            data = json.dumps(body).encode() if isinstance(body, (dict, list)) else str(body or "").encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json" if isinstance(body, (dict, list)) else "text/plain")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        do_GET = do_POST = do_PUT = do_DELETE = _any

        def log_message(self, *args):
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    scheme, host = "http", "127.0.0.1"
    if tls is not None:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(*tls)
        server.socket = context.wrap_socket(server.socket, server_side=True)
        scheme, host = "https", "localhost"
    thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
    thread.start()
    try:
        yield f"{scheme}://{host}:{server.server_address[1]}", received
    finally:
        server.shutdown()
        server.server_close()
        thread.join()


def self_signed_cert(directory: Path, hostname: str = "localhost") -> tuple[Path, Path]:
    """A self-signed leaf for hostname, written as (cert.pem, key.pem); the cert is its own CA."""
    key = ec.generate_private_key(ec.SECP256R1())
    name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, hostname)])
    now = datetime.now(UTC)
    cert = (
        x509.CertificateBuilder()
        .subject_name(name)
        .issuer_name(name)
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - timedelta(minutes=1))
        .not_valid_after(now + timedelta(days=1))
        .add_extension(x509.SubjectAlternativeName([x509.DNSName(hostname)]), critical=False)
        .add_extension(x509.BasicConstraints(ca=False, path_length=None), critical=True)
        .sign(key, hashes.SHA256())
    )
    cert_path, key_path = directory / "cert.pem", directory / "key.pem"
    cert_path.write_bytes(cert.public_bytes(serialization.Encoding.PEM))
    key_path.write_bytes(
        key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())
    )
    return cert_path, key_path


# --- a browser for BrowserLogin (llm_journeys.tokens) --------------------------


class FakeIdentityProvider:
    """Keycloak and the apps behind it, as a browser sees them.

    `users` maps username to password. Each SPA load on `ui` with a session
    takes the next of `tokens` as the bearer of its first /api/ request.
    With bearer=None the SPA sends that request without an Authorization
    header; with bearer="..." it sends that literal header value.
    """

    def __init__(self, ui: str, users: dict[str, str], tokens=(), *, keycloak="https://keycloak.nebari.test",
                 bearer: str | None | object = ...):
        self.ui = ui
        self.users = dict(users)
        self.tokens = list(tokens)
        self.keycloak = keycloak
        self.bearer = bearer
        self.logins: list[str] = []  # usernames of accepted form posts, in order
        self.rejected: list[str] = []

    def auth_url(self) -> str:
        return f"{self.keycloak}/realms/nebari/protocol/openid-connect/auth?client_id=spa&state=st4te&code_challenge=c"

    def next_bearer(self) -> str | None:
        if self.bearer is not ...:
            return self.bearer
        return f"Bearer {self.tokens.pop(0)}"


class FakeBrowserRequest:
    """A Request: as in Playwright, header_value is a call to the browser, so it fails once its page is closed."""

    def __init__(self, page, url: str, headers: dict[str, str]):
        self._page = page
        self.url = url
        self._headers = {k.lower(): v for k, v in headers.items()}

    def header_value(self, name: str) -> str | None:
        if self._page.closed:
            raise TargetClosedError()  # Request.header_value: Target page, context or browser has been closed
        return self._headers.get(name.lower())


class FakeLocator:
    def __init__(self, page, selector: str):
        self._page, self._selector = page, selector

    def is_visible(self) -> bool:
        return self._page.form_shown and self._selector in ("#username", "#password", "#kc-login")


CHROME_ERROR_PAGE = "chrome-error://chromewebdata/"


class FakeBrowserPage:
    """The Page calls BrowserLogin makes: on("request"), goto, locator().is_visible, fill, click,
    wait_for_timeout, url, close.

    Its goto takes the next of its context's `fail_goto` (see FakeBrowserContext) as how this page fails.
    """

    def __init__(self, context):
        self.context = context
        self.url = "about:blank"
        self.form_shown = False
        self.closed = False
        self.filled: dict[str, str] = {}
        self.emitted_api = False  # an /api/ request was sent before this page failed (emit_api_before_fail)
        self._handlers = []
        self._return_to = None
        self._fail: set[str] = set()

    def on(self, event, handler):
        assert event == "request", event
        self._handlers.append(handler)

    def _send(self, url, headers=None):
        for handler in list(self._handlers):
            handler(FakeBrowserRequest(self, url, headers or {}))

    def goto(self, url):
        idp = self.context.idp
        self.context.visited.append(url)
        if self.context.fail_goto:
            self._fail = set(self.context.fail_goto.pop(0).split("+"))
        for failure, error in (("network_changed", "net::ERR_NETWORK_CHANGED"),
                               ("cert_invalid", "net::ERR_CERT_AUTHORITY_INVALID")):
            if failure in self._fail:
                if self.context.emit_api_before_fail:
                    self._send(f"{idp.ui}/api/me", {"Authorization": idp.next_bearer()})
                    self.emitted_api = True
                raise PlaywrightError(f"page.goto: {error} at {url}")
        if "http_500" in self._fail:  # Keycloak answers with its error page
            self.url, self.form_shown = f"{idp.keycloak}/realms/nebari/protocol/openid-connect/auth", False
            return SimpleNamespace(url=self.url, status=500)
        self._send(url)
        if "chrome_error" in self._fail:  # the navigation failed with no exception
            self.url, self.form_shown = CHROME_ERROR_PAGE, False
            return None
        if not self.context.session:
            self._send(idp.auth_url())
            self.url, self.form_shown, self._return_to = idp.auth_url(), True, url
            return SimpleNamespace(url=self.url, status=200)
        self.url, self.form_shown = url, False
        self._arrive()
        return SimpleNamespace(url=self.url, status=200)

    def _arrive(self):
        """The page loaded on an app host with a session: the SPA, on ui, calls its API."""
        idp = self.context.idp
        if urlsplit(self.url).netloc != urlsplit(idp.ui).netloc:
            return
        self._send(f"{idp.ui}/assets/index.js")
        self._send(f"{idp.keycloak}/realms/nebari/protocol/openid-connect/token")
        self._send("https://elsewhere.nebari.test/api/me", {"Authorization": "Bearer not-the-ui-host"})
        bearer = idp.next_bearer()
        self._send(f"{idp.ui}/api/me", {} if bearer is None else {"Authorization": bearer})
        self._send(f"{idp.ui}/api/models", {"Authorization": "Bearer not-the-first-api-request"})

    def locator(self, selector):
        return FakeLocator(self, selector)

    def fill(self, selector, value):
        assert self.form_shown, f"fill({selector}) with no login form shown"
        self.filled[selector] = value

    def click(self, selector):
        assert self.form_shown and selector == "#kc-login", selector
        idp = self.context.idp
        username = self.filled.get("#username")
        if username in idp.users and idp.users[username] == self.filled.get("#password"):
            idp.logins.append(username)
            self.context.session = True
            if "after_submit_chrome_error" in self._fail:  # the redirect after the form failed
                self.url, self.form_shown = CHROME_ERROR_PAGE, False
                return
            self.url, self.form_shown = self._return_to, False
            self._arrive()
        else:
            idp.rejected.append(username)
            self.url = f"{idp.keycloak}/realms/nebari/login-actions/authenticate?session_code=s3ss10n&tab_id=t"

    def wait_for_timeout(self, ms):
        self.context.waited_ms += ms

    def close(self):
        self.closed = True
        if "close_raises" in self._fail:
            raise PlaywrightError("Target page, context or browser has been closed")


class FakeBrowserContext:
    """A BrowserContext: its pages share one Keycloak session (cookies).

    `fail_goto` is consumed one entry per goto, across its pages; an entry is
    one failure or several joined by "+": "network_changed" (goto raises
    net::ERR_NETWORK_CHANGED), "cert_invalid" (goto raises a non-transient
    error), "chrome_error" (the page lands on chrome-error:// with no
    exception), "after_submit_chrome_error" (it lands there once the Keycloak
    form is submitted), "http_500" (Keycloak answers with an error page),
    "close_raises" (that page's close() raises). With emit_api_before_fail a
    page whose goto raises first sends an /api/ request on the UI host.
    """

    def __init__(self, idp: FakeIdentityProvider):
        self.idp = idp
        self.session = False
        self.closed = False
        self.pages: list[FakeBrowserPage] = []
        self.visited: list[str] = []
        self.waited_ms = 0
        self.fail_goto: list[str] = []
        self.emit_api_before_fail = False

    def new_page(self):
        assert not self.closed, "new_page on a closed context"
        page = FakeBrowserPage(self)
        self.pages.append(page)
        return page

    def end_session(self):
        """Keycloak ended the SSO session (idle timeout, logout): the next load shows the form."""
        self.session = False

    def close(self):
        self.closed = True


class FakeBrowser:
    """The Browser call the suite's login-context factory makes: new_context(**browser_context_args)."""

    def __init__(self, idp: FakeIdentityProvider):
        self.idp = idp
        self.contexts: list[FakeBrowserContext] = []
        self.context_args: list[dict] = []

    def new_context(self, **kwargs):
        self.context_args.append(kwargs)
        context = FakeBrowserContext(self.idp)
        self.contexts.append(context)
        return context
