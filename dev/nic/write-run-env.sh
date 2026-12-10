#!/usr/bin/env bash
# Write the run directory record, <out-dir>/run.env (spec: the run directory
# record; Q97 to Q101). It is the one writer: `make nebari-up` calls it after
# `nic deploy`, and the phase 2 workflow calls it after deploy-nebari-action.
#
#
#   dev/nic/write-run-env.sh <nic-tag> <nic-config> <out-dir> [<nic-version-override>]
#
# The file holds exactly four keys, in the versions.env format (KEY=value, no
# quotes, no expansion), so Make `include` and bash read the same values:
#   NIC_TAG               <nic-tag>, as given
#   NIC_DOMAIN            `domain` of <nic-config>
#   NIC_PROJECT           `project_name` of <nic-config>
#   NIC_VERSION_OVERRIDE  the fourth argument: the NIC_VERSION the tag step was
#                         given, empty when the tag was resolved from the latest
#                         release (absent and empty mean the same)
# It needs no cluster: the same arguments give the same bytes. It never reads
# NIC_VERSION from its environment. Any existing <out-dir>/run.env is removed
# before the checks, so a refused call leaves no file (Q101). Refused: a config
# without `domain` or `project_name`, a value the format cannot hold, and a
# non-empty override that is not exactly <nic-tag> (Q100).
set -euo pipefail

me="write-run-env.sh"
if [ "$#" -lt 3 ] || [ "$#" -gt 4 ]; then
  echo "usage: $me <nic-tag> <nic-config> <out-dir> [<nic-version-override>]" >&2
  exit 2
fi
tag="$1" config="$2" out_dir="$3" override="${4-}"
out="$out_dir/run.env"

rm -f "$out"

if [ ! -f "$config" ]; then
  echo "$me: NIC config $config not found" >&2
  exit 1
fi
domain="$(yq '.domain // ""' "$config")"
project="$(yq '.project_name // ""' "$config")"
[ -n "$domain" ] || { echo "$me: $config has no domain" >&2; exit 1; }
[ -n "$project" ] || { echo "$me: $config has no project_name" >&2; exit 1; }

if [ -n "$override" ] && [ "$override" != "$tag" ]; then
  echo "$me: the NIC_VERSION override '$override' is not the NIC tag '$tag'; refusing to write $out" >&2
  exit 1
fi

for kv in "NIC_TAG=$tag" "NIC_DOMAIN=$domain" "NIC_PROJECT=$project"; do
  if ! [[ "${kv#*=}" =~ ^[A-Za-z0-9._-]+$ ]]; then
    echo "$me: ${kv%%=*} value '${kv#*=}' cannot be written in the versions.env format" >&2
    exit 1
  fi
done

mkdir -p "$out_dir"
tmp="$(mktemp "$out_dir/.run.env.XXXXXX")"
{
  echo "# Written by dev/nic/write-run-env.sh; read by dev/nic/load-run-env.sh. Do not edit."
  echo "NIC_TAG=$tag"
  echo "NIC_DOMAIN=$domain"
  echo "NIC_PROJECT=$project"
  echo "NIC_VERSION_OVERRIDE=$override"
} >"$tmp"
chmod 644 "$tmp"
mv "$tmp" "$out"
