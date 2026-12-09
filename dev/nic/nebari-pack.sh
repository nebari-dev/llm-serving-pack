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
# call when the file or a key is missing (Q97). Every kubectl call names the
# NIC cluster's context ($NIC_CONTEXT), never the current one.
#
# PACK_RELEASE=<version> (F13's starting point; spec "PACK_RELEASE mode and
# F13's starting point", Q79, Q82, Q91, Q93): every step first runs
# dev/nic/pack-release-gate.sh <repo> <version>, which refuses a release whose
# versions.env is missing or whose AI_GATEWAY_VERSION or GIE_VERSION differs
# from the working tree's (nebari-llm-serving-0.1.4, the latest release today,
# has none). PACK_RELEASE needs a fresh cluster: `before` then refuses, before
# it renders, builds or applies anything, when the pack Application exists or
# the provisioning record's mode is not release:<version>, naming the cause and
# `make nebari-down nebari-up` (user decision 2026-12-03). A record in
# release:<version> mode without the Application (a release run that stopped
# before its apply) is not refused: nothing of the pack is installed, and the
# step rewrites the record. An accepted release changes `before` only: the source check still
# runs; the pack file is rendered as the release-mode Application (the
# published OCI chart at <version>, with the release chart's pinned images);
# only mock-vllm is built; the access-log step, its refresh and wait are
# skipped (Q79, Q97); the record says release:<version>, chart_revision
# <version>, gie_revision GIE_VERSION from versions.env, and lists what was
# skipped. `apply` applies it with the same apply-pack-app.sh
# step under the same Application name, so the plain `make nebari-pack` of
# F13's upgrade step replaces its source in place (Q93) and rewrites the
# record. `after` skips the mock provider when the record's mode is
# release:<version> (no before-stage test uses it; the upgrade run applies it).
#
# before: first removes the rendered files of an earlier run, so a refused or
#   failed step leaves none for `apply`; reads HEAD once (`git rev-parse
#   HEAD`: the chart revision and the base of the image tag), runs the source
#   check first against the repoURL of
#   tests/journeys/install/pack-application.yaml (the one place the repository
#   is named), renders the pack Application into dev/.nebari/, creates
#   namespace llm-journeys, applies the AI Gateway prerequisites
#   examples/ai-gateway-prereqs.yaml as published (installation.md 4.1; its
#   GIE CRDs Application reads upstream at GIE_VERSION), commits the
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
#   no requested sync waiting, the rendered pack Application synced at its
#   rendered targetRevision, and the GIE CRDs Application last compared at
#   the prerequisites file's targetRevision), printing their state and the recorded
#   deviations, and exit 0 even when they have not converged (Q70: F1 judges
#   it); then a bounded wait until Gateway envoy-gateway-system/nebari-gateway
#   has the shared listeners llm-https and llm-internal-https, each with
#   Programmed=True (the suite builds its TLS trust once at session start, so
#   a host with no listener then fails the whole session; operator issue
#   nebari-dev/llm-serving-pack#326), printing each one's status and exiting 0
#   either way, in every mode.
#
# Timeouts (seconds): NEBARI_PACK_WAIT_TIMEOUT (default 600) for the
# Applications, NEBARI_PACK_MOCK_TIMEOUT (default 600) for the pack's
# namespace, CRD and operator before the mock provider,
# NEBARI_PACK_LISTENER_TIMEOUT (default 300) for the shared listeners.
# Failures before the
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

release="${PACK_RELEASE:-}"

KUBECTL=(kubectl --context "$NIC_CONTEXT")
JOURNEYS_NS=llm-journeys
pack_file="$run_dir/pack-application.yaml"
prereqs_file="$repo/examples/ai-gateway-prereqs.yaml"

say() { echo "$me: $*"; }
refuse() { echo "$me: $*" >&2; exit 1; }

# timed LABEL CMD...: run CMD and print how long it took.
timed() {
  local label="$1" start=$SECONDS
  shift
  "$@"
  say "$label: done in $((SECONDS - start))s"
}

