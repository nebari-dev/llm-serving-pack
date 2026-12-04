#!/usr/bin/env bash
# Make a committed access-log entry take effect on a NIC cluster (spec Q42,
# Q97, Q102).
#
#   dev/nic/refresh-access-log.sh <kube-context> <collector-svc> <collector-ns>
#
# Run after dev/nic/add-access-log.sh, whether or not it made a commit. Sets
# argocd.argoproj.io/refresh=hard on NIC's Application gateway-config (it syncs
# manifests/networking, where envoyproxy.yaml lives, with automated sync and
# self-heal), prints the Application's state, then waits until the live
# EnvoyProxy nebari-proxy-config in envoy-gateway-system holds this
# collector's entry. The entry is found by the identity add-access-log.sh
# writes: a spec.telemetry.accessLog.settings entry with an OpenTelemetry sink
# whose backendRefs list name <collector-svc> and namespace <collector-ns>
# (docs/architecture/contracts.md, NIC's EnvoyProxy `nebari-proxy-config`).
# Nothing is restarted: Envoy Gateway applies a changed EnvoyProxy to the
# running proxies.
#
# The wait is bounded by REFRESH_TIMEOUT seconds (default 300: the spec's floor
# is 3 minutes plus one sync, because NIC v0.19.0 retries a failed sync with a
# backoff capped at 3 minutes, Q102), polling every REFRESH_INTERVAL seconds
# (default 5). A timeout exits 1 naming the EnvoyProxy and the collector.
# Every kubectl call names <kube-context>.
set -euo pipefail

me="refresh-access-log.sh"
if [ "$#" -ne 3 ]; then
  echo "usage: $me <kube-context> <collector-svc> <collector-ns>" >&2
  exit 2
fi
context="$1" svc="$2" ns="$3"
[ -n "$context" ] || { echo "$me: the kube context is empty" >&2; exit 1; }
dns_label='^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'
[[ "$svc" =~ $dns_label ]] || { echo "$me: collector service [$svc] is not a DNS label" >&2; exit 1; }
[[ "$ns" =~ $dns_label ]] || { echo "$me: collector namespace [$ns] is not a DNS label" >&2; exit 1; }
timeout="${REFRESH_TIMEOUT:-300}" interval="${REFRESH_INTERVAL:-5}"
[[ "$timeout" =~ ^[0-9]+$ ]] || { echo "$me: REFRESH_TIMEOUT [$timeout] is not a whole number of seconds" >&2; exit 1; }
[[ "$interval" =~ ^[0-9]+(\.[0-9]+)?$ ]] || { echo "$me: REFRESH_INTERVAL [$interval] is not a number of seconds" >&2; exit 1; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
k() { kubectl --context "$context" "$@"; }

what="the access-log entry for $svc.$ns on envoy-gateway-system/nebari-proxy-config"
detail=""
entry_live() {
  local j n
  j=$(k -n envoy-gateway-system get envoyproxy nebari-proxy-config -o json 2>"$work/err") ||
    { detail="not found or unreadable: $(tail -n 1 "$work/err")"; return 1; }
  n=$(jq --arg svc "$svc" --arg ns "$ns" '[(.spec.telemetry.accessLog.settings // [])[]
      | select(any(.sinks[]?; .type == "OpenTelemetry"
          and any(.openTelemetry.backendRefs[]?; .name == $svc and .namespace == $ns)))] | length' <<<"$j")
  detail="$n matching entries live"
  [ "$n" -ge 1 ]
}

echo "$me: context $context, timeout ${timeout}s"
k -n argocd annotate application gateway-config argocd.argoproj.io/refresh=hard --overwrite
k -n argocd get application gateway-config -o json | jq -r --arg me "$me" '"\($me): Application gateway-config at the start: sync=\(.status.sync.status // "unknown") health=\(.status.health.status // "unknown") operationState.phase=\(.status.operationState.phase // "none") retryCount=\(.status.operationState.retryCount // 0)"'

echo "$me: waiting for $what"
start=$SECONDS
until entry_live; do
  if [ $((SECONDS - start)) -ge "$timeout" ]; then
    echo "$me: timed out after ${timeout}s waiting for $what: $detail" >&2
    exit 1
  fi
  sleep "$interval"
done
echo "$me: ready after $((SECONDS - start))s: $what"
