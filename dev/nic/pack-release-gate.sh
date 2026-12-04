#!/usr/bin/env bash
# The PACK_RELEASE gate of `make nebari-pack` (spec: "PACK_RELEASE mode and
# F13's starting point"; Q79, Q82, Q91).
#
#   dev/nic/pack-release-gate.sh <repo-root> <version>
#
# F13 upgrades from a published release only when that release installs the
# same gateway pins as the working tree: its own versions.env, read from the
# release tag nebari-llm-serving-<version> with `git show`, must hold the same
# AI_GATEWAY_VERSION and GIE_VERSION as <repo-root>/versions.env on disk. Only
# those two are compared: on `nebari` NIC supplies the Gateway API and Envoy
# Gateway, so GATEWAY_API_VERSION and ENVOY_GATEWAY_VERSION describe the dev
# cluster only (Q91).
#
# Exit 0 when the release qualifies. Exit 1, naming what was found, for a
# version that is not a release version, a tag the repository does not have,
# a release with no versions.env (nebari-llm-serving-0.1.4, the latest release
# today, Q82), or each compared key that differs or is missing on either side,
# with both values. Exit 2 for a usage error. Reads the repository only.
set -euo pipefail

me="pack-release-gate.sh"
if [ "$#" -ne 2 ]; then
  echo "usage: $me <repo-root> <version>" >&2
  exit 2
fi
repo="$1" version="$2"
compared=(AI_GATEWAY_VERSION GIE_VERSION)

refuse() { echo "$me: PACK_RELEASE=$version refused: $1" >&2; exit 1; }

# A chart version as the release tags carry it (0.1.4, 1.0.0-rc.1), so it is
# safe in a ref name and in the release-mode Application.
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] ||
  refuse "'$version' is not a release version (such as 0.2.0; the tag is nebari-llm-serving-<version>)"
tag="nebari-llm-serving-$version"
git -C "$repo" rev-parse -q --verify "refs/tags/$tag^{commit}" >/dev/null ||
  refuse "no tag $tag in $repo (git fetch --tags, or name a published release)"
release_env="$(git -C "$repo" show "refs/tags/$tag:versions.env" 2>/dev/null)" ||
  refuse "$tag has no versions.env (Q82): F13 has no starting point until a release is cut from versions.env (docs: local-development.md)"
[ -f "$repo/versions.env" ] || refuse "the working tree has no $repo/versions.env"

# pin KEY TEXT: the value of KEY in versions.env text (KEY=value lines, no
# quoting, no expansion); empty when the key is not set.
pin() { printf '%s\n' "$2" | sed -n "s/^$1=//p" | tail -n 1; }

diffs=()
for key in "${compared[@]}"; do
  have="$(pin "$key" "$release_env")"
  want="$(pin "$key" "$(cat "$repo/versions.env")")"
  if [ -z "$have" ] || [ -z "$want" ] || [ "$have" != "$want" ]; then
    diffs+=("$key: release ${have:-(not set)}, working tree ${want:-(not set)}")
  fi
done
if [ "${#diffs[@]}" -gt 0 ]; then
  {
    echo "$me: PACK_RELEASE=$version refused: $tag:versions.env and the working tree's versions.env differ in the pins the pack installs (Q82, Q91):"
    printf '  %s\n' "${diffs[@]}"
  } >&2
  exit 1
fi
echo "$me: $tag qualifies: ${compared[*]} match the working tree (GATEWAY_API_VERSION and ENVOY_GATEWAY_VERSION come from NIC, not compared)"
