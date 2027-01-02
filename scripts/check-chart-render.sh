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
# Also guards OpenMeter's meters (spec P5). With openmeter.meters.tagDimensions
# off (the default), neither meter groups by surface, agent, instance or
# subject and there is no pre-upgrade meters hook Job. With it on, both group
# by all four, the usage console gets METERS_TAG_DIMENSIONS=true, and the
# hook Job that adds new groupBy keys to the stored meters takes them from its
# own env, not the release's config ConfigMap, and carries pod labels the
# API's NetworkPolicy admits.
#
# And guards the limit checker (spec P11, P12, C5; Q53, Q64): with
# limits.enabled its EnvoyExtensionPolicy selects the pack namespace's model
# HTTPRoutes by label, sends request headers and the route name only, fails
# open with the messageTimeout the checker is given; the checker gets the
# settings the key manager and collector use, two replicas, a PDB, a Role on
# the limits ConfigMap only, and the NetworkPolicies it needs; the render
# fails naming limits.enabled without usage metering, an OpenMeter, the
# bundled OpenMeter's openmeter.meters.tagDimensions or the key manager; the
# install notes carry the unpriced-model warnings. With limits off none of it
# renders.
#
# And guards the Grafana dashboard: grafanaDashboard.enabled renders one
# ConfigMap with the label and folder the lgtm pack's Grafana looks for.
#
# Needs helm, jq and yq (mikefarah v4), no cluster, no network. Exits 0 on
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

cat > "$WORK/values-tags.yaml" <<YAML
openmeter:
  meters:
    tagDimensions: true
YAML

# The limits API's env (limits need usage metering and, with the bundled
# OpenMeter, the meters' tag dimensions, so both are on too).
cat > "$WORK/values-limits-api.yaml" <<YAML
usage:
  enabled: true
openmeter:
  meters:
    tagDimensions: true
limits:
  enabled: true
  adminGroups: [team-admins, ops]
YAML

render unset
render set "$WORK/values-set.yaml"
render tags "$WORK/values-tags.yaml"
render limits-api "$WORK/values-limits-api.yaml"

# One landing page tile for the pack: the usage pages are part of the web app, so
# the usage console's NebariApp has none, even with values left over from when
# it did.
tiles() {
  yq ea '[select(.kind == "NebariApp" and .spec.landingPage.enabled == true) | .metadata.name + "=" + .spec.landingPage.displayName] | .[]' "$1" \
    | grep -v '^---$' || true
}
render old-tile <(printf 'openmeter:\n  nebariapp:\n    landingPage: {enabled: true, displayName: LLM usage}\n')
for r in unset old-tile; do
  got="$(tiles "$WORK/render-$r.yaml")"
  if [ "$got" = "nebari-llm-serving-key-manager=LLM Serving" ]; then
    echo "PASS: $r: the web app has the only landing page tile"
  else
    echo "FAIL: $r: landing page tiles are [$got], want only the web app's" >&2; fail=1
  fi
done

check "unset: no LLM_OIDC_JWKS_URL on any Deployment" "$WORK/render-unset.yaml" LLM_OIDC_JWKS_URL ""
check "unset: no OIDC_KEYS_URL on any Deployment" "$WORK/render-unset.yaml" OIDC_KEYS_URL ""
# Limits are optional: off, the key manager carries none of the limits env.
for v in LLM_LIMITS_ENABLED LLM_LIMITS_ADMIN_GROUPS LLM_LIMITS_CONFIGMAP; do
  check "unset: no $v on any Deployment" "$WORK/render-unset.yaml" "$v" ""
done
KM_DEPLOY="nebari-llm-serving-key-manager"
check "limits on: LLM_LIMITS_ENABLED on the key manager" "$WORK/render-limits-api.yaml" LLM_LIMITS_ENABLED "$KM_DEPLOY=true"
check "limits on: LLM_LIMITS_ADMIN_GROUPS joined" "$WORK/render-limits-api.yaml" LLM_LIMITS_ADMIN_GROUPS "$KM_DEPLOY=team-admins,ops"
# The limit checker reads the same ConfigMap.
check "limits on: LLM_LIMITS_CONFIGMAP is <fullname>-limits on the key manager and the checker" "$WORK/render-limits-api.yaml" LLM_LIMITS_CONFIGMAP "$KM_DEPLOY=nebari-llm-serving-limits"$'\n'"nebari-llm-serving-limit-checker=nebari-llm-serving-limits"
check "set: LLM_OIDC_JWKS_URL only on the operator Deployment, with auth.oidc.jwksURL" "$WORK/render-set.yaml" LLM_OIDC_JWKS_URL "$OPERATOR_DEPLOY=$JWKS_URL"
check "set: OIDC_KEYS_URL only on the console Deployment, with openmeter.console.oidc.keysURL" "$WORK/render-set.yaml" OIDC_KEYS_URL "$CONSOLE_DEPLOY=$JWKS_URL"
# The usage console queries the tag dimensions only when the meters have them.
check "tagDimensions off: no METERS_TAG_DIMENSIONS on any Deployment" "$WORK/render-unset.yaml" METERS_TAG_DIMENSIONS ""
check "tagDimensions on: METERS_TAG_DIMENSIONS=true only on the console Deployment" "$WORK/render-tags.yaml" METERS_TAG_DIMENSIONS "$CONSOLE_DEPLOY=true"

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

