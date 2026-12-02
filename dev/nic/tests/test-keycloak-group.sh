#!/usr/bin/env bash
# Tests for dev/nic/keycloak-group.sh (installation.md 7.2, the Keycloak `llm`
# group step of `make nebari-pack`): every kubectl call names the context; the
# admin credentials go to the Keycloak pod on stdin, never in an argument; the
# group name is checked before anything runs; a failed exec fails the script.
#
#   bash dev/nic/tests/test-keycloak-group.sh
#
# kubectl is a stub on PATH; no cluster. The kcadm script that runs in the pod
# is exercised on the live NIC cluster (Task 33 report).
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
verb="$here/../keycloak-group.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

mkdir -p "$work/bin"
log="$work/calls"
USER_B64="$(printf 'kc-admin' | base64)"
PASS_B64="$(printf 's3cret-pass' | base64)"
stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
# One log line per call: newlines inside an argument (the in-pod script) are logged as \n.
stub "$work/bin/kubectl" "a=\"\$*\"; echo kubectl \"\${a//\$'\\n'/\\\\n}\" >>'$log'
case \"\$*\" in
  *'get secret keycloak-admin-credentials'*admin-username*) printf %s '$USER_B64' ;;
  *'get secret keycloak-admin-credentials'*admin-password*) printf %s '$PASS_B64' ;;
  *' exec '*) cat >'$work/stdin'; [ -n \"\${EXEC_FAIL:-}\" ] && exit 1; echo 'group llm: created' ;;
esac"

run() {
  : >"$log"
  rm -f "$work/stdin"
  env PATH="$work/bin:$PATH" "$@" >"$work/out" 2>&1
  rc=$?
}

run "$verb" kind-llm-pack-test llm
check "exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "every kubectl call names the context" bash -c "! grep -v -- '--context kind-llm-pack-test' '$log'"
check "execs in the keycloak namespace" grep -q -- "-n keycloak exec -i " "$log"
check "the password is in no argument" bash -c "! grep -q 's3cret-pass' '$log'"
check "the user and password go on stdin" bash -c "[ \"\$(sed -n 1p '$work/stdin')\" = kc-admin ] && [ \"\$(sed -n 2p '$work/stdin')\" = s3cret-pass ]"
check "realm nebari and the group are passed" grep -q -- "nebari llm\$" "$log"
# kcadm.sh 26.x needs a console to prompt and reads no password from a pipe;
# it takes KC_CLI_PASSWORD from its environment instead of --password, which
# would put the password in kcadm's argv inside the pod.
check "the in-pod script passes no --password to kcadm" bash -c "! grep -q -- '--password' '$log'"
check "the in-pod script hands kcadm the password in KC_CLI_PASSWORD" grep -q 'KC_CLI_PASSWORD="\$password"' "$log"
check "prints the result" grep -q "group llm: created" "$work/out"

run env EXEC_FAIL=1 "$verb" kind-llm-pack-test llm
check "failed exec: exit non-zero" [ "$rc" -ne 0 ]

run "$verb" kind-llm-pack-test 'llm; rm -rf /'
check "bad group name: refused" [ "$rc" -ne 0 ]
check "bad group name: no kubectl call" [ ! -s "$log" ]

run "$verb" kind-llm-pack-test
check "missing argument: usage exit 2" [ "$rc" -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
