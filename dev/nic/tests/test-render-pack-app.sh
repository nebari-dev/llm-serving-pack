#!/usr/bin/env bash
# Tests for dev/nic/render-pack-app.sh, which renders the journey pack
# Application and the GIE CRDs Application into the run directory (spec Test
# approach row "Journey pack Application and GIE CRDs Application"; Q93, Q95).
#
#   bash dev/nic/tests/test-render-pack-app.sh
#
# Runs the real script on the real templates in tests/journeys/install/.
# Needs bash, yq (mikefarah v4) and helm (for the chart render check); no
# cluster, no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"
render="$repo/dev/nic/render-pack-app.sh"
install_dir="$repo/tests/journeys/install"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

sha="0123456789abcdef0123456789abcdef01234567"
domain="journey.test"
tag="0123456789ab-dirty-feedc0ffee12"
repo_url="https://github.com/nebari-dev/llm-serving-pack.git"

snapshot() { (cd "$install_dir" && find . -type f -print0 | sort -z | xargs -0 sha256sum) 2>/dev/null; }
before="$(snapshot)"

out="$work/out"
"$render" "$sha" "$domain" "$tag" "$out" >"$work/log" 2>&1
rc=$?
check "render: exit 0" [ "$rc" -eq 0 ]
pack="$out/pack-application.yaml"
gie="$out/gie-crds-application.yaml"
check "both files land in the given directory" [ -f "$pack" ] && [ -f "$gie" ]
check "nothing else lands in the given directory" eq "$(ls "$out" | tr '\n' ' ')" "gie-crds-application.yaml pack-application.yaml "

# --- the pack Application: the add-software-pack input rules
check "pack: exactly one document" eq "$(yq ea '[.] | length' "$pack")" "1"
check "pack: kind Application" eq "$(yq '.kind' "$pack")" "Application"
check "pack: apiVersion argoproj.io/v1alpha1" eq "$(yq '.apiVersion' "$pack")" "argoproj.io/v1alpha1"
check "pack: one spec.source" eq "$(yq '.spec.source | type' "$pack")" "!!map"
check "pack: no spec.sources" eq "$(yq '.spec | has("sources")' "$pack")" "false"
check "pack: targetRevision is the given commit" eq "$(yq '.spec.source.targetRevision' "$pack")" "$sha"
check "pack: repoURL is the pack's GitHub repository" eq "$(yq '.spec.source.repoURL' "$pack")" "$repo_url"
check "pack: path is the chart" eq "$(yq '.spec.source.path' "$pack")" "charts/nebari-llm-serving"
check "pack: no chart key (a Git source)" eq "$(yq '.spec.source | has("chart")' "$pack")" "false"
check "pack: no placeholder left" bash -c "! grep -q '%%' '$pack'"

# The values block, read as YAML of its own.
yq '.spec.source.helm.values' "$pack" >"$work/values.yaml"
v() { yq "$1" "$work/values.yaml"; }
for key in operator keyManager frontend; do
  check "values: $key image tag" eq "$(v ".$key.image.tag")" "$tag"
  check "values: $key pullPolicy IfNotPresent" eq "$(v ".$key.image.pullPolicy")" "IfNotPresent"
  check "values: $key image repository left at the chart default" eq "$(v ".$key.image | has(\"repository\")")" "false"
done
for key in setup console; do
  check "values: openmeter.$key image tag" eq "$(v ".openmeter.$key.image.tag")" "$tag"
done
check "values: model-downloader left at its chart default (Q78)" eq "$(v 'has("modelDownloader")')" "false"
check "values: baseDomain" eq "$(v '.platform.baseDomain')" "$domain"
check "values: clusterIssuer nebari-ca-issuer (deviation 3, Q102)" eq "$(v '.platform.tls.clusterIssuer')" "nebari-ca-issuer"
check "values: no webhook issuer set (Q102)" eq "$(v '.operator | has("webhook")')" "false"
check "values: storage class standard (deviation 4)" eq "$(v '.defaults.storage.storageClassName')" "standard"
check "values: one frontend block with the Keycloak URL" eq "$(v '.frontend.keycloak.url')" "https://keycloak.$domain"
check "values: OIDC issuer" eq "$(v '.auth.oidc.issuerURL')" "https://keycloak.$domain/realms/nebari"
kc="http://keycloak-keycloakx-http.keycloak.svc.cluster.local:8080"
check "values: auth.oidc.jwksURL is the in-cluster certs URL (Q85, Q106)" eq "$(v '.auth.oidc.jwksURL')" "$kc/realms/nebari/protocol/openid-connect/certs"
check "values: keyManager.keycloak.url is the in-cluster base URL, no realm path" eq "$(v '.keyManager.keycloak.url')" "$kc"
check "values: openmeter.console.oidc.keysURL is the in-cluster certs URL (Q91)" eq "$(v '.openmeter.console.oidc.keysURL')" "$kc/realms/nebari/protocol/openid-connect/certs"
check "values: console discoveryURL left empty (Q91)" eq "$(v '.openmeter.console.oidc | has("discoveryURL")')" "false"
check "values: usage on" eq "$(v '.usage.enabled')" "true"
check "values: OpenMeter on" eq "$(v '.openmeter.enabled')" "true"
check "values: usage console published by its NebariApp" eq "$(v '.openmeter.nebariapp.enabled')" "true"
check "values: usage console host" eq "$(v '.openmeter.nebariapp.hostname')" "usage.$domain"
check "values: console sign-in groups left at the chart default" eq "$(v '.openmeter.nebariapp | has("auth")')" "false"
check "values: key-manager host" eq "$(v '.keyManager.nebariApp.hostname')" "llm-keys.$domain"
check "values: no duplicate keys" bash -c "! grep -E '^[a-zA-Z]+:' '$work/values.yaml' | sort | uniq -d | grep -q ."

