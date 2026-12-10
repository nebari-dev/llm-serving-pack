#!/usr/bin/env bash
# Tests for dev/nic/pack-release-gate.sh, the PACK_RELEASE gate of
# `make nebari-pack` (spec Test approach row "F13 starting point"; Q82, Q91):
#   - a release whose tag has no versions.env is refused, naming the file;
#   - a release whose GIE_VERSION or AI_GATEWAY_VERSION differs from the
#     working tree's is refused, naming each differing key and both values;
#   - a release that differs only in ENVOY_GATEWAY_VERSION or
#     GATEWAY_API_VERSION is accepted (on nebari NIC supplies both);
#   - a matching release is accepted;
#   - a version with no tag is refused naming the tag; a wrong argument count
#     is a usage error (exit 2).
#
#   bash dev/nic/tests/test-pack-release-gate.sh
#
# Runs the real script on a temporary git repository with release tags; no
# cluster, no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
gate="$here/../pack-release-gate.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
has() { grep -qF -- "$1" "$work/out" || { sed 's/^/     out: /' "$work/out" >&2; return 1; }; }

repo="$work/repo"
mkdir -p "$repo"
g() { git -C "$repo" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false -c tag.gpgsign=false "$@"; }
g init -q
pins() { # pins GIE AI_GW ENVOY_GW GATEWAY_API
  cat >"$repo/versions.env" <<EOF
# a comment line
CERT_MANAGER_VERSION=v1.17.2
GATEWAY_API_VERSION=$4
GIE_VERSION=$1
ENVOY_GATEWAY_VERSION=$3
AI_GATEWAY_VERSION=$2
EOF
}
release() { # release VERSION: commit the tree and tag it as the chart release
  g add -A
  g commit -q --allow-empty -m "release $1"
  g tag "nebari-llm-serving-$1"
}

# 0.1.4: no versions.env at all (as the real 0.1.4)
echo chart >"$repo/Chart.yaml"
release 0.1.4
# 0.2.0: another GIE_VERSION
pins v1.4.0 v1.1.0 v1.8.1 v1.5.1
release 0.2.0
# 0.2.1: another AI_GATEWAY_VERSION and GIE_VERSION
pins v1.4.0 v1.0.2 v1.8.1 v1.5.1
release 0.2.1
# 0.3.0: another ENVOY_GATEWAY_VERSION and GATEWAY_API_VERSION only
pins v1.5.0 v1.1.0 v1.7.0 v1.4.0
release 0.3.0
# 0.4.0: the same pins as the working tree
pins v1.5.0 v1.1.0 v1.8.1 v1.5.1
release 0.4.0
# 0.5.0: AI_GATEWAY_VERSION missing from the release's file
pins v1.5.0 v1.1.0 v1.8.1 v1.5.1
sed -i.bak '/^AI_GATEWAY_VERSION=/d' "$repo/versions.env" && rm "$repo/versions.env.bak"
release 0.5.0
# The working tree: the current pins, uncommitted (the gate reads the file on disk).
pins v1.5.0 v1.1.0 v1.8.1 v1.5.1

run() { "$gate" "$@" >"$work/out" 2>&1; rc=$?; }

run "$repo" 0.1.4
check "no versions.env: refused (exit 1)" [ "$rc" -eq 1 ]
check "no versions.env: names the tag and the file (Q82)" has "nebari-llm-serving-0.1.4 has no versions.env (Q82)"

run "$repo" 0.2.0
check "other GIE_VERSION: refused (exit 1)" [ "$rc" -eq 1 ]
check "other GIE_VERSION: names the key and both values" has "GIE_VERSION: release v1.4.0, working tree v1.5.0"
check "other GIE_VERSION: AI_GATEWAY_VERSION not named" bash -c "! grep -q AI_GATEWAY_VERSION '$work/out'"

run "$repo" 0.2.1
check "two keys differ: refused" [ "$rc" -eq 1 ]
check "two keys differ: names GIE_VERSION" has "GIE_VERSION: release v1.4.0, working tree v1.5.0"
check "two keys differ: names AI_GATEWAY_VERSION" has "AI_GATEWAY_VERSION: release v1.0.2, working tree v1.1.0"

run "$repo" 0.3.0
check "other ENVOY_GATEWAY_VERSION and GATEWAY_API_VERSION only: accepted (not compared, Q91)" [ "$rc" -eq 0 ] ||
  sed 's/^/     out: /' "$work/out" >&2

run "$repo" 0.4.0
check "matching pins: accepted" [ "$rc" -eq 0 ]

run "$repo" 0.5.0
check "key missing from the release's versions.env: refused" [ "$rc" -eq 1 ]
check "key missing from the release's versions.env: named" has "AI_GATEWAY_VERSION: release (not set), working tree v1.1.0"

run "$repo" 9.9.9
check "no such tag: refused" [ "$rc" -eq 1 ]
check "no such tag: names it" has "nebari-llm-serving-9.9.9"

run "$repo" 'v0.4.0;x'
check "not a version: refused" [ "$rc" -eq 1 ]

sed -i.bak '/^GIE_VERSION=/d' "$repo/versions.env" && rm "$repo/versions.env.bak"
run "$repo" 0.4.0
check "key missing from the working tree's versions.env: refused" [ "$rc" -eq 1 ]
check "key missing from the working tree's versions.env: named" has "GIE_VERSION: release v1.5.0, working tree (not set)"
pins v1.5.0 v1.1.0 v1.8.1 v1.5.1

run "$repo"
check "one argument: usage error (exit 2)" [ "$rc" -eq 2 ]
run
check "no argument: usage error (exit 2)" [ "$rc" -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
