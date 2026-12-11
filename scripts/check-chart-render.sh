#!/usr/bin/env bash
# check-chart-render.sh - Guards the two in-cluster JWKS settings (spec Q85,
# Q91): the pack chart renders LLM_OIDC_JWKS_URL on the operator Deployment
# only when auth.oidc.jwksURL is set, and OIDC_KEYS_URL on the usage console
# Deployment only when openmeter.console.oidc.keysURL is set. Setting the
# values adds the two env entries and nothing else; unset renders neither.
#
# Renders the chart with OpenMeter on, once with neither value and once with
# both, and checks each env var appears exactly once, with the value given,
# on its own Deployment and on no other in the second render, and nowhere in
# the first.
#
# Also guards OpenMeter's meters (spec P5): both group by surface, agent,
# instance and subject, and the pre-upgrade hook Job that adds new groupBy
# keys to the stored meters takes them from its own env, not the release's
# config ConfigMap, and carries pod labels the API's NetworkPolicy admits.
#
# Needs helm and yq (mikefarah v4), no cluster, no network. Exits 0 on
# success; exits 1 and says what is wrong on failure.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHART="$ROOT/charts/nebari-llm-serving"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

JWKS_URL="http://keycloak-keycloakx-http.keycloak.svc.cluster.local:8080/realms/nebari/protocol/openid-connect/certs"

# The values a minimal OpenMeter-on install needs to render: the image tags the
# release workflow normally sets, and the console's sign-in.
cat > "$WORK/base.yaml" <<YAML
auth:
  oidc:
    issuerURL: https://keycloak.example.test/realms/nebari
frontend:
  keycloak:
    url: https://keycloak.example.test
  image:
    tag: t
operator:
  image:
    tag: t
keyManager:
  image:
    tag: t
  nebariApp:
    enabled: true
    hostname: llm-keys.example.test
openmeter:
  enabled: true
  setup:
    image:
      tag: t
  console:
    image:
      tag: t
  nebariapp:
    enabled: true
    hostname: usage.example.test
YAML

cat > "$WORK/values-set.yaml" <<YAML
auth:
  oidc:
    jwksURL: $JWKS_URL
openmeter:
  console:
    oidc:
      keysURL: $JWKS_URL
YAML

render() { # render NAME [extra values file]
  local name="$1"; shift
  local args=(-f "$WORK/base.yaml")
  for f in "$@"; do args+=(-f "$f"); done
  helm template nebari-llm-serving "$CHART" --namespace nebari-llm-serving-system \
    "${args[@]}" > "$WORK/render-$name.yaml"
}

# env_values FILE VAR: one "DEPLOYMENT=VALUE" line for every container env
# entry named VAR on any Deployment.
env_values() {
  yq ea '[select(.kind == "Deployment") | .metadata.name as $d | .spec.template.spec.containers[].env[]? | select(.name == "'"$2"'") | $d + "=" + .value] | .[]' "$1" \
    | grep -v '^---$' || true
}

OPERATOR_DEPLOY="nebari-llm-serving-operator"
CONSOLE_DEPLOY="nebari-llm-serving-openmeter-console"

fail=0
check() { # check NAME FILE VAR WANT ("" = absent from every Deployment)
  local got
  got="$(env_values "$2" "$3")"
  if [ "$got" = "$4" ]; then
    echo "PASS: $1"
  else
    echo "FAIL: $1: $3 is [$got], want [$4]" >&2
    fail=1
  fi
}

render unset
render set "$WORK/values-set.yaml"

check "unset: no LLM_OIDC_JWKS_URL on any Deployment" "$WORK/render-unset.yaml" LLM_OIDC_JWKS_URL ""
check "unset: no OIDC_KEYS_URL on any Deployment" "$WORK/render-unset.yaml" OIDC_KEYS_URL ""
check "set: LLM_OIDC_JWKS_URL only on the operator Deployment, with auth.oidc.jwksURL" "$WORK/render-set.yaml" LLM_OIDC_JWKS_URL "$OPERATOR_DEPLOY=$JWKS_URL"
check "set: OIDC_KEYS_URL only on the console Deployment, with openmeter.console.oidc.keysURL" "$WORK/render-set.yaml" OIDC_KEYS_URL "$CONSOLE_DEPLOY=$JWKS_URL"

# Setting the two values adds those two env entries and changes nothing else.
if diff <(grep -v -e 'LLM_OIDC_JWKS_URL' -e 'OIDC_KEYS_URL' "$WORK/render-set.yaml" | grep -v -F "$JWKS_URL") \
        <(grep -v -e 'LLM_OIDC_JWKS_URL' -e 'OIDC_KEYS_URL' "$WORK/render-unset.yaml") >/dev/null; then
  echo "PASS: setting the values changes only those two env entries"