# The identity record (contract P17) is rendered only with usage.enabled or
# limits.enabled: the default render has no LLM_IDENTITIES_CONFIGMAP.
cat > "$WORK/values-usage.yaml" <<YAML
usage:
  enabled: true
YAML
render usage "$WORK/values-usage.yaml"
KEY_MANAGER_DEPLOY="nebari-llm-serving-key-manager"
check "unset: no LLM_IDENTITIES_CONFIGMAP on any Deployment" "$WORK/render-unset.yaml" LLM_IDENTITIES_CONFIGMAP ""
check "usage.enabled: LLM_IDENTITIES_CONFIGMAP on the key manager only" "$WORK/render-usage.yaml" LLM_IDENTITIES_CONFIGMAP "$KEY_MANAGER_DEPLOY=nebari-llm-serving-identities"
check "limits.enabled: LLM_IDENTITIES_CONFIGMAP on the key manager only" "$WORK/render-limits-api.yaml" LLM_IDENTITIES_CONFIGMAP "$KEY_MANAGER_DEPLOY=nebari-llm-serving-identities"

# --- Meters (spec P5) and the pre-upgrade meters hook --------------------------
OM_CONFIG="nebari-llm-serving-openmeter-config"
HOOK_JOB="nebari-llm-serving-openmeter-meters"
meters_json() { # meters_json RENDER: both meters from OpenMeter's config, as sorted JSON
  yq 'select(.kind == "ConfigMap" and .metadata.name == "'"$OM_CONFIG"'") | .data["config.yaml"]' "$1" \
    | yq -o json -I0 '.meters | sort_by(.slug) | sort_keys(..)'
}

# tagDimensions off (the default): the meters keep their earlier groupBy, and
# nothing renders the hook Job, so an upgrade neither runs it nor changes the
# stored meters.
meters_json "$WORK/render-unset.yaml" > "$WORK/meters-off.json"
for slug in llm_tokens llm_requests; do
  extra="$(yq -p json -o json -I0 '[.[] | select(.slug == "'"$slug"'") | .groupBy | keys | .[] | select(. == "surface" or . == "agent" or . == "instance" or . == "subject" or . == "limit")]' "$WORK/meters-off.json")"
  base="$(yq -p json -o yaml '.[] | select(.slug == "'"$slug"'") | .groupBy | length' "$WORK/meters-off.json")"
  if [ "$extra" = "[]" ] && [ "$base" -gt 0 ]; then
    echo "PASS: tagDimensions off: meter $slug groups by none of surface, agent, instance, subject, limit"
  else
    echo "FAIL: tagDimensions off: meter $slug is missing or groups by $extra" >&2
    fail=1
  fi
done
if [ -z "$(yq 'select(.kind == "Job" and .metadata.name == "'"$HOOK_JOB"'") | .metadata.name' "$WORK/render-unset.yaml")" ]; then
  echo "PASS: tagDimensions off: no $HOOK_JOB Job"
else
  echo "FAIL: tagDimensions off: $HOOK_JOB is rendered" >&2
  fail=1
fi

# tagDimensions on: both meters also group by the four dimensions the
# collector records (P4), each from the event field of the same name, and
# keep every key they had with it off.
meters_json "$WORK/render-tags.yaml" > "$WORK/meters-config.json"
for slug in llm_tokens llm_requests; do
  for dim in surface agent instance subject; do
    got="$(yq -p json -o yaml '.[] | select(.slug == "'"$slug"'") | .groupBy.'"$dim" "$WORK/meters-config.json")"
    if [ "$got" = "\$.$dim" ]; then
      echo "PASS: tagDimensions on: meter $slug groups by $dim from \$.$dim"
    else
      echo "FAIL: tagDimensions on: meter $slug groupBy.$dim is [$got], want [\$.$dim]" >&2
      fail=1
    fi
  done