# The PACK_RELEASE gate (Q82, Q91), the first call of every step in that mode.
release_gate() {
  [ -z "$release" ] || "$here/pack-release-gate.sh" "$repo" "$release" || exit 1
}

# PACK_RELEASE installs the release on a fresh cluster only: an existing pack
# Application would be replaced in place by an older release, and a record in
# working-tree mode means an earlier install. The Application is the real
# signal; a release:<version> record alone is a release run that stopped
# before its apply.
release_needs_fresh_cluster() {
  local app found mode
  [ -n "$release" ] || return 0
  app="$(yq '.metadata.name' "$install_dir/pack-application.yaml")"
  # Each read is a plain assignment, so a failed kubectl (unreachable,
  # forbidden, unknown resource) fails the step under set -e; inside a test
  # it would read as "absent" and pass.
  found="$("${KUBECTL[@]}" -n argocd get application "$app" --ignore-not-found -o name)"
  if [ -n "$found" ]; then
    refuse "PACK_RELEASE=$release needs a fresh cluster: the pack Application $app already exists in argocd. Run make nebari-down nebari-up, then make nebari-pack PACK_RELEASE=$release"
  fi
  mode="$("${KUBECTL[@]}" -n "$JOURNEYS_NS" get configmap provision --ignore-not-found -o jsonpath='{.data.mode}')"
  if [ -n "$mode" ] && [[ "$mode" != release:* ]]; then
    refuse "PACK_RELEASE=$release needs a fresh cluster: the provisioning record $JOURNEYS_NS/provision has mode $mode (an earlier install). Run make nebari-down nebari-up, then make nebari-pack PACK_RELEASE=$release"
  fi
}

need_rendered() {
  [ -f "$pack_file" ] ||
    refuse "$pack_file not found; run make -C dev nebari-pack-before first"
}

