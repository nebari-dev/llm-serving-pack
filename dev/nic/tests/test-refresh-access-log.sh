#!/usr/bin/env bash
# Tests for dev/nic/refresh-access-log.sh (spec Test approach row "Access log
# takes effect"; Q42, Q97, Q102): the hard-refresh annotation on Application
# gateway-config comes before the wait; an EnvoyProxy that never holds the
# entry ends in a non-zero exit; no restart is issued; the entry is found by
# the identity add-access-log.sh writes.
#
#   bash dev/nic/tests/test-refresh-access-log.sh
#
# The live object the stub kubectl serves is made by running the real
# add-access-log.sh on a temp GitOps repo, so the wait is checked against what
# that verb writes. Needs bash, git, jq and yq; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
nic="$(cd "$here/.." && pwd)"
verb="$nic/refresh-access-log.sh"
add_access_log="$nic/add-access-log.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

svc=nebari-llm-serving-usage-collector
ns=nebari-llm-serving-system
never=1000000

# NIC's EnvoyProxy without the entry, then with it as add-access-log.sh writes
# it (for this collector and for another one).
repo="$work/gitops"
mkdir -p "$repo/manifests/networking"
git -C "$repo" init -q -b main
git -C "$repo" config user.name test
git -C "$repo" config user.email test@example.test
cat >"$repo/manifests/networking/envoyproxy.yaml" <<'YAML'
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata:
  name: nebari-proxy-config
  namespace: envoy-gateway-system
spec:
  provider:
    type: Kubernetes
    kubernetes:
      envoyService:
        name: nebari-gateway
        type: NodePort
YAML
git -C "$repo" add -A
git -C "$repo" -c commit.gpgsign=false commit -q -m bootstrap
yq -o json "$repo/manifests/networking/envoyproxy.yaml" >"$work/live-without.json"
"$add_access_log" "$repo" "$svc" "$ns" >/dev/null 2>&1 || { echo "add-access-log.sh failed; cannot build the fixture" >&2; exit 1; }
yq -o json "$repo/manifests/networking/envoyproxy.yaml" >"$work/live-with.json"
git -C "$repo" checkout -q HEAD~1 -- manifests/networking/envoyproxy.yaml
"$add_access_log" "$repo" other-collector other-ns >/dev/null 2>&1 || { echo "add-access-log.sh failed; cannot build the fixture" >&2; exit 1; }
yq -o json "$repo/manifests/networking/envoyproxy.yaml" >"$work/live-other.json"

calls="$work/calls"
mkdir -p "$work/bin"
cat >"$work/bin/kubectl" <<'STUB'
#!/usr/bin/env bash
# Stub kubectl for test-refresh-access-log.sh. State lives in $STUB_DIR.
set -uo pipefail
d="$STUB_DIR"
echo "$*" >>"$d/calls"
. "$d/config"
case " $* " in
  *" annotate application gateway-config "*)
    echo "application.argoproj.io/gateway-config annotated"; exit 0 ;;
  *" get application gateway-config "*)
    echo '{"status":{"sync":{"status":"OutOfSync"},"health":{"status":"Healthy"},"operationState":{"phase":"Succeeded","retryCount":0}}}'
    exit 0 ;;
  *" get envoyproxy nebari-proxy-config "*)
    n=0; [ -f "$d/count" ] && n=$(cat "$d/count"); echo $((n + 1)) >"$d/count"
    if [ "$n" -lt "$PENDING" ]; then cat "$d/live-without.json"; else cat "$d/$AFTER"; fi
    exit 0 ;;
esac
echo "stub kubectl: unexpected call: $*" >&2
exit 1
STUB
chmod +x "$work/bin/kubectl"

