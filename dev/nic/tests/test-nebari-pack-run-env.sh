#!/usr/bin/env bash
# Tests for how `make nebari-pack` and its three step targets read the run
# directory record dev/.nebari/run.env (spec Test approach row "Run directory
# record"; Q97, Q98, Q99) and how they run in PACK_RELEASE mode (Q79, Q82):
#   - with no run.env, or one without a key, every target stops naming the
#     file and dev/nic/write-run-env.sh before any other call;
#   - a run.env written with the NIC_VERSION override makes the pack step list
#     the NIC_VERSION deviation (printed and in the provisioning record) with
#     NIC_VERSION absent from the environment;
#   - a run.env written without it lists none, even with NIC_VERSION in the
#     environment;
#   - PACK_RELEASE set runs dev/nic/pack-release-gate.sh <repo> <version>
#     first in every target; a refusal stops the target with the gate's
#     message before any other call (this replaces the Slice 10 refusal);
#   - an accepted release: the source check still runs, the pack file is the
#     release-mode Application, examples/ai-gateway-prereqs.yaml is applied as
#     published, only mock-vllm is built, the access-log step and its refresh
#     are skipped and recorded, and the record holds mode release:<version>,
#     chart_revision the version and gie_revision GIE_VERSION of versions.env;
#   - a plain run after a release run writes a record that holds only its own
#     values (Design Risks row 40);
#   - PACK_RELEASE needs a fresh cluster: `before` refuses, naming the cause
#     and `make nebari-down nebari-up`, before it renders, builds or applies
#     anything, when the pack Application exists or the provisioning record's
#     mode is not release:<version>; a leftover release:<version> record
#     without the Application (a release run that died before its apply) is
#     not refused.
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

# The physical path, as make -C reports it: on macOS $TMPDIR is under /var,
# a symlink to /private/var.
work="$(mktemp -d)" && work="$(cd "$work" && pwd -P)" || exit 1
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

SHA=0123456789abcdef0123456789abcdef01234567
TAG="$SHA"
GIE="$(sed -n 's/^GIE_VERSION=//p' "$repo/versions.env")"

tree="$work/tree"
mkdir -p "$tree/dev/nic" "$tree/tests/journeys/install" "$tree/examples" "$work/bin" "$work/home"
cp "$repo/dev/Makefile" "$tree/dev/Makefile"
cp "$repo/versions.env" "$tree/versions.env"
cp "$repo/dev/nic/nebari-pack.sh" "$repo/dev/nic/load-run-env.sh" "$repo/dev/nic/write-run-env.sh" \
  "$repo/dev/nic/render-pack-app.sh" "$tree/dev/nic/"
cp "$repo/tests/journeys/install/pack-application.yaml" \
  "$repo/tests/journeys/install/pack-application-release.yaml" "$repo/tests/journeys/install/values-release.yaml" \
  "$tree/tests/journeys/install/"
cp "$repo/examples/ai-gateway-prereqs.yaml" "$repo/examples/envoy-gateway-overlay.yaml" \
  "$repo/examples/usage-access-log.yaml" "$tree/examples/"
printf 'project_name: llm-pack-test\ndomain: pack.test\n' >"$work/nic-config.yaml"
run_dir="$tree/dev/.nebari"

log="$work/calls"
stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
for tool in docker kind; do
  stub "$work/bin/$tool" "echo $tool \"\$*\" >>'$log'"
