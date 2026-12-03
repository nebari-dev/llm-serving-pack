#!/usr/bin/env bash
# Tests for how `make nebari-pack` and its three step targets read the run
# directory record dev/.nebari/run.env (spec Test approach row "Run directory
# record"; Q97, Q98, Q99) and refuse PACK_RELEASE until Slice 13:
#   - with no run.env, or one without a key, every target stops naming the
#     file and dev/nic/write-run-env.sh before any other call;
#   - a run.env written with the NIC_VERSION override makes the pack step list
#     the NIC_VERSION deviation (printed and in the provisioning record) with
#     NIC_VERSION absent from the environment;
#   - a run.env written without it lists none, even with NIC_VERSION in the
#     environment;
#   - PACK_RELEASE set is refused with "PACK_RELEASE mode is built in Slice 13"
#     before any other call.
# It also pins, for the `before` step, the order of the calls (the source
# check first, the record before the end) and the record's revision keys.
#
#   bash dev/nic/tests/test-nebari-pack-run-env.sh
#
# Runs a copy of dev/Makefile and the real dev/nic/nebari-pack.sh,
# load-run-env.sh, write-run-env.sh and render-pack-app.sh against stubs:
# kubectl, git, docker and kind on PATH, and the other dev/nic verbs and
# dev/write-provision-record.sh in the copied tree. No cluster, no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

SHA=0123456789abcdef0123456789abcdef01234567
TAG="$SHA"

tree="$work/tree"
mkdir -p "$tree/dev/nic" "$tree/tests/journeys/install" "$tree/examples" "$work/bin" "$work/home"
cp "$repo/dev/Makefile" "$tree/dev/Makefile"
cp "$repo/versions.env" "$tree/versions.env"
cp "$repo/dev/nic/nebari-pack.sh" "$repo/dev/nic/load-run-env.sh" "$repo/dev/nic/write-run-env.sh" \
  "$repo/dev/nic/render-pack-app.sh" "$tree/dev/nic/"
cp "$repo/tests/journeys/install/pack-application.yaml" "$repo/tests/journeys/install/gie-crds-application.yaml" \
  "$tree/tests/journeys/install/"
cp "$repo/examples/envoy-ai-gateway.yaml" "$repo/examples/envoy-gateway-overlay.yaml" \
  "$repo/examples/usage-access-log.yaml" "$tree/examples/"
printf 'project_name: llm-pack-test\ndomain: pack.test\n' >"$work/nic-config.yaml"
run_dir="$tree/dev/.nebari"

log="$work/calls"
stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
for tool in kubectl docker kind; do
  stub "$work/bin/$tool" "echo $tool \"\$*\" >>'$log'"
done
stub "$work/bin/git" "echo git \"\$*\" >>'$log'
case \"\$*\" in *'rev-parse HEAD'*) echo $SHA ;; esac"
for verb in check-source.sh add-overlay.sh refresh-envoy-gateway.sh add-access-log.sh refresh-access-log.sh \
  keycloak-group.sh apply-pack-app.sh; do
  stub "$tree/dev/nic/$verb" "echo $verb \"\$*\" >>'$log'"
done
stub "$tree/dev/nic/image-tag.sh" "echo image-tag.sh \"\$*\" >>'$log'; echo $TAG"
stub "$tree/dev/nic/build-images.sh" "echo build-images.sh \"\$*\" >>'$log'
printf '%s' '{\"app=mock-provider\": {\"reference\": \"mock-vllm:$TAG\", \"id\": \"sha256:aa\", \"repo_digests\": []}}' >\"\$4\""
stub "$tree/dev/write-provision-record.sh" "echo write-provision-record.sh \"\$*\" >>'$log'; cp \"\$2\" '$work/record.json'"

# run TARGET [ENV...]: make TARGET in the copied tree, NIC_VERSION and
# PACK_RELEASE removed from the environment unless given in ENV.
run() {
  local target="$1"; shift
  : >"$log"
  rm -f "$work/record.json"
  env -u NIC_VERSION -u PACK_RELEASE HOME="$work/home" PATH="$work/bin:$PATH" "$@" \
    make -C "$tree/dev" --no-print-directory "$target" >"$work/out" 2>&1
  rc=$?
}
write_env() { rm -f "$run_dir/run.env"; "$tree/dev/nic/write-run-env.sh" v0.19.0 "$work/nic-config.yaml" "$run_dir" "$@" >/dev/null; }
no_calls() { [ ! -s "$log" ] || { sed 's/^/     call: /' "$log" >&2; return 1; }; }
names_file_and_writer() { grep -q "dev/.nebari/run.env" "$work/out" && grep -q "dev/nic/write-run-env.sh" "$work/out"; }

# --- no run.env: every target stops before any call, naming the file and the writer
rm -rf "$run_dir"
for target in nebari-pack nebari-pack-before nebari-pack-apply nebari-pack-after; do
  run "$target"
  check "no run.env, $target: refused" [ "$rc" -ne 0 ]
  check "no run.env, $target: names the file and write-run-env.sh" names_file_and_writer
  check "no run.env, $target: no other call" no_calls
done

# --- a run.env without one key (NIC_VERSION_OVERRIDE): the same
write_env
sed -i '/^NIC_VERSION_OVERRIDE=/d' "$run_dir/run.env"
for target in nebari-pack nebari-pack-before nebari-pack-apply nebari-pack-after; do
  run "$target"
  check "key missing, $target: refused" [ "$rc" -ne 0 ]
  check "key missing, $target: names the file and write-run-env.sh" names_file_and_writer
  check "key missing, $target: names the key" grep -q "NIC_VERSION_OVERRIDE" "$work/out"
  check "key missing, $target: no other call" no_calls