done
# llm_requests also groups by limit (spend-limit refusals); llm_tokens does
# not, since a refused call has no tokens.
expect_meter_limit() { # expect_meter_limit SLUG WANT
  local got
  got="$(yq -p json -o yaml '.[] | select(.slug == "'"$1"'") | .groupBy.limit' "$WORK/meters-config.json")"
  if [ "$got" = "$2" ]; then
    echo "PASS: tagDimensions on: meter $1 groupBy.limit is [$2]"
  else
    echo "FAIL: tagDimensions on: meter $1 groupBy.limit is [$got], want [$2]" >&2
    fail=1
  fi
}
expect_meter_limit llm_requests '$.limit'
expect_meter_limit llm_tokens 'null'
dropped="$(jq -c -n --slurpfile off "$WORK/meters-off.json" --slurpfile on "$WORK/meters-config.json" \
  '[$off[0][] as $m | ($on[0][] | select(.slug == $m.slug)) as $n | $m.groupBy | to_entries[] | select($n.groupBy[.key] != .value) | "\($m.slug).\(.key)"]')"
if [ "$dropped" = "[]" ]; then
  echo "PASS: tagDimensions on: both meters keep every groupBy key they have with it off"
else
  echo "FAIL: tagDimensions on: groupBy keys dropped or changed: $dropped" >&2
  fail=1
fi

# The hook Job that adds new groupBy keys to the stored meters before an
# upgrade. Helm runs it before it applies the release's ConfigMaps, so its
# meters must come from its own env, never from the release's config
# ConfigMap (which would still hold the old groupBy).
yq 'select(.kind == "Job" and .metadata.name == "'"$HOOK_JOB"'")' "$WORK/render-tags.yaml" > "$WORK/meters-job.yaml"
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
done < <(yq -o json -I0 'select(.kind == "NetworkPolicy" and .metadata.name == "'"$API_POLICY"'") | .spec.ingress[].from[].podSelector.matchLabels | select(. != null)' "$WORK/render-tags.yaml")
if [ -n "$admitted" ] && [ "$pod_labels" != "{}" ]; then
  echo "PASS: $HOOK_JOB's pod carries labels the $API_POLICY NetworkPolicy admits"
else
  echo "FAIL: $HOOK_JOB's pod labels $pod_labels match no podSelector of the $API_POLICY NetworkPolicy" >&2
  fail=1
fi

# --- Limit checker (spec P11, P12, C5; Q53, Q64) --------------------------------
# With limits.enabled the chart runs the checker in front of every model route
# of the pack's namespace, fail-open, with two replicas and a PDB, and refuses
# to render without usage metering and an OpenMeter. With limits off (the
# default) none of its resources render.
NS="nebari-llm-serving-system"
FULL="nebari-llm-serving"
CHECKER="$FULL-limit-checker"
KEY_MANAGER="$FULL-key-manager"
LIMITS_CM="$FULL-limits"

cat > "$WORK/values-limits.yaml" <<YAML
usage:
  enabled: true
openmeter:
  meters:
    tagDimensions: true
limits:
  enabled: true
  checker:
    messageTimeout: 250ms
YAML
render limits "$WORK/values-limits.yaml"
R="$WORK/render-limits.yaml"

expect() { # expect NAME GOT WANT
  if [ "$2" = "$3" ]; then
    echo "PASS: $1"
  else
    echo "FAIL: $1: got [$2], want [$3]" >&2
    fail=1
  fi
}
# obj KIND NAME [FILE]: the rendered object of that kind and name, as one JSON line.
obj() { yq -o json -I0 'select(.kind == "'"$1"'" and .metadata.name == "'"$2"'")' "${3:-$R}"; }
# count FILE YQ-CONDITION: how many rendered objects meet the condition.
count() { yq -o json -I0 'select('"$2"')' "$1" | grep -c . || true; }
# env_of FILE DEPLOYMENT VAR: the value of VAR on that Deployment's first container.
env_of() { yq 'select(.kind == "Deployment" and .metadata.name == "'"$2"'") | .spec.template.spec.containers[0].env[] | select(.name == "'"$3"'") | .value' "$1"; }

