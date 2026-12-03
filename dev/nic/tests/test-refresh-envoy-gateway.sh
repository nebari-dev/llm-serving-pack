#!/usr/bin/env bash
# Tests for dev/nic/refresh-envoy-gateway.sh (spec Test approach row "Envoy
# Gateway overlay takes effect"; Q95, Q97, Q102): the order of the calls is
# the hard-refresh annotation on Application envoy-gateway, then the CRDs
# Established, then the ai-gateway-controller rollout, then
# envoy-gateway-config holding the AI Gateway extensionManager, and the restart
# of deployment/envoy-gateway with a rollout wait only after all three; each
# never-ready case exits non-zero with no restart and names what it waited
# for; a CRD or Deployment not found at first is waited for; everything ready
# on the first call still issues the restart.
#
#   bash dev/nic/tests/test-refresh-envoy-gateway.sh
#
# A stub kubectl on PATH records every call and answers from counters: each
# object is NotFound for its first <missing> reads, not ready for the next
# <pending>, then ready. Needs bash, jq and yq; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
nic="$(cd "$here/.." && pwd)"
verb="$nic/refresh-envoy-gateway.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

never=1000000
calls="$work/calls"
mkdir -p "$work/bin"
cat >"$work/bin/kubectl" <<'STUB'
#!/usr/bin/env bash
# Stub kubectl for test-refresh-envoy-gateway.sh. State lives in $STUB_DIR.
set -uo pipefail
d="$STUB_DIR"
echo "$*" >>"$d/calls"
# shellcheck disable=SC1091
. "$d/config"
tick() { # tick KEY: print how many reads of KEY came before this one
  local f="$d/count.$1" n=0
  [ -f "$f" ] && n=$(cat "$f")
  echo $((n + 1)) >"$f"
  echo "$n"
}
state() { # state KEY MISSING PENDING -> notfound | pending | ready
  local n; n=$(tick "$1")
  if [ "$n" -lt "$2" ]; then echo notfound
  elif [ "$n" -lt $(($2 + $3)) ]; then echo pending
  else echo ready; fi
}
args=" $* "
case "$args" in
  *" annotate application envoy-gateway "*)
    echo "application.argoproj.io/envoy-gateway annotated"; exit 0 ;;
  *" get application envoy-gateway "*)
    echo '{"status":{"sync":{"status":"Synced"},"health":{"status":"Healthy"},"operationState":{"phase":"Succeeded","retryCount":0}}}'
    exit 0 ;;
  *" get crd "*)
    name=""
    set -- $args
    while [ "$#" -gt 0 ]; do [ "$1" = crd ] && { name="$2"; break; }; shift; done
    case "$(state "crd.$name" "$CRD_MISSING" "$CRD_PENDING")" in
      notfound) echo "Error from server (NotFound): customresourcedefinitions.apiextensions.k8s.io \"$name\" not found" >&2; exit 1 ;;
      pending) s=False ;;
      ready) s=True ;;
    esac
    jq -n --arg n "$name" --arg s "$s" '{metadata: {name: $n}, status: {conditions: [{type: "NamesAccepted", status: "True"}, {type: "Established", status: $s}]}}'
    exit 0 ;;
  *" get deployment ai-gateway-controller "*)
    case "$(state dep "$DEP_MISSING" "$DEP_PENDING")" in
      notfound) echo 'Error from server (NotFound): deployments.apps "ai-gateway-controller" not found' >&2; exit 1 ;;
      pending) echo '{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"observedGeneration":2,"replicas":1,"updatedReplicas":1,"availableReplicas":0}}' ;;
      ready) echo '{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"observedGeneration":2,"replicas":1,"updatedReplicas":1,"readyReplicas":1,"availableReplicas":1}}' ;;
    esac
    exit 0 ;;
  *" get configmap envoy-gateway-config "*)
    case "$(state cm 0 "$CM_PENDING")" in
      pending) cfg="$CM_BEFORE" ;;
      *) cfg="$CM_AFTER" ;;
    esac
    jq -n --arg c "$cfg" '{data: {"envoy-gateway.yaml": $c}}'
    exit 0 ;;
  *" rollout restart deployment/envoy-gateway "*)
    echo "deployment.apps/envoy-gateway restarted"; exit 0 ;;
  *" rollout status deployment/envoy-gateway "*)
    [ "${RESTART_ROLLOUT_FAILS:-0}" = 1 ] && { echo "error: timed out waiting for the condition" >&2; exit 1; }
    echo 'deployment "envoy-gateway" successfully rolled out'; exit 0 ;;
