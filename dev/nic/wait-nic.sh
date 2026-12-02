#!/usr/bin/env bash
# Wait for a NIC deployment to converge, the local copy of the `wait` of
# deploy-nebari-action v0.4.0 (src/nic.ts, waitForApplications, lines 408-636;
# action.yml lines 52-61). `make nebari-up` runs it after `nic deploy`, before
# it writes dev/.nebari/run.env, as the phase 2 workflow calls the writer only
# after the action's wait.
#
#   dev/nic/wait-nic.sh <kube-context>
#
# Polls the Argo CD Applications in namespace argocd every 10 seconds (nic.ts
# line 635). Converged means at least one Application, nebari-root among them
# and Synced (so every child Application manifest has been applied), and every
# Application Healthy (nic.ts lines 507-516). That state must hold for 3
# consecutive polls with an unchanged set of Application names (nic.ts lines
# 408-412, 584-595), since an Application mid-sync can read Healthy before its
# later-wave resources exist. As in the action, Applications other than
# nebari-root that are Healthy but not Synced do not stop it; they are named
# on success. A failed kubectl poll is reported and retried.
#
# NIC_WAIT_TIMEOUT (seconds, default 1200, the action's wait-timeout default)
# bounds the wait. At the timeout it exits 1 naming nebari-root's sync when it
# is missing or not Synced and each Application that is not Healthy with its
# sync and health (nic.ts lines 617-632). It prints how long it waited either
# way. The action's restart-budget fast fail (nic.ts lines 274-406, 518-583)
# is not mirrored: a crashloop here runs to the timeout. Every kubectl call
# names <kube-context>.
#
# Test hook: NIC_WAIT_POLL_INTERVAL=<seconds> replaces the 10-second interval.
set -euo pipefail

me="wait-nic.sh"
if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: $me <kube-context>" >&2
  exit 2
fi
context="$1"
timeout="${NIC_WAIT_TIMEOUT:-1200}"
interval="${NIC_WAIT_POLL_INTERVAL:-10}"
required_stable=3
if ! [[ "$timeout" =~ ^[1-9][0-9]*$ ]]; then
  echo "$me: NIC_WAIT_TIMEOUT must be a positive integer number of seconds, got '$timeout'" >&2
  exit 1
fi
[[ "$interval" =~ ^[0-9]+(\.[0-9]+)?$ ]] ||
  { echo "$me: NIC_WAIT_POLL_INTERVAL must be a number of seconds, got '$interval'" >&2; exit 1; }

echo "$me: waiting up to ${timeout}s for the Argo CD Applications on $context to converge (nebari-root Synced, every Application Healthy, $required_stable polls in a row)"
errf="$(mktemp)"
trap 'rm -f "$errf"' EXIT
start=$SECONDS
stable=0
prev_names=""
warned=""
while :; do
  apps=""
  if out="$(kubectl --context "$context" -n argocd get applications.argoproj.io \
    -o 'jsonpath={range .items[*]}{.metadata.name}{" "}{.status.sync.status}{" "}{.status.health.status}{" "}{.spec.destination.namespace}{"\n"}{end}' 2>"$errf")"; then
    apps="$out"
  elif [ -z "$warned" ]; then
    warned=1
    echo "$me: kubectl get applications failed: $(tr '\n' ' ' <"$errf"); retrying until the timeout (if this persists, the kube context or API server is the problem)" >&2
  else
    echo "$me: kubectl get applications failed again: $(tr '\n' ' ' <"$errf")" >&2
  fi

  # One line per Application: name sync health. A missing status reads Unknown.
  states="$(awk 'NF { print $1, ($2 == "" ? "Unknown" : $2), ($3 == "" ? "Unknown" : $3) }' <<<"$apps")"
  count="$(grep -c . <<<"$states" || true)"
  root_sync="$(awk '$1 == "nebari-root" { print $2; exit }' <<<"$states")"
  not_healthy="$(awk '$3 != "Healthy" { printf "  %s: sync=%s health=%s\n", $1, $2, $3 }' <<<"$states")"
  converged=""
  if [ "$count" -gt 0 ] && [ -z "$not_healthy" ] && [ "$root_sync" = Synced ]; then
    converged=1
  fi
  names="$(awk '{ print $1 }' <<<"$states" | sort | paste -sd, -)"
  if [ -n "$converged" ] && [ "$names" = "$prev_names" ]; then
    stable=$((stable + 1))
  elif [ -n "$converged" ]; then
    stable=1
  else
    stable=0
  fi
  prev_names="$names"

  if [ "$stable" -ge "$required_stable" ]; then
    echo "$me: all $count Applications Healthy and nebari-root Synced after $((SECONDS - start))s"
    out_of_sync="$(awk '$2 != "Synced" { printf "%s%s (%s)", sep, $1, $2; sep = ", " }' <<<"$states")"
    if [ -n "$out_of_sync" ]; then
      echo "$me: Healthy but not Synced (the action only warns about these): $out_of_sync"
    fi
    exit 0
  fi

  if [ $((SECONDS - start)) -ge "$timeout" ]; then
    {
      echo "$me: Applications not converged within ${timeout}s (waited $((SECONDS - start))s):"
      if [ "$count" -eq 0 ]; then
        echo "  no Applications found"
      else
        if [ -z "$root_sync" ]; then
          echo "  nebari-root: not found"
        elif [ "$root_sync" != Synced ]; then
          echo "  nebari-root: sync=$root_sync (must be Synced)"
        fi
        [ -z "$not_healthy" ] || printf '%s\n' "$not_healthy"
        if [ -n "$converged" ]; then
          echo "  converged, but not yet for $required_stable polls in a row with the same Applications"
        fi
      fi
    } >&2
    exit 1
  fi
  sleep "$interval"
done
