#!/usr/bin/env bash
# Render the journey pack Application and the GIE CRDs Application into the
# run directory (spec: "Journey pack Application", Q93, Q95).
#
#   dev/nic/render-pack-app.sh <sha> <domain> <image-tag> <out-dir> [<release-version>]
#
# Reads the templates tests/journeys/install/pack-application.yaml and
# tests/journeys/install/gie-crds-application.yaml and writes
# <out-dir>/pack-application.yaml and <out-dir>/gie-crds-application.yaml,
# with <sha> as the targetRevision of both, <domain> as the platform domain and
# <image-tag> as the tag of the five images built from the commit. <out-dir> is
# the git-ignored run directory dev/.nebari/; nothing is written under
# tests/journeys/install, where an output would make the tree dirty for the
# source check.
#
# <sha> must be a full commit SHA, never a branch name or an empty value, so
# an Application cannot follow a moving ref. The same arguments give the same
# bytes. Both outputs are removed before any check, so a refused call leaves
# neither file behind for a later step to apply. Exit 0 when written, 1 when
# refused, 2 for a usage error.
#
# PACK_RELEASE mode (Q79, Q93, Q95): with <release-version> (a chart version
# such as 0.2.0) the pack file is rendered from
# tests/journeys/install/pack-application-release.yaml instead, the published
# OCI chart at that version as installation.md 8.1 installs it, with
# tests/journeys/install/values-release.yaml (domain filled in) as its
# helm.values and no image tag; its targetRevision is the version. The GIE
# CRDs file is the same as without it, at <sha>. The output names do not
# change, so the same apply step and the same Application name serve both
# modes.
set -euo pipefail

me="render-pack-app.sh"
if [ "$#" -ne 4 ] && [ "$#" -ne 5 ]; then
  echo "usage: $me <sha> <domain> <image-tag> <out-dir> [<release-version>]" >&2
  exit 2
fi
sha="$1" domain="$2" tag="$3" out_dir="$4" release="${5:-}"

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
templates="$repo/tests/journeys/install"
names=(pack-application.yaml gie-crds-application.yaml)

for n in "${names[@]}"; do
  rm -f "$out_dir/$n"
done

refuse() { echo "$me: $1" >&2; exit 1; }
[[ "$sha" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "revision '$sha' is not a full commit SHA (40 lowercase hex characters)"
[[ "$domain" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]] ||
  refuse "domain '$domain' is not a DNS name"
# A Docker image tag: up to 128 of [A-Za-z0-9_.-], not starting with . or -.
[[ "$tag" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] ||
  refuse "image tag '$tag' is not a valid image tag"
# A chart version as the release tags carry it; no sed metacharacter.
[ "$#" -eq 4 ] || [[ "$release" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] ||
  refuse "release version '$release' is not a chart version (such as 0.2.0)"

mkdir -p "$out_dir"
# Both files are rendered and checked first and moved into place together, so
# a refusal leaves neither.
trap 'for n in "${names[@]}"; do rm -f "$out_dir/.$n.tmp" "$out_dir/.$n.tmp.values"; done' EXIT
# fill FILE: FILE without its leading comment block, the placeholders filled.
# The values are checked above to hold no sed metacharacter (/, &, \).
fill() {
  awk 'body || !/^#/ { body = 1; print }' "$1" |
    sed -e "s/%%REVISION%%/$sha/g" -e "s/%%DOMAIN%%/$domain/g" -e "s/%%IMAGE_TAG%%/$tag/g" \
      -e "s/%%RELEASE_VERSION%%/$release/g"
}
for n in "${names[@]}"; do
  src="$n" want="$sha" from="tests/journeys/install/$n"
  if [ -n "$release" ] && [ "$n" = pack-application.yaml ]; then
    src=pack-application-release.yaml want="$release"
    from="tests/journeys/install/pack-application-release.yaml and values-release.yaml"
    [ -f "$templates/values-release.yaml" ] || refuse "template $templates/values-release.yaml not found"
  fi
  [ -f "$templates/$src" ] || refuse "template $templates/$src not found"
  tmp="$out_dir/.$n.tmp"
  # The template's leading comment block describes the template; the output
  # gets a one-line header instead.
  {
    echo "# Rendered by dev/nic/render-pack-app.sh from $from; do not edit."
    if [ "$src" = pack-application-release.yaml ]; then
      # The release values go in place of the %%VALUES%% line, indented as
      # the block scalar under helm.values.
      fill "$templates/values-release.yaml" >"$tmp.values"
      fill "$templates/$src" | awk -v values="$tmp.values" '
        $0 == "%%VALUES%%" { while ((getline line < values) > 0) print (line == "" ? "" : "        " line); next }
        { print }'
      rm -f "$tmp.values"
    else
      fill "$templates/$src"
    fi
  } >"$tmp"
  if grep -q '%%' "$tmp"; then
    refuse "$templates/$src has a placeholder this script does not fill: $(grep -o '%%[A-Za-z_]*%%' "$tmp" | sort -u | tr '\n' ' ')"
  fi
  # The rules add-software-pack v0.4.0 applies (action.yml:72-76): exactly one
  # Application; for target-revision, one spec.source and no spec.sources.
  if [ "$(yq ea '[.] | length' "$tmp")" != 1 ] ||
    [ "$(yq '.kind' "$tmp")" != Application ] ||
    [ "$(yq '.spec.source.targetRevision' "$tmp")" != "$want" ] ||
    [ "$(yq '.spec | has("sources")' "$tmp")" != false ]; then
    refuse "$templates/$src does not render to one single-source Application at $want"
  fi
done
for n in "${names[@]}"; do
  mv "$out_dir/.$n.tmp" "$out_dir/$n"
  echo "$me: wrote $out_dir/$n"
done
