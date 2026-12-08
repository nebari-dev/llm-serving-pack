"""F5 to F8 and F12: who may call a model, on which endpoint, with what credential, and from which pod.

F8 ports dev/test-model-scope.sh:201-214. Its denials (403, 401) come from
the gateway's authorization filter before any backend is reached, so a
denial means something only once the positive controls pass: each test
first waits (bounded) for every control to return 200, which also covers
a fresh model or key still converging in the gateway after Ready, and only
then asserts. A status that never arrives fails the test.

F12 ports dev/usage-e2e.sh:138-142 (Q66, Q67, Q77, Q83). Each isolation
test runs two probe pods that differ only in the one label a NetworkPolicy
admits: the labelled pod must get HTTP 200 from the URL first, so OpenMeter
being down, a wrong URL or a broken probe fails the test instead of reading
as "isolated"; then the unlabelled pod must fail to connect to the same URL.
"""

import logging
import re
import time
from collections.abc import Callable

import pytest
from nebari_journeys.keycloak import generated_password, scratch_username

from llm_journeys import gateway, models, usage
from llm_journeys.keys import KeyManagerClient, KeyManagerError
from llm_journeys.tokens import BrowserLogin, token_source

CONVERGE_TIMEOUT = 240  # see test_models.CONVERGE_TIMEOUT
EPP_LABEL = {"app.kubernetes.io/name": "epp"}  # operator/internal/controller/reconcilers/networkpolicy.go:62-73
MODEL_PORT = 8000  # the model Service's port (modelservice.go buildService)
CLIENT_ID_HEADER = "x-llm-client-id"
INVALID_API_KEY = "not-a-real-key"  # dev/test-model-scope.sh:204
# KeyManagerClient's message for handler.go:167-168 (http.Error adds the newline it strips).
OUTSIDER_MINT_REFUSED = r"POST /api/keys returned HTTP 403, want 201: forbidden: no access to model"

log = logging.getLogger(__name__)


def _served(model: dict) -> str:
    return model["spec"]["model"]["name"]


def _sender(endpoint, model: dict, bearer: Callable[[], str]) -> Callable[[], int]:
    """A zero-argument chat call; the bearer stays in a closure, so no traceback frame shows it as an argument."""
    return lambda: gateway.chat(endpoint, _served(model), bearer())


def _converged(send: Callable[[], int], description: str) -> None:
    """Wait until send() returns 200, then assert a fresh call does."""
    gateway.wait_for_status(send, 200, timeout=CONVERGE_TIMEOUT, description=description)
    assert send() == 200, description


@pytest.mark.feature("F5")
@pytest.mark.integration
@pytest.mark.journey
def test_external_endpoint_with_api_key(target, scratch_model, api_key):
    model = scratch_model()
    key = api_key(model["metadata"]["name"])
    _converged(_sender(target.external, model, lambda: key.secret), "an API key on the external endpoint")


@pytest.mark.feature("F6")
@pytest.mark.integration
@pytest.mark.journey
def test_internal_endpoint_with_token(target, scratch_model, scratch_user, user_token):
    model = scratch_model(public=False, groups=[target.llm_group])
    username, password = scratch_user(groups=[target.llm_group])
    _converged(_sender(target.internal, model, lambda: user_token(username, password)),
               f"a token of a {target.llm_group} member on the internal endpoint")


@pytest.mark.feature("F7")
@pytest.mark.integration
@pytest.mark.journey
def test_group_restricted_model_denies_outsider(target, scratch_model, scratch_user, user_token):
    model = scratch_model(public=False, groups=[target.llm_group])
    name = model["metadata"]["name"]
    member = scratch_user(groups=[target.llm_group])
    outsider = scratch_user()  # in no group

    def token(user):
        return user_token(*user)

    # Positive control: the member gets through, so the route and its group rule are in place.
    _converged(_sender(target.internal, model, lambda: token(member)),
               f"a token of a {target.llm_group} member (control)")

    status = gateway.chat(target.internal, _served(model), token(outsider))
    assert status == 403, "an outsider's token on the internal endpoint"

    member_keys = KeyManagerClient(target.key_manager, lambda: token(member))
    outsider_keys = KeyManagerClient(target.key_manager, lambda: token(outsider))
    assert name in {m["Name"] for m in member_keys.models()}  # control: the listing has it for a member
    assert name not in {m["Name"] for m in outsider_keys.models()}

    # key-manager/internal/api/handler.go:158-170: no access to the model is
    # 403 "forbidden: no access to model". A key minted by mistake is revoked
    # before the test fails, so nothing lingers.
    try:
        minted = outsider_keys.create_key(name, "journey test key")
    except KeyManagerError as error:
        message = str(error)
        assert re.fullmatch(OUTSIDER_MINT_REFUSED, message), message
    else:
        outsider_keys.revoke_key(minted)
        pytest.fail(f"an outsider minted key {minted.client_id} for {name}; it has been revoked")


