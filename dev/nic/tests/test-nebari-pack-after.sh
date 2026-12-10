#!/usr/bin/env bash
# Tests for `make nebari-pack-after` (dev/nic/nebari-pack.sh after; spec call
# stack "after the pack Application", Q40, Q70, Q80):
#   - once the pack's namespace, PassthroughModel CRD and operator are there,
#     the mock provider is rendered from tests/journeys/install/mock-provider.yaml.tmpl
#     with the pack namespace and the recorded mock-vllm image, applied, and
#     its CA ConfigMap written;
#   - when they never come, the mock provider is not applied and the step
#     still exits 0;
#   - the Applications are waited on with a bound, their state and the
#     recorded deviations printed, and the step exits 0 converged or not;
#   - converged needs, besides Synced and Healthy, no operation Running and no
#     sync operation waiting, and the rendered pack Application synced at
#     its rendered targetRevision (a re-run at a new commit); the Applications
#     of examples/ai-gateway-prereqs.yaml have no wanted revision;
#   - a record without the mock image is refused;
#   - a record in release:<version> mode (PACK_RELEASE) skips the mock
#     provider and still waits on the Applications.
#
#   bash dev/nic/tests/test-nebari-pack-after.sh
#
# Runs the real nebari-pack.sh in a copied tree with a stub kubectl; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

SHA=0123456789abcdef0123456789abcdef01234567
tree="$work/tree"
mkdir -p "$tree/dev/nic" "$tree/tests/journeys/install" "$tree/examples" "$work/bin" "$work/home"
cp "$repo/dev/nic/nebari-pack.sh" "$repo/dev/nic/load-run-env.sh" "$repo/dev/nic/write-run-env.sh" \
  "$repo/dev/nic/render-pack-app.sh" "$tree/dev/nic/"
cp "$repo/tests/journeys/install/pack-application.yaml" \
  "$repo/tests/journeys/install/pack-application-release.yaml" "$repo/tests/journeys/install/values-release.yaml" \
  "$repo/tests/journeys/install/mock-provider.yaml.tmpl" "$tree/tests/journeys/install/"
cp "$repo/examples/ai-gateway-prereqs.yaml" "$tree/examples/"
GIE_TAG="$(yq 'select(.metadata.name == "gateway-api-inference-extension") | .spec.source.targetRevision' "$tree/examples/ai-gateway-prereqs.yaml")"
printf 'project_name: llm-pack-test\ndomain: pack.test\n' >"$work/nic-config.yaml"
run_dir="$tree/dev/.nebari"
"$tree/dev/nic/write-run-env.sh" v0.19.0 "$work/nic-config.yaml" "$run_dir" >/dev/null
"$tree/dev/nic/render-pack-app.sh" "$SHA" pack.test "$SHA" "$run_dir" >/dev/null

