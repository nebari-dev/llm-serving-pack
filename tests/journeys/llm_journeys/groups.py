"""Scratch team groups in the nebari realm, for F10's per-team usage.

The usage collector names a user's team by their first group starting with
`team-` (charts/nebari-llm-serving/files/usage-collector.yaml, TEAM_GROUP_PREFIX).
F10 makes its own team groups per test instead of relying on groups the
realm happens to have, so neither profile needs realm data beyond what it
installs. A scratch group is named `team-journey-<8 hex>` and carries the
attribute nebari.dev/test-journey=true; the session sweep removes a group
only when both guards hold, as nebari_journeys' user sweep does with its
prefix and email domain.

KeycloakGroups speaks Keycloak's admin REST API through the public surface
of nebari_journeys' Keycloak (base_url, verify, session, token()).
"""

import uuid

import requests
from nebari_journeys.keycloak import SCRATCH_USER_PREFIX
from nebari_journeys.sweep import SweepResult

from llm_journeys.target import JOURNEY_LABEL, REALM

TEAM_GROUP_PREFIX = "team-"  # the collector's default TEAM_GROUP_PREFIX
SCRATCH_GROUP_PREFIX = f"{TEAM_GROUP_PREFIX}{SCRATCH_USER_PREFIX}"  # "team-journey-"
SCRATCH_ATTRIBUTES = {JOURNEY_LABEL: ["true"]}
REQUEST_TIMEOUT = 30
LIST_LIMIT = 200


def new_team_group_name() -> str:
    return f"{SCRATCH_GROUP_PREFIX}{uuid.uuid4().hex[:8]}"


class KeycloakGroups:
    """Top-level groups of the nebari realm: list, create, delete."""

    def __init__(self, keycloak) -> None:
        self._keycloak = keycloak

    def _url(self, path: str) -> str:
        return f"{self._keycloak.base_url}/admin/realms/{REALM}/groups{path}"

    def _send(self, method: str, path: str, **kwargs) -> requests.Response:
        response = self._keycloak.session.request(
            method,
            self._url(path),
            headers={"Authorization": f"Bearer {self._keycloak.token()}"},
            verify=self._keycloak.verify,
            timeout=REQUEST_TIMEOUT,
            **kwargs,
        )
        response.raise_for_status()
        return response

    def list(self, search: str) -> list[dict]:
        """Groups whose name contains `search` (Keycloak's infix match), with their attributes."""
        return self._send(
            "GET", "", params={"search": search, "briefRepresentation": "false", "max": LIST_LIMIT}
        ).json()

    def create(self, name: str) -> str:
        """Create a scratch group; returns its id."""
        response = self._send("POST", "", json={"name": name, "attributes": SCRATCH_ATTRIBUTES})
        location = response.headers.get("Location")
        if not location:
            raise RuntimeError(f"Keycloak returned no Location header for the new group {name}")
        return location.rstrip("/").rsplit("/", 1)[-1]

    def delete(self, group_id: str) -> None:
        self._send("DELETE", f"/{group_id}")


def _is_scratch(group: dict) -> bool:
    return (group.get("name") or "").startswith(SCRATCH_GROUP_PREFIX) and (
        (group.get("attributes") or {}).get(JOURNEY_LABEL) == ["true"]
    )


def sweep_scratch_groups(groups: KeycloakGroups) -> SweepResult:
    """Delete the scratch team groups crashed runs left behind. Never raises.

    A group whose name matches the search but lacks a guard is reported as
    skipped; a listing or delete failure is reported as failed.
    """
    result = SweepResult()
    try:
        listing = groups.list(SCRATCH_GROUP_PREFIX)
    except (requests.RequestException, ValueError) as error:
        result.failed.append(f"<listing failed: {type(error).__name__}: {error}>")
        return result
    for group in listing:
        name = group.get("name") or ""
        if not _is_scratch(group):
            result.skipped.append(name)
            continue
        try:
            groups.delete(group["id"])
        except (requests.RequestException, KeyError):
            result.failed.append(name)
        else:
            result.deleted.append(name)
    return result


LIMITS_ADMIN_GROUP = "llm-usage-admins"  # LLM_LIMITS_ADMIN_GROUPS' default; F16 makes it when the realm has none


def sweep_limits_admin_group(groups: KeycloakGroups) -> SweepResult:
    """Delete the limits admin group a killed F16 run left behind. Never raises.

    The group has a real name a deployment may use, so only one carrying the
    journey marker (F16 creates it with the marker, as every scratch group) is
    deleted; a group of that exact name without it is reported as skipped.
    """
    result = SweepResult()
    try:
        listing = [g for g in groups.list(LIMITS_ADMIN_GROUP) if g.get("name") == LIMITS_ADMIN_GROUP]
    except (requests.RequestException, ValueError) as error:
        result.failed.append(f"<listing failed: {type(error).__name__}: {error}>")
        return result
    for group in listing:
        if (group.get("attributes") or {}).get(JOURNEY_LABEL) != ["true"]:
            result.skipped.append(LIMITS_ADMIN_GROUP)
            continue
        try:
            groups.delete(group["id"])
        except (requests.RequestException, KeyError):
            result.failed.append(LIMITS_ADMIN_GROUP)
        else:
            result.deleted.append(LIMITS_ADMIN_GROUP)
    return result
