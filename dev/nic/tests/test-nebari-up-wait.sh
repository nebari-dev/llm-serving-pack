#!/usr/bin/env bash
# Tests for how `make nebari-up` waits for NIC to converge: after `nic deploy`
# it runs dev/nic/wait-nic.sh with the context kind-<project_name>, and only
# then writes dev/.nebari/run.env, the order deploy-nebari-action and the
# phase 2 workflow follow (the action waits, then the workflow calls the
# writer). A wait that fails leaves no run.env; NIC_WAIT_TIMEOUT reaches the
# wait.
#
#   bash dev/nic/tests/test-nebari-up-wait.sh
#
# Runs a copy of dev/Makefile with stub resolve-nic-tag.sh, install-nic.sh,
# wait-nic.sh, nic and kind, and the real write-run-env.sh; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

tree="$work/tree"
mkdir -p "$tree/dev/nic" "$work/bin" "$work/home"
cp "$repo/dev/Makefile" "$tree/dev/Makefile"
cp "$repo/versions.env" "$tree/versions.env"
cp "$repo/dev/nic/write-run-env.sh" "$repo/dev/nic/load-run-env.sh" "$tree/dev/nic/"
cat >"$tree/dev/nic/nic-config.yaml" <<YAML
project_name: llm-wait-test
domain: wait.test
cluster:
  local:
    http_port: $(free_port)
    https_port: $(free_port)
repository:
  local: {}
YAML
run_env="$tree/dev/.nebari/run.env"

stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
log="$work/calls"
stub "$tree/dev/nic/resolve-nic-tag.sh" "echo v0.19.0"
stub "$tree/dev/nic/install-nic.sh" "echo '$work/bin/nic'"
stub "$tree/dev/nic/wait-nic.sh" "echo wait-nic \"\$@\" NIC_WAIT_TIMEOUT=\${NIC_WAIT_TIMEOUT:-} run.env=\$([ -e '$run_env' ] && echo present || echo absent) >>'$log'; exit \${WAIT_EXIT:-0}"
stub "$work/bin/nic" "echo nic \"\$@\" >>'$log'"
stub "$work/bin/kind" "printf ''"

up() {
  : >"$log"
  rm -f "$run_env"
  env -u NIC_WAIT_TIMEOUT HOME="$work/home" PATH="$work/bin:$PATH" "$@" make -C "$tree/dev" --no-print-directory nebari-up >"$work/out" 2>&1
  rc=$?
}

# --- converged: deploy, then the wait on the project's context, then run.env
up
check "converged: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "the wait follows nic deploy" \
  [ "$(cut -d' ' -f1-2 "$log" | tr '\n' '|')" = "nic deploy|wait-nic kind-llm-wait-test|" ]
check "run.env is written after the wait, not before" grep -q "run.env=absent" "$log"
check "converged: run.env written" grep -qx "NIC_PROJECT=llm-wait-test" "$run_env"

# --- NIC_WAIT_TIMEOUT reaches the wait
up NIC_WAIT_TIMEOUT=300
check "NIC_WAIT_TIMEOUT passed through" grep -q "NIC_WAIT_TIMEOUT=300" "$log"

# --- the wait fails: the target fails and leaves no run.env
up WAIT_EXIT=1
check "wait failed: exit non-zero" [ "$rc" -ne 0 ]
check "wait failed: no run.env" [ ! -e "$run_env" ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