step_before() {
  local sha repo_url gie_revision tag collector_svc collector_ns work
  # A previous run's rendered file goes first, so a refused or failed step
  # leaves none for nebari-pack-apply to apply at the old commit.
  rm -f "$pack_file"
  release_gate
  release_needs_fresh_cluster
  sha="$(git -C "$repo" rev-parse HEAD)"
  repo_url="$(yq '.spec.source.repoURL' "$install_dir/pack-application.yaml")"
  # The GIE CRDs Application of the prerequisites file reads upstream at this
  # tag (render-pins writes it from versions.env); the record carries it.
  gie_revision="$(sed -n 's/^GIE_VERSION=//p' "$repo/versions.env")"
  [ -n "$gie_revision" ] || refuse "GIE_VERSION not found in $repo/versions.env"

  # The source check first, before anything is rendered or applied (Q94, Q95).
  timed "source check ($repo_url at $sha)" "$here/check-source.sh" "$repo" "$repo_url" "$sha"

  tag="$("$here/image-tag.sh" "$repo" "$sha")"
  say "commit $sha, image tag $tag${release:+, PACK_RELEASE $release (the published chart nebari-llm-serving $release)}"
  "$here/render-pack-app.sh" "$sha" "$NIC_DOMAIN" "$tag" "$run_dir" ${release:+"$release"}

  "${KUBECTL[@]}" create namespace "$JOURNEYS_NS" --dry-run=client -o yaml | "${KUBECTL[@]}" apply -f - >/dev/null

  # (1) Dependencies: the AI Gateway prerequisites as published
  # (installation.md 4.1).
  "${KUBECTL[@]}" apply -f "$prereqs_file"

  # (2) The two NIC-owned files (installation.md 6.1 to 6.3; usage.mdx).
  timed "envoy-gateway overlay" "$here/add-overlay.sh" "$NIC_GITOPS_DIR" envoy-gateway \
    "$repo/examples/envoy-gateway-overlay.yaml" 20-ai-gateway.yaml
  timed "envoy-gateway refresh" "$here/refresh-envoy-gateway.sh" "$NIC_CONTEXT"
  collector_svc="$(yq '[.. | select(type == "!!map" and has("backendRefs")) | .backendRefs[0]] | .[0].name' \
    "$repo/examples/usage-access-log.yaml")"
  collector_ns="$(yq '[.. | select(type == "!!map" and has("backendRefs")) | .backendRefs[0]] | .[0].namespace' \
    "$repo/examples/usage-access-log.yaml")"
  local skipped=()
  if [ -z "$release" ]; then
    timed "access-log entry" "$here/add-access-log.sh" "$NIC_GITOPS_DIR" "$collector_svc" "$collector_ns"
    timed "access-log refresh" "$here/refresh-access-log.sh" "$NIC_CONTEXT" "$collector_svc" "$collector_ns"
  else
    # Usage metering is a feature the release-mode install does not turn on
    # (Q79, Q97); the upgrade run adds the entry.
    skipped+=("access-log entry (add-access-log.sh, refresh-access-log.sh and its wait): PACK_RELEASE installs no usage metering (Q79, Q97); the upgrade run adds it")
    say "skipped: access-log entry and its refresh (PACK_RELEASE)"
  fi

  # (3) The Keycloak group (installation.md 7.2).
  timed "Keycloak group llm" "$here/keycloak-group.sh" "$NIC_CONTEXT" llm

  # (4) The six images.
  work="$(mktemp -d)"
  # shellcheck disable=SC2064 # expand now: $work is local
  trap "rm -rf '$work'" EXIT
  local deviations mode chart_revision
  if [ -z "$release" ]; then
    timed "images" "$here/build-images.sh" "$repo" "$tag" "$NIC_CLUSTER" "$work/images.json"
    mode=working-tree chart_revision="$sha"
    deviations=(
      "chart from the pack's GitHub repository at the commit under test ($sha), not the published OCI chart"
      "images built from the commit (tag $tag) and loaded into kind, not pulled from a registry"
      "platform.tls.clusterIssuer: nebari-ca-issuer"
      "storage class standard"
      "no GPU operator; models run the mock vLLM image"
      "mock provider for F9 (PassthroughModel mock-provider)"
      "model-downloader at its chart default"
      "Applications applied with kubectl, not stored in pack-apps/ of the GitOps repo; the pack Application applied with a sync request as add-software-pack applies it"
    )
  else
    # The release chart's own pinned images; mock-vllm for the test's models.
    timed "images (mock-vllm only)" "$here/build-images.sh" "$repo" "$tag" "$NIC_CLUSTER" "$work/images.json" mock-vllm
    skipped+=("images operator, key-manager, frontend, usage-console, openmeter-setup not built: the release chart's pinned images (Q79)")
    skipped+=("mock provider for F9 (nebari-pack-after): no before-stage test uses it; the upgrade run applies it")
    mode="release:$release" chart_revision="$release"
    deviations=(
      "platform.tls.clusterIssuer: nebari-ca-issuer"
      "storage class standard"
      "no GPU operator; models run the mock vLLM image (built from the commit, tag $tag, and loaded into kind)"
      "Applications applied with kubectl, not stored in pack-apps/ of the GitOps repo; the pack Application applied with a sync request as add-software-pack applies it"
    )
  fi

  # (5) The provisioning record, before the pack Application and any wait (Q84).
  if [ -n "$NIC_VERSION_OVERRIDE" ]; then
    deviations+=("NIC_VERSION=$NIC_VERSION_OVERRIDE (override of the latest NIC release)")
  fi
  jq -n --arg mode "$mode" --arg nic_tag "$NIC_TAG" --arg chart "$chart_revision" --arg gie "$gie_revision" \
    --slurpfile images "$work/images.json" --argjson skipped "$(jq -n '$ARGS.positional' --args ${skipped[@]+"${skipped[@]}"})" \
    '{mode: $mode, nic_tag: $nic_tag, chart_revision: $chart, gie_revision: $gie,
      deviations: $ARGS.positional, skipped: $skipped, images: $images[0]}' \
    --args "${deviations[@]}" >"$work/record.json"
  "$repo/dev/write-provision-record.sh" "$NIC_CONTEXT" "$work/record.json"

  say "deviations from installation.md (recorded in $JOURNEYS_NS/provision):"
  printf '  - %s\n' "${deviations[@]}"
  if [ "${#skipped[@]}" -gt 0 ]; then
    say "skipped steps (recorded in $JOURNEYS_NS/provision):"
    printf '  - %s\n' "${skipped[@]}"
  fi
}

