"""llm_journeys.keycloak_admin: the suite's Keycloak admin session retries only an empty HTTP 500 (user decision A).

On NIC the AI Gateway's ext_proc answers an empty 500 for Keycloak while
models change (a product issue). The suite's own setup calls retry that one
shape, a bounded number of times, and record every retry for run-info.json.
"""

import pytest
import requests
from nebari_journeys.keycloak import Keycloak

from llm_journeys import keycloak_admin
from llm_journeys.keycloak_admin import KeycloakRetriesExhausted, KeycloakRetrySession
from tests_lib.fakes import http_fake


def scripted(*replies):
    """respond() answering each request with the next (status, body); the last one repeats."""
    left = list(replies)

    def respond(request):
        return left.pop(0) if len(left) > 1 else left[0]

    return respond


@pytest.fixture(autouse=True)
def no_sleep(monkeypatch):
    slept = []
    monkeypatch.setattr(keycloak_admin.time, "sleep", slept.append)
    return slept


def test_empty_500_is_retried_and_counted(no_sleep):
    session = KeycloakRetrySession()
    with http_fake(scripted((500, ""), (500, ""), (201, {"ok": True}))) as (base, received):
        response = session.post(f"{base}/admin/realms/nebari/users?x=secret-query", json={"username": "u"})
    assert response.status_code == 201
    assert len(received) == 3
    assert [(r["method"], r["path"]) for r in session.retries] == [("POST", "/admin/realms/nebari/users")] * 2
    assert all(r["time"].endswith("Z") or "+00:00" in r["time"] for r in session.retries)
    assert "secret-query" not in repr(session.retries)
    assert no_sleep == list(keycloak_admin.RETRY_DELAYS[:2])


def test_500_with_a_body_is_not_retried():
    session = KeycloakRetrySession()
    with http_fake(scripted((500, {"error": "unknown_error"}))) as (base, received):
        response = session.get(f"{base}/admin/realms/nebari/groups")
    assert response.status_code == 500 and len(received) == 1
    assert session.retries == []


@pytest.mark.parametrize("status", [400, 401, 404, 409, 502, 503])
def test_other_statuses_are_not_retried(status):
    session = KeycloakRetrySession()
    with http_fake(scripted((status, ""))) as (base, received):
        response = session.delete(f"{base}/admin/realms/nebari/users/1")
    assert response.status_code == status and len(received) == 1
    assert session.retries == []


def test_retries_exhausted_raises_with_the_count():
    session = KeycloakRetrySession()
    with http_fake(scripted((500, ""))) as (base, received):
        with pytest.raises(KeycloakRetriesExhausted) as error:
            session.post(f"{base}/realms/master/protocol/openid-connect/token", data={"password": "pw-123"})
    attempts = len(keycloak_admin.RETRY_DELAYS) + 1
    assert len(received) == attempts
    assert len(session.retries) == len(keycloak_admin.RETRY_DELAYS)
    assert f"{attempts} times" in str(error.value)
    assert "/realms/master/protocol/openid-connect/token" in str(error.value)
    assert "pw-123" not in str(error.value)
    assert isinstance(error.value, requests.RequestException)  # sweeps treat it as a failed call


def test_with_admin_retries_puts_the_session_on_a_keycloak():
    keycloak = keycloak_admin.with_admin_retries(Keycloak(base_url="https://kc.test", password="pw"))
    assert isinstance(keycloak.session, KeycloakRetrySession)
    assert keycloak_admin.admin_retries(keycloak) is keycloak.session.retries
    assert keycloak_admin.admin_retries(object()) == []


# An empty 500 on the response path means Keycloak already ran the request:
# after a retry, the retried POST's 409 and the retried DELETE's 404 are the
# first attempt's success (checkpoint C3).


def by_request(routes):
    """respond() picking a scripted list of replies by (method, path without query); each list's last one repeats."""
    left = {key: list(replies) for key, replies in routes.items()}

    def respond(request):
        replies = left[(request.method, request.path.split("?")[0])]
        return replies.pop(0) if len(replies) > 1 else replies[0]

    return respond


