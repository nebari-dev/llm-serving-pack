#!/usr/bin/env bash
# Tests for the run directory record (spec Test approach row "Run directory
# record"; Q97 to Q101): dev/nic/write-run-env.sh writes it, and
# dev/nic/load-run-env.sh reads it for every later bash step.
#
#   bash dev/nic/tests/test-write-run-env.sh
#
# Needs bash, yq (mikefarah v4) and make; no cluster, no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
nic="$(cd "$here/.." && pwd)"
writer="$nic/write-run-env.sh"
loader="$nic/load-run-env.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { # check NAME CMD...
  local name="$1"; shift
  if "$@"; then pass "$name"; else fail "$name"; fi
}

cat >"$work/config.yaml" <<'YAML'
project_name: llm-test
domain: example.test
certificate:
  type: selfsigned
cluster:
  local: {}
repository:
  local: {}
YAML
grep -v '^domain:' "$work/config.yaml" >"$work/no-domain.yaml"
grep -v '^project_name:' "$work/config.yaml" >"$work/no-project.yaml"

# run_writer OUT_DIR ARGS... : runs the writer with NIC_VERSION unset unless the
# caller exports it; stdout+stderr to $work/out, exit code to $rc.
run_writer() {
  "$writer" "$@" >"$work/out" 2>&1
  rc=$?
}
value_of() { # value_of FILE KEY: the value of KEY=, or "<absent>"
  local line
  line="$(grep -E "^$2=" "$1")" || { echo "<absent>"; return; }
  echo "${line#*=}"
}

# --- the three keys from the tag and the config, in the versions.env format
d="$work/basic"
run_writer v0.19.0 "$work/config.yaml" "$d"
check "writer exits 0" [ "$rc" -eq 0 ]
check "run.env written" [ -f "$d/run.env" ]
check "NIC_TAG is the tag" [ "$(value_of "$d/run.env" NIC_TAG)" = "v0.19.0" ]
check "NIC_DOMAIN from the config" [ "$(value_of "$d/run.env" NIC_DOMAIN)" = "example.test" ]
check "NIC_PROJECT from the config" [ "$(value_of "$d/run.env" NIC_PROJECT)" = "llm-test" ]
keys="$(grep -vE '^(#|$)' "$d/run.env" | cut -d= -f1 | tr '\n' ' ')"
check "exactly the four keys, in order (got: $keys)" [ "$keys" = "NIC_TAG NIC_DOMAIN NIC_PROJECT NIC_VERSION_OVERRIDE " ]
check "versions.env format: KEY=value, no quotes, spaces or \$" \
  bash -c "! grep -vE '^(#|$)' '$d/run.env' | grep -vqE '^[A-Z_]+=[^[:space:]\"'\''\$]*\$'"

# Make include and bash read the same values, and an empty value is a defined key.
cat >"$work/Makefile" <<MK
include $d/run.env
show:
	@echo "tag=\$(NIC_TAG) project=\$(NIC_PROJECT) override=[\$(NIC_VERSION_OVERRIDE)] origin=\$(origin NIC_VERSION_OVERRIDE)"
MK
check "make include reads the same values; the empty key has origin 'file'" \
  [ "$(make -s -f "$work/Makefile" show)" = "tag=v0.19.0 project=llm-test override=[] origin=file" ]

# --- the same inputs give the same bytes
run_writer v0.19.0 "$work/config.yaml" "$work/basic2"
check "same inputs, same bytes (other dir)" cmp -s "$d/run.env" "$work/basic2/run.env"
cp "$d/run.env" "$work/first.env"
run_writer v0.19.0 "$work/config.yaml" "$d"
check "same inputs, same bytes (rewrite)" cmp -s "$work/first.env" "$d/run.env"

# --- a config without the domain or the project name is refused
run_writer v0.19.0 "$work/no-domain.yaml" "$work/nodomain"
check "no domain: refused" [ "$rc" -ne 0 ]
check "no domain: names the field" grep -q "domain" "$work/out"
check "no domain: no file" [ ! -e "$work/nodomain/run.env" ]
run_writer v0.19.0 "$work/no-project.yaml" "$work/noproject"
check "no project_name: refused" [ "$rc" -ne 0 ]
check "no project_name: names the field" grep -q "project_name" "$work/out"
check "no project_name: no file" [ ! -e "$work/noproject/run.env" ]
run_writer v0.19.0 "$work/missing.yaml" "$work/noconfig"
check "missing config file: refused" [ "$rc" -ne 0 ]
check "missing config file: no file" [ ! -e "$work/noconfig/run.env" ]

# --- the override (Q98, Q99)
run_writer v0.19.0 "$work/config.yaml" "$work/ov" v0.19.0
check "override equal to the tag: written" [ "$rc" -eq 0 ]
check "override equal to the tag: held" [ "$(value_of "$work/ov/run.env" NIC_VERSION_OVERRIDE)" = "v0.19.0" ]

run_writer v0.19.0 "$work/config.yaml" "$work/ovempty" ""
check "empty fourth argument: key present and empty" [ "$(value_of "$work/ovempty/run.env" NIC_VERSION_OVERRIDE)" = "" ]
check "empty fourth argument = absent: same bytes" cmp -s "$d/run.env" "$work/ovempty/run.env"

