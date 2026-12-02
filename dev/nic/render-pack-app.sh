#!/usr/bin/env bash
# Render the journey pack Application and the GIE CRDs Application into the
# run directory (spec: "Journey pack Application", Q93, Q95).
#
#   dev/nic/render-pack-app.sh <sha> <domain> <image-tag> <out-dir>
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
set -euo pipefail

me="render-pack-app.sh"
if [ "$#" -ne 4 ]; then
  echo "usage: $me <sha> <domain> <image-tag> <out-dir>" >&2
  exit 2
fi
sha="$1" domain="$2" tag="$3" out_dir="$4"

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

mkdir -p "$out_dir"
# Both files are rendered and checked first and moved into place together, so
# a refusal leaves neither.
trap 'for n in "${names[@]}"; do rm -f "$out_dir/.$n.tmp"; done' EXIT
for n in "${names[@]}"; do
  [ -f "$templates/$n" ] || refuse "template $templates/$n not found"
  tmp="$out_dir/.$n.tmp"
  # The template's leading comment block describes the template; the output
  # gets a one-line header instead. The three values are checked above to hold
  # no sed metacharacter (/, &, \).
  {
    echo "# Rendered by dev/nic/render-pack-app.sh from tests/journeys/install/$n; do not edit."
    awk 'body || !/^#/ { body = 1; print }' "$templates/$n" |
      sed -e "s/%%REVISION%%/$sha/g" -e "s/%%DOMAIN%%/$domain/g" -e "s/%%IMAGE_TAG%%/$tag/g"
  } >"$tmp"
  if grep -q '%%' "$tmp"; then
    refuse "$templates/$n has a placeholder this script does not fill: $(grep -o '%%[A-Za-z_]*%%' "$tmp" | sort -u | tr '\n' ' ')"
  fi
  # The rules add-software-pack v0.4.0 applies (action.yml:72-76): exactly one
  # Application; for target-revision, one spec.source and no spec.sources.
  if [ "$(yq ea '[.] | length' "$tmp")" != 1 ] ||
    [ "$(yq '.kind' "$tmp")" != Application ] ||
    [ "$(yq '.spec.source.targetRevision' "$tmp")" != "$sha" ] ||
    [ "$(yq '.spec | has("sources")' "$tmp")" != false ]; then
    refuse "$templates/$n does not render to one single-source Application at $sha"
  fi
done
for n in "${names[@]}"; do
  mv "$out_dir/.$n.tmp" "$out_dir/$n"
  echo "$me: wrote $out_dir/$n"
done