# Limits off (the default and the usage-on render above): nothing of the checker.
for f in "$WORK/render-unset.yaml" "$WORK/render-set.yaml"; do
  expect "limits off: no limit-checker object in $(basename "$f")" \
    "$(count "$f" '.metadata.name == "'"$CHECKER"'" or .metadata.name == "'"$CHECKER-pods"'" or .kind == "EnvoyExtensionPolicy" or .kind == "PodDisruptionBudget"')" "0"
  expect "limits off: no LLM_LIMIT_CHECKER_STATUS in $(basename "$f")" \
    "$(env_of "$f" "$KEY_MANAGER" LLM_LIMIT_CHECKER_STATUS)" ""
done

# The key manager reads each checker pod's counts through a headless
# Service on the pods' health port.
expect "headless Service: every checker pod's health port" \
  "$(jq -c '{ns: .metadata.namespace, ip: .spec.clusterIP, sel: .spec.selector, ports: .spec.ports}' <<<"$(obj Service "$CHECKER-pods")")" \
  '{"ns":"'"$NS"'","ip":"None","sel":{"app":"'"$CHECKER"'"},"ports":[{"name":"health","port":8081,"targetPort":"health"}]}'
expect "key manager: LLM_LIMIT_CHECKER_STATUS names the headless Service" \
  "$(env_of "$R" "$KEY_MANAGER" LLM_LIMIT_CHECKER_STATUS)" "$CHECKER-pods.$NS.svc:8081"

POLICY="$(obj EnvoyExtensionPolicy "$CHECKER")"
expect "policy: in the pack's namespace" "$(jq -r '.metadata.namespace' <<<"$POLICY")" "$NS"
# C5: selects HTTPRoutes by the operator's label, in its own namespace only
# (no namespaces.from, so no route of another namespace and no ReferenceGrant).
expect "policy: targets HTTPRoutes by the C1 label only, in its own namespace" \
  "$(jq -c '.spec | {targetRefs, targetRef, targetSelectors}' <<<"$POLICY")" \
  '{"targetRefs":null,"targetRef":null,"targetSelectors":[{"group":"gateway.networking.k8s.io","kind":"HTTPRoute","matchLabels":{"app.kubernetes.io/managed-by":"nebari-llm-operator"}}]}'
expect "policy: one external processor" "$(jq '.spec.extProc | length' <<<"$POLICY")" "1"
# C5: processingMode.request must be present or Envoy Gateway sends nothing;
# request headers only (no body), no response phase; the route name is sent
# so the checker can tell the -internal from the -external route.
expect "policy: request headers with xds.route_name, no body, no response" \
  "$(jq -c '.spec.extProc[0].processingMode' <<<"$POLICY")" '{"request":{"attributes":["xds.route_name"]}}'
expect "policy: failOpen true" "$(jq -c '.spec.extProc[0].failOpen' <<<"$POLICY")" "true"
expect "policy: messageTimeout from limits.checker.messageTimeout" "$(jq -r '.spec.extProc[0].messageTimeout' <<<"$POLICY")" "250ms"
expect "policy: backend is the checker Service's grpc port" \
  "$(jq -c '.spec.extProc[0].backendRefs' <<<"$POLICY")" '[{"name":"'"$CHECKER"'","port":9002}]'
expect "ReferenceGrant: none (routes and checker share the policy's namespace)" \
  "$(count "$R" '.kind == "ReferenceGrant"')" "0"

DEPLOY="$(obj Deployment "$CHECKER")"
expect "checker: two replicas" "$(jq '.spec.replicas' <<<"$DEPLOY")" "2"
expect "checker: image follows the pack's pattern" "$(jq -r '.spec.template.spec.containers[0].image' <<<"$DEPLOY")" \
  "ghcr.io/nebari-dev/llm-serving-pack/limit-checker:latest"
expect "checker: LLM_EXTPROC_MESSAGE_TIMEOUT equals the policy's messageTimeout" \
  "$(env_of "$R" "$CHECKER" LLM_EXTPROC_MESSAGE_TIMEOUT)/$(jq -r '.spec.extProc[0].messageTimeout' <<<"$POLICY")" "250ms/250ms"
expect "checker: LLM_LIMITS_CONFIGMAP is the key manager's" \
  "$(env_of "$R" "$CHECKER" LLM_LIMITS_CONFIGMAP)/$(env_of "$R" "$KEY_MANAGER" LLM_LIMITS_CONFIGMAP)" "$LIMITS_CM/$LIMITS_CM"
expect "checker: LLM_LIMITS_NAMESPACE is the key manager's namespace" \
  "$(jq -c '.spec.template.spec.containers[0].env[] | select(.name == "LLM_LIMITS_NAMESPACE")' <<<"$DEPLOY")" \
  '{"name":"LLM_LIMITS_NAMESPACE","value":"'"$NS"'"}'