NIC_VERSION=v0.19.0 "$writer" v0.19.0 "$work/config.yaml" "$work/ovenv" >"$work/out" 2>&1
check "NIC_VERSION in the env, no fourth argument: key empty" \
  [ "$(value_of "$work/ovenv/run.env" NIC_VERSION_OVERRIDE)" = "" ]
NIC_VERSION=v0.19.0 "$writer" v0.19.0 "$work/config.yaml" "$work/ovenv2" "" >"$work/out" 2>&1
check "NIC_VERSION in the env, empty fourth argument: key empty" \
  [ "$(value_of "$work/ovenv2/run.env" NIC_VERSION_OVERRIDE)" = "" ]
NIC_VERSION=v9.9.9 "$writer" v0.19.0 "$work/config.yaml" "$work/ovenv3" >"$work/out" 2>&1
check "NIC_VERSION differing in the env is not read (no refusal)" [ -f "$work/ovenv3/run.env" ]

# --- a non-empty override that differs from the tag is refused (Q100)
run_writer v0.19.0 "$work/config.yaml" "$work/ovbad" v0.18.0
check "differing override: refused" [ "$rc" -ne 0 ]
check "differing override: names the tag" grep -q "v0.19.0" "$work/out"
check "differing override: names the override" grep -q "v0.18.0" "$work/out"
check "differing override: no file" [ ! -e "$work/ovbad/run.env" ]

# exact string comparison (Q101)
run_writer v0.18.0 "$work/config.yaml" "$work/ovexact" 0.18.0
check "v0.18.0 with override 0.18.0: refused" [ "$rc" -ne 0 ]
check "v0.18.0 with override 0.18.0: no file" [ ! -e "$work/ovexact/run.env" ]

# --- a refused call over an existing run.env leaves no file (Q101)
mkdir -p "$work/stale"
cp "$d/run.env" "$work/stale/run.env"
run_writer v0.19.0 "$work/config.yaml" "$work/stale" v0.18.0
check "refused override over an existing run.env: refused" [ "$rc" -ne 0 ]
check "refused override over an existing run.env: file gone" [ ! -e "$work/stale/run.env" ]
cp "$d/run.env" "$work/stale/run.env"
run_writer v0.19.0 "$work/no-domain.yaml" "$work/stale"
check "refused config over an existing run.env: file gone" [ ! -e "$work/stale/run.env" ]

# --- load-run-env.sh
# load DIR [ENV...]: source the loader in a clean bash and print the six values.
load() {
  local dir="$1"; shift
  env -i HOME=/home/tester PATH="$PATH" "$@" bash -c '
    . "$1" "$2" || { echo "rc=$?"; exit 0; }
    echo "TAG=$NIC_TAG DOMAIN=$NIC_DOMAIN PROJECT=$NIC_PROJECT OVERRIDE=[$NIC_VERSION_OVERRIDE]"
    echo "CONTEXT=$NIC_CONTEXT CLUSTER=$NIC_CLUSTER GITOPS=$NIC_GITOPS_DIR"
  ' _ "$loader" "$dir" >"$work/out" 2>&1
}

load "$work/nothere"
check "loader, missing file: returns non-zero" grep -q "^rc=" "$work/out"
check "loader, missing file: names the file" grep -q "$work/nothere/run.env" "$work/out"
check "loader, missing file: names the writer" grep -q "dev/nic/write-run-env.sh" "$work/out"

mkdir -p "$work/nokey"
grep -v '^NIC_VERSION_OVERRIDE=' "$d/run.env" >"$work/nokey/run.env"
load "$work/nokey" NIC_VERSION_OVERRIDE=v0.19.0
check "loader, no NIC_VERSION_OVERRIDE key (even if set in env): refused" grep -q "^rc=" "$work/out"
check "loader, missing key: names the key" grep -q "NIC_VERSION_OVERRIDE" "$work/out"
check "loader, missing key: names the file" grep -q "$work/nokey/run.env" "$work/out"
check "loader, missing key: names the writer" grep -q "dev/nic/write-run-env.sh" "$work/out"

mkdir -p "$work/notag"
grep -v '^NIC_TAG=' "$d/run.env" >"$work/notag/run.env"
load "$work/notag" NIC_TAG=v0.19.0
check "loader, no NIC_TAG key (even if set in env): refused" grep -q "^rc=" "$work/out"

load "$d"
check "loader, empty override: accepted" grep -q "^TAG=v0.19.0 DOMAIN=example.test PROJECT=llm-test OVERRIDE=\[\]$" "$work/out"
check "loader derives context, cluster and GitOps dir from the project" \
  grep -q "^CONTEXT=kind-llm-test CLUSTER=llm-test GITOPS=/home/tester/.nic/gitops/llm-test$" "$work/out"

load "$work/ov"
check "loader, override set: read" grep -q "OVERRIDE=\[v0.19.0\]" "$work/out"

# The loader leaves no helper function or variable behind and keeps its code.
probe() { # probe DIR: rc and leftovers after sourcing
  env -i HOME=/home/tester PATH="$PATH" bash -c '
    . "$1" "$2" 2>/dev/null; rc=$?
    echo "rc=$rc fn=$(declare -F _nic_load_run_env || echo none) var=${_nic_load_run_env_rc-unset}"
  ' _ "$loader" "$1"
}
check "loader, success: rc 0, nothing left behind" [ "$(probe "$d")" = "rc=0 fn=none var=unset" ]
check "loader, missing file: rc 1, nothing left behind" [ "$(probe "$work/nothere")" = "rc=1 fn=none var=unset" ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
