#!/usr/bin/env bash
# Tests for dev/nic/build-images.sh (spec "Images", Q78, Q80, Q81, Q89): the
# six images are built with BuildKit from their own build contexts (as
# .github/workflows/build-images.yaml builds the published ones), tagged with
# the given tag, loaded into the kind cluster, and recorded by what
# `crictl inspecti` reports on the kind node, never by `docker inspect`. With a
# fifth argument `mock-vllm` (PACK_RELEASE mode, Q79) only mock-vllm.
#
#   bash dev/nic/tests/test-build-images.sh
#
# docker and kind are stubs on PATH; no cluster, no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
builder="$here/../build-images.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

root="$work/repo"
mkdir -p "$root" "$work/bin"
TAG=0123456789abcdef0123456789abcdef01234567-dirty-0123456789ab
GHCR=ghcr.io/nebari-dev/llm-serving-pack

log="$work/calls"
stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
# crictl inspecti answers with an id and a repo digest derived from the reference.
stub "$work/bin/docker" "echo docker \"\$*\" >>'$log'
[ \"\$1\" = build ] && echo \"DOCKER_BUILDKIT=\${DOCKER_BUILDKIT-unset}\" >>'$work/buildkit'
[ \"\${DOCKER_FAIL:-}\" = \"\$*\" ] && exit 1
if [ \"\$1\" = exec ]; then
  ref=\"\${@: -1}\"; h=\$(printf %s \"\$ref\" | sha256sum | cut -c1-64)
  printf '{\"status\": {\"id\": \"sha256:%s\", \"repoTags\": [\"%s\"], \"repoDigests\": [\"docker.io/library/import-2026-12-02@sha256:%s\"]}}\n' \"\$h\" \"\$ref\" \"\$h\"
fi
exit 0"
stub "$work/bin/kind" "echo kind \"\$*\" >>'$log'
if [ \"\$1 \$2\" = 'get nodes' ]; then echo llm-pack-test-control-plane; fi"

build() {
  : >"$log"
  rm -f "$work/images.json" "$work/buildkit"
  env PATH="$work/bin:$PATH" "$@" "$builder" "$root" "$TAG" llm-pack-test "$work/images.json" >"$work/out" 2>&1
  rc=$?
}

build
check "exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
has() { grep -qxF -- "$1" "$log" || { echo "     no call: $1" >&2; return 1; }; }
check "operator: context operator/" has "docker build -f $root/operator/Dockerfile -t $GHCR/operator:$TAG $root/operator"
check "key-manager: context the repo root" has "docker build -f $root/key-manager/Dockerfile -t $GHCR/key-manager:$TAG $root"
check "frontend: context frontend/" has "docker build -f $root/frontend/Dockerfile -t $GHCR/frontend:$TAG $root/frontend"
check "usage-console: context the repo root" has "docker build -f $root/usage-console/Dockerfile -t $GHCR/usage-console:$TAG $root"
check "openmeter-setup: context the repo root" has "docker build -f $root/openmeter-setup/Dockerfile -t $GHCR/openmeter-setup:$TAG $root"
check "mock-vllm: context dev/mock-vllm/" has "docker build -f $root/dev/mock-vllm/Dockerfile -t mock-vllm:$TAG $root/dev/mock-vllm"
check "six builds" eq "$(grep -c '^docker build ' "$log")" 6
check "kind load of all six into the cluster" has "kind load docker-image $GHCR/operator:$TAG $GHCR/key-manager:$TAG $GHCR/frontend:$TAG $GHCR/usage-console:$TAG $GHCR/openmeter-setup:$TAG mock-vllm:$TAG --name llm-pack-test"
check "crictl inspecti on the node, per image" eq "$(grep -c '^docker exec llm-pack-test-control-plane crictl inspecti -o json ' "$log")" 6
check "never docker inspect" bash -c "! grep -q '^docker inspect\|^docker image inspect' '$log'"
check "loaded before inspected" bash -c "[ \$(grep -n '^kind load' '$log' | cut -d: -f1) -lt \$(grep -n 'crictl inspecti' '$log' | head -n1 | cut -d: -f1) ]"

# openmeter-setup runs only in Jobs: the bootstrap hook (TTL 24 h) and ensure-secret
# (no TTL), so one set-based selector covers both and still matches a pod a day later.
want_keys='["app.kubernetes.io/instance=nebari-llm-serving,app.kubernetes.io/component in (bootstrap,ensure-secret)","app.kubernetes.io/instance=nebari-llm-serving,app.kubernetes.io/component=console","app=mock-provider","app=nebari-llm-serving-frontend","app=nebari-llm-serving-key-manager","app=nebari-llm-serving-operator"]'
check "record keys are the pods' label selectors" eq "$(jq -c 'keys' "$work/images.json")" "$want_keys"
check "each record has exactly reference, id, repo_digests" \
  jq -e 'all(.[]; (keys == ["id","reference","repo_digests"]) and (.id | startswith("sha256:")) and (.repo_digests | length == 1))' "$work/images.json"
ref_hash="$(printf %s "$GHCR/operator:$TAG" | sha256sum | cut -c1-64)"
check "operator record: reference, and id from crictl" \
  eq "$(jq -r '.["app=nebari-llm-serving-operator"] | .reference + " " + .id' "$work/images.json")" "$GHCR/operator:$TAG sha256:$ref_hash"
check "mock-vllm record: reference" eq "$(jq -r '.["app=mock-provider"].reference' "$work/images.json")" "mock-vllm:$TAG"

# --- BuildKit: every build runs with DOCKER_BUILDKIT=1, even when the caller
# set it to 0 (the legacy builder would build from the wrong context)
build DOCKER_BUILDKIT=0
check "BuildKit: exit 0" [ "$rc" -eq 0 ]
check "BuildKit: six builds" eq "$(grep -c . "$work/buildkit")" 6
check "BuildKit: each with DOCKER_BUILDKIT=1" eq "$(sort -u "$work/buildkit")" DOCKER_BUILDKIT=1

# --- a failed build: non-zero, nothing loaded, no output file
build DOCKER_FAIL="build -f $root/frontend/Dockerfile -t $GHCR/frontend:$TAG $root/frontend"
check "failed build: exit non-zero" [ "$rc" -ne 0 ]
check "failed build: nothing loaded" bash -c "! grep -q '^kind load' '$log'"
check "failed build: no output file" [ ! -e "$work/images.json" ]

# --- PACK_RELEASE mode (Q79): a fifth argument `mock-vllm` builds, loads and
# records mock-vllm only; the pack runs the release chart's pinned images
: >"$log"
rm -f "$work/images.json"
env PATH="$work/bin:$PATH" "$builder" "$root" "$TAG" llm-pack-test "$work/images.json" mock-vllm >"$work/out" 2>&1
rc=$?
check "mock-vllm only: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "mock-vllm only: one build" eq "$(grep -c '^docker build ' "$log")" 1
check "mock-vllm only: the mock image's build" has "docker build -f $root/dev/mock-vllm/Dockerfile -t mock-vllm:$TAG $root/dev/mock-vllm"
check "mock-vllm only: loads only it" has "kind load docker-image mock-vllm:$TAG --name llm-pack-test"
check "mock-vllm only: record has only app=mock-provider" eq "$(jq -c 'keys' "$work/images.json")" '["app=mock-provider"]'

# --- usage
env PATH="$work/bin:$PATH" "$builder" "$root" "$TAG" >"$work/out" 2>&1
check "missing arguments: usage exit 2" [ $? -eq 2 ]
env PATH="$work/bin:$PATH" "$builder" "$root" "$TAG" llm-pack-test "$work/images.json" operator >"$work/out" 2>&1
check "fifth argument other than mock-vllm: usage exit 2" [ $? -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