USERS = "/admin/realms/nebari/users"
GROUPS = "/admin/realms/nebari/groups"


def test_409_after_a_retry_is_the_first_post_creating_the_user():
    session = KeycloakRetrySession()
    routes = {
        ("POST", USERS): [(500, ""), (409, {"errorMessage": "User exists with same username"})],
        ("GET", USERS): [
            (200, [{"id": "u-other", "username": "journey-abc1x"}, {"id": "u-1", "username": "journey-abc1"}]),
        ],
    }
    with http_fake(by_request(routes)) as (base, received):
        response = session.post(
            f"{base}{USERS}", json={"username": "journey-abc1"}, headers={"Authorization": "Bearer t"}
        )
    assert response.status_code == 201
    assert response.headers["Location"] == f"{base}{USERS}/u-1"
    response.raise_for_status()
    lookup = received[-1]
    assert lookup.method == "GET" and "username=journey-abc1" in lookup.path and "exact=true" in lookup.path
    assert lookup.header_values("Authorization") == ["Bearer t"]
    assert len(session.retries) == 1
    assert session.retries[0]["method"] == "POST" and session.retries[0]["path"] == USERS
    assert "409" in session.retries[0]["outcome"] and "first attempt" in session.retries[0]["outcome"]


def test_409_after_a_retry_is_the_first_post_creating_the_group():
    session = KeycloakRetrySession()
    routes = {
        ("POST", GROUPS): [(500, ""), (500, ""), (409, {"errorMessage": "Top level group named exists"})],
        ("GET", GROUPS): [(200, [{"id": "g-1", "name": "team-journey-1234abcd"}])],
    }
    with http_fake(by_request(routes)) as (base, received):
        response = session.post(f"{base}{GROUPS}", json={"name": "team-journey-1234abcd", "attributes": {}})
    assert response.status_code == 201
    assert response.headers["Location"] == f"{base}{GROUPS}/g-1"
    assert "search=team-journey-1234abcd" in received[-1].path
    assert len(session.retries) == 2
    assert "outcome" not in session.retries[0]
    assert "409" in session.retries[1]["outcome"]


def test_409_after_a_retry_with_nothing_found_is_returned_unchanged():
    session = KeycloakRetrySession()
    routes = {("POST", USERS): [(500, ""), (409, {"errorMessage": "x"})], ("GET", USERS): [(200, [])]}
    with http_fake(by_request(routes)) as (base, _):
        response = session.post(f"{base}{USERS}", json={"username": "journey-abc1"})
    assert response.status_code == 409
    assert "outcome" not in session.retries[0]


def test_404_after_a_retry_is_the_first_delete():
    session = KeycloakRetrySession()
    with http_fake(scripted((500, ""), (404, {"error": "User not found"}))) as (base, received):
        response = session.delete(f"{base}{USERS}/u-1")
    assert response.status_code == 204
    response.raise_for_status()
    assert len(received) == 2
    assert "404" in session.retries[0]["outcome"] and "first attempt" in session.retries[0]["outcome"]


@pytest.mark.parametrize("method, status", [("post", 409), ("delete", 404)])
def test_409_or_404_with_no_retry_is_returned_unchanged(method, status):
    session = KeycloakRetrySession()
    with http_fake(scripted((status, ""))) as (base, received):
        response = getattr(session, method)(f"{base}{USERS}", json={"username": "journey-abc1"})
    assert response.status_code == status and len(received) == 1
    assert session.retries == []


def test_404_after_a_retried_get_is_returned_unchanged():
    session = KeycloakRetrySession()
    with http_fake(scripted((500, ""), (404, ""))) as (base, _):
        response = session.get(f"{base}{USERS}/u-1")
    assert response.status_code == 404
    assert "outcome" not in session.retries[0]