run() { # run PENDING AFTER-FILE [SVC NS]
  rm -f "$work/count"; : >"$calls"
  printf 'PENDING=%s\nAFTER=%s\n' "$1" "$2" >"$work/config"
  STUB_DIR="$work" PATH="$work/bin:$PATH" REFRESH_TIMEOUT="${TIMEOUT:-2}" REFRESH_INTERVAL=0.05 \
    "$verb" kind-test "${3:-$svc}" "${4:-$ns}" >"$work/out" 2>&1
  rc=$?
}
first_line() { grep -n -m1 -- "$1" "$calls" | cut -d: -f1; }
no_restart() { ! grep -q -e "rollout" -e "delete" -e "restart" "$calls"; }

# --- the entry is live on the first read
run 0 live-with.json
check "live at once: exit 0" [ "$rc" -eq 0 ]
check "the first call is the hard-refresh annotation on Application gateway-config in argocd" \
  bash -c "head -n1 '$calls' | grep -q -- '-n argocd annotate application gateway-config argocd.argoproj.io/refresh=hard'"
check "the EnvoyProxy read is nebari-proxy-config in envoy-gateway-system" \
  grep -q -- "-n envoy-gateway-system get envoyproxy nebari-proxy-config" "$calls"
check "the annotation comes before the first EnvoyProxy read" \
  [ "$(first_line 'annotate application gateway-config')" -lt "$(first_line 'get envoyproxy')" ]
check "live at once: no restart" no_restart
check "every kubectl call names the context" bash -c "[ -s '$calls' ] && ! grep -v -q -- '--context kind-test' '$calls'"
check "prints the wait's duration" grep -q " after [0-9]*s" "$work/out"

# --- the entry arrives after a few reads
run 4 live-with.json
check "late: exit 0" [ "$rc" -eq 0 ]
check "late: read until the entry is there" [ "$(grep -c 'get envoyproxy' "$calls")" -ge 5 ]
check "late: no restart" no_restart

# --- never: non-zero, names what it waited for, no restart
run "$never" live-with.json
check "never: non-zero" [ "$rc" -ne 0 ]
check "never: names nebari-proxy-config and the collector" \
  bash -c "grep -q 'envoy-gateway-system/nebari-proxy-config' '$work/out' && grep -q '$svc' '$work/out'"
check "never: no restart" no_restart

# --- an entry of another identity does not count
run 0 live-other.json
check "another collector's entry only: non-zero" [ "$rc" -ne 0 ]
run 0 live-other.json other-collector other-ns
check "the same file, asked for that collector: exit 0" [ "$rc" -eq 0 ]

# --- the default timeout has the spec's floor (Q102)
rm -f "$work/count"; : >"$calls"
printf 'PENDING=0\nAFTER=live-with.json\n' >"$work/config"
STUB_DIR="$work" PATH="$work/bin:$PATH" REFRESH_INTERVAL=0.05 "$verb" kind-test "$svc" "$ns" >"$work/out" 2>&1
check "default timeout: exit 0" [ "$?" -eq 0 ]
default_timeout=$(sed -n 's/.*timeout \([0-9][0-9]*\)s.*/\1/p' "$work/out" | head -n1)
check "default timeout is printed and at least 240s" [ "${default_timeout:-0}" -ge 240 ]

# --- refusals: no kubectl call
: >"$calls"
STUB_DIR="$work" PATH="$work/bin:$PATH" "$verb" "" "$svc" "$ns" >/dev/null 2>&1
check "empty context: refused" [ "$?" -ne 0 ]
STUB_DIR="$work" PATH="$work/bin:$PATH" "$verb" kind-test "" "$ns" >/dev/null 2>&1
check "empty service: refused" [ "$?" -ne 0 ]
STUB_DIR="$work" PATH="$work/bin:$PATH" "$verb" kind-test "$svc" "Bad_NS" >/dev/null 2>&1
check "invalid namespace: refused" [ "$?" -ne 0 ]
check "refusals: no kubectl call" [ ! -s "$calls" ]
STUB_DIR="$work" PATH="$work/bin:$PATH" "$verb" kind-test "$svc" >/dev/null 2>&1
check "two arguments: usage error (exit 2)" [ "$?" -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
