#!/usr/bin/env bash
# Install the pack on the local NIC cluster the way add-software-pack does
# (spec: the `make nebari-pack` call stack; Q93, Q94, Q95, Q97). One step per
# call, so the phase 2 workflow can run `before` and `after` around the
# add-software-pack sub-action, which takes the place of `apply` there:
#
#   dev/nic/nebari-pack.sh before    make -C dev nebari-pack-before
#   dev/nic/nebari-pack.sh apply     make -C dev nebari-pack-apply
#   dev/nic/nebari-pack.sh after     make -C dev nebari-pack-after
#
# Every step first reads dev/.nebari/run.env through dev/nic/load-run-env.sh
# and stops, naming the file and dev/nic/write-run-env.sh, before any other
# call when the file or a key is missing (Q97). PACK_RELEASE (the F13
# starting point, Q79, Q82) is refused until Slice 13 builds it. Every kubectl
# call names the NIC cluster's context ($NIC_CONTEXT), never the current one.
#
# before: first removes the rendered files of an earlier run, so a refused or
#   failed step leaves none for `apply`; reads HEAD once (`git rev-parse
#   HEAD`: the chart revision, the GIE CRDs revision and the base of the
#   image tag), runs the source check first
#   against the repoURL of tests/journeys/install/pack-application.yaml (the
#   one place the repository is named), renders the two Applications into
#   dev/.nebari/, creates namespace llm-journeys, applies
#   examples/envoy-ai-gateway.yaml and the GIE CRDs Application, commits the
#   envoy-gateway overlay and refreshes and waits on it, commits the
#   access-log entry and refreshes and waits on it, makes sure the Keycloak
#   group `llm` exists, builds and loads the six images, and writes the
#   provisioning record (Q84: before the pack Application and any wait). It
#   prints the deviations it recorded.
# apply: dev/nic/apply-pack-app.sh on the rendered pack Application (the local
#   copy of the sub-action's apply step); no wait.
# after: the mock provider from tests/journeys/install/mock-provider.yaml.tmpl
#   with its CA ConfigMap and PassthroughModel, once the pack's namespace,
#   PassthroughModel CRD and operator are there (a bounded wait; when they do
#   not come, it says so and does not apply it); then a bounded wait for the
#   four Applications (Synced and Healthy, no operation Running or Terminating,
#   no requested sync waiting, and the two rendered ones synced at their
#   rendered targetRevision), printing their state and the recorded
#   deviations, and exit 0 even when they have not converged (Q70: F1 judges
#   it).
#
# Timeouts (seconds): NEBARI_PACK_WAIT_TIMEOUT (default 600) for the
# Applications, NEBARI_PACK_MOCK_TIMEOUT (default 600) for the pack's
# namespace, CRD and operator before the mock provider. Failures before the
# Applications wait (the source check, a GitOps commit, a refresh wait, an
# image build, a rejected kubectl apply) fail the step.
set -euo pipefail

me="nebari-pack.sh"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
run_dir="$repo/dev/.nebari"
install_dir="$repo/tests/journeys/install"