esac
echo "stub kubectl: unexpected call: $*" >&2
exit 1
STUB
chmod +x "$work/bin/kubectl"

cm_without='apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyGateway
gateway:
  controllerName: gateway.envoyproxy.io/gatewayclass-controller'
cm_with="$cm_without
extensionManager:
  service:
    fqdn:
      hostname: ai-gateway-controller.envoy-ai-gateway-system.svc.cluster.local
      port: 1063"
cm_wrong_host="${cm_with/ai-gateway-controller.envoy-ai-gateway-system/somebody-else.default}"

write_config() { # write_config [KEY=VALUE...]: fresh stub state and config
  rm -f "$work"/count.* "$calls"
  : >"$calls"
  {
    echo "CRD_MISSING=0 CRD_PENDING=0 DEP_MISSING=0 DEP_PENDING=0 CM_PENDING=0"
    printf 'CM_BEFORE=%q\n' "$cm_without"
    printf 'CM_AFTER=%q\n' "$cm_with"
    for kv in "$@"; do printf '%s=%q\n' "${kv%%=*}" "${kv#*=}"; done
  } >"$work/config"
}
run() { # run [KEY=VALUE...]: the verb on kind-test against a fresh stub
  write_config "$@"
  STUB_DIR="$work" PATH="$work/bin:$PATH" REFRESH_TIMEOUT="${TIMEOUT:-2}" REFRESH_INTERVAL=0.05 \
    "$verb" kind-test >"$work/out" 2>&1
  rc=$?
}
first_line() { grep -n -m1 -- "$1" "$calls" | cut -d: -f1; }
last_line() { grep -n -- "$1" "$calls" | tail -n1 | cut -d: -f1; }
before() { # before A B: every A-call precedes every B-call
  local la fb
  la=$(last_line "$1"); fb=$(first_line "$2")
  [ -n "$la" ] && [ -n "$fb" ] && [ "$la" -lt "$fb" ] || {
    echo "     last [$1] at ${la:-none}, first [$2] at ${fb:-none}" >&2; return 1; }
}
no_restart() { ! grep -q "rollout restart" "$calls"; }

want_crds="aigatewayroutes.aigateway.envoyproxy.io aiservicebackends.aigateway.envoyproxy.io backendsecuritypolicies.aigateway.envoyproxy.io gatewayconfigs.aigateway.envoyproxy.io inferencepools.inference.networking.k8s.io mcproutes.aigateway.envoyproxy.io quotapolicies.aigateway.envoyproxy.io"

# --- everything ready on the first call: the restart is still issued (Q97)
run
check "all ready: exit 0" [ "$rc" -eq 0 ]
check "all ready: the first call is the hard-refresh annotation on Application envoy-gateway in argocd" \
  bash -c "head -n1 '$calls' | grep -q -- '-n argocd annotate application envoy-gateway argocd.argoproj.io/refresh=hard'"
check "all ready: the CRDs read are the installation.md 4.2 list" \
  eq "$(grep ' get crd ' "$calls" | sed 's/.* get crd \([^ ]*\).*/\1/' | sort -u | tr '\n' ' ' | sed 's/ $//')" "$want_crds"
check "order: annotation before the CRDs" before "annotate application envoy-gateway" " get crd "
check "order: CRDs before the controller rollout" before " get crd " "get deployment ai-gateway-controller"
check "order: controller rollout before the ConfigMap" before "get deployment ai-gateway-controller" "get configmap envoy-gateway-config"
check "order: ConfigMap before the restart" before "get configmap envoy-gateway-config" "rollout restart deployment/envoy-gateway"
check "order: restart before the rollout wait" before "rollout restart deployment/envoy-gateway" "rollout status deployment/envoy-gateway"
check "the restart and its wait are in envoy-gateway-system" \
  eq "$(grep -c -- '-n envoy-gateway-system rollout' "$calls")" "2"
check "the controller is read in envoy-ai-gateway-system" grep -q -- "-n envoy-ai-gateway-system get deployment ai-gateway-controller" "$calls"
check "the ConfigMap is read in envoy-gateway-system" grep -q -- "-n envoy-gateway-system get configmap envoy-gateway-config" "$calls"
check "exactly one restart" eq "$(grep -c 'rollout restart' "$calls")" "1"
check "every kubectl call names the context" bash -c "[ -s '$calls' ] && ! grep -v -q -- '--context kind-test' '$calls'"
check "prints the envoy-gateway Application's operation phase and retryCount" grep -q "retryCount=0" "$work/out"
check "prints each wait's duration" [ "$(grep -c " after [0-9]*s" "$work/out")" -ge 4 ]