step_apply() {
  release_gate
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

# NAME=WANT=WANT_COMPARED...: one line per Application: name sync health
# phase revision want-revision compared want-compared pending. WANT is the
# revision it must be synced at (status.sync.revision), empty for any;
# WANT_COMPARED the targetRevision Argo CD must have compared last
# (status.sync.comparedTo.source.targetRevision), empty for any: a Git tag
# syncs at the commit it resolves to, and after `kubectl apply` moves the tag
# the status reads Synced for the old one until Argo CD compares again.
# pending is "yes" while a requested sync operation (`.operation`) has not
# been taken up.
app_states() {
  local arg name want want_compared
  for arg in "$@"; do
    IFS='=' read -r name want want_compared <<<"$arg"
    "${KUBECTL[@]}" -n argocd get application "$name" -o json 2>/dev/null |
      jq -r --arg want "$want" --arg want_compared "$want_compared" \
        '[.metadata.name, (.status.sync.status // "-"), (.status.health.status // "-"),
          (.status.operationState.phase // "-"), (.status.sync.revision // "-"),
          (if $want == "" then "-" else $want end),
          (.status.sync.comparedTo.source.targetRevision // "-"),
          (if $want_compared == "" then "-" else $want_compared end),
          (if .operation then "yes" else "no" end)] | @tsv' ||
      printf '%s\tNotFound\t-\t-\t-\t-\t-\t-\tno\n' "$name"
  done
}

# NAME...: one line per shared listener, name then the status of its Programmed
# condition ("absent" when the Gateway has no such listener, "-" when it has no
# Programmed condition yet).
listener_states() {
  local gw name
  gw="$("${KUBECTL[@]}" -n envoy-gateway-system get gateway nebari-gateway -o json 2>/dev/null)" || gw='{}'
  for name in "$@"; do
    jq -r --arg n "$name" '[.status.listeners[]? | select(.name == $n)] as $l |
      $n + "\t" + (if ($l | length) == 0 then "absent"
        else ([$l[0].conditions[]? | select(.type == "Programmed") | .status] | first // "-") end)' <<<"$gw" ||
      printf '%s\tabsent\n' "$name"
  done
}

wait_shared_listeners() {
  local timeout="${NEBARI_PACK_LISTENER_TIMEOUT:-300}" start=$SECONDS states bad
  local names=(llm-https llm-internal-https)
  while :; do
    states="$(listener_states "${names[@]}")"
    bad="$(awk -F'\t' '$2 != "True" { printf "%s%s", (n++ ? "," : ""), $1 }' <<<"$states")"
    if [ -z "$bad" ]; then
      say "shared listeners llm-https and llm-internal-https Programmed after $((SECONDS - start))s"
      break
    fi
    if [ $((SECONDS - start)) -ge "$timeout" ]; then
      say "shared listener(s) ${bad//,/ } NOT Programmed within ${timeout}s; exiting 0 (the suite will report the host as unserved; see nebari-dev/llm-serving-pack#326)"
      break
    fi
    sleep 10
  done
  awk -F'\t' '{ printf "  %s Programmed=%s\n", $1, $2 }' <<<"$states"
}

step_after() {
  release_gate
  need_rendered
  local ns release_name mock_image mode timeout="${NEBARI_PACK_WAIT_TIMEOUT:-600}" start apps=() states
  local prereq_names gie_target pack_app name
  ns="$(yq '.spec.destination.namespace' "$pack_file")"
  release_name="$(yq '.spec.source.helm.releaseName' "$pack_file")"
  [[ "$ns" =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] || refuse "pack namespace '$ns' in $pack_file is not a DNS label"
  [[ "$release_name" =~ ^[a-z0-9]([-a-z0-9]{0,51}[a-z0-9])?$ ]] || refuse "releaseName '$release_name' in $pack_file is not a DNS label"
  mock_image="$("${KUBECTL[@]}" -n "$JOURNEYS_NS" get configmap provision -o jsonpath='{.data.images}' |
    jq -r '.["app=mock-provider"].reference // ""')"
  [[ "$mock_image" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] ||
    refuse "the provisioning record $JOURNEYS_NS/provision names no mock-vllm image (app=mock-provider); run make -C dev nebari-pack-before"

  mode="$("${KUBECTL[@]}" -n "$JOURNEYS_NS" get configmap provision -o jsonpath='{.data.mode}')"
  if [[ "$mode" == release:* ]]; then
    say "mock provider skipped: the record's mode is $mode (no before-stage test uses it; the upgrade run applies it)"
  else
    mock_provider "$ns" "$release_name" "$mock_image"
  fi

  # Bounded wait for the Applications; report, never fail (Q70). Converged:
  # Synced and Healthy, no operation Running or Terminating and no requested
  # sync waiting, the rendered pack Application synced at its rendered
  # targetRevision, and the GIE CRDs Application last compared at the
  # prerequisites file's targetRevision (a tag: Argo CD reports it synced at
  # the commit the tag resolves to, so the tag is checked against
  # status.sync.comparedTo). On a re-run at a new commit or GIE_VERSION the
  # status still reads Synced and Healthy for the previous revision until
  # Argo CD has compared again. The two AI Gateway Applications have no wanted
  # revision. Each read is a plain assignment, so a yq failure fails the step.
  prereq_names="$(yq -N '.metadata.name' "$prereqs_file")"
  gie_target="$(yq 'select(.metadata.name == "gateway-api-inference-extension") | .spec.source.targetRevision' "$prereqs_file")"
  [ -n "$gie_target" ] || refuse "$prereqs_file has no gateway-api-inference-extension Application with a targetRevision"
  pack_app="$(yq '.metadata.name + "=" + .spec.source.targetRevision + "="' "$pack_file")"
  while IFS= read -r name; do
    if [ "$name" = gateway-api-inference-extension ]; then
      apps+=("$name==$gie_target")
    else
      apps+=("$name==")
    fi
  done <<<"$prereq_names"
  apps+=("$pack_app")
  start=$SECONDS
  while :; do
    states="$(app_states "${apps[@]}")"
    if ! awk -F'\t' '$2 != "Synced" || $3 != "Healthy" || $4 == "Running" || $4 == "Terminating" ||
        ($6 != "-" && $5 != $6) || ($8 != "-" && $7 != $8) || $9 != "no" { bad = 1 } END { exit bad }' <<<"$states"; then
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
  { printf 'NAME\tSYNC\tHEALTH\tOPERATION\tREVISION\tWANT\tCOMPARED\tWANT-COMPARED\tSYNC-REQUESTED\n'; printf '%s\n' "$states"; } |
    column -t -s $'\t' | sed 's/^/  /'
  "${KUBECTL[@]}" -n "$ns" get passthroughmodel,llmmodel 2>/dev/null | sed 's/^/  /' || true

  # Bounded wait for the two shared listeners the operator adds to the Gateway;
  # report, never fail (Q70). The journey suite builds its TLS trust once at
  # session start, so a pack host with no listener then fails the whole session
  # (operator bug nebari-dev/llm-serving-pack#326: the second can arrive late).
  wait_shared_listeners


  say "deviations from installation.md (from $JOURNEYS_NS/provision):"
  "${KUBECTL[@]}" -n "$JOURNEYS_NS" get configmap provision -o jsonpath='{.data.deviations}' | jq -r '.[] | "  - " + .'
}

case "$step" in
  before) step_before ;;
  apply) step_apply ;;
  after) step_after ;;
esac
