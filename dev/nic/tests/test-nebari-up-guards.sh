#!/usr/bin/env bash
# Tests for the refusals of `make nebari-up` that keep a cluster and its
# run.env describing the same NIC tag. NIC v0.19.0 `nic deploy` skips writing
# its manifests when the GitOps repo is already bootstrapped
# (pkg/nic/deploy.go:566-575), so a kept GitOps dir would deploy the old tag's
# platform while run.env records the new one.
#
#   bash dev/nic/tests/test-nebari-up-guards.sh
#
# Runs a copy of dev/Makefile with stub resolve-nic-tag.sh, install-nic.sh, nic
# and kind, the real write-run-env.sh and load-run-env.sh, and HOME set to a
# temp dir (the GitOps dir is $HOME/.nic/gitops/<project_name>). Checks:
#   - GitOps dir present without its kind cluster: refused before anything
#     runs, naming the dir and how to remove it;
#   - kind cluster present and run.env holding another NIC_TAG than the one
#     resolved: refused naming both tags, nic not run, run.env kept;
#   - kind cluster present with the same tag in run.env, or with no run.env:
#     runs (idempotent re-run);
#   - a failed nic deploy leaves no run.env from an earlier run.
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
home="$work/home"
gitops="$home/.nic/gitops/llm-guard-test"
mkdir -p "$tree/dev/nic" "$work/bin" "$home"
cp "$repo/dev/Makefile" "$tree/dev/Makefile"
cp "$repo/versions.env" "$tree/versions.env"
cp "$repo/dev/nic/write-run-env.sh" "$repo/dev/nic/load-run-env.sh" "$tree/dev/nic/"
cat >"$tree/dev/nic/nic-config.yaml" <<YAML
project_name: llm-guard-test
domain: guard.test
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
stub "$tree/dev/nic/resolve-nic-tag.sh" "echo resolve-nic-tag >>'$log'; echo \"\${NIC_VERSION:-v0.19.0}\""
stub "$tree/dev/nic/install-nic.sh" "echo install-nic \"\$@\" >>'$log'; echo '$work/bin/nic'"
# The convergence wait after nic deploy (test-nebari-up-wait.sh covers it).
stub "$tree/dev/nic/wait-nic.sh" ":"
stub "$work/bin/nic" "echo nic \"\$@\" >>'$log'; exit \${NIC_EXIT:-0}"
stub "$work/bin/kind" "printf '%s' \"\${KIND_CLUSTERS:-}\""

up() {
  : >"$log"
  env HOME="$home" PATH="$work/bin:$PATH" "$@" make -C "$tree/dev" --no-print-directory nebari-up >"$work/out" 2>&1
  rc=$?
}
write_run_env() { # write_run_env TAG
  "$tree/dev/nic/write-run-env.sh" "$1" "$tree/dev/nic/nic-config.yaml" "$tree/dev/.nebari" >/dev/null
}

# --- GitOps dir without its cluster
mkdir -p "$gitops"
up
check "GitOps dir, no cluster: refused" [ "$rc" -ne 0 ]
check "GitOps dir, no cluster: names the dir" grep -q "$gitops" "$work/out"
check "GitOps dir, no cluster: says how to remove it" grep -q "rm -rf $gitops" "$work/out"
check "GitOps dir, no cluster: nothing ran" [ ! -s "$log" ]
check "GitOps dir, no cluster: no run.env" [ ! -e "$run_env" ]

# --- cluster exists, run.env at another tag
write_run_env v0.18.0
up KIND_CLUSTERS=$'llm-guard-test\n'
check "other tag in run.env: refused" [ "$rc" -ne 0 ]
check "other tag in run.env: names the old tag" grep -q "v0.18.0" "$work/out"
check "other tag in run.env: names the resolved tag" grep -q "v0.19.0" "$work/out"
check "other tag in run.env: points at nebari-down and the GitOps dir" \
  bash -c "grep -q 'make nebari-down' '$work/out' && grep -q '$gitops' '$work/out'"
check "other tag in run.env: nic not installed or run" [ "$(cat "$log")" = "resolve-nic-tag" ]
check "other tag in run.env: run.env kept for nebari-down" grep -qx "NIC_TAG=v0.18.0" "$run_env"

up KIND_CLUSTERS=$'llm-guard-test\n' NIC_VERSION=v0.20.0
check "NIC_VERSION differing from run.env: refused" [ "$rc" -ne 0 ]
check "NIC_VERSION differing from run.env: names both tags" \
  bash -c "grep -q 'v0.18.0' '$work/out' && grep -q 'v0.20.0' '$work/out'"

# --- cluster exists, same tag: idempotent re-run
write_run_env v0.19.0
up KIND_CLUSTERS=$'llm-guard-test\n'
check "same tag in run.env: exit 0" [ "$rc" -eq 0 ]
check "same tag in run.env: nic deploy ran" grep -qx "nic deploy -f nic/nic-config.yaml" "$log"
check "same tag in run.env: run.env rewritten" grep -qx "NIC_TAG=v0.19.0" "$run_env"

# --- cluster exists, no run.env: runs
rm -f "$run_env"
up KIND_CLUSTERS=$'llm-guard-test\n'
check "cluster, no run.env: exit 0" [ "$rc" -eq 0 ]

# --- a failed nic deploy leaves no stale run.env
write_run_env v0.19.0
up KIND_CLUSTERS=$'llm-guard-test\n' NIC_EXIT=4
check "failed nic deploy: refused" [ "$rc" -ne 0 ]
check "failed nic deploy: nic deploy was reached" grep -qx "nic deploy -f nic/nic-config.yaml" "$log"
check "failed nic deploy: no run.env left" [ ! -e "$run_env" ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
