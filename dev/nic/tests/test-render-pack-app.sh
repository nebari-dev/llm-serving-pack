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

# --- PACK_RELEASE mode (Q79, Q93, Q95): a fifth argument, the release
# version, makes the pack file the release-mode Application (the published OCI
# chart at that version, as installation.md 8.1) with the minimal release
# values; the GIE file is still at the commit.
version="0.2.0"
rel="$work/rel"
"$render" "$sha" "$domain" "$tag" "$rel" "$version" >"$work/log" 2>&1
rc=$?
check "release: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/log" >&2
rpack="$rel/pack-application.yaml"
rgie="$rel/gie-crds-application.yaml"
check "release: both files, nothing else" eq "$(ls "$rel" 2>/dev/null | tr '\n' ' ')" "gie-crds-application.yaml pack-application.yaml "
check "release: pack exactly one document" eq "$(yq ea '[.] | length' "$rpack")" "1"
check "release: pack kind Application" eq "$(yq '.kind' "$rpack")" "Application"
check "release: pack one spec.source, no spec.sources" eq "$(yq '.spec.source | type' "$rpack")/$(yq '.spec | has("sources")' "$rpack")" "!!map/false"
check "release: OCI repository as installation.md 8.1" eq "$(yq '.spec.source.repoURL' "$rpack")" "quay.io/nebari/charts"
check "release: chart nebari-llm-serving" eq "$(yq '.spec.source.chart' "$rpack")" "nebari-llm-serving"
check "release: targetRevision is the release version" eq "$(yq '.spec.source.targetRevision' "$rpack")" "$version"
check "release: no Git path" eq "$(yq '.spec.source | has("path")' "$rpack")" "false"
check "release: no placeholder left" bash -c "! grep -q '%%' '$rpack'"
check "release: rendered header names both inputs" \
  bash -c "head -n1 '$rpack' | grep -qF 'from tests/journeys/install/pack-application-release.yaml and values-release.yaml'"
for expr in .metadata .spec.project .spec.destination .spec.syncPolicy .spec.source.helm.releaseName; do
  check "release: pack $expr as installation.md 8.1 (same Application name, Q93)" same_as_doc "$rpack" "$work/doc-pack.yaml" "$expr"
done
check "release: same Application name as the working-tree pack file" \
  eq "$(yq '.metadata.name' "$rpack")" "$(yq '.metadata.name' "$work/out2/pack-application.yaml")"
yq '.spec.source.helm.values' "$rpack" >"$work/rvalues.yaml"
rv() { yq "$1" "$work/rvalues.yaml"; }
check "release values: baseDomain" eq "$(rv '.platform.baseDomain')" "$domain"
check "release values: clusterIssuer nebari-ca-issuer (deviation 3)" eq "$(rv '.platform.tls.clusterIssuer')" "nebari-ca-issuer"
check "release values: storage class standard (deviation 4)" eq "$(rv '.defaults.storage.storageClassName')" "standard"
check "release values: OIDC issuer" eq "$(rv '.auth.oidc.issuerURL')" "https://keycloak.$domain/realms/nebari"
check "release values: frontend Keycloak URL" eq "$(rv '.frontend.keycloak.url')" "https://keycloak.$domain"
check "release values: key-manager host" eq "$(rv '.keyManager.nebariApp.hostname')" "llm-keys.$domain"
check "release values: key-manager JWKS from the in-cluster Keycloak" eq "$(rv '.keyManager.keycloak.url')" "$kc"
check "release values: no image override (the release chart's pinned images, Q79)" \
  eq "$(rv '[.. | select(type == "!!map" and has("image"))] | length')" "0"
check "release values: the image tag appears nowhere" bash -c "! grep -qF -- '$tag' '$rpack'"
check "release values: no usage or OpenMeter (a feature the release may lack, Q79)" \
  eq "$(rv 'has("usage") or has("openmeter")')" "false"
check "release values: no webhook issuer (0.1.4 has no such key)" eq "$(rv '.operator | has("webhook")')" "false"
check "release values: no in-cluster JWKS URL keys 0.1.4 lacks" \
  eq "$(rv '(.auth.oidc | has("jwksURL"))')" "false"
# Only keys the chart knows: every leaf path of the release values is a path
# of the chart's values.yaml at this commit (the keys the next release ships).
chart_paths="$(yq -o json '.' "$repo/charts/nebari-llm-serving/values.yaml" |
  jq -r 'paths | map(tostring) | join(".")' | sort -u)"
unknown="$(yq -o json '.' "$work/rvalues.yaml" | jq -r 'paths(scalars) | map(tostring) | join(".")' |
  sort -u | comm -23 - <(printf '%s\n' "$chart_paths"))"
check "release values: every key is a chart value" eq "$unknown" ""
check "release: GIE file at the commit, not the release" eq "$(yq '.spec.source.targetRevision' "$rgie")" "$sha"
check "release: GIE file the same as the working-tree render" cmp -s "$rgie" "$work/out2/gie-crds-application.yaml"
if helm template nebari-llm-serving "$repo/charts/nebari-llm-serving" \
  --namespace "$(yq '.spec.destination.namespace' "$rpack")" -f "$work/rvalues.yaml" >/dev/null 2>"$work/helm.err"; then
  pass "release: the chart at this commit renders with the release values"
else
  fail "release: the chart at this commit renders with the release values: $(cat "$work/helm.err")"
fi
"$render" "$sha" "$domain" "$tag" "$work/rel2" "$version" >/dev/null 2>&1
check "release: same inputs, same bytes" cmp -s "$rpack" "$work/rel2/pack-application.yaml"
refused_release() { # refused_release NAME VERSION
  local d="$work/refused-rel-$RANDOM"
  "$render" "$sha" "$domain" "$tag" "$d" "$2" >"$work/log" 2>&1
  local r=$?
  check "$1: refused (exit 1)" [ "$r" -eq 1 ]
  check "$1: nothing written" bash -c "[ ! -e '$d/pack-application.yaml' ] && [ ! -e '$d/gie-crds-application.yaml' ]"
}
refused_release "release version with a v prefix" "v0.2.0"
refused_release "release version with a slash" "0.2/0"
refused_release "release version a branch name" "main"
"$render" "$sha" "$domain" "$tag" "$work/six" "$version" extra >/dev/null 2>&1
check "six arguments: usage error (exit 2)" [ "$?" -eq 2 ]
# A refused release render removes what an earlier render left.
"$render" "$sha" "$domain" "$tag" "$rel" "v0.2.0" >/dev/null 2>&1
check "refused release re-render leaves no stale file" bash -c "[ ! -e '$rpack' ] && [ ! -e '$rgie' ]"

# --- nothing is written under tests/journeys/install
check "tests/journeys/install unchanged" eq "$(snapshot)" "$before"

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