done

# --- PACK_RELEASE: refused until Slice 13, before any other call
write_env
for target in nebari-pack nebari-pack-before nebari-pack-apply nebari-pack-after; do
  run "$target" PACK_RELEASE=0.1.4
  check "PACK_RELEASE, $target: refused" [ "$rc" -ne 0 ]
  check "PACK_RELEASE, $target: says it is built in Slice 13" grep -q "PACK_RELEASE mode is built in Slice 13" "$work/out"
  check "PACK_RELEASE, $target: no other call" no_calls
done
run nebari-pack-before PACK_RELEASE=
check "PACK_RELEASE empty: runs" [ "$rc" -eq 0 ]

# --- written with the override, NIC_VERSION absent: the deviation is listed
write_env v0.19.0
run nebari-pack-before
check "override: before exits 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "override: deviation printed" grep -qF "NIC_VERSION=v0.19.0 (override of the latest NIC release)" "$work/out"
check "override: deviation in the record" \
  bash -c "jq -e '.deviations | index(\"NIC_VERSION=v0.19.0 (override of the latest NIC release)\")' '$work/record.json' >/dev/null"

# --- written without it, NIC_VERSION in the environment: none listed
write_env
run nebari-pack-before NIC_VERSION=v0.19.0
check "no override, NIC_VERSION set: before exits 0" [ "$rc" -eq 0 ]
check "no override, NIC_VERSION set: no deviation printed" bash -c "! grep -q 'NIC_VERSION=' '$work/out'"
check "no override, NIC_VERSION set: none in the record" \
  bash -c "jq -e '[.deviations[] | select(startswith(\"NIC_VERSION=\"))] | length == 0' '$work/record.json' >/dev/null"

# --- the before step: call order, and what the record holds
write_env
run nebari-pack-before
first_call="$(head -n1 "$log")"
check "before: first call is git rev-parse HEAD" bash -c "[[ '$first_call' == git*'rev-parse HEAD'* ]]"
second_call="$(sed -n 2p "$log")"
check "before: the source check comes next, with the template's repoURL and the SHA" \
  eq "$second_call" "check-source.sh $tree https://github.com/nebari-dev/llm-serving-pack.git $SHA"
check "before: git rev-parse HEAD read once" eq "$(grep -c 'rev-parse HEAD' "$log")" 1
check "before: rendered pack Application at the SHA" \
  eq "$(yq '.spec.source.targetRevision' "$run_dir/pack-application.yaml")" "$SHA"
check "before: rendered GIE Application at the SHA" \
  eq "$(yq '.spec.source.targetRevision' "$run_dir/gie-crds-application.yaml")" "$SHA"
check "before: every kubectl call names the context" \
  bash -c "! grep '^kubectl ' '$log' | grep -v -- '--context kind-llm-pack-test'"
check "before: the record is the last call" bash -c "tail -n1 '$log' | grep -q '^write-provision-record.sh kind-llm-pack-test '"
check "before: apply-pack-app.sh not called" bash -c "! grep -q '^apply-pack-app.sh' '$log'"
check "before: record mode" eq "$(jq -r .mode "$work/record.json")" working-tree
check "before: record nic_tag" eq "$(jq -r .nic_tag "$work/record.json")" v0.19.0
check "before: record chart_revision is the SHA" eq "$(jq -r .chart_revision "$work/record.json")" "$SHA"
check "before: record gie_revision is the SHA" eq "$(jq -r .gie_revision "$work/record.json")" "$SHA"
check "before: record images from build-images.sh" \
  eq "$(jq -r '.images["app=mock-provider"].reference' "$work/record.json")" "mock-vllm:$TAG"
check "before: record lists the model-downloader deviation" \
  bash -c "jq -e '[.deviations[] | select(test(\"model-downloader\"))] | length == 1' '$work/record.json' >/dev/null"

# --- a refused before removes the previous run's rendered files, so a
# nebari-pack-apply on its own cannot apply the old commit's Application
check "previous run left both rendered files" \
  bash -c "[ -f '$run_dir/pack-application.yaml' ] && [ -f '$run_dir/gie-crds-application.yaml' ]"
stub "$tree/dev/nic/check-source.sh" "echo check-source.sh \"\$*\" >>'$log'; echo 'check-source.sh: refused (1 finding(s))' >&2; exit 1"
run nebari-pack-before
check "refused before: fails" [ "$rc" -ne 0 ]
check "refused before: the previous pack Application removed" [ ! -e "$run_dir/pack-application.yaml" ]
check "refused before: the previous GIE CRDs Application removed" [ ! -e "$run_dir/gie-crds-application.yaml" ]
run nebari-pack-apply
check "apply after a refused before: refused" [ "$rc" -ne 0 ]
check "apply after a refused before: names nebari-pack-before" grep -q "nebari-pack-before" "$work/out"
check "apply after a refused before: nothing applied" bash -c "! grep -q '^apply-pack-app.sh' '$log'"

# --- a failing source check stops the step before anything is rendered, built or applied
rm -f "$run_dir/pack-application.yaml" "$run_dir/gie-crds-application.yaml"
run nebari-pack
check "source check refuses: nebari-pack fails" [ "$rc" -ne 0 ]
check "source check refuses: only git and the check ran" \
  bash -c "! grep -v -e '^git ' -e '^check-source.sh ' '$log'"
check "source check refuses: nothing rendered" [ ! -e "$run_dir/pack-application.yaml" ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
