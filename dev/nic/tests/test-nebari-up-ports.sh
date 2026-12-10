#!/usr/bin/env bash
# Tests for `make nebari-up`'s host port check and its steps.
#
#   bash dev/nic/tests/test-nebari-up-ports.sh
#
# Runs a copy of dev/Makefile in a temp tree with stub resolve-nic-tag.sh,
# install-nic.sh, nic and kind, the real write-run-env.sh and a config whose
# gateway host ports are free high ports, so it needs no cluster, no network and
# no privileged port. Checks:
#   - the port check tests 127.0.0.1:<port> only: a listener on another address
#     (127.0.0.2, as Tailscale listens on its own interface) does not stop it;
#   - a listener on 127.0.0.1 at either port stops the target before anything
#     else runs, naming the port;
#   - the port check is skipped when the kind cluster already exists (a re-run
#     of nebari-up on its own cluster, which holds the ports);
#   - the steps run in order and write-run-env.sh gets $(NIC_VERSION) as its
#     fourth argument (empty when unset).
# Needs python3, yq and make. The 127.0.0.2 case also needs that address on
# the loopback interface: Linux has it, macOS only as an lo0 alias, so on
# macOS without the alias that case is skipped.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"

work="$(mktemp -d)"
pids=()
cleanup() {
  for p in ${pids[@]+"${pids[@]}"}; do kill "$p" 2>/dev/null; done
  wait 2>/dev/null
  rm -rf "$work"
}
trap cleanup EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}
# listen ADDR PORT: a TCP listener in the background until the test ends.
listen() {
  local ready="$work/ready.$1.$2"
  python3 -c '
import socket, sys, time, pathlib
s = socket.socket()
s.bind((sys.argv[1], int(sys.argv[2])))
s.listen()
pathlib.Path(sys.argv[3]).touch()
time.sleep(600)
' "$1" "$2" "$ready" &
  pids+=($!)
  for _ in $(seq 50); do [ -e "$ready" ] && return 0; sleep 0.1; done
  echo "listener on $1:$2 did not start" >&2
  return 1
}
stop_listeners() {
  for p in ${pids[@]+"${pids[@]}"}; do kill "$p" 2>/dev/null; done
  wait 2>/dev/null
  pids=()
}

http_port="$(free_port)"
https_port="$(free_port)"
while [ "$https_port" = "$http_port" ]; do https_port="$(free_port)"; done

tree="$work/tree"
mkdir -p "$tree/dev/nic" "$work/bin"
cp "$repo/dev/Makefile" "$tree/dev/Makefile"
cp "$repo/versions.env" "$tree/versions.env"
cp "$repo/dev/nic/write-run-env.sh" "$repo/dev/nic/load-run-env.sh" "$tree/dev/nic/"
cat >"$tree/dev/nic/nic-config.yaml" <<YAML
project_name: llm-ports-test
domain: ports.test
cluster:
  local:
    http_port: $http_port
    https_port: $https_port
repository:
  local: {}
YAML

stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
log="$work/calls"
stub "$tree/dev/nic/resolve-nic-tag.sh" "echo resolve-nic-tag NIC_VERSION=\${NIC_VERSION:-} >>'$log'; echo \"\${NIC_VERSION:-v0.19.0}\""
stub "$tree/dev/nic/install-nic.sh" "echo install-nic \"\$@\" >>'$log'; echo '$work/bin/nic'"
# The convergence wait after nic deploy (test-nebari-up-wait.sh covers it).
stub "$tree/dev/nic/wait-nic.sh" ":"
stub "$work/bin/nic" "echo nic \"\$@\" >>'$log'"
stub "$work/bin/kind" "printf '%s' \"\${KIND_CLUSTERS:-}\""

# up [ENV...]: run make nebari-up in the tree; output in $work/out, code in $rc.
up() {
  : >"$log"
  rm -f "$tree/dev/.nebari/run.env"
  env HOME="$work/home" PATH="$work/bin:$PATH" "$@" make -C "$tree/dev" --no-print-directory nebari-up >"$work/out" 2>&1
  rc=$?
}

# --- a listener on another address does not stop it
if [ "$(uname -s)" = Darwin ] && [[ "$(ifconfig lo0)" != *"inet 127.0.0.2 "* ]]; then
  echo "skip listener on 127.0.0.2 only: lo0 has no 127.0.0.2 (sudo ifconfig lo0 alias 127.0.0.2 adds it)"
