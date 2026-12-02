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
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

mkdir -p "$work/bin"
log="$work/calls"
USER_B64="$(printf 'kc-admin' | base64)"
PASS_B64="$(printf 's3cret-pass' | base64)"
stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
# The StatefulSet keycloak/keycloak-keycloakx as the API returns it. STS_MODE:
# ready (default), late (NotFound for the first STS_AFTER gets, then ready),
# missing (always NotFound), notready (present, no ready replica). The Secret:
# NotFound for the first SECRET_AFTER gets (default 0).
cat >"$work/sts-ready.json" <<'JSON'
{"metadata": {"generation": 1}, "spec": {"replicas": 1, "updateStrategy": {"type": "RollingUpdate"}},
 "status": {"observedGeneration": 1, "replicas": 1, "readyReplicas": 1, "updatedReplicas": 1,
            "currentRevision": "keycloak-keycloakx-abc", "updateRevision": "keycloak-keycloakx-abc"}}
JSON
cat >"$work/sts-notready.json" <<'JSON'
{"metadata": {"generation": 1}, "spec": {"replicas": 1, "updateStrategy": {"type": "RollingUpdate"}},
 "status": {"observedGeneration": 1, "replicas": 1, "readyReplicas": 0, "updatedReplicas": 1,
            "currentRevision": "keycloak-keycloakx-abc", "updateRevision": "keycloak-keycloakx-abc"}}
JSON
printf '{"data": {"admin-username": "%s", "admin-password": "%s"}}' "$USER_B64" "$PASS_B64" >"$work/secret.json"
# One log line per call: newlines inside an argument (the in-pod script) are logged as \n.
cat >"$work/bin/kubectl" <<STUB
#!/usr/bin/env bash
a="\$*"; echo "kubectl \${a//\$'\n'/\\\\n}" >>'$log'
count() { local n; n=\$(cat "$work/\$1" 2>/dev/null || echo 0); n=\$((n + 1)); echo "\$n" >"$work/\$1"; echo "\$n"; }
case "\$*" in
  *'get statefulset keycloak-keycloakx'*)
    n=\$(count sts-count)
    case "\${STS_MODE:-ready}" in
      ready) cat '$work/sts-ready.json' ;;
      notready) cat '$work/sts-notready.json' ;;
      missing) echo 'Error from server (NotFound): statefulsets.apps "keycloak-keycloakx" not found' >&2; exit 1 ;;
      late) if [ "\$n" -le "\${STS_AFTER:-2}" ]; then echo 'Error from server (NotFound): statefulsets.apps "keycloak-keycloakx" not found' >&2; exit 1; fi
            cat '$work/sts-ready.json' ;;
    esac ;;
  *'get secret keycloak-admin-credentials'*)
    n=\$(count secret-count)
    if [ "\$n" -le "\${SECRET_AFTER:-0}" ]; then echo 'Error from server (NotFound): secrets "keycloak-admin-credentials" not found' >&2; exit 1; fi
    cat '$work/secret.json' ;;
  *' exec '*) cat >'$work/stdin'; [ -n "\${EXEC_FAIL:-}" ] && exit 1; echo 'group llm: created' ;;
esac
STUB
chmod +x "$work/bin/kubectl"

run() {
  : >"$log"
  rm -f "$work/stdin" "$work/sts-count" "$work/secret-count"
  env PATH="$work/bin:$PATH" KEYCLOAK_INTERVAL=0.1 "$@" >"$work/out" 2>&1
  rc=$?
}

run "$verb" kind-llm-pack-test llm
check "exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "every kubectl call names the context" bash -c "! grep -v -- '--context kind-llm-pack-test' '$log'"
check "execs in the keycloak namespace" grep -q -- "-n keycloak exec -i " "$log"
check "the password is in no argument" bash -c "! grep -q 's3cret-pass' '$log'"
check "the user and password go on stdin" bash -c "[ \"\$(sed -n 1p '$work/stdin')\" = kc-admin ] && [ \"\$(sed -n 2p '$work/stdin')\" = s3cret-pass ]"
check "realm nebari and the group are passed" grep -q -- "nebari llm\$" "$log"
check "prints the result" grep -q "group llm: created" "$work/out"

