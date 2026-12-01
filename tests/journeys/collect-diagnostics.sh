#!/usr/bin/env bash
# Collect a suite run's cluster-side evidence into one directory (spec Q105,
# Q106). run-suite.sh calls it after pytest and before the report, whatever
# pytest returned, and ignores its exit code.
#
#   collect-diagnostics.sh <kube-context> <out-dir>
#
# Items, each collected on its own:
#   pods.tsv                        the pod listing (namespace, name, labels) the
#                                   log items are chosen from
#   logs/<component>/<ns>_<pod>.log and .previous.log
#                                   kubectl logs --all-containers --prefix
#                                   --ignore-errors, current and previous
#                                   container, for the pods of: operator,
#                                   key-manager, usage-console, usage-collector,
#                                   envoy-gateway, ai-gateway-controller,
#                                   gateway-proxy (at most 3 pods per component)
#   events.txt                      kubectl get events -A
#   objects/<kind>.yaml             LLMModel, PassthroughModel, SecurityPolicy,
#                                   HTTPRoute and Argo CD Application, -A -o yaml
#   provision-record.yaml           ConfigMap llm-journeys/provision
#   index.txt                       one line per item: its status and command
#
# Pods are found by their labels, across all namespaces, so the pack namespace
# of each target does not matter: the kind-dev manifests label the operator
# and key-manager app=llm-operator and app=llm-key-manager; the pack chart
# labels them app=<release>-operator and app=<release>-key-manager with
# app.kubernetes.io/name=nebari-llm-serving; the usage collector is
# app=<name>-usage-collector; the console is the nebari-openmeter component
# "console"; envoy-gateway is control-plane=envoy-gateway; the AI Gateway
# controller is app.kubernetes.io/name=ai-gateway-helm; a gateway proxy is
# component "proxy" managed by envoy-gateway.
#
# Every kubectl call names --context <kube-context> and
# --request-timeout=<T>s, and is also stopped (TERM, then KILL 1s later) if it
# runs past T seconds. T is $COLLECT_DIAGNOSTICS_TIMEOUT, default 10.
# No call reads a Secret.
#
# Bound: the run ends within (number of items) x (T + 1) seconds. The number
# of items is 1 (pod listing) + 2 per collected pod + 7 (events, five kinds,
# the record), at most 1 + 7 x 3 x 2 + 7 = 50, so at most 50 x 11s = 550s
# with the default T. The collector prints the bound of each run.
#
# A failed or timed-out item leaves a file in its place holding the command
# and the error, and the collector goes on. An item that does not exist on
# the cluster (no Applications on kind-dev, no provisioning record, no
# previous container, no pod of a component) leaves a file saying so and is
# not an error. Exit 0 when nothing failed, 1 when an item failed, 2 on a
# usage error. The directory is evidence for a reader; no program parses it.
set -uo pipefail

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
  echo "usage: $0 <kube-context> <out-dir>" >&2
  exit 2
fi
context="$1"
out="$2"
timeout="${COLLECT_DIAGNOSTICS_TIMEOUT:-10}"
case "$timeout" in
  '' | *[!0-9]* | 0)
    echo "collect-diagnostics.sh: COLLECT_DIAGNOSTICS_TIMEOUT must be a whole number of seconds, got '$timeout'" >&2
    exit 2
    ;;
esac
grace=1
max_pods=3

COMPONENTS="operator key-manager usage-console usage-collector envoy-gateway ai-gateway-controller gateway-proxy"

mkdir -p "$out/logs" "$out/objects" || exit 2
scratch="$(mktemp -d)" || exit 2
trap 'rm -rf "$scratch"' EXIT
: >"$out/index.txt"

failed=0
items=0