# F8, integration only: per-model key scoping and x-llm-client-id spoofing.


def _converge_pair(target, request, pair: tuple[dict, dict], login_retries: list[dict[str, str]]) -> None:
    """Wait until each model of the pair answers 200 to a key minted for it, then revoke the keys.

    The keys belong to a scratch user in target.llm_group made for this alone;
    the keys are revoked and the user deleted whether or not the wait succeeds.
    Every removal is tried; their failures are raised together after a
    successful wait, and only logged when the wait already failed, so they
    never replace that failure.
    """
    username, password = scratch_username(), generated_password()
    user_id = target.keycloak.create_user(username, password)
    minted = []
    succeeded = False
    tokens = None
    try:
        target.keycloak.add_user_to_group(user_id, target.llm_group)
        # The session-scoped context factory: this runs under the module-scoped
        # model_pair, which may not ask for pytest-playwright's new_context.
        tokens = token_source(target, lambda: request.getfixturevalue("new_login_context")(), login_retries=login_retries)
        keys = KeyManagerClient(target.key_manager, lambda: tokens.token(username, password))
        for model in pair:
            minted.append(keys.create_key(model["metadata"]["name"], "journey convergence key"))
        for label, model, key in zip("AB", pair, minted):
            _converged(_sender(target.external, model, lambda key=key: key.secret),
                       f"a convergence key to model {label} (shared pair)")
        succeeded = True
    finally:
        failures = []
        for key in minted:
            try:
                keys.revoke_key(key)
            except Exception as error:  # noqa: BLE001 - try every removal, then report them all
                failures.append(f"API key {key.model}/{key.client_id}: {type(error).__name__}: {error}")
        if isinstance(tokens, BrowserLogin):
            try:
                tokens.close()
            except Exception as error:  # noqa: BLE001 - try every removal, then report them all
                failures.append(f"browser contexts of {username}: {type(error).__name__}: {error}")
        try:
            target.keycloak.delete_user(user_id)
        except Exception as error:  # noqa: BLE001 - try every removal, then report them all
            failures.append(f"user {username}: {type(error).__name__}: {error}")
        if failures:
            message = "could not remove the shared pair's convergence keys or user:\n  " + "\n  ".join(failures)
            if succeeded:
                raise RuntimeError(message)
            log.error(message)


@pytest.fixture(scope="module")
def model_pair(request, target, sweep_leftovers, login_retries):
    """(model A, model B): two public mock models shared by the F8 tests, converged once.

    Module scope saves a model pair per F8 test; each test still mints its own
    keys (two_models, api_key), so no key state passes between tests. Depends
    on sweep_leftovers so the session sweep runs before these models exist.
    Removed at module teardown unless --keep, as scratch_model does.
    """
    made: list[str] = []
    try:
        for _ in range(2):
            name = models.new_model_name()
            models.apply_model(target, models.mock_llm_model(target, name, f"test/{name}", public=True))
            made.append(name)
        pair = [models.wait_ready(target, "LLMModel", name, timeout=180) for name in made]
        _converge_pair(target, request, (pair[0], pair[1]), login_retries)
        yield pair[0], pair[1]
    finally:
        if made and request.config.getoption("--keep"):
            log.warning("--keep: leaving models %s", ", ".join(f"LLMModel/{name}" for name in made))
        elif made:
            failures = []
            for name in reversed(made):
                try:
                    # delete_model also removes what issue #194 leaves of a journey model.
                    models.delete_model(target, "LLMModel", name)
                except Exception as error:  # noqa: BLE001 - try every delete, then report them all
                    failures.append(f"LLMModel/{name}: {type(error).__name__}: {error}")
            if failures:
                raise RuntimeError("could not remove models:\n  " + "\n  ".join(failures))


