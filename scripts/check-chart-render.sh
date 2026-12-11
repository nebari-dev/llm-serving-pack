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

cat > "$WORK/values-limits.yaml" <<YAML
limits:
  enabled: true
  adminGroups: [team-admins, ops]
YAML

render unset
render set "$WORK/values-set.yaml"
render limits "$WORK/values-limits.yaml"

check "unset: no LLM_OIDC_JWKS_URL on any Deployment" "$WORK/render-unset.yaml" LLM_OIDC_JWKS_URL ""
check "unset: no OIDC_KEYS_URL on any Deployment" "$WORK/render-unset.yaml" OIDC_KEYS_URL ""
# Limits are optional: off, the key manager carries none of the limits env.
for v in LLM_LIMITS_ENABLED LLM_LIMITS_ADMIN_GROUPS LLM_LIMITS_CONFIGMAP; do
  check "unset: no $v on any Deployment" "$WORK/render-unset.yaml" "$v" ""
done
KM_DEPLOY="nebari-llm-serving-key-manager"
check "limits on: LLM_LIMITS_ENABLED on the key manager" "$WORK/render-limits.yaml" LLM_LIMITS_ENABLED "$KM_DEPLOY=true"
check "limits on: LLM_LIMITS_ADMIN_GROUPS joined" "$WORK/render-limits.yaml" LLM_LIMITS_ADMIN_GROUPS "$KM_DEPLOY=team-admins,ops"
check "limits on: LLM_LIMITS_CONFIGMAP is <fullname>-limits" "$WORK/render-limits.yaml" LLM_LIMITS_CONFIGMAP "$KM_DEPLOY=nebari-llm-serving-limits"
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
check "limits.enabled alone: LLM_IDENTITIES_CONFIGMAP on the key manager only" "$WORK/render-limits.yaml" LLM_IDENTITIES_CONFIGMAP "$KEY_MANAGER_DEPLOY=nebari-llm-serving-identities"

exit $fail