expect "checker: LLM_OPENMETER_URL is the key manager's" \
  "$(env_of "$R" "$CHECKER" LLM_OPENMETER_URL)" "$(env_of "$R" "$KEY_MANAGER" LLM_OPENMETER_URL)"
expect "checker: LLM_KEY_OWNERS_URL is the collector's key-owner lookup" \
  "$(env_of "$R" "$CHECKER" LLM_KEY_OWNERS_URL)" "$(env_of "$R" "$FULL-usage-collector" KEY_OWNER_URL)"
expect "checker: LLM_OIDC_GROUPS_CLAIM_FORM is the key manager's" \
  "$(env_of "$R" "$CHECKER" LLM_OIDC_GROUPS_CLAIM_FORM)" "$(env_of "$R" "$KEY_MANAGER" LLM_OIDC_GROUPS_CLAIM_FORM)"
expect "checker: spend refresh and owner TTL defaults" \
  "$(env_of "$R" "$CHECKER" LLM_SPEND_REFRESH)/$(env_of "$R" "$CHECKER" LLM_OWNER_TTL)/$(env_of "$R" "$CHECKER" LLM_OWNER_NEGATIVE_TTL)" "30s/5m/10s"
expect "checker: no OTEL_* variable by default" \
  "$(jq -r '[.spec.template.spec.containers[0].env[].name | select(startswith("OTEL_"))] | length' <<<"$DEPLOY")" "0"
expect "checker: no OpenMeter token without usage.openmeter.existingSecret" \
  "$(env_of "$R" "$CHECKER" LLM_OPENMETER_TOKEN)" ""
expect "checker: pod carries the OpenMeter client label" \
  "$(jq -r '.spec.template.metadata.labels["llm.nebari.dev/openmeter-client"]' <<<"$DEPLOY")" "true"
expect "checker: grpc 9002 and health 8081 ports" \
  "$(jq -c '[.spec.template.spec.containers[0].ports[] | {name, containerPort}]' <<<"$DEPLOY")" \
  '[{"name":"grpc","containerPort":9002},{"name":"health","containerPort":8081}]'

render limits-token "$WORK/values-limits.yaml" <(printf 'usage:\n  openmeter:\n    existingSecret: om-token\n')
expect "checker: OpenMeter token from usage.openmeter.existingSecret" \
  "$(jq -r '.spec.template.spec.containers[0].env[] | select(.name == "LLM_OPENMETER_TOKEN") | .valueFrom.secretKeyRef.name + "/" + .valueFrom.secretKeyRef.key' <<<"$(obj Deployment "$CHECKER" "$WORK/render-limits-token.yaml")")" \
  "om-token/token"

# Its pod is admitted to OpenMeter's API by the subchart's policy.
pod_labels="$(jq -c '.spec.template.metadata.labels' <<<"$DEPLOY")"
admitted=""
while read -r sel; do
  if [ -n "$sel" ] && [ "$(jq -n --argjson s "$sel" --argjson l "$pod_labels" '$s | to_entries | all(.value == $l[.key])')" = "true" ]; then
    admitted=yes
  fi
done < <(yq -o json -I0 'select(.kind == "NetworkPolicy" and .metadata.name == "'"$API_POLICY"'") | .spec.ingress[].from[].podSelector.matchLabels | select(. != null)' "$R")
expect "checker: pod admitted by the $API_POLICY NetworkPolicy" "$admitted" "yes"

SVC="$(obj Service "$CHECKER")"
expect "Service: grpc port 9002 to the checker pods" \
  "$(jq -c '{sel: .spec.selector, ports: [.spec.ports[] | {name, port, targetPort}]}' <<<"$SVC")" \
  '{"sel":{"app":"'"$CHECKER"'"},"ports":[{"name":"grpc","port":9002,"targetPort":"grpc"}]}'

PDB="$(obj PodDisruptionBudget "$CHECKER")"
expect "PDB: minAvailable 1 over the checker pods" \
  "$(jq -c '{min: .spec.minAvailable, sel: .spec.selector.matchLabels}' <<<"$PDB")" '{"min":1,"sel":{"app":"'"$CHECKER"'"}}'