log="$work/calls"
cat >"$work/bin/kubectl" <<STUB
#!/usr/bin/env bash
echo "kubectl \$*" >>'$log'
args="\$*"
case "\$args" in
  *'get namespace '*) exit "\${NS_MISSING:-0}" ;;
  *'get crd passthroughmodels.llm.nebari.dev'*) echo True ;;
  *'get deployment nebari-llm-serving-operator'*) echo 1 ;;
  *'get secret mock-provider-api-key'*) exit 1 ;;
  *'create secret generic mock-provider-api-key'*) cat >'$work/apikey' ;;
  *'apply -f $run_dir/mock-provider.yaml'*) cp '$run_dir/mock-provider.yaml' '$work/applied.yaml' ;;
  *'wait certificate/mock-provider-tls'*) : ;;
  *'get secret mock-provider-tls'*) printf %s "\$(printf 'CERT' | base64)" ;;
  *'create configmap mock-provider-ca'*) echo "ca:\$(cat)" ;;
  *'apply -f -'*) cat >'$work/ca-applied' ;;
  *'get gateway nebari-gateway'*)
    # The shared listeners the operator adds. GW_FIXTURE names a JSON file to
    # answer with; GW_LATE_AFTER=n answers without llm-internal-https for the
    # first n polls (counted in $work/gwpolls). Default: both Programmed.
    n=\$(( \$(cat '$work/gwpolls' 2>/dev/null || echo 0) + 1 )); echo "\$n" >'$work/gwpolls'
    if [ -n "\${GW_LATE_AFTER:-}" ] && [ "\$n" -le "\${GW_LATE_AFTER}" ]; then
      echo '{"status":{"listeners":[{"name":"llm-https","conditions":[{"type":"Programmed","status":"True"}]}]}}'
    elif [ -n "\${GW_FIXTURE:-}" ]; then cat "\$GW_FIXTURE"
    else echo '{"status":{"listeners":[{"name":"llm-https","conditions":[{"type":"Programmed","status":"True"}]},{"name":"llm-internal-https","conditions":[{"type":"Programmed","status":"True"}]}]}}'
    fi ;;
  *'get configmap provision'*'.data.images'*)
    images='{"app=mock-provider": {"reference": "mock-vllm:$SHA"}}'
    printf %s "\${RECORD_IMAGES:-\$images}" ;;
  *'get configmap provision'*'.data.deviations'*) printf %s '["dev one", "dev two"]' ;;
  *'get configmap provision'*'.data.mode'*) printf %s "\${RECORD_MODE:-working-tree}" ;;
  *'-n argocd get application '*)
    name="\$(printf %s "\$args" | sed -E 's/.* get application ([^ ]+) .*/\1/')"
    # The synced revision is the rendered SHA unless STALE_APP names this
    # Application; PENDING_OP_APP gives it a sync operation not yet taken up.
    rev=$SHA; [ "\$name" = "\${STALE_APP:-}" ] && rev=fedcba9876543210fedcba9876543210fedcba98
    # PACK_APP_REV: the pack Application's synced revision (a release version).
    [ "\$name" = nebari-llm-serving ] && [ -n "\${PACK_APP_REV:-}" ] && rev="\$PACK_APP_REV"
    op=; [ "\$name" = "\${PENDING_OP_APP:-}" ] && op=',"operation":{"sync":{}}'
    # The targetRevision Argo CD last compared: the GIE tag of the prerequisites
    # file for the GIE CRDs Application unless GIE_COMPARED says otherwise.
    cmp=; [ "\$name" = gateway-api-inference-extension ] && cmp="\${GIE_COMPARED-$GIE_TAG}"
    printf '{"metadata":{"name":"%s"},"status":{"sync":{"status":"Synced","revision":"%s","comparedTo":{"source":{"targetRevision":"%s"}}},"health":{"status":"%s"},"operationState":{"phase":"%s"}}%s}' "\$name" "\$rev" "\$cmp" "\${HEALTH:-Healthy}" "\${PHASE:-Succeeded}" "\$op" ;;
esac
exit 0
STUB
chmod +x "$work/bin/kubectl"
# A short sleep, so the listener wait's 10 s poll interval does not slow the cases.
printf '#!/usr/bin/env bash\nexec /bin/sleep 0.3\n' >"$work/bin/sleep"
chmod +x "$work/bin/sleep"

after() {
  : >"$log"
  rm -f "$work/gwpolls"
  rm -f "$work/applied.yaml" "$work/apikey" "$work/ca-applied" "$run_dir/mock-provider.yaml"
  env -u PACK_RELEASE HOME="$work/home" PATH="$work/bin:$PATH" NEBARI_PACK_WAIT_TIMEOUT=0 NEBARI_PACK_MOCK_TIMEOUT=0 NEBARI_PACK_LISTENER_TIMEOUT=30 "$@" \
    "$tree/dev/nic/nebari-pack.sh" after >"$work/out" 2>&1
  rc=$?
}

# --- the pack is up and the Applications converge
after
check "converged: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "mock provider applied" [ -s "$work/applied.yaml" ]
check "rendered into the pack namespace" \
  bash -c "[ \"\$(yq -N '.metadata.namespace' '$work/applied.yaml' | sort -u)\" = nebari-llm-serving-system ]"
check "PassthroughModel host in the pack namespace" \
  bash -c "[ \"\$(yq 'select(.kind == \"PassthroughModel\") | .spec.provider.hostname' '$work/applied.yaml')\" = mock-provider.nebari-llm-serving-system.svc.cluster.local ]"
check "the recorded mock image" \
  bash -c "[ \"\$(yq 'select(.kind == \"Deployment\") | .spec.template.spec.containers[0].image' '$work/applied.yaml')\" = mock-vllm:$SHA ]"