# --- same name, project, destination, sync policy and metadata as installation.md 8.1
docs="$repo/docs/src/content/docs/installation.md"
# Every yaml code block of a section, as one multi-document stream. The docs'
# pin tokens (%%pin:KEY%%, filled by the docs build) are not YAML; they become
# a plain word.
section_yaml() { # section_yaml "### 8.1"
  awk -v head="$1" '
    index($0, head) == 1 { in_s = 1; next }
    in_s && /^#{2,3} / { exit }
    in_s && /^```yaml/ { in_b = 1; print "---"; next }
    in_b && /^```/ { in_b = 0; next }
    in_b { print }
  ' "$docs" | sed -E 's/%%pin:[A-Z_]+%%/pin/g'
}
section_yaml "### 8.1" | yq 'select(.metadata.name == "nebari-llm-serving")' >"$work/doc-pack.yaml"
section_yaml "### 4.1" | yq 'select(.metadata.name == "gateway-api-inference-extension")' >"$work/doc-gie.yaml"
same_as_doc() { # same_as_doc FILE DOCFILE EXPR
  eq "$(yq -o json -I0 "$3" "$1")" "$(yq -o json -I0 "$3" "$2")"
}
for expr in .metadata .spec.project .spec.destination .spec.syncPolicy .spec.source.helm.releaseName; do
  check "pack: $expr as installation.md 8.1" same_as_doc "$pack" "$work/doc-pack.yaml" "$expr"
done

# --- the GIE CRDs Application
check "gie: exactly one document" eq "$(yq ea '[.] | length' "$gie")" "1"
check "gie: kind Application" eq "$(yq '.kind' "$gie")" "Application"
check "gie: targetRevision is the same commit" eq "$(yq '.spec.source.targetRevision' "$gie")" "$sha"
check "gie: source is the pack repository" eq "$(yq '.spec.source.repoURL' "$gie")" "$repo_url"
check "gie: path tests/journeys/install/gie" eq "$(yq '.spec.source.path' "$gie")" "tests/journeys/install/gie"
check "gie: kustomization exists at that path" [ -f "$repo/tests/journeys/install/gie/kustomization.yaml" ]
check "gie: no placeholder left" bash -c "! grep -q '%%' '$gie'"
for expr in .metadata .spec.project .spec.destination .spec.syncPolicy; do
  check "gie: $expr as installation.md 4.1" same_as_doc "$gie" "$work/doc-gie.yaml" "$expr"
done

# --- the chart renders with these values (the template stays installable)
if helm template nebari-llm-serving "$repo/charts/nebari-llm-serving" \
  --namespace "$(yq '.spec.destination.namespace' "$pack")" -f "$work/values.yaml" >"$work/chart.yaml" 2>"$work/helm.err"; then
  pass "chart renders with the rendered values"
else
  fail "chart renders with the rendered values: $(cat "$work/helm.err")"
fi

# --- the same inputs give the same bytes
"$render" "$sha" "$domain" "$tag" "$work/out2" >/dev/null 2>&1
check "same inputs, same bytes (pack)" cmp -s "$pack" "$work/out2/pack-application.yaml"
check "same inputs, same bytes (gie)" cmp -s "$gie" "$work/out2/gie-crds-application.yaml"
cp "$pack" "$work/pack.first"
"$render" "$sha" "$domain" "$tag" "$out" >/dev/null 2>&1
check "re-render into the same directory: same bytes" cmp -s "$work/pack.first" "$pack"

# --- refusals write nothing
refused() { # refused NAME SHA DOMAIN TAG
  local d="$work/refused-$RANDOM"
  "$render" "$2" "$3" "$4" "$d" >"$work/log" 2>&1
  local r=$?
  check "$1: refused" [ "$r" -ne 0 ]
  check "$1: nothing written" bash -c "[ ! -e '$d/pack-application.yaml' ] && [ ! -e '$d/gie-crds-application.yaml' ]"
}
refused "empty revision" "" "$domain" "$tag"
refused "branch name as revision" "main" "$domain" "$tag"
refused "short SHA as revision" "${sha:0:12}" "$domain" "$tag"
refused "empty domain" "$sha" "" "$tag"
refused "domain with a slash" "$sha" "a/b" "$tag"
refused "empty image tag" "$sha" "$domain" ""
refused "image tag with a colon" "$sha" "$domain" "a:b"
"$render" "$sha" "$domain" >/dev/null 2>&1
check "two arguments: usage error (exit 2)" [ "$?" -eq 2 ]

# --- a refused re-render removes the files an earlier render left
"$render" "" "$domain" "$tag" "$out" >/dev/null 2>&1
check "refused re-render leaves no stale file" bash -c "[ ! -e '$pack' ] && [ ! -e '$gie' ]"

# --- nothing is written under tests/journeys/install
check "tests/journeys/install unchanged" eq "$(snapshot)" "$before"

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