# RBAC: get, list and watch on the one limits ConfigMap, nothing else (its
# watch uses a metadata.name field selector, which resourceNames admits).
expect "Role: only get/list/watch on the limits ConfigMap" \
  "$(jq -c '.rules' <<<"$(obj Role "$CHECKER")")" \
  '[{"apiGroups":[""],"resources":["configmaps"],"resourceNames":["'"$LIMITS_CM"'"],"verbs":["get","list","watch"]}]'
expect "RoleBinding: the Role to the checker's ServiceAccount" \
  "$(jq -c '{role: .roleRef.name, sa: [.subjects[] | .kind + "/" + .namespace + "/" + .name]}' <<<"$(obj RoleBinding "$CHECKER")")" \
  '{"role":"'"$CHECKER"'","sa":["ServiceAccount/'"$NS"'/'"$CHECKER"'"]}'
expect "Deployment: runs as the checker's ServiceAccount" \
  "$(jq -r '.spec.template.spec.serviceAccountName' <<<"$DEPLOY")" "$CHECKER"

# NetworkPolicies: the gateway reaches the checker's grpc port; the probes its
# health port; the key manager's key-owners port admits the checker.
expect "NetworkPolicy: gateway namespaces to grpc, anyone to health" \
  "$(jq -c '{sel: .spec.podSelector.matchLabels, ingress: .spec.ingress}' <<<"$(obj NetworkPolicy "$CHECKER")")" \
  '{"sel":{"app":"'"$CHECKER"'"},"ingress":[{"from":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"envoy-gateway-system"}}}],"ports":[{"port":"grpc","protocol":"TCP"}]},{"ports":[{"port":"health","protocol":"TCP"}]}]}'
expect "key-owners NetworkPolicy admits the collector and the checker" \
  "$(jq -c '[.spec.ingress[] | select(.ports[0].port == "key-owners") | .from[].podSelector.matchLabels.app]' <<<"$(obj NetworkPolicy "$FULL-key-owners")")" \
  '["'"$FULL"'-usage-collector","'"$CHECKER"'"]'
render usage <(printf 'usage:\n  enabled: true\n')
expect "limits off: key-owners NetworkPolicy admits only the collector" \
  "$(jq -c '[.spec.ingress[] | select(.ports[0].port == "key-owners") | .from[].podSelector.matchLabels.app]' <<<"$(obj NetworkPolicy "$FULL-key-owners" "$WORK/render-usage.yaml")")" \
  '["'"$FULL"'-usage-collector"]'
expect "limits off, usage on: no limit-checker object" \
  "$(count "$WORK/render-usage.yaml" '.metadata.name == "'"$CHECKER"'" or .kind == "EnvoyExtensionPolicy" or .kind == "PodDisruptionBudget"')" "0"

# extraEnv (keyManager, limits.checker): empty by default renders nothing
# extra; a set entry is appended. One replica: no PDB. networkPolicy off: no
# checker NetworkPolicy.
expect "extraEnv empty: no OTEL_* and no extraEnv comment on the key manager" \
  "$(jq -r '[.spec.template.spec.containers[0].env[].name | select(startswith("OTEL_"))] | length' <<<"$(obj Deployment "$KEY_MANAGER")")/$(grep -c 'extraEnv' "$R" || true)" "0/0"
cat > "$WORK/values-extra.yaml" <<YAML
keyManager:
  extraEnv:
    - name: OTEL_SERVICE_NAME
      value: km-test
limits:
  checker:
    replicas: 1
    extraEnv:
      - name: OTEL_EXPORTER_OTLP_ENDPOINT
        value: http://collector.test:4318
    networkPolicy:
      enabled: false
YAML
render extra "$WORK/values-limits.yaml" "$WORK/values-extra.yaml"
X="$WORK/render-extra.yaml"
expect "keyManager.extraEnv appended to the key manager's env" \
  "$(jq -c '.spec.template.spec.containers[0].env[-1]' <<<"$(obj Deployment "$KEY_MANAGER" "$X")")" '{"name":"OTEL_SERVICE_NAME","value":"km-test"}'
expect "limits.checker.extraEnv appended to the checker's env" \
  "$(jq -c '.spec.template.spec.containers[0].env[-1]' <<<"$(obj Deployment "$CHECKER" "$X")")" '{"name":"OTEL_EXPORTER_OTLP_ENDPOINT","value":"http://collector.test:4318"}'
expect "one replica: no PDB" "$(count "$X" '.kind == "PodDisruptionBudget"')" "0"
expect "networkPolicy.enabled false: no checker NetworkPolicy" \
  "$(count "$X" '.kind == "NetworkPolicy" and .metadata.name == "'"$CHECKER"'"')" "0"