# run_item FILE ABSENT_REGEX ABSENT_NOTE CMD...: runs CMD with the
# per-command timeout, stdout to FILE. When CMD fails and its stderr matches
# ABSENT_REGEX (empty matches nothing), FILE says the item is not present,
# with ABSENT_NOTE; any other failure or a timeout leaves FILE holding the
# command, the error and any partial output.
#
# With $logs_item=1 the command is `kubectl logs --all-containers --prefix
# --ignore-errors`. Without --ignore-errors kubectl stops at the first
# container whose log it cannot read, in random order, so one container with
# no previous log would hide another's (kubectl v0.37.1
# pkg/cmd/logs/logs.go:425-443). With it, kubectl exits 0 and prints each
# per-container error to stdout as an unprefixed `error: ...` line, while log
# lines carry the `[pod/<pod>/<container>] ` prefix. So after exit 0: an
# `error:` line that does not match ABSENT_REGEX makes the item failed; only
# matching `error:` lines and no log line makes it absent; otherwise it is ok
# and the file keeps both the logs and the `error:` lines.
logs_item=0
run_item() {
  local file="$1" absent="$2" note="$3" pid dog code status
  shift 3
  items=$((items + 1))
  rm -f "$scratch/timedout"
  "$@" >"$scratch/stdout" 2>"$scratch/stderr" </dev/null &
  pid=$!
  (
    trap 'kill "$s" 2>/dev/null; exit 0' TERM
    sleep "$timeout" &
    s=$!
    wait "$s"
    if kill -TERM "$pid" 2>/dev/null; then
      : >"$scratch/timedout"
      sleep "$grace" &
      s=$!
      wait "$s"
      kill -KILL "$pid" 2>/dev/null
    fi
  ) >/dev/null 2>&1 &
  dog=$!
  code=0
  wait "$pid" || code=$?
  kill -TERM "$dog" 2>/dev/null
  wait "$dog" 2>/dev/null

  local errors="" other="" logs=""
  if [ "$logs_item" = 1 ]; then
    errors="$(grep '^error: ' "$scratch/stdout")"
    other="$(printf '%s\n' "$errors" | grep -Ev -- "${absent:-^\$}")"
    logs="$(grep -v '^error: ' "$scratch/stdout")"
  fi
  if [ -e "$scratch/timedout" ]; then
    status=timeout
  elif [ "$code" = 0 ] && [ -n "$other" ]; then
    status=failed
  elif [ "$code" = 0 ] && [ -n "$errors" ] && [ -z "$logs" ]; then
    status=absent
  elif [ "$code" = 0 ]; then
    status=ok
  elif [ -n "$absent" ] && grep -Eq -- "$absent" "$scratch/stderr"; then
    status=absent
  else
    status=failed
  fi

  case "$status" in
    ok) cat "$scratch/stdout" >"$file" ;;
    absent)
      {
        echo "# not present on this cluster (not an error): $note"
        echo "# command: $*"
        cat "$scratch/stderr"
        cat "$scratch/stdout"
      } >"$file"
      ;;
    *)
      failed=$((failed + 1))
      {
        if [ "$status" = timeout ]; then
          echo "# FAILED: timed out after ${timeout}s"
        elif [ "$code" = 0 ]; then
          echo "# FAILED: kubectl logs reported errors (exit 0 with --ignore-errors; see the error: lines)"
        else
          echo "# FAILED: exit $code"
        fi
        echo "# command: $*"
        echo "# error:"
        cat "$scratch/stderr"
        if [ -s "$scratch/stdout" ]; then
          echo "# partial output:"
          cat "$scratch/stdout"
        fi
      } >"$file"
      ;;
  esac
  printf '%s\t%s\t%s\n' "$status" "${file#"$out"/}" "$*" >>"$out/index.txt"
}

# The argv every kubectl call starts with.
kubectl_argv=(kubectl --context "$context" --request-timeout="${timeout}s")

# 1. The pod listing the log items are chosen from.
jsonpath='{range .items[*]}{.metadata.namespace}{"\t"}{.metadata.name}{"\t"}{.metadata.labels.app}{"\t"}{.metadata.labels.app\.kubernetes\.io/name}{"\t"}{.metadata.labels.app\.kubernetes\.io/component}{"\t"}{.metadata.labels.control-plane}{"\t"}{.metadata.labels.app\.kubernetes\.io/managed-by}{"\n"}{end}'
run_item "$out/pods.tsv" "" "" "${kubectl_argv[@]}" get pods -A -o "jsonpath=$jsonpath"
listing_ok=0
[ "$(tail -n 1 "$out/index.txt" | cut -f1)" = ok ] && listing_ok=1

