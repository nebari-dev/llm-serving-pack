"""F3 and F4: the key-manager UI and its REST API.

F4 is ported from dev/test-auth.sh:121-123 (the bearer checks) plus the mint,
list and revoke round trip. A revoked key reaches the gateway through
Envoy Gateway's Secret sync, so its 401 is waited for (bounded), as is the
200 of a fresh key on a fresh model.
"""

import time
from collections.abc import Callable
from urllib.parse import urlsplit

import pytest
import requests
from nebari_journeys.ui import login_via_keycloak
from playwright.sync_api import expect

from llm_journeys import gateway
from llm_journeys.keys import ApiKey, KeyManagerClient
from llm_journeys.tokens import token_claims

CONVERGE_TIMEOUT = 240  # see test_models.CONVERGE_TIMEOUT
MODELS_PATH = "/api/models"
MODEL_RESYNC_TIMEOUT = 90  # the key manager lists models again every 30 s
POLL_INTERVAL = 5
REQUEST_TIMEOUT = 30
UI_TIMEOUT_MS = 60_000  # the SPA's first render after the login redirect, and the key's creation


def _served(model: dict) -> str:
    return model["spec"]["model"]["name"]


def _client(target, user_token, user: tuple[str, str]) -> KeyManagerClient:
    username, password = user
    return KeyManagerClient(target.key_manager, lambda: user_token(username, password))


def _assert_issuer(token: Callable[[], str], want: str) -> None:
    """The token's iss is `want` (R6-F7). The token comes from a closure and the claim is bound before the assert,
    so a failure prints neither the token nor a frame argument holding it."""
    iss = token_claims(token()).get("iss")
    assert iss == want, f"the token's iss {iss!r} is not {want}"


def _wait_until_listed(keys: KeyManagerClient, name: str) -> None:
    """Wait for the key manager's next listing of the models to hold `name` (bounded)."""
    deadline = time.monotonic() + MODEL_RESYNC_TIMEOUT
    while not (listed := any(entry["Name"] == name for entry in keys.models())) and time.monotonic() < deadline:
        time.sleep(POLL_INTERVAL)
    assert listed, f"{MODELS_PATH} does not list {name} after {MODEL_RESYNC_TIMEOUT} s"


def _get_models(target, headers: dict) -> requests.Response:
    return requests.get(f"{target.key_manager.base_url}{MODELS_PATH}", headers=headers,
                        verify=target.key_manager.verify, timeout=REQUEST_TIMEOUT)


@pytest.mark.feature("F4")
@pytest.mark.integration
@pytest.mark.journey
def test_key_rest_api_mint_list_revoke(target, scratch_model, scratch_user, user_token, api_key):
    model = scratch_model()["metadata"]["name"]
    user = scratch_user(groups=[target.llm_group])
    keys = _client(target, user_token, user)

    key = api_key(model, user=user)
    listed = {k["clientId"]: k for k in keys.list_keys()}
    assert key.client_id in listed
    assert listed[key.client_id]["modelName"] == model

    keys.revoke_key(key)
    assert key.client_id not in {k["clientId"] for k in keys.list_keys()}


@pytest.mark.feature("F4")
@pytest.mark.integration
@pytest.mark.journey
def test_revoked_key_gets_401(target, scratch_model, scratch_user, user_token, api_key):
    model = scratch_model()
    user = scratch_user(groups=[target.llm_group])
    key = api_key(model["metadata"]["name"], user=user)

    def send() -> int:
        return gateway.chat(target.external, _served(model), key.secret)

    gateway.wait_for_status(send, 200, timeout=CONVERGE_TIMEOUT, description="a fresh key before revoke")
    assert send() == 200

    _client(target, user_token, user).revoke_key(key)
    gateway.wait_for_status(send, 401, timeout=CONVERGE_TIMEOUT, description="the revoked key")
    assert send() == 401


@pytest.mark.feature("F4")
@pytest.mark.integration
@pytest.mark.journey
def test_valid_bearer_lists_models(target, scratch_user, user_token):
    username, password = scratch_user(groups=[target.llm_group])
    response = _get_models(target, {"Authorization": f"Bearer {user_token(username, password)}"})
    assert response.status_code == 200
    assert isinstance(response.json()["models"], list)


@pytest.mark.feature("F4")
@pytest.mark.integration
@pytest.mark.journey
def test_model_list_reports_readiness(target, scratch_model, scratch_user, user_token):
    """A model the operator calls Ready is listed as Ready with its replica counts (#383)."""
    name = scratch_model()["metadata"]["name"]  # the fixture returns once status.phase is Ready
    keys = _client(target, user_token, scratch_user(groups=[target.llm_group]))

    def readiness() -> tuple | None:
        for entry in keys.models():
            if entry["Name"] == name:
                return entry.get("Phase"), entry.get("ReadyReplicas"), entry.get("DesiredReplicas")
        return None  # not in the key manager's list yet

    deadline = time.monotonic() + MODEL_RESYNC_TIMEOUT
    while (seen := readiness()) != ("Ready", 1, 1) and time.monotonic() < deadline:
        time.sleep(POLL_INTERVAL)
    assert seen == ("Ready", 1, 1), f"{MODELS_PATH} lists {name} as {seen}, not Ready with 1 of 1 replicas"