if [ $# -ne 1 ] || ! [[ "$1" =~ ^(before|apply|after)$ ]]; then
  echo "usage: $me before|apply|after" >&2
  exit 2
fi
step="$1"

# shellcheck source=dev/nic/load-run-env.sh
. "$here/load-run-env.sh" "$run_dir" || exit 1

if [ -n "${PACK_RELEASE:-}" ]; then
  echo "$me: PACK_RELEASE=$PACK_RELEASE: PACK_RELEASE mode is built in Slice 13; run without it" >&2
  exit 1
fi

KUBECTL=(kubectl --context "$NIC_CONTEXT")
JOURNEYS_NS=llm-journeys
pack_file="$run_dir/pack-application.yaml"
gie_file="$run_dir/gie-crds-application.yaml"

say() { echo "$me: $*"; }
refuse() { echo "$me: $*" >&2; exit 1; }

# timed LABEL CMD...: run CMD and print how long it took.
timed() {
  local label="$1" start=$SECONDS
  shift
  "$@"
  say "$label: done in $((SECONDS - start))s"
}

need_rendered() {
  [ -f "$pack_file" ] && [ -f "$gie_file" ] ||
    refuse "$pack_file or $gie_file not found; run make -C dev nebari-pack-before first"
}

step_before() {
  local sha repo_url gie_url tag collector_svc collector_ns work
  # A previous run's rendered files go first, so a refused or failed step
  # leaves none for nebari-pack-apply to apply at the old commit.
  rm -f "$pack_file" "$gie_file"
  sha="$(git -C "$repo" rev-parse HEAD)"
  repo_url="$(yq '.spec.source.repoURL' "$install_dir/pack-application.yaml")"
  gie_url="$(yq '.spec.source.repoURL' "$install_dir/gie-crds-application.yaml")"
  [ "$gie_url" = "$repo_url" ] ||
    refuse "the two Application templates name different repositories ($repo_url, $gie_url); the source check asks one"

  # The source check first: the GIE CRDs Application below already reads the
  # commit from GitHub (Q94, Q95).
  timed "source check ($repo_url at $sha)" "$here/check-source.sh" "$repo" "$repo_url" "$sha"

  tag="$("$here/image-tag.sh" "$repo" "$sha")"
  say "commit $sha, image tag $tag"
  "$here/render-pack-app.sh" "$sha" "$NIC_DOMAIN" "$tag" "$run_dir"

  "${KUBECTL[@]}" create namespace "$JOURNEYS_NS" --dry-run=client -o yaml | "${KUBECTL[@]}" apply -f - >/dev/null

  # (1) Dependencies: the two AI Gateway Applications as published, then the
  # GIE CRDs Application at the commit (installation.md 4.1).
  "${KUBECTL[@]}" apply -f "$repo/examples/envoy-ai-gateway.yaml"
  "${KUBECTL[@]}" apply -f "$gie_file"

  # (2) The two NIC-owned files (installation.md 6.1 to 6.3; usage.mdx).
  timed "envoy-gateway overlay" "$here/add-overlay.sh" "$NIC_GITOPS_DIR" envoy-gateway \
    "$repo/examples/envoy-gateway-overlay.yaml" 20-ai-gateway.yaml
  timed "envoy-gateway refresh" "$here/refresh-envoy-gateway.sh" "$NIC_CONTEXT"
  collector_svc="$(yq '[.. | select(type == "!!map" and has("backendRefs")) | .backendRefs[0]] | .[0].name' \
    "$repo/examples/usage-access-log.yaml")"
  collector_ns="$(yq '[.. | select(type == "!!map" and has("backendRefs")) | .backendRefs[0]] | .[0].namespace' \
    "$repo/examples/usage-access-log.yaml")"
  timed "access-log entry" "$here/add-access-log.sh" "$NIC_GITOPS_DIR" "$collector_svc" "$collector_ns"
  timed "access-log refresh" "$here/refresh-access-log.sh" "$NIC_CONTEXT" "$collector_svc" "$collector_ns"

  # (3) The Keycloak group (installation.md 7.2).
  timed "Keycloak group llm" "$here/keycloak-group.sh" "$NIC_CONTEXT" llm

  # (4) The six images.
  work="$(mktemp -d)"
  # shellcheck disable=SC2064 # expand now: $work is local
  trap "rm -rf '$work'" EXIT
  timed "images" "$here/build-images.sh" "$repo" "$tag" "$NIC_CLUSTER" "$work/images.json"

  # (5) The provisioning record, before the pack Application and any wait (Q84).
  local deviations=(
    "chart from the pack's GitHub repository at the commit under test ($sha), not the published OCI chart"
    "images built from the commit (tag $tag) and loaded into kind, not pulled from a registry"
    "platform.tls.clusterIssuer: nebari-ca-issuer"
    "storage class standard"
    "no GPU operator; models run the mock vLLM image"
    "mock provider for F9 (PassthroughModel mock-provider)"
    "model-downloader at its chart default"
    "Applications applied with kubectl, not stored in pack-apps/ of the GitOps repo; the pack Application applied with a sync request as add-software-pack applies it; the GIE kustomization read from the pack repository, not the cluster-config repo"
  )
  if [ -n "$NIC_VERSION_OVERRIDE" ]; then
    deviations+=("NIC_VERSION=$NIC_VERSION_OVERRIDE (override of the latest NIC release)")
  fi
  jq -n --arg nic_tag "$NIC_TAG" --arg sha "$sha" --slurpfile images "$work/images.json" \
    '{mode: "working-tree", nic_tag: $nic_tag, chart_revision: $sha, gie_revision: $sha,
      deviations: $ARGS.positional, skipped: [], images: $images[0]}' \
    --args "${deviations[@]}" >"$work/record.json"
  "$repo/dev/write-provision-record.sh" "$NIC_CONTEXT" "$work/record.json"

  say "deviations from installation.md (recorded in $JOURNEYS_NS/provision):"
  printf '  - %s\n' "${deviations[@]}"
}

