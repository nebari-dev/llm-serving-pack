#!/usr/bin/env bash
# Add the pack's access-log entry to NIC's EnvoyProxy in a NIC cluster's GitOps
# repo (spec Q42, Q57, Q97; the user step of usage.mdx).
#
#   dev/nic/add-access-log.sh <gitops-dir> <collector-svc> <collector-ns>
#
# Puts the one `settings` entry of examples/usage-access-log.yaml, with its
# OpenTelemetry sink's backendRef set to <collector-svc> in <collector-ns>,
# under spec.telemetry.accessLog.settings of EnvoyProxy nebari-proxy-config in
# <gitops-dir>/manifests/networking/envoyproxy.yaml, and commits that one file,
# unsigned (`-c commit.gpgsign=false`) and as `llm-serving-pack journeys
# <journeys@nebari.invalid>` (author and committer, so a CI runner with no git
# identity commits too), only when `git status` shows a change to it. No
# second EnvoyProxy is created and nothing else in the file is changed.
#
# The entry's identity (the published entry has no `name` field; spec "Open
# for the builder", Q97): an entry is this collector's entry when one of its
# sinks is of type OpenTelemetry and lists a backendRef whose name is
# <collector-svc> and whose namespace is <collector-ns>. The same identity is
# what dev/nic/refresh-access-log.sh waits for and what `preflight` checks
# (docs/architecture/contracts.md, NIC's EnvoyProxy `nebari-proxy-config`).
# The first entry with that identity is replaced in place and any later one is
# removed; with none, the entry is appended. Entries of any other identity are
# kept as they are. A second run with the same input exits 0 and makes no
# commit.
#
# The commit alone does not change the cluster: dev/nic/refresh-access-log.sh
# follows. `nic deploy --regen-apps` rewrites the file and erases the entry; a
# later run of this verb puts it back.
set -euo pipefail

me="add-access-log.sh"
if [ "$#" -ne 3 ]; then
  echo "usage: $me <gitops-dir> <collector-svc> <collector-ns>" >&2
  exit 2
fi
gitops="$1" svc="$2" ns="$3"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
example="$(cd "$here/../.." && pwd)/examples/usage-access-log.yaml"

dns_label='^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'
[[ "$svc" =~ $dns_label ]] || { echo "$me: collector service [$svc] is not a DNS label" >&2; exit 1; }
[[ "$ns" =~ $dns_label ]] || { echo "$me: collector namespace [$ns] is not a DNS label" >&2; exit 1; }
[ -d "$gitops" ] && top=$(git -C "$gitops" rev-parse --show-toplevel 2>/dev/null) ||
  { echo "$me: $gitops is not a git repository" >&2; exit 1; }
rel="manifests/networking/envoyproxy.yaml"
file="$top/$rel"
[ -f "$file" ] || { echo "$me: $file not found (NIC writes it on its first deploy)" >&2; exit 1; }
[ "$(yq ea '[.] | length' "$file")" = 1 ] &&
  [ "$(yq '.kind + "/" + .metadata.namespace + "/" + .metadata.name' "$file")" = \
    "EnvoyProxy/envoy-gateway-system/nebari-proxy-config" ] ||
  { echo "$me: $file is not the one document EnvoyProxy envoy-gateway-system/nebari-proxy-config" >&2; exit 1; }

# The entry, from the example: exactly one settings entry with exactly one
# OpenTelemetry sink holding exactly one backendRef, which is re-pointed.
[ "$(yq '[.spec.telemetry.accessLog.settings[]] | length' "$example")" = 1 ] &&
  [ "$(yq '[.spec.telemetry.accessLog.settings[0].sinks[] | select(.type == "OpenTelemetry")
           | .openTelemetry.backendRefs[]] | length' "$example")" = 1 ] ||
  { echo "$me: $example must hold one settings entry with one OpenTelemetry backendRef" >&2; exit 1; }
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export SVC="$svc" NS="$ns" ENTRY="$work/entry.yaml"
yq '.spec.telemetry.accessLog.settings[0]
    | ((.sinks[] | select(.type == "OpenTelemetry") | .openTelemetry.backendRefs[0])
       |= (.name = strenv(SVC) | .namespace = strenv(NS)))' "$example" >"$ENTRY"

ours='((.sinks // []) | any_c(.type == "OpenTelemetry" and ((.openTelemetry.backendRefs // []) | any_c(.name == strenv(SVC) and .namespace == strenv(NS)))))'
first=$(yq "(.spec.telemetry.accessLog.settings // []) | to_entries | map(select(.value | $ours)) | .[0].key // \"none\"" "$file")
if [ "$first" = none ]; then
  yq -i '.spec.telemetry.accessLog.settings += [load(strenv(ENTRY))]' "$file"
else
  I="$first" yq -i ".spec.telemetry.accessLog.settings |= (
      .[:(strenv(I) | tonumber)] + [load(strenv(ENTRY))]
      + (.[(strenv(I) | tonumber):] | map(select($ours | not))))" "$file"
fi

git -C "$top" add -- "$rel"
if [ -z "$(git -C "$top" status --porcelain -- "$rel")" ]; then
  echo "$me: access-log entry for $svc.$ns unchanged in $top/$rel, no commit"
  exit 0
fi
git -C "$top" -c user.name='llm-serving-pack journeys' -c user.email='journeys@nebari.invalid' \
  -c commit.gpgsign=false commit -q \
  -m "Add the usage access-log entry for $svc.$ns to nebari-proxy-config (dev/nic/add-access-log.sh)" -- "$rel"
echo "$me: committed the access-log entry for $svc.$ns in $top/$rel ($(git -C "$top" rev-parse --short HEAD))"
