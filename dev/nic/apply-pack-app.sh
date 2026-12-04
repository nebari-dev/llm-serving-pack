#!/usr/bin/env bash
# Apply a pack Application with a sync request, the way add-software-pack does
# (spec Q95): the local copy of the sub-action's apply step,
# nebari-dev/deploy-nebari-action add-software-pack/action.yml:67-89 at v0.4.0.
# A newer version of the sub-action is a reason to re-read this file.
#
#   dev/nic/apply-pack-app.sh <kube-context> <application-file>
#
# <application-file> must hold exactly one Argo CD Application. It is applied
# in namespace argocd with an `operation` attached, Argo CD's declarative sync
# request, built from the Application's own sync policy:
#   operation = { initiatedBy: { username: <unique per call> },
#                 retry: <spec.syncPolicy.retry, or {limit: 5}>,
#                 sync: { prune: <spec.syncPolicy.automated.prune, or false>,
#                         syncOptions: <spec.syncPolicy.syncOptions> } }
# It differs from the sub-action in two ways, both on purpose: it names the
# kube context, where the sub-action uses the exported KUBECONFIG, and it has
# no target-revision argument, because render-pack-app.sh already wrote
# targetRevision. Like the sub-action with `wait: 'false'`, it does not wait for
# the sync it requests. It prints the Application and the sync request id.
set -euo pipefail

me="apply-pack-app.sh"
if [ "$#" -ne 2 ]; then
  echo "usage: $me <kube-context> <application-file>" >&2
  exit 2
fi
context="$1" manifest="$2"
[ -n "$context" ] || { echo "$me: the kube context is empty" >&2; exit 1; }
[ -f "$manifest" ] || { echo "$me: $manifest not found" >&2; exit 1; }

# From here to the apply: action.yml:71-87 at v0.4.0, without the
# target-revision line (86). `kubectl patch --local` converts the manifest to
# JSON and changes nothing on a cluster, but it does look up the Application
# type on the cluster of its context, so it names the context too and never
# falls back to the current one (spec: every local kubectl call names the NIC
# cluster's context).
sync_id="apply-pack-app-$(date +%s%N)-$$-$RANDOM"
rendered=$(kubectl --context "$context" patch --local -f "$manifest" --type merge -p '{}' -o json |
  jq -s --arg id "$sync_id" --arg manifest "$manifest" '
    if length != 1 or .[0].kind != "Application" then
      error("\($manifest) must hold exactly one Argo CD Application")
    else . end
    | .[0]
    | .operation = {
      initiatedBy: {username: $id},
      retry: (.spec.syncPolicy.retry // {limit: 5}),
      sync: {
        prune: (.spec.syncPolicy.automated.prune // false),
        syncOptions: .spec.syncPolicy.syncOptions
      }
    }')
app=$(kubectl --context "$context" apply -n argocd -f - -o name <<<"$rendered")
echo "$me: applied $app in argocd (context $context) with sync request $sync_id"