expect "networkPolicy.enabled false: key-owners still admits the checker" \
  "$(jq -c '[.spec.ingress[] | select(.ports[0].port == "key-owners") | .from[].podSelector.matchLabels.app]' <<<"$(obj NetworkPolicy "$FULL-key-owners" "$X")")" \
  '["'"$FULL"'-usage-collector","'"$CHECKER"'"]'

# Guards (Q53): limits need usage metering (which also makes the operator
# remove caller-sent identity headers) and an OpenMeter, the bundled one with
# its meters' tag dimensions (spend is read by the subject groupBy key), and
# the key manager.
guard() { # guard NAME [--names VALUE] --set ...: the render fails and names limits.enabled (and VALUE)
  local name="$1"; shift
  local also="limits.enabled"
  if [ "${1:-}" = "--names" ]; then also="$2"; shift 2; fi
  local out
  if out="$(helm template nebari-llm-serving "$CHART" --namespace "$NS" -f "$WORK/base.yaml" --set limits.enabled=true "$@" 2>&1)"; then
    echo "FAIL: guard $name: the render succeeded" >&2; fail=1
  elif grep -q 'limits.enabled' <<<"$out" && grep -q -F "$also" <<<"$out"; then
    echo "PASS: guard $name"
  else
    echo "FAIL: guard $name: the error does not name limits.enabled and $also: $out" >&2; fail=1
  fi
}
guard "limits without usage.enabled" --set usage.enabled=false
guard "limits without an OpenMeter" --set usage.enabled=true --set openmeter.enabled=false
guard "limits with the bundled OpenMeter without its tag dimensions" --names openmeter.meters.tagDimensions \
  --set usage.enabled=true
guard "limits without the key manager" --names keyManager.enabled --set usage.enabled=true --set openmeter.meters.tagDimensions=true \
  --set keyManager.enabled=false --set keyManager.nebariApp.enabled=false
# An external OpenMeter (usage.openmeter.url) is not checked: the chart cannot
# see its meters, so the render goes through whatever tagDimensions says.
if helm template nebari-llm-serving "$CHART" --namespace "$NS" -f "$WORK/base.yaml" --set limits.enabled=true \
     --set usage.enabled=true --set openmeter.enabled=false --set usage.openmeter.url=http://openmeter.example.test >/dev/null 2>&1; then
  echo "PASS: limits with an external OpenMeter render without tagDimensions"
else
  echo "FAIL: limits with an external OpenMeter (usage.openmeter.url) failed to render" >&2; fail=1
fi

# A console in dev mode checks no sign-in or groups. Behind a key manager with
# sign-in, which passes every signed-in person's request on to the usage API,
# it would show everyone's usage to all of them: the chart refuses the pair,
# and renders it when the key manager is in dev mode too.
if out="$(helm template nebari-llm-serving "$CHART" --namespace "$NS" -f "$WORK/base.yaml" \
     --set openmeter.nebariapp.enabled=false --set openmeter.console.devMode=true 2>&1)"; then
  echo "FAIL: guard dev-mode console behind a key manager with sign-in: the render succeeded" >&2; fail=1
elif grep -q -F 'openmeter.console.devMode' <<<"$out" && grep -q -F 'keyManager.devMode.enabled' <<<"$out"; then
  echo "PASS: guard dev-mode console behind a key manager with sign-in"
else
  echo "FAIL: guard dev-mode console: the error does not name openmeter.console.devMode and keyManager.devMode.enabled: $out" >&2; fail=1
fi
if helm template nebari-llm-serving "$CHART" --namespace "$NS" -f "$WORK/base.yaml" \
     --set openmeter.nebariapp.enabled=false --set openmeter.console.devMode=true \
     --set keyManager.devMode.enabled=true >/dev/null 2>&1; then
  echo "PASS: dev-mode console renders with the key manager in dev mode"
else
  echo "FAIL: dev-mode console with the key manager in dev mode failed to render" >&2; fail=1
fi

# A devMode left on beside sign-in is ignored by the console, so it renders.
for signin in "openmeter.nebariapp.enabled=true,openmeter.nebariapp.hostname=usage.example.test" \
  "openmeter.nebariapp.enabled=false,openmeter.console.oidc.issuerURL=https://kc.example.test/realms/r,openmeter.console.oidc.clientID=c"; do
  if out="$(helm template nebari-llm-serving "$CHART" --namespace "$NS" -f "$WORK/base.yaml" \
       --set openmeter.console.devMode=true --set "$signin" 2>&1)" && ! grep -q CONSOLE_DEV_MODE <<<"$out"; then
    echo "PASS: leftover devMode renders with console sign-in (${signin%%,*})"
  else
    echo "FAIL: leftover devMode with console sign-in ($signin) failed to render, or turned dev mode on" >&2; fail=1
  fi