check "caConfigMapName mock-provider-ca, served names unchanged" \
  bash -c "[ \"\$(yq ea -o=json -I=0 '[select(.kind == \"PassthroughModel\")] | .[0] | [.spec.provider.tls.caConfigMapName, .spec.models.declared]' '$work/applied.yaml')\" = '[\"mock-provider-ca\",[\"mock/small\",\"mock/large\"]]' ] || { yq ea -o=json -I=0 '[select(.kind == \"PassthroughModel\")] | .[0] | [.spec.provider.tls.caConfigMapName, .spec.models.declared]' '$work/applied.yaml' >&2; exit 1; }"
check "no placeholder left" bash -c "! grep -q '%%' '$work/applied.yaml'"
check "rendered header" bash -c "head -n1 '$work/applied.yaml' | grep -q '^# Rendered by dev/nic/nebari-pack.sh'"
check "API key Secret created when absent" [ -s "$work/apikey" ]
check "CA ConfigMap applied" grep -q "ca:" "$work/ca-applied"
check "every kubectl call names the context" bash -c "[ -s '$log' ] && ! grep -v -- '--context kind-llm-pack-test' '$log'"
check "waits on the four Applications" bash -c "for a in envoy-ai-gateway-crds envoy-ai-gateway gateway-api-inference-extension nebari-llm-serving; do grep -q \"get application \$a \" '$log' || exit 1; done"
check "says converged" grep -q "Synced and Healthy" "$work/out"
check "prints the recorded deviations" bash -c "grep -q '  - dev one' '$work/out' && grep -q '  - dev two' '$work/out'"

# --- not converged within the bound: still exit 0, state printed
after HEALTH=Progressing
check "not converged: exit 0" [ "$rc" -eq 0 ]
check "not converged: says so" grep -q "NOT converged" "$work/out"
check "not converged: prints the state" grep -q "Progressing" "$work/out"

# --- a re-run at a new commit, before Argo CD has caught up: Synced and
# Healthy for the previous revision, or with the sync still running or not yet
# taken up, is not converged
after STALE_APP=nebari-llm-serving
check "nebari-llm-serving synced at another revision: exit 0" [ "$rc" -eq 0 ]
check "nebari-llm-serving synced at another revision: NOT converged" grep -q "NOT converged" "$work/out"
after STALE_APP=envoy-ai-gateway
check "an AI Gateway Application at its own chart revision: converged" grep -q "Synced and Healthy" "$work/out"
# Argo CD reports the GIE tag as the commit it resolves to, so the GIE CRDs
# Application has no wanted revision in this wait.
after STALE_APP=gateway-api-inference-extension
check "the GIE CRDs Application at the commit its tag resolves to: converged" grep -q "Synced and Healthy" "$work/out"
# A GIE_VERSION bump on a re-used cluster: kubectl apply moved the tag, but
# Argo CD has not compared since and still reads Synced for the old tag.
check "the prerequisites file names a GIE tag" [ -n "$GIE_TAG" ]
after GIE_COMPARED=v0.0.1-old
check "GIE targetRevision changed, comparedTo still the old tag: exit 0" [ "$rc" -eq 0 ]
check "GIE targetRevision changed, comparedTo still the old tag: NOT converged" grep -q "NOT converged" "$work/out"
check "GIE targetRevision changed, comparedTo still the old tag: prints the old tag" grep -q "v0.0.1-old" "$work/out"
after GIE_COMPARED=
check "GIE never compared: NOT converged" grep -q "NOT converged" "$work/out"
after GIE_COMPARED="$GIE_TAG"
check "GIE comparedTo equals the tag: converged" grep -q "Synced and Healthy" "$work/out"
after PHASE=Running
check "operation Running: NOT converged" grep -q "NOT converged" "$work/out"
check "operation Running: prints the phase" grep -q "Running" "$work/out"
after PENDING_OP_APP=nebari-llm-serving
check "sync operation not yet taken up: NOT converged" grep -q "NOT converged" "$work/out"