else
  echo "FAIL: setting the values changed more than the two env entries" >&2
  diff <(grep -v -e 'LLM_OIDC_JWKS_URL' -e 'OIDC_KEYS_URL' "$WORK/render-set.yaml" | grep -v -F "$JWKS_URL") \
       <(grep -v -e 'LLM_OIDC_JWKS_URL' -e 'OIDC_KEYS_URL' "$WORK/render-unset.yaml") | head -20 >&2 || true
  fail=1
fi

# --- Meters (spec P5) and the pre-upgrade meters hook --------------------------
# Both meters group by the four dimensions the collector records (P4), each
# from the event field of the same name.
OM_CONFIG="nebari-llm-serving-openmeter-config"
yq 'select(.kind == "ConfigMap" and .metadata.name == "'"$OM_CONFIG"'") | .data["config.yaml"]' "$WORK/render-unset.yaml" \
  | yq -o json -I0 '.meters | sort_by(.slug) | sort_keys(..)' > "$WORK/meters-config.json"
for slug in llm_tokens llm_requests; do
  for dim in surface agent instance subject; do
    got="$(yq -p json -o yaml '.[] | select(.slug == "'"$slug"'") | .groupBy.'"$dim" "$WORK/meters-config.json")"
    if [ "$got" = "\$.$dim" ]; then
      echo "PASS: meter $slug groups by $dim from \$.$dim"
    else
      echo "FAIL: meter $slug groupBy.$dim is [$got], want [\$.$dim]" >&2
      fail=1
    fi
  done
done

# The hook Job that adds new groupBy keys to the stored meters before an
# upgrade. Helm runs it before it applies the release's ConfigMaps, so its
# meters must come from its own env, never from the release's config
# ConfigMap (which would still hold the old groupBy).
HOOK_JOB="nebari-llm-serving-openmeter-meters"
yq 'select(.kind == "Job" and .metadata.name == "'"$HOOK_JOB"'")' "$WORK/render-unset.yaml" > "$WORK/meters-job.yaml"
if [ "$(yq '.metadata.annotations["helm.sh/hook"]' "$WORK/meters-job.yaml")" = "pre-upgrade" ]; then
  echo "PASS: $HOOK_JOB is a pre-upgrade hook"
else
  echo "FAIL: no Job $HOOK_JOB with helm.sh/hook: pre-upgrade" >&2
  fail=1
fi
mounted="$(yq '[.spec.template.spec.volumes[]? | select(.configMap.name == "'"$OM_CONFIG"'")] | length' "$WORK/meters-job.yaml")"
if [ -s "$WORK/meters-job.yaml" ] && [ "$mounted" = "0" ]; then
  echo "PASS: $HOOK_JOB does not mount the release's $OM_CONFIG"
else
  echo "FAIL: $HOOK_JOB is missing or mounts $OM_CONFIG, which still holds the old meters when the hook runs" >&2
  fail=1
fi
yq '.spec.template.spec.containers[].env[]? | select(.name == "OPENMETER_METERS") | .value' "$WORK/meters-job.yaml" \
  | yq -p json -o json -I0 'sort_by(.slug) | sort_keys(..)' > "$WORK/meters-hook.json" 2>/dev/null || true
if [ -s "$WORK/meters-config.json" ] && cmp -s "$WORK/meters-config.json" "$WORK/meters-hook.json"; then
  echo "PASS: $HOOK_JOB gets the config's meters in its env OPENMETER_METERS"
else
  echo "FAIL: $HOOK_JOB's OPENMETER_METERS [$(cat "$WORK/meters-hook.json")] is not the config's meters [$(cat "$WORK/meters-config.json")]" >&2
  fail=1
fi

# Its pod must reach OpenMeter's API: some podSelector of the API's
# NetworkPolicy names only labels the pod carries, with the same values.
API_POLICY="nebari-llm-serving-openmeter-api"
pod_labels="$(yq -o json -I0 '.spec.template.metadata.labels // {}' "$WORK/meters-job.yaml")"
admitted=""
while read -r sel; do
  if [ -n "$sel" ] && [ "$(jq -n --argjson s "$sel" --argjson l "$pod_labels" '$s | to_entries | all(.value == $l[.key])')" = "true" ]; then
    admitted=yes
  fi
done < <(yq -o json -I0 'select(.kind == "NetworkPolicy" and .metadata.name == "'"$API_POLICY"'") | .spec.ingress[].from[].podSelector.matchLabels | select(. != null)' "$WORK/render-unset.yaml")
if [ -n "$admitted" ] && [ "$pod_labels" != "{}" ]; then
  echo "PASS: $HOOK_JOB's pod carries labels the $API_POLICY NetworkPolicy admits"
else
  echo "FAIL: $HOOK_JOB's pod labels $pod_labels match no podSelector of the $API_POLICY NetworkPolicy" >&2
  fail=1
fi

exit $fail
