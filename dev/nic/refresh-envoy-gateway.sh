#!/usr/bin/env bash
# Make a committed envoy-gateway overlay take effect on a NIC cluster
# (spec Q95, Q97, Q102; installation.md 5.1, 5.2 and 6.1 to 6.3).
#
#   dev/nic/refresh-envoy-gateway.sh <kube-context>
#
# Run after dev/nic/add-overlay.sh has committed the AI Gateway overlay. In
# this order:
#   1. sets argocd.argoproj.io/refresh=hard on NIC's Application envoy-gateway
#      (6.1), so Argo CD reads the commit while the verb waits, and prints the
#      Application's operation phase and retryCount (Design Risks row 37);
#   2. waits until the CRDs of installation.md 5.1 are Established;
#   3. waits until the rollout of deployment ai-gateway-controller in
#      envoy-ai-gateway-system has finished (5.2);
#   4. waits until the key envoy-gateway.yaml of ConfigMap envoy-gateway-config
#      in envoy-gateway-system holds the extensionManager service of
#      examples/envoy-gateway-overlay.yaml (6.3);
#   5. only then restarts deployment envoy-gateway in envoy-gateway-system and
#      waits for its rollout (6.2).
# The controller reads its configuration only when it starts, and NIC's
# gateway-helm v1.9.1 puts no checksum of it on the pod template, so nothing
# else rolls it. The restart is issued on every run, also when every wait
# returns at once (Q97). A CRD or Deployment that does not exist yet is waited
# for.
#
# Each wait is bounded by REFRESH_TIMEOUT seconds (default 300: the spec's
# floor is 3 minutes plus one sync, because NIC v0.19.0 retries a failed sync
# with a backoff capped at 3 minutes, Q102), polling every REFRESH_INTERVAL
# seconds (default 5). A timeout exits 1 naming what was waited for, with no
# restart. Every kubectl call names <kube-context>. Prints each wait's
# duration.
set -euo pipefail

me="refresh-envoy-gateway.sh"
if [ "$#" -ne 1 ]; then
  echo "usage: $me <kube-context>" >&2
  exit 2
fi
context="$1"
[ -n "$context" ] || { echo "$me: the kube context is empty" >&2; exit 1; }
timeout="${REFRESH_TIMEOUT:-300}" interval="${REFRESH_INTERVAL:-5}"
[[ "$timeout" =~ ^[0-9]+$ ]] || { echo "$me: REFRESH_TIMEOUT [$timeout] is not a whole number of seconds" >&2; exit 1; }
[[ "$interval" =~ ^[0-9]+(\.[0-9]+)?$ ]] || { echo "$me: REFRESH_INTERVAL [$interval] is not a number of seconds" >&2; exit 1; }
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
overlay="$(cd "$here/../.." && pwd)/examples/envoy-gateway-overlay.yaml"
want=$(yq '.config.envoyGateway.extensionManager.service.fqdn | .hostname + ":" + (.port | tostring)' "$overlay")

# installation.md 5.1: the aigateway.envoyproxy.io CRDs it lists, and the GIE
# InferencePool CRD.
crds=(
  aigatewayroutes.aigateway.envoyproxy.io
  aiservicebackends.aigateway.envoyproxy.io
  backendsecuritypolicies.aigateway.envoyproxy.io
  gatewayconfigs.aigateway.envoyproxy.io
  mcproutes.aigateway.envoyproxy.io
  quotapolicies.aigateway.envoyproxy.io
  inferencepools.inference.networking.k8s.io
)

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
k() { kubectl --context "$context" "$@"; }
err() { tail -n 1 "$work/err" 2>/dev/null; }

detail=""
wait_for() { # wait_for <what> <check>: <check> returns 0 when ready, sets $detail
  local what="$1" check="$2" start=$SECONDS
  echo "$me: waiting for $what"
  until "$check"; do
    if [ $((SECONDS - start)) -ge "$timeout" ]; then
      echo "$me: timed out after ${timeout}s waiting for $what: $detail; envoy-gateway not restarted" >&2
      exit 1
    fi
    sleep "$interval"
  done
  echo "$me: ready after $((SECONDS - start))s: $what"
}

crds_established() {
  local c s pending=()
  for c in "${crds[@]}"; do
    if ! s=$(k get crd "$c" -o json 2>"$work/err" |
      jq -r '[.status.conditions[]? | select(.type == "Established") | .status][0] // "absent"'); then
      pending+=("$c (not found or unreadable: $(err))")
    elif [ "$s" != True ]; then
      pending+=("$c (Established=$s)")
    fi
  done
  detail="not Established: ${pending[*]:-}"
  [ "${#pending[@]}" -eq 0 ]
}

# The rollout rule of `kubectl rollout status` for a Deployment.
controller_rolled_out() {
  local j
  j=$(k -n envoy-ai-gateway-system get deployment ai-gateway-controller -o json 2>"$work/err") ||
    { detail="not found or unreadable: $(err)"; return 1; }
  detail=$(jq -r '(.spec.replicas // 1) as $want | (.status // {}) as $s
    | if ($s.observedGeneration // 0) < .metadata.generation then "generation \(.metadata.generation) not observed yet"
      elif ($s.updatedReplicas // 0) < $want then "\($s.updatedReplicas // 0) of \($want) replicas updated"
      elif ($s.replicas // 0) > ($s.updatedReplicas // 0) then "old replicas still terminating"
      elif ($s.availableReplicas // 0) < ($s.updatedReplicas // 0) then "\($s.availableReplicas // 0) of \($s.updatedReplicas) updated replicas available"
      else "rolled out" end' <<<"$j")
  [ "$detail" = "rolled out" ]
}

config_has_extension() {
  local j got
  j=$(k -n envoy-gateway-system get configmap envoy-gateway-config -o json 2>"$work/err") ||
    { detail="not found or unreadable: $(err)"; return 1; }
  got=$(jq -r '.data["envoy-gateway.yaml"] // ""' <<<"$j" |
    yq '.extensionManager.service.fqdn | select(. != null) | .hostname + ":" + (.port | tostring)' 2>/dev/null) || got=""
  detail="extensionManager service is [${got:-none}], want [$want]"
  [ "$got" = "$want" ]
}

echo "$me: context $context, timeout ${timeout}s per wait"
k -n argocd annotate application envoy-gateway argocd.argoproj.io/refresh=hard --overwrite
k -n argocd get application envoy-gateway -o json | jq -r --arg me "$me" '"\($me): Application envoy-gateway at the start: sync=\(.status.sync.status // "unknown") health=\(.status.health.status // "unknown") operationState.phase=\(.status.operationState.phase // "none") retryCount=\(.status.operationState.retryCount // 0)"'

wait_for "the AI Gateway and InferencePool CRDs to be Established" crds_established
wait_for "the rollout of envoy-ai-gateway-system/ai-gateway-controller" controller_rolled_out
wait_for "envoy-gateway-system/envoy-gateway-config to hold the AI Gateway extensionManager ($want)" config_has_extension

k -n envoy-gateway-system rollout restart deployment/envoy-gateway
start=$SECONDS
k -n envoy-gateway-system rollout status deployment/envoy-gateway --timeout="${timeout}s" ||
  { echo "$me: the rollout of envoy-gateway-system/envoy-gateway did not finish within ${timeout}s" >&2; exit 1; }
echo "$me: restarted envoy-gateway-system/envoy-gateway, rolled out after $((SECONDS - start))s"
