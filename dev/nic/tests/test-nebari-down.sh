#!/usr/bin/env bash
# Tests for `make nebari-down`: it reads dev/.nebari/run.env through
# dev/nic/load-run-env.sh, destroys the NIC cluster with the nic binary of the
# recorded tag and the same config, and removes run.env.
#
#   bash dev/nic/tests/test-nebari-down.sh
#
# Runs a copy of dev/Makefile with stub install-nic.sh and nic; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

tree="$work/tree"
mkdir -p "$tree/dev/nic" "$tree/dev/.nebari" "$work/bin"
cp "$repo/dev/Makefile" "$tree/dev/Makefile"
cp "$repo/versions.env" "$tree/versions.env"
cp "$repo/dev/nic/write-run-env.sh" "$repo/dev/nic/load-run-env.sh" "$tree/dev/nic/"
printf 'project_name: llm-down-test\ndomain: down.test\n' >"$tree/dev/nic/nic-config.yaml"

stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
log="$work/calls"
stub "$tree/dev/nic/install-nic.sh" "echo install-nic \"\$@\" >>'$log'; echo '$work/bin/nic'"
stub "$work/bin/nic" "echo nic \"\$@\" >>'$log'"

down() {
  : >"$log"
  env HOME="$work/home" PATH="$work/bin:$PATH" make -C "$tree/dev" --no-print-directory nebari-down >"$work/out" 2>&1
  rc=$?
}

# --- no run.env: stops naming the file and the writer, destroys nothing
down
check "no run.env: refused" [ "$rc" -ne 0 ]
check "no run.env: names the file" grep -q ".nebari/run.env" "$work/out"
check "no run.env: names the writer" grep -q "dev/nic/write-run-env.sh" "$work/out"
check "no run.env: nic not run" [ ! -s "$log" ]
check "no run.env: says how to remove a cluster without one" \
  bash -c "grep -q 'kind delete cluster --name llm-down-test' '$work/out' && grep -q 'rm -rf $work/home/.nic/gitops/llm-down-test' '$work/out'"

# --- with run.env: nic of the recorded tag destroys the config's cluster
"$tree/dev/nic/write-run-env.sh" v0.19.0 "$tree/dev/nic/nic-config.yaml" "$tree/dev/.nebari" >/dev/null
down
check "run.env present: exit 0" [ "$rc" -eq 0 ]
check "installs nic at the recorded tag" grep -qx "install-nic v0.19.0 .nebari/nic/v0.19.0" "$log"
check "nic destroy with the config, no prompt" grep -qx "nic destroy -f nic/nic-config.yaml --auto-approve" "$log"
check "run.env removed" [ ! -e "$tree/dev/.nebari/run.env" ]
check "prints the kept GitOps dir and how to remove it" \
  grep -q "rm -rf $work/home/.nic/gitops/llm-down-test" "$work/out"

# --- run.env naming another project than the config: refused, nothing destroyed
mkdir -p "$work/other"
printf 'project_name: llm-other\ndomain: down.test\n' >"$work/other/cfg.yaml"
"$tree/dev/nic/write-run-env.sh" v0.19.0 "$work/other/cfg.yaml" "$tree/dev/.nebari" >/dev/null
down
check "project mismatch: refused" [ "$rc" -ne 0 ]
check "project mismatch: names both projects" \
  bash -c "grep -q 'llm-other' '$work/out' && grep -q 'llm-down-test' '$work/out'"
check "project mismatch: nic not run" [ ! -s "$log" ]
check "project mismatch: run.env kept" [ -e "$tree/dev/.nebari/run.env" ]
rm -f "$tree/dev/.nebari/run.env"

# --- a failed destroy keeps run.env
"$tree/dev/nic/write-run-env.sh" v0.19.0 "$tree/dev/nic/nic-config.yaml" "$tree/dev/.nebari" >/dev/null
stub "$work/bin/nic" "echo nic \"\$@\" >>'$log'; exit 3"
down
check "failed destroy: refused" [ "$rc" -ne 0 ]
check "failed destroy: run.env kept" [ -e "$tree/dev/.nebari/run.env" ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