done

# Landing-page tile: an empty icon renders the pack's own icon as a data URI. A
# missing files/icon.svg would still render, as an empty image.
tile_icon() { # tile_icon ARG...: the key manager tile's icon with those args
  helm template nebari-llm-serving "$CHART" --namespace "$NS" -f "$WORK/base.yaml" \
    --set keyManager.nebariApp.enabled=true --set keyManager.nebariApp.hostname=keys.example.test "$@" \
    -s templates/key-manager-nebariapp.yaml | yq '.spec.landingPage.icon'
}
expect "tile: the built-in icon by default" "$(tile_icon)" "data:image/svg+xml;base64,$(base64 < "$CHART/files/icon.svg" | tr -d '\n')"
expect "tile: a custom icon wins" "$(tile_icon --set keyManager.nebariApp.landingPage.icon=https://cdn.example.test/i.svg)" "https://cdn.example.test/i.svg"

# Install notes (Q64): with limits on, the unpriced-model and catchAll
# warnings; the empty-modelResources warning only when the list is empty.
# helm template does not render NOTES.txt and helm install --dry-run needs a
# cluster, so a copy of the chart renders it through tpl as one YAML string.
cp -r "$CHART" "$WORK/notes-chart"
cp "$CHART/templates/NOTES.txt" "$WORK/notes-chart/files/notes-copy.txt"
printf 'notes: {{ tpl (.Files.Get "files/notes-copy.txt") . | toJson }}\n' > "$WORK/notes-chart/templates/notes-render.yaml"
notes() { # notes FILE...: NOTES.txt as an install with those values renders it
  local args=(-f "$WORK/base.yaml")
  for f in "$@"; do args+=(-f "$f"); done
  helm template nebari-llm-serving "$WORK/notes-chart" --namespace "$NS" "${args[@]}" \
    -s templates/notes-render.yaml | yq '.notes'
}
notes "$WORK/values-limits.yaml" > "$WORK/notes-limits.txt"
notes "$WORK/values-limits.yaml" <(printf 'openmeter:\n  modelResources: []\n') > "$WORK/notes-empty.txt"
notes > "$WORK/notes-off.txt"
has() { grep -q -F "$2" "$1" && echo yes || echo no; }
expect "notes: limits on names unpriced model resources" "$(has "$WORK/notes-limits.txt" "no priced feature")" "yes"
expect "notes: limits on names catchAll passthroughs" "$(has "$WORK/notes-limits.txt" "catchAll")" "yes"
expect "notes: limits on, modelResources set: no empty-list warning" "$(has "$WORK/notes-limits.txt" "openmeter.modelResources is empty")" "no"
expect "notes: limits on, modelResources empty: the empty-list warning" "$(has "$WORK/notes-empty.txt" "openmeter.modelResources is empty")" "yes"
expect "notes: limits off: no limits warning" "$(has "$WORK/notes-off.txt" "catchAll")" "no"

# grafanaDashboard.enabled: one ConfigMap the lgtm pack's Grafana loads into
# its Nebari folder, in the pack's namespace, with the dashboard file as is.
render dashboard <(printf 'grafanaDashboard:\n  enabled: true\nglobal:\n  namespace: llm-pack\n')
DASH="$(obj ConfigMap nebari-llm-serving-grafana-dashboard "$WORK/render-dashboard.yaml")"
expect "dashboard: namespace, label and folder" \
  "$(jq -r '[.metadata.namespace, .metadata.labels.grafana_dashboard, .metadata.annotations.grafana_folder] | join(" ")' <<<"$DASH")" "llm-pack 1 Nebari"
expect "dashboard: the uid is the file's name" "$(jq -r '.data["nebari-llm-traffic.json"] | fromjson | .uid' <<<"$DASH")" "nebari-llm-traffic"
expect "dashboard: the file renders unchanged" "$(jq -r '.data["nebari-llm-traffic.json"] | fromjson | tojson' <<<"$DASH")" \
  "$(jq -r tojson "$CHART/files/dashboards/nebari-llm-traffic.json")"
render dashboard-off
expect "dashboard: off by default" "$(grep -c 'grafana_dashboard' "$WORK/render-dashboard-off.yaml" || true)" "0"

exit $fail
