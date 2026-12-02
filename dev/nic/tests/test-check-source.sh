#!/usr/bin/env bash
# Tests for the source check, dev/nic/check-source.sh (spec Test approach rows
# "Source check" and "Run directory and the source check"; Q94, Q95).
#
#   bash dev/nic/tests/test-check-source.sh
#
# A temp git repo with a bare repo as its remote stands in for the pack repo
# and GitHub; a second bare repo stands in for a fork. Needs bash and git; no
# cluster, no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
check_source="$(cd "$here/.." && pwd)/check-source.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

# Keep the developer's git config out of the fixture.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
g() { git -C "$repo" -c user.name=test -c user.email=test@example.test "$@"; }

remote="$work/remote.git"
fork="$work/fork.git"
repo="$work/repo"
git init -q --bare "$remote"
git init -q --bare "$fork"
git init -q "$repo"
mkdir -p "$repo/charts/nebari-llm-serving/templates" "$repo/tests/journeys/install/gie" "$repo/other"
echo "name: nebari-llm-serving" >"$repo/charts/nebari-llm-serving/Chart.yaml"
echo "kind: Deployment" >"$repo/charts/nebari-llm-serving/templates/a.yaml"
echo "kind: Application" >"$repo/tests/journeys/install/pack-application.yaml"
echo "kind: Kustomization" >"$repo/tests/journeys/install/gie/kustomization.yaml"
echo "elsewhere" >"$repo/other/file.txt"
printf 'dev/.nebari/\n' >"$repo/.gitignore"
g add -A && g commit -q -m first
g push -q "$remote" HEAD:refs/heads/main
pushed="$(g rev-parse HEAD)"
# A second pushed commit, so the remote holds a commit that is not a branch tip.
echo "more" >>"$repo/other/file.txt"
g commit -q -am second
g push -q "$remote" HEAD:refs/heads/main
tip="$(g rev-parse HEAD)"

run() { # run SHA: the check against $remote; output to $work/out, exit code to $rc
  "$check_source" "$repo" "$remote" "$1" >"$work/out" 2>&1
  rc=$?
}

# --- a clean pushed commit passes, and so does a pushed commit that is not a tip
run "$tip"
check "clean pushed commit: exit 0" [ "$rc" -eq 0 ]
g checkout -q "$pushed"
run "$pushed"
check "pushed commit that is not a branch tip: exit 0" [ "$rc" -eq 0 ]
g checkout -q -

# --- a commit the remote does not hold is refused and named
echo "local" >>"$repo/other/file.txt"
g commit -q -am local-only
local_only="$(g rev-parse HEAD)"
run "$local_only"
check "local-only commit: refused" [ "$rc" -ne 0 ]
check "local-only commit: names the commit" grep -q "$local_only" "$work/out"
check "local-only commit: names the remote" grep -qF "$remote" "$work/out"

# --- a commit held only by a fork, with no pull request, is refused (Q95, DR35)
g push -q "$fork" HEAD:refs/heads/topic
run "$local_only"
check "fork-only commit: refused" [ "$rc" -ne 0 ]
check "fork-only commit: names the commit" grep -q "$local_only" "$work/out"
# The developer's own git config does not change the answer: the probe fetch
# runs anonymously, without the global config (here one that would send the
# fetch to the fork).
printf '[url "%s"]\n\tinsteadOf = %s\n' "$fork" "$remote" >"$work/gitconfig"
GIT_CONFIG_GLOBAL="$work/gitconfig" "$check_source" "$repo" "$remote" "$local_only" >"$work/out" 2>&1
rc=$?
check "fork-only commit: refused even when the global git config redirects to the fork" [ "$rc" -ne 0 ]
# A fork commit with a pull request open is served by the base repository
# through refs/pull/<n>/head (as GitHub does) and passes (DR35 decision).
git -C "$fork" push -q "$remote" "$local_only:refs/pull/1/head"
run "$local_only"
check "fork commit with an open pull request (refs/pull/1/head): exit 0" [ "$rc" -eq 0 ]
g reset -q --hard "$tip"

# --- an edit under the chart is refused and named; so is a staged one
echo "# edit" >>"$repo/charts/nebari-llm-serving/templates/a.yaml"
run "$tip"
check "edit under the chart: refused" [ "$rc" -ne 0 ]
check "edit under the chart: names the file" grep -q "charts/nebari-llm-serving/templates/a.yaml" "$work/out"
g add charts/nebari-llm-serving/templates/a.yaml
run "$tip"
check "staged edit under the chart: refused" [ "$rc" -ne 0 ]
check "staged edit under the chart: names the file" grep -q "charts/nebari-llm-serving/templates/a.yaml" "$work/out"
g reset -q --hard "$tip"

