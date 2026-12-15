"""llm_journeys.groups: F10's scratch team groups and their sweep, against a fake /groups admin API."""

import pytest

from llm_journeys import groups
from llm_journeys.groups import KeycloakGroups
from tests_lib.fakes import FakeKeycloak

SCRATCH = {"nebari.dev/test-journey": ["true"]}


def test_team_group_name_is_a_team_and_a_journey_name():
    name = groups.new_team_group_name()
    assert name.startswith("team-journey-") and len(name) == len("team-journey-") + 8
    assert name != groups.new_team_group_name()


def test_create_marks_the_group_and_returns_its_id():
    keycloak = FakeKeycloak()
    group_id = KeycloakGroups(keycloak).create("team-journey-abcd1234")
    assert group_id == "id-team-journey-abcd1234"
    method, url, kwargs = keycloak.session.calls[0]
    assert (method, url) == ("POST", "https://keycloak.nebari.test/admin/realms/nebari/groups")
    assert kwargs["json"] == {"name": "team-journey-abcd1234", "attributes": SCRATCH}
    assert kwargs["headers"] == {"Authorization": "Bearer admin-token"}
    assert kwargs["verify"] is True and kwargs["timeout"]


def test_create_conflict_raises():
    keycloak = FakeKeycloak(groups=[{"id": "x", "name": "team-journey-abcd1234"}])
    with pytest.raises(Exception, match="409"):
        KeycloakGroups(keycloak).create("team-journey-abcd1234")


def test_delete_removes_the_group():
    keycloak = FakeKeycloak(groups=[{"id": "g1", "name": "team-journey-1", "attributes": SCRATCH}])
    KeycloakGroups(keycloak).delete("g1")
    assert keycloak.session.names() == []


def test_list_asks_for_full_representations():
    keycloak = FakeKeycloak()
    KeycloakGroups(keycloak).list("team-journey-")
    assert keycloak.session.calls[0][2]["params"]["briefRepresentation"] == "false"


def test_sweep_deletes_only_groups_with_both_guards():
    keycloak = FakeKeycloak(groups=[
        {"id": "a", "name": "team-journey-aaaa0000", "attributes": SCRATCH},
        {"id": "b", "name": "team-journey-bbbb0000", "attributes": {}},  # no marker: skipped
        {"id": "c", "name": "prod-team-journey-cccc", "attributes": SCRATCH},  # infix match only: skipped
        {"id": "d", "name": "team-a", "attributes": {}},  # not listed by the search
    ])
    result = groups.sweep_scratch_groups(KeycloakGroups(keycloak))
    assert result.deleted == ["team-journey-aaaa0000"]
    assert sorted(result.skipped) == ["prod-team-journey-cccc", "team-journey-bbbb0000"]
    assert result.failed == []
    assert keycloak.session.names() == ["prod-team-journey-cccc", "team-a", "team-journey-bbbb0000"]


def test_sweep_reports_failures_and_never_raises():
    keycloak = FakeKeycloak(groups=[{"id": "a", "name": "team-journey-aaaa0000", "attributes": SCRATCH}])
    keycloak.session.fail_on = ("DELETE", "a")
    assert groups.sweep_scratch_groups(KeycloakGroups(keycloak)).failed == ["team-journey-aaaa0000"]
    keycloak.session.fail_on = ("GET", None)
    result = groups.sweep_scratch_groups(KeycloakGroups(keycloak))
    assert len(result.failed) == 1 and result.failed[0].startswith("<listing failed")


@pytest.mark.parametrize(
    "existing, deleted, skipped, left",
    [
        pytest.param([{"id": "a", "name": "llm-usage-admins", "attributes": SCRATCH}], ["llm-usage-admins"], [], [],
                     id="marked: deleted"),
        pytest.param([{"id": "a", "name": "llm-usage-admins", "attributes": {}}], [], ["llm-usage-admins"],
                     ["llm-usage-admins"], id="a real group of that name is spared"),
        pytest.param([{"id": "b", "name": "llm-usage-admins-2", "attributes": SCRATCH}], [], [],
                     ["llm-usage-admins-2"], id="another name is not touched"),
    ],
)
def test_sweep_limits_admin_group(existing, deleted, skipped, left):
    keycloak = FakeKeycloak(groups=existing)
    result = groups.sweep_limits_admin_group(KeycloakGroups(keycloak))
    assert (result.deleted, result.skipped, result.failed) == (deleted, skipped, [])
    assert keycloak.session.names() == left