step_apply() {
  need_rendered
  "$here/apply-pack-app.sh" "$NIC_CONTEXT" "$pack_file"
}

# The mock provider (7): needs the pack's namespace, its PassthroughModel CRD
# and the operator, whose webhook admits the PassthroughModel.
mock_provider() {
  local ns="$1" release="$2" mock_image="$3" timeout="${NEBARI_PACK_MOCK_TIMEOUT:-600}" start=$SECONDS last=""
  while :; do
    if ! "${KUBECTL[@]}" get namespace "$ns" >/dev/null 2>&1; then
      last="namespace $ns not found"
    elif [ "$("${KUBECTL[@]}" get crd passthroughmodels.llm.nebari.dev \
      -o jsonpath='{.status.conditions[?(@.type=="Established")].status}' 2>/dev/null)" != True ]; then
      last="CRD passthroughmodels.llm.nebari.dev not Established"
    elif [ "$("${KUBECTL[@]}" -n "$ns" get deployment "$release-operator" \
      -o jsonpath='{.status.availableReplicas}' 2>/dev/null)" -ge 1 ] 2>/dev/null; then
      break
    else
      last="deployment $ns/$release-operator not available"
    fi
    if [ $((SECONDS - start)) -ge "$timeout" ]; then
      say "mock provider NOT applied: after ${timeout}s, $last (the pack did not come up; F1 reports it)"
      return 0
    fi
    sleep 5
  done
  say "pack namespace, PassthroughModel CRD and operator ready after $((SECONDS - start))s"

  if ! "${KUBECTL[@]}" -n "$ns" get secret mock-provider-api-key >/dev/null 2>&1; then
    # The gateway sends this upstream; the mock does not check it.
    openssl rand -hex 24 | tr -d '\n' |
      "${KUBECTL[@]}" -n "$ns" create secret generic mock-provider-api-key --from-file=apiKey=/dev/stdin >/dev/null
  fi
  # The template's leading comment block describes the template; the output
  # gets a one-line header instead, as render-pack-app.sh does.
  {
    echo "# Rendered by dev/nic/nebari-pack.sh from tests/journeys/install/mock-provider.yaml.tmpl; do not edit."
    awk 'body || !/^#/ { body = 1; print }' "$install_dir/mock-provider.yaml.tmpl" |
      sed -e "s|%%NAMESPACE%%|$ns|g" -e "s|%%MOCK_IMAGE%%|$mock_image|g"
  } >"$run_dir/mock-provider.yaml"
  if grep -q '%%' "$run_dir/mock-provider.yaml"; then
    refuse "a placeholder is left in $run_dir/mock-provider.yaml"
  fi
  # The operator's webhook may not be serving the instant its pod is available.
  local i
  for i in $(seq 1 30); do
    if "${KUBECTL[@]}" apply -f "$run_dir/mock-provider.yaml" >/dev/null 2>"$run_dir/mock-provider.err"; then
      break
    fi
    [ "$i" -lt 30 ] || { cat "$run_dir/mock-provider.err" >&2; refuse "kubectl apply of $run_dir/mock-provider.yaml rejected"; }
    sleep 2
  done
  rm -f "$run_dir/mock-provider.err"
  "${KUBECTL[@]}" -n "$ns" wait certificate/mock-provider-tls --for=condition=Ready --timeout=120s >/dev/null
  # Public certificate only (self-signed, so it is its own CA); the key stays in the Secret.
  "${KUBECTL[@]}" -n "$ns" get secret mock-provider-tls -o jsonpath='{.data.tls\.crt}' | base64 -d |
    "${KUBECTL[@]}" -n "$ns" create configmap mock-provider-ca --from-file=ca.crt=/dev/stdin \
      --dry-run=client -o yaml | "${KUBECTL[@]}" apply -f - >/dev/null
  say "mock provider applied in $ns ($mock_image), CA ConfigMap mock-provider-ca"
}