# component<TAB>namespace<TAB>pod, for the listed components only.
: >"$scratch/pods"
if [ "$listing_ok" = 1 ]; then
  awk -F'\t' '
    {
      ns = $1; pod = $2; app = $3; name = $4; comp = $5; cp = $6; mb = $7
      c = ""
      if (app == "llm-operator" || (name == "nebari-llm-serving" && app ~ /-operator$/)) c = "operator"
      else if (app == "llm-key-manager" || (name == "nebari-llm-serving" && app ~ /-key-manager$/)) c = "key-manager"
      else if (app ~ /-usage-collector$/) c = "usage-collector"
      else if (name == "nebari-openmeter" && comp == "console") c = "usage-console"
      else if (cp == "envoy-gateway") c = "envoy-gateway"
      else if (name == "ai-gateway-helm") c = "ai-gateway-controller"
      else if (comp == "proxy" && mb == "envoy-gateway") c = "gateway-proxy"
      if (c != "") print c "\t" ns "\t" pod
    }' "$out/pods.tsv" | sort >"$scratch/pods"
fi

# 2. Logs, current and previous container, per pod of each listed component.
pod_items=0
for component in $COMPONENTS; do
  dir="$out/logs/$component"
  mkdir -p "$dir"
  if [ "$listing_ok" != 1 ]; then
    {
      echo "# FAILED: the pod listing failed, so no pod of $component was found"
      cat "$out/pods.tsv"
    } >"$dir/pods-not-listed.txt"
    continue
  fi
  n=0
  while IFS="$(printf '\t')" read -r c ns pod; do
    [ "$c" = "$component" ] || continue
    n=$((n + 1))
    if [ "$n" -gt "$max_pods" ]; then
      echo "$ns/$pod" >>"$dir/more-pods-not-collected.txt"
      continue
    fi
    pod_items=$((pod_items + 2))
  done <"$scratch/pods"
  if [ "$n" = 0 ]; then
    echo "# no pod of $component on this cluster (not an error)" >"$dir/no-pods.txt"
  fi
done

total=$((1 + pod_items + 7))
echo "collect-diagnostics.sh: context $context, bound: $total items x $((timeout + grace))s = $((total * (timeout + grace)))s" >&2

for component in $COMPONENTS; do
  dir="$out/logs/$component"
  n=0
  while IFS="$(printf '\t')" read -r c ns pod; do
    [ "$c" = "$component" ] || continue
    n=$((n + 1))
    [ "$n" -le "$max_pods" ] || continue
    logs_item=1
    run_item "$dir/${ns}_${pod}.log" "" "" \
      "${kubectl_argv[@]}" -n "$ns" logs "$pod" --all-containers --prefix --timestamps --ignore-errors
    run_item "$dir/${ns}_${pod}.previous.log" "previous terminated container .* not found" "no previous container" \
      "${kubectl_argv[@]}" -n "$ns" logs "$pod" --all-containers --prefix --timestamps --previous --ignore-errors
    logs_item=0
  done <"$scratch/pods"
done

# 3. Cluster events.
run_item "$out/events.txt" "" "" "${kubectl_argv[@]}" get events -A

# 4. The pack's objects and the Argo CD Applications, by full resource name.
not_served="doesn't have a resource type"
for kind in llmmodels.llm.nebari.dev passthroughmodels.llm.nebari.dev \
  securitypolicies.gateway.envoyproxy.io httproutes.gateway.networking.k8s.io \
  applications.argoproj.io; do
  run_item "$out/objects/${kind%%.*}.yaml" "$not_served" "the API does not serve $kind" "${kubectl_argv[@]}" get "$kind" -A -o yaml
done

# 5. The provisioning record. --ignore-not-found prints nothing for a missing
# record or namespace.
record="$out/provision-record.yaml"
run_item "$record" "" "" "${kubectl_argv[@]}" -n llm-journeys get configmap provision -o yaml --ignore-not-found
if [ "$(tail -n 1 "$out/index.txt" | cut -f1)" = ok ] && [ ! -s "$record" ]; then
  echo "# not present on this cluster (not an error): ConfigMap llm-journeys/provision" >"$record"
  sed -i.bak '$ s/^ok/absent/' "$out/index.txt" && rm -f "$out/index.txt.bak"
fi

echo "collect-diagnostics.sh: $items items, $failed failed, written to $out" >&2
[ "$failed" = 0 ] || exit 1
exit 0
