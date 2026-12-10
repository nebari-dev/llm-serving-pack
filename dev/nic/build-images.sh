#!/usr/bin/env bash
# Build the six images of the `nebari` profile from the working tree, load
# them into the NIC kind cluster and record what the node holds (spec
# "Images"; Q78, Q80, Q81, Q89).
#
#   dev/nic/build-images.sh <repo-root> <tag> <kind-cluster> <out-json> [mock-vllm]
#
# The five first-party images the pack chart runs are built under the chart's
# default repositories (ghcr.io/nebari-dev/llm-serving-pack/<name>:<tag>), so
# the journey pack Application only sets their tags; mock-vllm is built as
# mock-vllm:<tag>. Each uses its own build context, as
# .github/workflows/build-images.yaml builds the published images: operator/
# for the operator, frontend/ for the frontend, the repository root for
# key-manager, usage-console and openmeter-setup, and dev/mock-vllm/ for the
# mock. All six are loaded with one `kind load docker-image --name
# <kind-cluster>`, then read back with `crictl inspecti` on each kind node.
#
# <out-json> is written only when everything succeeded: one object, keyed by
# the label selector of the pods that run the image (the provisioning
# record's `images`), each value {"reference", "id", "repo_digests"} from the
# node (`status.id`, `status.repoDigests`). Docker's own image ID is never
# read: it never appears on the node (Q89). A node that reports another id
# than the first node is refused.
#
# With the fifth argument `mock-vllm` (PACK_RELEASE mode, Q79) only mock-vllm
# is built, loaded and recorded: the release chart runs its own pinned images,
# and the test's models still run the mock.
set -euo pipefail

me="build-images.sh"
if [ $# -ne 4 ] && ! { [ $# -eq 5 ] && [ "$5" = mock-vllm ]; }; then
  echo "usage: $me <repo-root> <tag> <kind-cluster> <out-json> [mock-vllm]" >&2
  exit 2
fi
only="${5:-}"
root="$(cd "$1" && pwd)"
tag="$2"
cluster="$3"
out="$4"

if ! [[ "$tag" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]]; then
  echo "$me: '$tag' is not a valid image tag" >&2
  exit 1
fi
rm -f "$out"

ghcr=ghcr.io/nebari-dev/llm-serving-pack
release=nebari-llm-serving # the journey pack Application's releaseName; the chart's labels follow it
# selector | reference | dockerfile (relative to root) | build context (relative to root)
images=(
  "app=$release-operator|$ghcr/operator:$tag|operator/Dockerfile|operator"
  "app=$release-key-manager|$ghcr/key-manager:$tag|key-manager/Dockerfile|"
  "app=$release-frontend|$ghcr/frontend:$tag|frontend/Dockerfile|frontend"
  "app.kubernetes.io/instance=$release,app.kubernetes.io/component=console|$ghcr/usage-console:$tag|usage-console/Dockerfile|"
  # openmeter-setup runs only in Job pods: the bootstrap post-install hook (TTL
  # 24 h) and ensure-secret (no TTL). One set-based selector matches both, so F1
  # finds a pod for it a day after the install and covers every pod that runs it.
  "app.kubernetes.io/instance=$release,app.kubernetes.io/component in (bootstrap,ensure-secret)|$ghcr/openmeter-setup:$tag|openmeter-setup/Dockerfile|"
  "app=mock-provider|mock-vllm:$tag|dev/mock-vllm/Dockerfile|dev/mock-vllm"
)
if [ "$only" = mock-vllm ]; then
  images=("${images[@]: -1}")
fi

# Build with BuildKit, as CI does. The legacy builder ignores the
# Dockerfile.dockerignore files and operator/.dockerignore's `!**/*.go`, so it
# builds from the wrong context. With this set, a docker without buildx stops
# with an error instead of falling back to the legacy builder.
export DOCKER_BUILDKIT=1
refs=()
for entry in "${images[@]}"; do
  IFS='|' read -r _ ref dockerfile context <<<"$entry"
  ctx="$root${context:+/$context}"
  start=$SECONDS
  echo "$me: building $ref (context ${context:-.}/)" >&2
  docker build -f "$root/$dockerfile" -t "$ref" "$ctx"
  echo "$me: built $ref in $((SECONDS - start))s" >&2
  refs+=("$ref")
done

start=$SECONDS
kind load docker-image "${refs[@]}" --name "$cluster"
echo "$me: loaded ${#refs[@]} images into kind cluster $cluster in $((SECONDS - start))s" >&2

nodes=()
while IFS= read -r node; do
  [ -n "$node" ] && nodes+=("$node")
done < <(kind get nodes --name "$cluster")
if [ "${#nodes[@]}" -eq 0 ]; then
  echo "$me: kind cluster $cluster has no nodes" >&2
  exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
i=0
for entry in "${images[@]}"; do
  IFS='|' read -r sel ref _ _ <<<"$entry"
  n=0
  for node in "${nodes[@]}"; do
    docker exec "$node" crictl inspecti -o json "$ref" >"$work/$i.$n.json"
    n=$((n + 1))
  done
  printf '%s\n%s\n' "$sel" "$ref" >"$work/$i.entry"
  i=$((i + 1))
done

python3 -I - "$work" "$i" "${#nodes[@]}" >"$work/images.json" <<'PY'
import json, sys
work, count, nodes = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
out = {}
for i in range(count):
    with open(f"{work}/{i}.entry") as f:
        sel, ref = f.read().splitlines()
    seen = []
    for n in range(nodes):
        with open(f"{work}/{i}.{n}.json") as f:
            st = json.load(f)["status"]
        seen.append((st["id"], st.get("repoDigests") or []))
    ids = {s[0] for s in seen}
    if len(ids) != 1 or not seen[0][0]:
        sys.exit(f"build-images.sh: {ref}: the kind nodes report different or empty ids: {sorted(ids)}")
    out[sel] = {"reference": ref, "id": seen[0][0], "repo_digests": seen[0][1]}
print(json.dumps(out, sort_keys=True))
PY
mv "$work/images.json" "$out"
echo "$me: recorded ${#refs[@]} images from crictl inspecti on ${nodes[*]}" >&2