# --- the shared listeners llm-https and llm-internal-https on the Gateway
# (operator bug nebari-dev/llm-serving-pack#326: the second one can arrive
# minutes late, and the suite builds its TLS trust once at session start)
after
check "listeners Programmed at once: exit 0" [ "$rc" -eq 0 ]
check "listeners Programmed at once: says so" grep -q "shared listeners llm-https and llm-internal-https Programmed after" "$work/out"
check "listeners: asks the nebari-gateway Gateway with the context" \
  grep -q -- "--context kind-llm-pack-test -n envoy-gateway-system get gateway nebari-gateway" "$log"
after GW_LATE_AFTER=2
check "listener late: exit 0" [ "$rc" -eq 0 ]
check "listener late: waited for it" bash -c "[ \"\$(cat '$work/gwpolls')\" -ge 3 ]"
check "listener late: success message" grep -q "shared listeners llm-https and llm-internal-https Programmed after" "$work/out"
after GW_LATE_AFTER=1000 NEBARI_PACK_LISTENER_TIMEOUT=1
check "listener never present: exit 0" [ "$rc" -eq 0 ]
check "listener never present: names it and the issue" \
  grep -q "shared listener(s) llm-internal-https NOT Programmed within 1s; exiting 0 (the suite will report the host as unserved; see nebari-dev/llm-serving-pack#326)" "$work/out"
check "listener never present: reports absent" grep -q "llm-internal-https.*absent" "$work/out"
check "listener never present: reports the other as True" grep -q "llm-https.*True" "$work/out"
echo '{"status":{"listeners":[{"name":"llm-https","conditions":[{"type":"Programmed","status":"True"}]},{"name":"llm-internal-https","conditions":[{"type":"Programmed","status":"False"}]}]}}' >"$work/gw-false.json"
after GW_FIXTURE="$work/gw-false.json" NEBARI_PACK_LISTENER_TIMEOUT=1
check "listener Programmed=False: exit 0" [ "$rc" -eq 0 ]
check "listener Programmed=False: NOT Programmed" grep -q "shared listener(s) llm-internal-https NOT Programmed within 1s" "$work/out"
check "listener Programmed=False: reports False" grep -q "llm-internal-https.*False" "$work/out"

# --- the pack never came up: no mock provider, still exit 0
after NS_MISSING=1 HEALTH=Degraded
check "no pack namespace: exit 0" [ "$rc" -eq 0 ]
check "no pack namespace: mock provider not applied" [ ! -e "$work/applied.yaml" ]
check "no pack namespace: says so" grep -q "mock provider NOT applied" "$work/out"

# --- a record without the mock image: refused
after RECORD_IMAGES='{}'
check "no mock image in the record: refused" [ "$rc" -ne 0 ]
check "no mock image in the record: names the record" grep -q "llm-journeys/provision" "$work/out"
check "no mock image in the record: nothing applied" [ ! -e "$work/applied.yaml" ]

# --- PACK_RELEASE mode (the record's mode is release:<version>): the mock
# provider is skipped (no before-stage test uses it, and the release may lack
# what it needs; the upgrade run applies it), the Applications are still
# waited on, the pack one at the release version, and the step exits 0
"$tree/dev/nic/render-pack-app.sh" "$SHA" pack.test "$SHA" "$run_dir" 0.2.0 >/dev/null
after RECORD_MODE=release:0.2.0 PACK_APP_REV=0.2.0
check "release mode: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "release mode: mock provider not applied" [ ! -e "$work/applied.yaml" ]
check "release mode: no API key Secret made" [ ! -e "$work/apikey" ]
check "release mode: says the mock provider is skipped" grep -q "mock provider skipped" "$work/out"
check "release mode: converged at the release version" grep -q "Synced and Healthy" "$work/out"
check "release mode: every kubectl call names the context" bash -c "! grep -v -- '--context kind-llm-pack-test' '$log'"
"$tree/dev/nic/render-pack-app.sh" "$SHA" pack.test "$SHA" "$run_dir" >/dev/null

# --- the rendered Applications missing: refused, naming the before target
mv "$run_dir/pack-application.yaml" "$work/pack.bak"
after
check "not rendered: refused" [ "$rc" -ne 0 ]
check "not rendered: names nebari-pack-before" grep -q "nebari-pack-before" "$work/out"
mv "$work/pack.bak" "$run_dir/pack-application.yaml"

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