@pytest.mark.feature("F4")
@pytest.mark.integration
@pytest.mark.journey
def test_missing_bearer_rejected(target):
    assert _get_models(target, {}).status_code == 401


@pytest.mark.feature("F4")
@pytest.mark.integration
@pytest.mark.journey
def test_invalid_bearer_rejected(target):
    assert _get_models(target, {"Authorization": "Bearer not.a.jwt"}).status_code == 401


# --- F3 ---------------------------------------------------------------------


@pytest.mark.feature("F3")
@pytest.mark.journey
def test_ui_login_and_mint_key(target, scratch_model, scratch_user, user_token, page):
    """Log in through Keycloak in Chromium, open a model from the Models page, mint a key on it, find it in GET /api/keys.

    The path is a first-time user's: the Models page lists the model, its page
    shows the gateway's base URL and a curl call with the model's ID, and its
    Create key dialog has the model already chosen.

    The bearer the SPA sends on its first /api/ request is the token checked
    for the issuer (R6-F7: preflight cannot mint one on nebari without a
    browser). A trace kept on failure holds the scratch user's password and
    the minted key (nebari_journeys.ui residual-risk note); both die with the
    run.
    """
    model = scratch_model()
    name, namespace = model["metadata"]["name"], model["metadata"]["namespace"]
    username, password = scratch_user(groups=[target.llm_group])
    # The Models page asks for the list once, so it must hold the new model before the login.
    _wait_until_listed(_client(target, user_token, (username, password)), name)
    ui_netloc = urlsplit(target.ui.base_url).netloc
    api_requests = []

    def on_request(request) -> None:
        parts = urlsplit(request.url)
        if parts.netloc == ui_netloc and parts.path.startswith("/api/"):
            api_requests.append(request)

    page.on("request", on_request)
    login_via_keycloak(page, f"{target.ui.base_url}/", username, password)
    card = page.get_by_role("link", name=name, exact=True)
    expect(card).to_be_visible(timeout=UI_TIMEOUT_MS)

    assert api_requests, "the SPA made no /api/ request on its own host after the login"
    scheme, _, token = (api_requests[0].header_value("authorization") or "").partition(" ")
    # Bound first: a failing `assert scheme == ...` would print the header's first word, a raw token if it has no scheme.
    has_bearer = scheme == "Bearer" and bool(token)
    assert has_bearer, f"the SPA's first API request ({urlsplit(api_requests[0].url).path}) carried no bearer"
    _assert_issuer(lambda: token, target.issuer_url)

    card.click()
    expect(page.get_by_role("heading", level=1, name=name, exact=True)).to_be_visible(timeout=UI_TIMEOUT_MS)
    # The chart writes https://llm.<domain> with no port, whatever port the run reaches it on.
    base_url = f"https://{urlsplit(target.external.base_url).hostname}/v1"
    expect(page.get_by_role("figure", name="Base URL")).to_contain_text(base_url)
    curl = page.get_by_role("figure", name="curl example")
    expect(curl).to_contain_text(f"curl {base_url}/chat/completions")
    expect(curl).to_contain_text(f'"model":"{_served(model)}"')

    description = f"journey F3 {name}"
    page.get_by_role("button", name="Create new key").click()
    expect(page.locator("#model-select")).to_contain_text(f"{namespace}/{name}")
    page.fill("#description-input", description)
    page.get_by_role("button", name="Create", exact=True).click()
    created = page.locator("#created-client-id")
    expect(created).not_to_have_value("", timeout=UI_TIMEOUT_MS)
    client_id = created.input_value()

    # The revoke uses a fresh token: the captured one may be near expiry by then.
    _check_and_revoke(KeyManagerClient(target.key_manager, lambda: token),
                      KeyManagerClient(target.key_manager, lambda: user_token(username, password)),
                      client_id, name, description)


def _check_and_revoke(listing: KeyManagerClient, owner: KeyManagerClient, client_id: str, model: str,
                      description: str) -> None:
    """The key the UI minted is in `listing`'s GET /api/keys with its model and description.

    Whatever happens, the owner then revokes it if the key-manager lists it:
    the DELETE needs the key's namespace, which only the listing gives.
    """
    try:
        listed = {k["clientId"]: k for k in listing.list_keys()}
        assert client_id in listed, f"the key {client_id} minted in the UI is not in GET /api/keys"
        assert listed[client_id]["modelName"] == model
        assert listed[client_id]["description"] == description
    finally:
        for key in owner.list_keys():
            if key["clientId"] == client_id:
                owner.revoke_key(ApiKey(key["namespace"], model, client_id, secret=""))
