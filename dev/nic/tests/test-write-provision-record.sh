#!/usr/bin/env bash
# Tests for dev/write-provision-record.sh, the writer of the provisioning
# record, for the two keys the `nebari` profile adds (spec "Journey pack
# Application", Q94, Q95): `chart_revision` and `gie_revision` are required
# strings, stored as they are (empty on kind-dev), next to the five earlier
# keys.
#
#   bash dev/nic/tests/test-write-provision-record.sh
#
# kubectl is a stub on PATH that keeps the manifest it is given; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
writer="$(cd "$here/../.." && pwd)/write-provision-record.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

mkdir -p "$work/bin"
stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"; chmod +x "$1"; }
# `get configmap provision` fails (absent), so the writer creates it; `create -f -` keeps stdin.
stub "$work/bin/kubectl" "echo kubectl \"\$*\" >>'$work/calls'
case \"\$*\" in
  *'create -f -'*) cat >'$work/manifest.json' ;;
  *'get configmap'*) exit 1 ;;
  *'apply -f -'*) cat >/dev/null ;;
  *'create namespace'*) echo 'apiVersion: v1' ;;
esac"

SHA=0123456789abcdef0123456789abcdef01234567
record() { # JQ-EXPR applied to the base record
  jq -n --arg sha "$SHA" "{mode: \"working-tree\", nic_tag: \"v0.19.0\", chart_revision: \$sha, gie_revision: \$sha,
    deviations: [\"d1\"], skipped: [], images: {\"app=x\": {reference: \"x:1\", id: \"sha256:aa\", repo_digests: []}}} | $1" \
    >"$work/record.json"
}
write() {
  rm -f "$work/manifest.json" "$work/calls"
  env PATH="$work/bin:$PATH" "$writer" kind-test "$work/record.json" >"$work/out" 2>&1
  rc=$?
}

record .
write
check "full record: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "chart_revision stored as a string" eq "$(jq -r .data.chart_revision "$work/manifest.json")" "$SHA"
check "gie_revision stored as a string" eq "$(jq -r .data.gie_revision "$work/manifest.json")" "$SHA"
check "the five earlier keys still there" \
  eq "$(jq -c '.data | keys' "$work/manifest.json")" '["chart_revision","deviations","gie_revision","images","mode","nic_tag","skipped"]'
check "every kubectl call names the context" bash -c "[ -s '$work/calls' ] && ! grep -v -- '--context kind-test' '$work/calls'"

record '.chart_revision = "" | .gie_revision = ""'
write
check "empty revisions (kind-dev): exit 0" [ "$rc" -eq 0 ]
check "empty revisions stored empty" eq "$(jq -r '.data.chart_revision + "|" + .data.gie_revision' "$work/manifest.json")" "|"

for key in chart_revision gie_revision; do
  record "del(.$key)"
  write
  check "no $key: refused" [ "$rc" -ne 0 ]
  check "no $key: names it" grep -q "$key" "$work/out"
  check "no $key: nothing written" [ ! -e "$work/manifest.json" ]
  record ".$key = 1"
  write
  check "$key not a string: refused" [ "$rc" -ne 0 ]
done

# --- Design Risks row 40: a record written in release:<version> mode and
# then rewritten in working-tree mode (F13's upgrade step) holds only the
# second run's values. kubectl here keeps the ConfigMap between calls: `get`
# finds it once created, `replace` and `create` store the manifest whole.
mkdir -p "$work/bin2"
stub "$work/bin2/kubectl" "echo kubectl \"\$*\" >>'$work/calls'
case \"\$*\" in
  *'create -f -'* | *'replace -f -'*) cat >'$work/stored.json' ;;
  *'get configmap'*) [ -e '$work/stored.json' ] ;;
  *'apply -f -'*) cat >/dev/null ;;
  *'create namespace'*) echo 'apiVersion: v1' ;;
esac"
rm -f "$work/stored.json"
jq -n --arg sha "$SHA" '{mode: "release:0.2.0", nic_tag: "v0.18.0", chart_revision: "0.2.0", gie_revision: $sha,
  deviations: ["release deviation"], skipped: ["access-log entry", "mock provider"],
  images: {"app=mock-provider": {reference: "mock-vllm:old", id: "sha256:old", repo_digests: ["import@sha256:old"]}}}' \
  >"$work/release.json"
jq -n --arg sha "$SHA" '{mode: "working-tree", nic_tag: "v0.19.0", chart_revision: $sha, gie_revision: $sha,
  deviations: ["chart from the commit"], skipped: [],
  images: {"app=nebari-llm-serving-operator": {reference: "op:new", id: "sha256:new", repo_digests: []}}}' \
  >"$work/upgrade.json"
env PATH="$work/bin2:$PATH" "$writer" kind-test "$work/release.json" >"$work/out" 2>&1
check "release record: written" bash -c "[ -s '$work/stored.json' ] && [ \"\$(jq -r .data.mode '$work/stored.json')\" = release:0.2.0 ]"
: >"$work/calls"
env PATH="$work/bin2:$PATH" "$writer" kind-test "$work/upgrade.json" >"$work/out" 2>&1
check "rewrite: exit 0" [ "$?" -eq 0 ]
check "rewrite: the existing record is replaced, not created" grep -q -- 'replace -f -' "$work/calls"
check "rewrite: holds exactly the second run's values" \
  eq "$(jq -cS '.data | .deviations |= fromjson | .skipped |= fromjson | .images |= fromjson' "$work/stored.json")" \
  "$(jq -cS . "$work/upgrade.json")"
check "rewrite: no value of the release record left" bash -c "! grep -q -e 'release:' -e '0\\.2\\.0' -e 'sha256:old' -e 'access-log' -e 'v0\\.18\\.0' '$work/stored.json'"

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
