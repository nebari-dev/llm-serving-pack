"""F1: the pack install converged, runs the commit's images and synced at the commit.

Journey tier, and the after stage of a release run (Q95, Q96): on nebari
the provisioning record holds the commit's images and revisions (Q78, Q94),
and after the upgrade it describes the commit's install. Not the before
stage, which follows a release:<version> install with no commit-built
images to compare. The pack Applications are the four make nebari-pack
applies (target.PACK_APPLICATIONS).
"""

import pytest

from llm_journeys.target import (
    GIE_APPLICATION,
    NEBARI_RELEASE,
    PACK_APPLICATIONS,
    application_problems,
    application_revision,
    pack_image_problems,
    revision_mismatch,
)


@pytest.mark.feature("F1")
@pytest.mark.journey
@pytest.mark.release("after")
def test_pack_applications_healthy_and_synced(target):
    problems = application_problems(target, PACK_APPLICATIONS)
    assert not problems, "pack Applications not Synced and Healthy:\n  " + "\n  ".join(problems)


@pytest.mark.feature("F1")
@pytest.mark.journey
@pytest.mark.release("after")
def test_pack_pods_run_recorded_images(target):
    problems = pack_image_problems(target)
    assert not problems, "pack pods and the provisioning record's images disagree:\n  " + "\n  ".join(problems)


@pytest.mark.feature("F1")
@pytest.mark.journey
@pytest.mark.release("after")
def test_applications_at_recorded_revisions(target):
    mismatches = [
        message
        for name, want in ((NEBARI_RELEASE, target.chart_revision), (GIE_APPLICATION, target.gie_revision))
        if (message := revision_mismatch(name, application_revision(target, name), want)) is not None
    ]
    assert not mismatches, "\n".join(mismatches)