# NAME=WANT...: one line per Application: name sync health phase revision
# want-revision pending. WANT is the revision it must be synced at, empty for
# any; pending is "yes" while a requested sync operation (`.operation`) has not
# been taken up.
app_states() {
  local arg
  for arg in "$@"; do
    "${KUBECTL[@]}" -n argocd get application "${arg%%=*}" -o json 2>/dev/null |
      jq -r --arg want "${arg#*=}" \
        '[.metadata.name, (.status.sync.status // "-"), (.status.health.status // "-"),
          (.status.operationState.phase // "-"), (.status.sync.revision // "-"),
          (if $want == "" then "-" else $want end), (if .operation then "yes" else "no" end)] | @tsv' ||
      printf '%s\tNotFound\t-\t-\t-\t-\tno\n' "${arg%%=*}"
  done
}

step_after() {
  need_rendered
  local ns release mock_image timeout="${NEBARI_PACK_WAIT_TIMEOUT:-600}" start apps=() states
  ns="$(yq '.spec.destination.namespace' "$pack_file")"
  release="$(yq '.spec.source.helm.releaseName' "$pack_file")"
  [[ "$ns" =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] || refuse "pack namespace '$ns' in $pack_file is not a DNS label"
  [[ "$release" =~ ^[a-z0-9]([-a-z0-9]{0,51}[a-z0-9])?$ ]] || refuse "releaseName '$release' in $pack_file is not a DNS label"
  mock_image="$("${KUBECTL[@]}" -n "$JOURNEYS_NS" get configmap provision -o jsonpath='{.data.images}' |
    jq -r '.["app=mock-provider"].reference // ""')"
  [[ "$mock_image" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] ||
    refuse "the provisioning record $JOURNEYS_NS/provision names no mock-vllm image (app=mock-provider); run make -C dev nebari-pack-before"

  mock_provider "$ns" "$release" "$mock_image"

  # Bounded wait for the Applications; report, never fail (Q70). Converged:
  # Synced and Healthy, no operation Running or Terminating and no requested
  # sync waiting, and the two rendered Applications synced at their rendered
  # targetRevision. On a re-run at a new commit the status still reads Synced
  # and Healthy for the previous revision until Argo CD has compared again.
  mapfile -t apps < <(yq -N '.metadata.name + "="' "$repo/examples/envoy-ai-gateway.yaml")
  apps+=("$(yq '.metadata.name + "=" + .spec.source.targetRevision' "$gie_file")"
    "$(yq '.metadata.name + "=" + .spec.source.targetRevision' "$pack_file")")
  start=$SECONDS
  while :; do
    states="$(app_states "${apps[@]}")"
    if ! awk -F'\t' '$2 != "Synced" || $3 != "Healthy" || $4 == "Running" || $4 == "Terminating" ||
        ($6 != "-" && $5 != $6) || $7 != "no" { bad = 1 } END { exit bad }' <<<"$states"; then
      if [ $((SECONDS - start)) -ge "$timeout" ]; then
        say "Applications NOT converged within ${timeout}s; exiting 0, F1 reports it (Q70):"
        break
      fi
      sleep 10
      continue
    fi
    say "Applications Synced and Healthy after $((SECONDS - start))s:"
    break
  done
  { printf 'NAME\tSYNC\tHEALTH\tOPERATION\tREVISION\tWANT\tSYNC-REQUESTED\n'; printf '%s\n' "$states"; } |
    column -t -s $'\t' | sed 's/^/  /'
  "${KUBECTL[@]}" -n "$ns" get passthroughmodel,llmmodel 2>/dev/null | sed 's/^/  /' || true

  say "deviations from installation.md (from $JOURNEYS_NS/provision):"
  "${KUBECTL[@]}" -n "$JOURNEYS_NS" get configmap provision -o jsonpath='{.data.deviations}' | jq -r '.[] | "  - " + .'
}

case "$step" in
  before) step_before ;;
  apply) step_apply ;;
  after) step_after ;;
esac