# --- not found at first, then not ready, then ready: waited for
# The default 2 s budget is too short here: the stub needs several polls per
# wait, and under load (parallel test runs) the CRD wait ran out first.
TIMEOUT=30 run CRD_MISSING=2 CRD_PENDING=2 DEP_MISSING=2 DEP_PENDING=2 CM_PENDING=3
check "late: exit 0" [ "$rc" -eq 0 ]
check "late: CRDs read again until Established" [ "$(grep -c ' get crd inferencepools' "$calls")" -ge 5 ]
check "late: controller read again until rolled out" [ "$(grep -c 'get deployment ai-gateway-controller' "$calls")" -ge 5 ]
check "late: ConfigMap read again until it holds the extension" [ "$(grep -c 'get configmap envoy-gateway-config' "$calls")" -ge 4 ]
check "late: restart issued once, after all three" eq "$(grep -c 'rollout restart' "$calls")" "1"
check "late: order kept" before "get configmap envoy-gateway-config" "rollout restart deployment/envoy-gateway"

# --- never ready: non-zero, no restart, names what it waited for
run CRD_MISSING=$never
check "CRDs never created: non-zero" [ "$rc" -ne 0 ]
check "CRDs never created: no restart" no_restart
check "CRDs never created: no later gate read" bash -c "! grep -q -e 'get deployment' -e 'get configmap' '$calls'"
check "CRDs never created: names the CRDs and Established" \
  bash -c "grep -q 'inferencepools.inference.networking.k8s.io' '$work/out' && grep -q 'Established' '$work/out'"
run CRD_PENDING=$never
check "CRDs never Established: non-zero" [ "$rc" -ne 0 ]
check "CRDs never Established: no restart" no_restart
check "CRDs never Established: names a CRD" grep -q 'aigatewayroutes.aigateway.envoyproxy.io' "$work/out"

run DEP_MISSING=$never
check "controller never created: non-zero" [ "$rc" -ne 0 ]
check "controller never created: no restart" no_restart
check "controller never created: names it" grep -q 'ai-gateway-controller' "$work/out"
run DEP_PENDING=$never
check "controller never rolled out: non-zero" [ "$rc" -ne 0 ]
check "controller never rolled out: no restart" no_restart
check "controller never rolled out: no ConfigMap read" bash -c "! grep -q 'get configmap' '$calls'"
check "controller never rolled out: names it" grep -q 'envoy-ai-gateway-system/ai-gateway-controller' "$work/out"

run CM_PENDING=$never
check "ConfigMap never holds the extension: non-zero" [ "$rc" -ne 0 ]
check "ConfigMap never holds the extension: no restart" no_restart
check "ConfigMap never holds the extension: names it" \
  bash -c "grep -q 'envoy-gateway-config' '$work/out' && grep -q 'extensionManager' '$work/out'"
run CM_PENDING=$never CM_BEFORE="$cm_wrong_host"
check "ConfigMap naming another extension host: non-zero" [ "$rc" -ne 0 ]
check "ConfigMap naming another extension host: no restart" no_restart

run RESTART_ROLLOUT_FAILS=1
check "restart rollout never finishes: non-zero" [ "$rc" -ne 0 ]
check "restart rollout never finishes: names deployment/envoy-gateway" grep -q 'envoy-gateway-system/envoy-gateway' "$work/out"

# --- the default timeout has the spec's floor: 3 minutes plus one sync (Q102)
write_config
STUB_DIR="$work" PATH="$work/bin:$PATH" REFRESH_INTERVAL=0.05 "$verb" kind-test >"$work/out" 2>&1
check "default timeout: exit 0 when all ready" [ "$?" -eq 0 ]
default_timeout=$(sed -n 's/.*timeout \([0-9][0-9]*\)s per wait.*/\1/p' "$work/out" | head -n1)
check "default timeout is printed and at least 240s" [ "${default_timeout:-0}" -ge 240 ]

# --- refusals: no kubectl call
: >"$calls"
STUB_DIR="$work" PATH="$work/bin:$PATH" "$verb" "" >"$work/out" 2>&1
check "empty context: refused" [ "$?" -ne 0 ]
STUB_DIR="$work" PATH="$work/bin:$PATH" REFRESH_TIMEOUT=abc "$verb" kind-test >"$work/out" 2>&1
check "non-numeric timeout: refused" [ "$?" -ne 0 ]
check "refusals: no kubectl call" [ ! -s "$calls" ]
STUB_DIR="$work" PATH="$work/bin:$PATH" "$verb" >/dev/null 2>&1
check "no argument: usage error (exit 2)" [ "$?" -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