@pytest.fixture
def two_models(target, model_pair, api_key):
    """(model A, key A, model B, key B): the shared pair, each with a key minted for this test, both converged."""
    model_a, model_b = model_pair
    key_a = api_key(model_a["metadata"]["name"])
    key_b = api_key(model_b["metadata"]["name"])
    _converged(_sender(target.external, model_a, lambda: key_a.secret), "A's key to model A (control)")
    _converged(_sender(target.external, model_b, lambda: key_b.secret), "B's key to model B (control)")
    return model_a, key_a, model_b, key_b


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_key_scope_own_model_allowed(target, two_models):
    model_a, key_a, model_b, key_b = two_models
    status_a = gateway.chat(target.external, _served(model_a), key_a.secret)
    status_b = gateway.chat(target.external, _served(model_b), key_b.secret)
    assert status_a == 200, "A's key to model A"
    assert status_b == 200, "B's key to model B"


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_key_scope_cross_model_denied(target, two_models):
    _, key_a, model_b, _ = two_models
    status = gateway.chat(target.external, _served(model_b), key_a.secret)
    assert status == 403, "A's key to model B"


@pytest.mark.feature("F8")
@pytest.mark.integration
def test_invalid_api_key_rejected(target, model_pair, api_key):
    _, model_b = model_pair
    key_b = api_key(model_b["metadata"]["name"])
    _converged(_sender(target.external, model_b, lambda: key_b.secret), "B's key to model B (control)")
    status = gateway.chat(target.external, _served(model_b), INVALID_API_KEY)
    assert status == 401, "an invalid key to model B"


# dev/test-model-scope.sh:207-214: A's key to model B with a client-supplied
# x-llm-client-id naming B. The gateway must replace it with A's own ID.
SPOOFS = {
    "single": lambda a, b: [(CLIENT_ID_HEADER, b)],
    "duplicate": lambda a, b: [(CLIENT_ID_HEADER, b), (CLIENT_ID_HEADER, b)],
    "mixed-case": lambda a, b: [("X-LLM-CLIENT-ID", b)],
    "comma-joined": lambda a, b: [(CLIENT_ID_HEADER, f"{a},{b}")],
}


@pytest.mark.feature("F8")
@pytest.mark.integration
@pytest.mark.parametrize("spoof", list(SPOOFS))
def test_client_id_spoof_rejected(target, two_models, spoof):
    _, key_a, model_b, key_b = two_models
    headers = SPOOFS[spoof](key_a.client_id, key_b.client_id)
    status = gateway.chat(target.external, _served(model_b), key_a.secret, extra_headers=headers)
    assert status == 403, f"A's key to model B with a {spoof} {CLIENT_ID_HEADER} spoof"


# F12: network isolation, each negative check after its positive control (Q67).


def _control_answers(target, pod: tuple[str, str], url: str, description: str) -> None:
    """Poll `url` from `pod` until HTTP 200 (bounded).

    A ProbeError is "not yet" here, a connect timeout or refusal included:
    the policy or the backend may not be up when the pod is. wait_for_status
    retries only statuses, so it cannot poll this.
    """
    deadline = time.monotonic() + CONVERGE_TIMEOUT
    last = "no probe ran"
    answered = False
    while not answered:
        try:
            status = usage.status_from_pod(target, pod, url)
            last = f"HTTP {status}"
            answered = status == 200
        except usage.ProbeError as error:
            last = str(error)
        if answered or time.monotonic() >= deadline:
            break
        time.sleep(gateway.POLL_INTERVAL)
    assert answered, f"{description}: wanted HTTP 200, last {last} after {CONVERGE_TIMEOUT} s"


@pytest.mark.feature("F12")
@pytest.mark.integration
@pytest.mark.journey
def test_openmeter_isolated_from_unlabelled_pod(target, probe_pod):
    base = target.openmeter_cluster_url
    assert base, f"target {target.name} has no OpenMeter URL in the cluster"
    url = f"{base}/api/v1/meters"
    key, value = target.openmeter_client_label

    labelled = probe_pod(labels={key: value})
    _control_answers(target, labelled, url, f"a pod labelled {key}={value} asking OpenMeter's API (control)")

    unlabelled = probe_pod()
    reachable = usage.reachable_from_pod(target, unlabelled, url)
    assert reachable is False, f"an unlabelled pod in {target.namespace} reached {url}"


@pytest.mark.feature("F12")
@pytest.mark.journey
def test_model_pod_isolated_from_unlabelled_pod(target, scratch_model, probe_pod):
    name = scratch_model()["metadata"]["name"]
    url = f"http://{name}.{target.namespace}.svc:{MODEL_PORT}/health"

    labelled = probe_pod(labels=EPP_LABEL)
    _control_answers(target, labelled, url, f"an EPP-labelled pod asking {url} (control)")

    unlabelled = probe_pod()
    reachable = usage.reachable_from_pod(target, unlabelled, url)
    assert reachable is False, f"an unlabelled pod in {target.namespace} reached the model at {url}"
