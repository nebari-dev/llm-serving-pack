"""F13: upgrade from the previous release (Q35, Q59, Q79, Q82, Q91).

Two suite runs on `nebari` around the upgrade, joined by the release state
file at --state:

  make -C dev nebari-pack PACK_RELEASE=<version>   (the release install)
  pytest journeys ... --release-stage=before --state PATH   -> test_upgrade_before
  make -C dev nebari-pack                          (the upgrade to the commit)
  pytest journeys ... --release-stage=after --state PATH    -> test_upgrade_after

The before test makes a scratch user, a mock model and an API key on the
release, proves the key works, and writes the state file; it does not remove
what it made, because the after test needs it. The after test reads the file,
waits for the model to be Ready on the upgraded pack, proves the old key still
works, then removes the key, the model, the user and the file. The suite
never installs or upgrades anything itself. Not runnable until a release is
cut from versions.env (Q82): the PACK_RELEASE gate refuses 0.1.4.
"""

import logging
from collections.abc import Callable
from pathlib import Path

import pytest
from nebari_journeys.keycloak import generated_password, scratch_username

from llm_journeys import gateway, models
from llm_journeys.keys import KeyManagerClient
from llm_journeys.release import ReleaseState, read_state, write_state

log = logging.getLogger(__name__)

CONVERGE_TIMEOUT = 240  # see test_models.CONVERGE_TIMEOUT
UPGRADE_READY_TIMEOUT = 600  # the upgrade replaces the operator; the model is reconciled again after it
KIND = "LLMModel"


def _user_id(target, username: str) -> str:
    """The Keycloak id of `username` (an exact match of Keycloak's infix search)."""
    found = [u["id"] for u in target.keycloak.users(username) if u.get("username") == username]
    if len(found) != 1:
        raise RuntimeError(f"Keycloak has {len(found)} users named {username}, expected 1")
    return found[0]


def _remove(request, what: list[tuple[str, Callable[[], None]]]) -> None:
    """Run every removal in order, then report all that failed; nothing with --keep."""
    if request.config.getoption("--keep"):
        log.warning("--keep: leaving %s", ", ".join(label for label, _ in what))
        return
    failures = []
    for label, remove in what:
        try:
            remove()
        except Exception as error:  # noqa: BLE001 - try every removal, then report them all
            failures.append(f"{label}: {type(error).__name__}: {error}")
    if failures:
        raise RuntimeError("could not remove:\n  " + "\n  ".join(failures))


@pytest.mark.feature("F13")
@pytest.mark.release("before")
def test_upgrade_before(target, user_token, release_state_path: Path, request):
    assert target.nic_tag, "the provisioning record names no NIC tag; the state file needs the before run's (Q91)"
    made: list[tuple[str, Callable[[], None]]] = []  # removed if the stage fails before the state is written
    written = False
    try:
        username, password = scratch_username(), generated_password()
        user_id = target.keycloak.create_user(username, password)
        made.append((f"user {username}", lambda: target.keycloak.delete_user(user_id)))
        target.keycloak.add_user_to_group(user_id, target.llm_group)

        name = models.new_model_name()
        served = f"test/{name}"
        models.apply_model(target, models.mock_llm_model(target, name, served, public=True))
        made.insert(0, (f"{KIND}/{name}", lambda: models.delete_model(target, KIND, name)))
        models.wait_ready(target, KIND, name)

        keys = KeyManagerClient(target.key_manager, lambda: user_token(username, password))
        key = keys.create_key(name, "F13 key made before the upgrade")
        made.insert(0, (f"API key {name}/{key.client_id}", lambda: keys.revoke_key(key)))

        def send() -> int:
            return gateway.chat(target.external, served, key.secret)

        gateway.wait_for_status(send, 200, timeout=CONVERGE_TIMEOUT, description="the key made on the release")
        assert send() == 200

        write_state(
            release_state_path,
            ReleaseState(model_kind=KIND, model_name=name, served_name=served, username=username,
                         password=password, key=key, nic_tag=target.nic_tag),
        )
        written = True
    finally:
        if not written:
            _remove(request, made)


@pytest.mark.feature("F13")
@pytest.mark.release("after")
def test_upgrade_after(target, user_token, release_state_path: Path, request):
    state = read_state(release_state_path)
    try:
        models.wait_ready(target, state.model_kind, state.model_name, timeout=UPGRADE_READY_TIMEOUT)

        def send() -> int:
            return gateway.chat(target.external, state.served_name, state.key.secret)

        gateway.wait_for_status(send, 200, timeout=CONVERGE_TIMEOUT, description="the key made before the upgrade")
        assert send() == 200
    finally:
        keys = KeyManagerClient(target.key_manager, lambda: user_token(state.username, state.password))

        def revoke() -> None:
            if any(listed["clientId"] == state.key.client_id for listed in keys.list_keys()):
                keys.revoke_key(state.key)

        _remove(request, [
            (f"API key {state.key.model}/{state.key.client_id}", revoke),
            (f"{state.model_kind}/{state.model_name}",
             lambda: models.delete_model(target, state.model_kind, state.model_name)),
            (f"user {state.username}", lambda: target.keycloak.delete_user(_user_id(target, state.username))),
            (f"state file {release_state_path}", lambda: Path(release_state_path).unlink(missing_ok=True)),
        ])