execs() { grep -c -- ' exec ' "$log"; }
last_call_is_exec() { tail -n1 "$log" | grep -q -- ' exec '; }

# --- already ready: no delay, one exec
check "ready: the StatefulSet read once" eq "$(grep -c 'get statefulset keycloak-keycloakx' "$log")" 1
check "ready: exec once" eq "$(execs)" 1
check "ready: prints ready after 0s" grep -q "ready after 0s: .*keycloak/keycloak-keycloakx" "$work/out"

# --- the StatefulSet is NotFound at first, then ready: waited for, then one exec
start=$SECONDS
run env STS_MODE=late STS_AFTER=3 "$verb" kind-llm-pack-test llm
check "late: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "late: polled until ready (4 reads)" eq "$(grep -c 'get statefulset keycloak-keycloakx' "$log")" 4
check "late: exec once" eq "$(execs)" 1
check "late: exec after the last StatefulSet read" bash -c "[ \$(grep -n 'get statefulset' '$log' | tail -n1 | cut -d: -f1) -lt \$(grep -n ' exec ' '$log' | cut -d: -f1) ]"
check "late: every kubectl call names the context" bash -c "! grep -v -- '--context kind-llm-pack-test' '$log'"
check "late: prints ready after" grep -q "ready after [0-9]*s: .*keycloak/keycloak-keycloakx" "$work/out"
check "late: the result printed" last_call_is_exec

# --- never there: exit 1 naming what it waited for and what it saw, no exec
run env STS_MODE=missing KEYCLOAK_TIMEOUT=1 "$verb" kind-llm-pack-test llm
check "missing: exit 1" [ "$rc" -eq 1 ]
check "missing: names the StatefulSet" grep -q "keycloak/keycloak-keycloakx" "$work/out"
check "missing: says what it last saw" grep -q "NotFound" "$work/out"
check "missing: names the timeout" grep -q "timed out after 1s" "$work/out"
check "missing: no exec" eq "$(execs)" 0
check "missing: Secret not read" bash -c "! grep -q 'get secret' '$log'"

# --- present but no ready replica: exit 1 saying so, no exec
run env STS_MODE=notready KEYCLOAK_TIMEOUT=1 "$verb" kind-llm-pack-test llm
check "not ready: exit 1" [ "$rc" -eq 1 ]
check "not ready: says 0 of 1 ready" grep -q "0 of 1" "$work/out"
check "not ready: no exec" eq "$(execs)" 0

# --- the Secret appears after the StatefulSet: waited for, then one exec
run env SECRET_AFTER=2 "$verb" kind-llm-pack-test llm
check "late Secret: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "late Secret: polled (3 reads)" eq "$(grep -c 'get secret keycloak-admin-credentials' "$log")" 3
check "late Secret: exec once" eq "$(execs)" 1
check "late Secret: password still on stdin" bash -c "[ \"\$(sed -n 2p '$work/stdin')\" = s3cret-pass ]"

run env SECRET_AFTER=1000 KEYCLOAK_TIMEOUT=1 "$verb" kind-llm-pack-test llm
check "Secret never there: exit 1" [ "$rc" -eq 1 ]
check "Secret never there: names it" grep -q "keycloak/keycloak-admin-credentials" "$work/out"
check "Secret never there: no exec" eq "$(execs)" 0

run env KEYCLOAK_TIMEOUT=soon "$verb" kind-llm-pack-test llm
check "bad KEYCLOAK_TIMEOUT: refused" [ "$rc" -ne 0 ]
check "bad KEYCLOAK_TIMEOUT: no exec" eq "$(execs)" 0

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