elif listen 127.0.0.2 "$http_port" && listen 127.0.0.2 "$https_port"; then
  up
  check "listener on 127.0.0.2 only: exit 0" [ "$rc" -eq 0 ]
  check "listener on 127.0.0.2 only: nic deploy ran" grep -qx "nic deploy -f nic/nic-config.yaml" "$log"
else
  fail "could not listen on 127.0.0.2"
fi
stop_listeners

# --- the steps, in order, and the record
up
check "free ports: exit 0" [ "$rc" -eq 0 ]
check "steps in order: resolve, install, deploy" \
  [ "$(cut -d' ' -f1-2 "$log" | tr '\n' '|')" = "resolve-nic-tag NIC_VERSION=|install-nic v0.19.0|nic deploy|" ]
check "install-nic.sh gets the tag and a per-tag dir under dev/.nebari" grep -qx "install-nic v0.19.0 .nebari/nic/v0.19.0" "$log"
check "prints the resolved tag" grep -q "v0.19.0" "$work/out"
check "run.env written, override empty" grep -qx "NIC_VERSION_OVERRIDE=" "$tree/dev/.nebari/run.env"
check "run.env holds the config's project" grep -qx "NIC_PROJECT=llm-ports-test" "$tree/dev/.nebari/run.env"

up NIC_VERSION=v0.19.0
check "NIC_VERSION set: exit 0" [ "$rc" -eq 0 ]
check "NIC_VERSION set: resolve-nic-tag.sh sees it" grep -qx "resolve-nic-tag NIC_VERSION=v0.19.0" "$log"
check "NIC_VERSION set: override recorded" grep -qx "NIC_VERSION_OVERRIDE=v0.19.0" "$tree/dev/.nebari/run.env"

# --- the tracked pin dev/nic/nic-version.pin: a non-empty NIC_VERSION, else the pin
pin="$tree/dev/nic/nic-version.pin"
printf 'v0.18.0\n' >"$pin"
up
check "pin: exit 0" [ "$rc" -eq 0 ]
check "pin: resolve-nic-tag.sh gets it" grep -qx "resolve-nic-tag NIC_VERSION=v0.18.0" "$log"
check "pin: override recorded" grep -qx "NIC_VERSION_OVERRIDE=v0.18.0" "$tree/dev/.nebari/run.env"
up NIC_VERSION=v0.19.0
check "NIC_VERSION beats the pin: exit 0" [ "$rc" -eq 0 ]
check "NIC_VERSION beats the pin: resolve-nic-tag.sh sees it" grep -qx "resolve-nic-tag NIC_VERSION=v0.19.0" "$log"
check "NIC_VERSION beats the pin: override recorded" grep -qx "NIC_VERSION_OVERRIDE=v0.19.0" "$tree/dev/.nebari/run.env"
up NIC_VERSION=
check "empty NIC_VERSION does not hide the pin: exit 0" [ "$rc" -eq 0 ]
check "empty NIC_VERSION does not hide the pin: resolve-nic-tag.sh gets it" grep -qx "resolve-nic-tag NIC_VERSION=v0.18.0" "$log"
check "empty NIC_VERSION does not hide the pin: override recorded" grep -qx "NIC_VERSION_OVERRIDE=v0.18.0" "$tree/dev/.nebari/run.env"
rm -f "$pin"

# --- a listener on 127.0.0.1 stops it first, naming the port
for port in "$http_port" "$https_port"; do
  listen 127.0.0.1 "$port"
  up
  check "127.0.0.1:$port taken: refused" [ "$rc" -ne 0 ]
  check "127.0.0.1:$port taken: names it" grep -q "127.0.0.1:$port" "$work/out"
  check "127.0.0.1:$port taken: nothing else ran" [ ! -s "$log" ]
  check "127.0.0.1:$port taken: no run.env" [ ! -e "$tree/dev/.nebari/run.env" ]
  stop_listeners
done

# --- a re-run on the cluster that holds the ports is not stopped
listen 127.0.0.1 "$http_port"
up KIND_CLUSTERS=$'other\nllm-ports-test\n'
check "cluster exists, its port taken: exit 0" [ "$rc" -eq 0 ]
check "cluster exists: nic deploy ran" grep -qx "nic deploy -f nic/nic-config.yaml" "$log"
up KIND_CLUSTERS=$'llm-ports-test-2\n'
check "another cluster with a longer name does not count: refused" [ "$rc" -ne 0 ]
stop_listeners

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