# --- an edit and a deletion under the install files are refused and named
echo "# edit" >>"$repo/tests/journeys/install/pack-application.yaml"
rm "$repo/tests/journeys/install/gie/kustomization.yaml"
run "$tip"
check "edit under tests/journeys/install: refused" [ "$rc" -ne 0 ]
check "edit under tests/journeys/install: names the file" grep -q "tests/journeys/install/pack-application.yaml" "$work/out"
check "deletion under tests/journeys/install: names the file" grep -q "tests/journeys/install/gie/kustomization.yaml" "$work/out"
g reset -q --hard "$tip"

# --- an untracked file under either path is refused and named
echo "new" >"$repo/charts/nebari-llm-serving/templates/new.yaml"
echo "new" >"$repo/tests/journeys/install/new.yaml"
run "$tip"
check "untracked files: refused" [ "$rc" -ne 0 ]
check "untracked file under the chart: named" grep -q "charts/nebari-llm-serving/templates/new.yaml" "$work/out"
check "untracked file under tests/journeys/install: named" grep -q "tests/journeys/install/new.yaml" "$work/out"
rm "$repo/charts/nebari-llm-serving/templates/new.yaml" "$repo/tests/journeys/install/new.yaml"

# --- every finding is named in one run: an unpushed commit and a dirty chart
echo "unpushed" >>"$repo/other/file.txt"
g commit -q -am unpushed
unpushed="$(g rev-parse HEAD)"
echo "# edit" >>"$repo/charts/nebari-llm-serving/Chart.yaml"
run "$unpushed"
check "two findings: refused" [ "$rc" -ne 0 ]
check "two findings: names the commit" grep -q "$unpushed" "$work/out"
check "two findings: names the file" grep -q "charts/nebari-llm-serving/Chart.yaml" "$work/out"
g reset -q --hard "$tip"

# --- a dirty file anywhere else passes
echo "dirty" >>"$repo/other/file.txt"
echo "untracked" >"$repo/other/untracked.txt"
run "$tip"
check "dirty and untracked files elsewhere: exit 0" [ "$rc" -eq 0 ]
g reset -q --hard "$tip"
rm -f "$repo/other/untracked.txt"

# --- a subdirectory given as <repo-root> still checks the paths from the top
run_sub() { "$check_source" "$repo/other" "$remote" "$1" >"$work/out" 2>&1; rc=$?; }
run_sub "$tip"
check "subdirectory as repo root, clean: exit 0" [ "$rc" -eq 0 ]
echo "# edit" >>"$repo/charts/nebari-llm-serving/templates/a.yaml"
echo "new" >"$repo/tests/journeys/install/new.yaml"
run_sub "$tip"
check "subdirectory as repo root, dirty chart: refused" [ "$rc" -ne 0 ]
check "subdirectory as repo root: names the edited file" grep -q "charts/nebari-llm-serving/templates/a.yaml" "$work/out"
check "subdirectory as repo root: names the untracked file" grep -q "tests/journeys/install/new.yaml" "$work/out"
g reset -q --hard "$tip"
rm -f "$repo/tests/journeys/install/new.yaml"

# --- rendered files left in the git-ignored run directory do not count (Q95)
mkdir -p "$repo/dev/.nebari"
echo "kind: Application" >"$repo/dev/.nebari/pack-application.yaml"
echo "kind: Application" >"$repo/dev/.nebari/gie-crds-application.yaml"
echo "NIC_TAG=v0.19.0" >"$repo/dev/.nebari/run.env"
run "$tip"
check "rendered files in dev/.nebari: exit 0" [ "$rc" -eq 0 ]

# --- the working tree is compared with the commit given, not only with HEAD
run "$pushed"
check "tree differs from the given commit under no checked path: exit 0" [ "$rc" -eq 0 ]
echo "# changed in a later commit" >>"$repo/charts/nebari-llm-serving/Chart.yaml"
g commit -q -am chart-change
g push -q "$remote" HEAD:refs/heads/main
run "$pushed"
check "chart differs from the given commit: refused" [ "$rc" -ne 0 ]
check "chart differs from the given commit: names the file" grep -q "charts/nebari-llm-serving/Chart.yaml" "$work/out"
tip="$(g rev-parse HEAD)"

# --- a revision that is not a full commit SHA is refused
run "main"
check "branch name: refused" [ "$rc" -ne 0 ]
check "branch name: says a full commit SHA is needed" grep -qi "full commit sha" "$work/out"
run "${tip:0:12}"
check "short SHA: refused" [ "$rc" -ne 0 ]
run ""
check "empty revision: refused" [ "$rc" -ne 0 ]

# --- usage
"$check_source" "$repo" "$remote" >/dev/null 2>&1
check "two arguments: usage error (exit 2)" [ "$?" -eq 2 ]
"$check_source" "$work/not-a-repo" "$remote" "$tip" >"$work/out" 2>&1
rc=$?
check "repo root that is not a git repo: refused" [ "$rc" -ne 0 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