done
# kubectl: logs its call; PACK_APP_EXISTS=1 makes the pack Application exist,
# RECORD_MODE gives the provisioning record that mode (no record when unset).
stub "$work/bin/kubectl" "echo kubectl \"\$*\" >>'$log'
case \"\$*\" in
  *'get application nebari-llm-serving'*)
    [ -z \"\${APP_READ_FAILS:-}\" ] || { echo 'Error from server (Forbidden): applications.argoproj.io is forbidden' >&2; exit 1; }
    [ -z \"\${PACK_APP_EXISTS:-}\" ] || echo application.argoproj.io/nebari-llm-serving ;;
  *'get configmap provision'*'.data.mode'*) printf %s \"\${RECORD_MODE:-}\" ;;
esac"
stub "$work/bin/git" "echo git \"\$*\" >>'$log'
case \"\$*\" in *'rev-parse HEAD'*) echo $SHA ;; esac"
for verb in check-source.sh add-overlay.sh refresh-envoy-gateway.sh add-access-log.sh refresh-access-log.sh \
  keycloak-group.sh apply-pack-app.sh; do
  stub "$tree/dev/nic/$verb" "echo $verb \"\$*\" >>'$log'"
done
# The gate: refuses with GATE_REFUSE set, as the real one does for 0.1.4.
stub "$tree/dev/nic/pack-release-gate.sh" "echo pack-release-gate.sh \"\$*\" >>'$log'
if [ -n \"\${GATE_REFUSE:-}\" ]; then echo 'pack-release-gate.sh: nebari-llm-serving-0.1.4 has no versions.env (Q82)' >&2; exit 1; fi"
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
sed -i.bak '/^NIC_VERSION_OVERRIDE=/d' "$run_dir/run.env" && rm "$run_dir/run.env.bak"
for target in nebari-pack nebari-pack-before nebari-pack-apply nebari-pack-after; do
  run "$target"
  check "key missing, $target: refused" [ "$rc" -ne 0 ]
  check "key missing, $target: names the file and write-run-env.sh" names_file_and_writer
  check "key missing, $target: names the key" grep -q "NIC_VERSION_OVERRIDE" "$work/out"
  check "key missing, $target: no other call" no_calls
done

# --- PACK_RELEASE refused by the gate (0.1.4 has no versions.env, Q82): the
# gate is the first call of every target and nothing else runs
write_env
for target in nebari-pack nebari-pack-before nebari-pack-apply nebari-pack-after; do
  run "$target" PACK_RELEASE=0.1.4 GATE_REFUSE=1
  check "PACK_RELEASE refused, $target: refused" [ "$rc" -ne 0 ]
  check "PACK_RELEASE refused, $target: the gate's message" grep -qF "nebari-llm-serving-0.1.4 has no versions.env (Q82)" "$work/out"
  check "PACK_RELEASE refused, $target: the gate is the only call" eq "$(cat "$log")" "pack-release-gate.sh $tree 0.1.4"
done
run nebari-pack-before PACK_RELEASE=
check "PACK_RELEASE empty: runs" [ "$rc" -eq 0 ]
check "PACK_RELEASE empty: no gate call" bash -c "! grep -q '^pack-release-gate.sh' '$log'"

# --- PACK_RELEASE accepted by the gate: the release-mode before step
write_env
run nebari-pack-before PACK_RELEASE=0.2.0
check "release before: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "release before: the gate first" eq "$(head -n1 "$log")" "pack-release-gate.sh $tree 0.2.0"
check "release before: the source check still runs, with the Git repository and the SHA" \
  grep -qxF "check-source.sh $tree https://github.com/nebari-dev/llm-serving-pack.git $SHA" "$log"
check "release before: pack Application from the OCI chart at the version" \
  eq "$(yq '.spec.source.repoURL + " " + .spec.source.chart + " " + .spec.source.targetRevision' "$run_dir/pack-application.yaml")" \
  "quay.io/nebari/charts nebari-llm-serving 0.2.0"
check "release before: applies the AI Gateway prerequisites as published" \
  grep -qxF "kubectl --context kind-llm-pack-test apply -f $tree/examples/ai-gateway-prereqs.yaml" "$log"
check "release before: no GIE CRDs Application rendered" [ ! -e "$run_dir/gie-crds-application.yaml" ]
check "release before: builds only mock-vllm" grep -qxE "build-images.sh $tree $TAG llm-pack-test [^ ]+ mock-vllm" "$log"
check "release before: access-log entry skipped" bash -c "! grep -q '^add-access-log.sh' '$log'"
check "release before: access-log refresh skipped" bash -c "! grep -q '^refresh-access-log.sh' '$log'"
check "release before: the envoy-gateway overlay still added" grep -q '^add-overlay.sh' "$log"
check "release before: Keycloak group still made" grep -q '^keycloak-group.sh' "$log"
check "release before: says the access log is skipped" grep -q "skipped: access-log" "$work/out"
check "release before: record mode" eq "$(jq -r .mode "$work/record.json")" "release:0.2.0"
check "release before: record chart_revision is the version" eq "$(jq -r .chart_revision "$work/record.json")" "0.2.0"
check "versions.env names a GIE_VERSION" [ -n "$GIE" ]
check "release before: record gie_revision is GIE_VERSION" eq "$(jq -r .gie_revision "$work/record.json")" "$GIE"
check "release before: record nic_tag" eq "$(jq -r .nic_tag "$work/record.json")" v0.19.0
check "release before: record skipped names the access-log step" \
  bash -c "jq -e '[.skipped[] | select(test(\"access-log\"))] | length == 1' '$work/record.json' >/dev/null"
check "release before: record skipped names the five pack images" \
  bash -c "jq -e '[.skipped[] | select(test(\"operator, key-manager, frontend, usage-console, openmeter-setup\"))] | length == 1' '$work/record.json' >/dev/null"
check "release before: record skipped names the mock provider" \
  bash -c "jq -e '[.skipped[] | select(test(\"mock provider\"))] | length == 1' '$work/record.json' >/dev/null"
check "release before: no commit-chart deviation" \
  bash -c "jq -e '[.deviations[] | select(test(\"chart from the pack.s GitHub repository\"))] | length == 0' '$work/record.json' >/dev/null"
check "release before: no commit-images deviation" \
  bash -c "jq -e '[.deviations[] | select(test(\"images built from the commit\"))] | length == 0' '$work/record.json' >/dev/null"
check "release before: the clusterIssuer deviation" \
  bash -c "jq -e '.deviations | index(\"platform.tls.clusterIssuer: nebari-ca-issuer\")' '$work/record.json' >/dev/null"
check "release before: the record is the last call" bash -c "tail -n1 '$log' | grep -q '^write-provision-record.sh kind-llm-pack-test '"
check "release before: asks whether the pack Application exists, naming the context" \
  grep -q "^kubectl --context kind-llm-pack-test -n argocd get application nebari-llm-serving " "$log"
cp "$work/record.json" "$work/release-record.json"

# --- PACK_RELEASE on a cluster that is not fresh: refused before anything is
# rendered, built or applied (user decision 2026-12-03)
not_fresh() { # not_fresh NAME CAUSE-TEXT ENV...
  local name="$1" cause="$2"
  shift 2
  run nebari-pack-before PACK_RELEASE=0.2.0 "$@"
  check "$name: refused" [ "$rc" -ne 0 ]
  check "$name: names the cause" grep -qF "$cause" "$work/out"
  check "$name: names the fix" grep -qF "make nebari-down nebari-up" "$work/out"
  check "$name: only the gate and kubectl reads ran" \
    bash -c "! grep -v -e '^pack-release-gate.sh ' -e '^kubectl .* get ' '$log'"
  check "$name: nothing rendered" [ ! -e "$run_dir/pack-application.yaml" ]
}
not_fresh "pack Application exists" "the pack Application nebari-llm-serving already exists" PACK_APP_EXISTS=1
not_fresh "working-tree record" "the provisioning record llm-journeys/provision has mode working-tree" RECORD_MODE=working-tree
not_fresh "release record and the Application" "the pack Application nebari-llm-serving already exists" \
  PACK_APP_EXISTS=1 RECORD_MODE=release:0.1.9
# A failed read fails the step (fail closed), whatever the other read finds.
for rec in "" release:0.1.9; do
  run nebari-pack-before PACK_RELEASE=0.2.0 APP_READ_FAILS=1 RECORD_MODE="$rec"
  check "Application read fails (record '$rec'): refused" [ "$rc" -ne 0 ]
  check "Application read fails (record '$rec'): kubectl's error shown" grep -q "Forbidden" "$work/out"
  check "Application read fails (record '$rec'): nothing built, rendered or applied" \
    bash -c "! grep -v -e '^pack-release-gate.sh ' -e '^kubectl .* get ' '$log'"
done
run nebari-pack-before PACK_RELEASE=0.2.0 RECORD_MODE=release:0.1.9
check "leftover release record, no Application: runs" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "leftover release record, no Application: record rewritten" eq "$(jq -r .mode "$work/record.json")" "release:0.2.0"
run nebari-pack-before PACK_APP_EXISTS=1 RECORD_MODE=working-tree
check "no PACK_RELEASE, existing install: runs (the upgrade step)" [ "$rc" -eq 0 ]
run nebari-pack-before PACK_RELEASE=0.2.0
cp "$work/record.json" "$work/release-record.json"
run nebari-pack-apply PACK_RELEASE=0.2.0
check "release apply: exit 0" [ "$rc" -eq 0 ]
check "release apply: the gate, then the same apply step on the rendered file (Q93, Q95)" \
  eq "$(cat "$log")" "pack-release-gate.sh $tree 0.2.0
apply-pack-app.sh kind-llm-pack-test $run_dir/pack-application.yaml"

# --- the upgrade step: a plain run after the release run rewrites the record
# with only its own values (Design Risks row 40)
run nebari-pack-before
check "upgrade before: exit 0" [ "$rc" -eq 0 ]
check "upgrade before: no gate call" bash -c "! grep -q '^pack-release-gate.sh' '$log'"
check "upgrade before: the same Application name, now the Git path at the commit" \
  eq "$(yq '.metadata.name + " " + .spec.source.path + " " + .spec.source.targetRevision' "$run_dir/pack-application.yaml")" \
  "nebari-llm-serving charts/nebari-llm-serving $SHA"
check "upgrade before: the steps the release skipped run" bash -c "grep -q '^add-access-log.sh' '$log' && grep -q '^refresh-access-log.sh' '$log'"
check "upgrade before: all six images built" grep -qxE "build-images.sh $tree $TAG llm-pack-test [^ ]+" "$log"
check "upgrade before: record mode working-tree" eq "$(jq -r .mode "$work/record.json")" working-tree
check "upgrade before: record chart_revision the commit" eq "$(jq -r .chart_revision "$work/record.json")" "$SHA"
check "upgrade before: record skipped empty" eq "$(jq -c .skipped "$work/record.json")" "[]"
check "upgrade before: no value of the release record left" \
  bash -c "! grep -q -e 'release:' -e '0\.2\.0' -e 'mock provider for F9: ' '$work/record.json'"
check "upgrade before: the records differ" bash -c "! cmp -s '$work/record.json' '$work/release-record.json'"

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
check "before: applies the AI Gateway prerequisites as published" \
  grep -qxF "kubectl --context kind-llm-pack-test apply -f $tree/examples/ai-gateway-prereqs.yaml" "$log"
check "before: no GIE CRDs Application rendered" [ ! -e "$run_dir/gie-crds-application.yaml" ]
check "before: every kubectl call names the context" \
  bash -c "! grep '^kubectl ' '$log' | grep -v -- '--context kind-llm-pack-test'"
check "before: the record is the last call" bash -c "tail -n1 '$log' | grep -q '^write-provision-record.sh kind-llm-pack-test '"
check "before: apply-pack-app.sh not called" bash -c "! grep -q '^apply-pack-app.sh' '$log'"
check "before: record mode" eq "$(jq -r .mode "$work/record.json")" working-tree
check "before: record nic_tag" eq "$(jq -r .nic_tag "$work/record.json")" v0.19.0
check "before: record chart_revision is the SHA" eq "$(jq -r .chart_revision "$work/record.json")" "$SHA"
check "before: record gie_revision is GIE_VERSION" eq "$(jq -r .gie_revision "$work/record.json")" "$GIE"
check "before: record images from build-images.sh" \
  eq "$(jq -r '.images["app=mock-provider"].reference' "$work/record.json")" "mock-vllm:$TAG"
check "before: record lists the model-downloader deviation" \
  bash -c "jq -e '[.deviations[] | select(test(\"model-downloader\"))] | length == 1' '$work/record.json' >/dev/null"

# --- versions.env without GIE_VERSION: refused before the source check
cp "$tree/versions.env" "$work/versions.env.bak"
sed -i '/^GIE_VERSION=/d' "$tree/versions.env"
run nebari-pack-before
check "no GIE_VERSION: refused" [ "$rc" -ne 0 ]
check "no GIE_VERSION: names it" grep -q "GIE_VERSION not found" "$work/out"
check "no GIE_VERSION: no source check, nothing applied" bash -c "! grep -q -e '^check-source.sh' -e ' apply ' '$log'"
cp "$work/versions.env.bak" "$tree/versions.env"
run nebari-pack-before
check "GIE_VERSION restored: before exits 0" [ "$rc" -eq 0 ]

# --- a refused before removes the previous run's rendered file, so a
# nebari-pack-apply on its own cannot apply the old commit's Application
check "previous run left the rendered file" [ -f "$run_dir/pack-application.yaml" ]
stub "$tree/dev/nic/check-source.sh" "echo check-source.sh \"\$*\" >>'$log'; echo 'check-source.sh: refused (1 finding(s))' >&2; exit 1"
run nebari-pack-before
check "refused before: fails" [ "$rc" -ne 0 ]
check "refused before: the previous pack Application removed" [ ! -e "$run_dir/pack-application.yaml" ]
run nebari-pack-apply
check "apply after a refused before: refused" [ "$rc" -ne 0 ]
check "apply after a refused before: names nebari-pack-before" grep -q "nebari-pack-before" "$work/out"
check "apply after a refused before: nothing applied" bash -c "! grep -q '^apply-pack-app.sh' '$log'"

# --- a failing source check stops the step before anything is rendered, built or applied
rm -f "$run_dir/pack-application.yaml"
run nebari-pack
check "source check refuses: nebari-pack fails" [ "$rc" -ne 0 ]
check "source check refuses: only git and the check ran" \
  bash -c "! grep -v -e '^git ' -e '^check-source.sh ' '$log'"
check "source check refuses: nothing rendered" [ ! -e "$run_dir/pack-application.yaml" ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
