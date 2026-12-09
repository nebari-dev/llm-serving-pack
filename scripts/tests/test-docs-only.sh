#!/usr/bin/env bash
# Tests for scripts/docs-only.sh (spec "Docs-only decision"): prints true only
# when at least one path changed and every changed path is under docs/ or ends
# in .md, never for examples/**, and never when the commits could not be
# compared (an unknown base prints false with a warning and exits 0).
#
#   bash scripts/tests/test-docs-only.sh
#
# Works on temp git repos with a local bare "origin"; no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/../docs-only.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }

# new_repo NAME: repo $work/NAME with one base commit (BASE_SHA) and a local
# bare origin $work/NAME-origin that holds it.
new_repo() {
    repo="$work/$1"
    origin="$work/$1-origin"
    git init -q --bare -b main "$origin"
    git -C "$origin" config uploadpack.allowAnySHA1InWant true
    git init -q -b main "$repo"
    g config user.name test
    g config user.email test@example.test
    g config commit.gpgsign false
    mkdir -p "$repo/docs" "$repo/dev" "$repo/examples" "$repo/charts/x"
    printf 'a\n' >"$repo/docs/keep.md"
    printf 'a\n' >"$repo/dev/x.sh"
    printf 'a\n' >"$repo/dev/Makefile"
    g add -A
    g commit -q -m base
    g remote add origin "$origin"
    g push -q origin main
    BASE_SHA="$(g rev-parse HEAD)"
}
g() { git -C "$repo" "$@"; }
# put PATH...: write each file with fresh content (creating dirs).
put() { local p; for p in "$@"; do mkdir -p "$repo/$(dirname "$p")"; printf '%s\n' "$RANDOM$RANDOM" >"$repo/$p"; done; }
commit() { g add -A; g commit -q -m change; HEAD_SHA="$(g rev-parse HEAD)"; }

# run_case NAME WANT_OUT WANT_EXIT WANT_ERR_SUBSTR BASE HEAD...
run_case() {
    local name="$1" want_out="$2" want_rc="$3" want_err="$4"; shift 4
    local out err rc
    out="$(cd "$repo" && bash "$script" "$@" 2>"$work/err")"; rc=$?
    err="$(cat "$work/err")"
    if [ "$out" = "$want_out" ] && [ "$rc" = "$want_rc" ] && [[ "$err" == *"$want_err"* ]]; then
        pass "$name"
    else
        fail "$name"
        echo "     got out=[$out] rc=[$rc] err=[$err]; want out=[$want_out] rc=[$want_rc] err~[$want_err]" >&2
    fi
}

new_repo docs-only
put docs/a.md; commit
run_case docs-only true 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo md-anywhere
put README.md charts/x/README.md; commit
run_case md-anywhere true 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo examples
put examples/a.yaml; commit
run_case examples false 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo examples-md
put examples/README.md; commit
run_case examples-md false 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo mixed
put docs/a.md dev/Makefile; commit
run_case mixed false 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo no-change
run_case no-change false 0 "" "$BASE_SHA" "$BASE_SHA"

new_repo rename-into-docs
g mv dev/x.sh docs/x.sh; commit
run_case rename-into-docs false 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo empty-base
put docs/a.md; commit
run_case empty-base false 0 "" "" "$HEAD_SHA"

new_repo unknown-base
put docs/a.md; commit
ghost="1111111111111111111111111111111111111111"
run_case unknown-base false 0 "$ghost" "$ghost" "$HEAD_SHA"

new_repo unknown-base-no-origin
put docs/a.md; commit
g remote remove origin
run_case unknown-base-no-origin false 0 "$ghost" "$ghost" "$HEAD_SHA"

# fetched-base: the base commit exists only on origin (pushed from a second
# clone), so only the fetch makes the answer possible. Merge base is the
# common parent, the head's README.md change is docs-only: true.
new_repo fetched-base
other="$work/fetched-base-other"
git clone -q "$origin" "$other"
git -C "$other" config user.name test
git -C "$other" config user.email test@example.test
git -C "$other" config commit.gpgsign false
printf 'x\n' >"$other/docs/remote.md"
git -C "$other" add -A
git -C "$other" commit -q -m remote
git -C "$other" push -q origin HEAD:refs/heads/side
remote_sha="$(git -C "$other" rev-parse HEAD)"
put README.md; commit
if git -C "$repo" cat-file -e "$remote_sha^{commit}" 2>/dev/null; then
    fail "fetched-base precondition: base already local"
fi
run_case fetched-base true 0 "" "$remote_sha" "$HEAD_SHA"

new_repo unknown-head
run_case unknown-head "" 1 "$ghost" "$BASE_SHA" "$ghost"

new_repo usage
run_case usage "" 2 "sage" "$BASE_SHA"

new_repo docsx
put docsx/a.txt; commit
run_case docsx false 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo mdx
put x.mdx; commit
run_case mdx false 0 "" "$BASE_SHA" "$HEAD_SHA"

# A root file named "docs" is not under docs/. Replace the docs/ directory by
# a file of that name.
new_repo root-file-docs
g rm -q -r docs; put docs; commit
run_case root-file-docs false 0 "" "$BASE_SHA" "$HEAD_SHA"

new_repo space-in-docs-path
put "docs/a b.md"; commit
run_case space-in-docs-path true 0 "" "$BASE_SHA" "$HEAD_SHA"

# Option injection: a base that git would parse as an option must never reach git.
new_repo option-base
put docs/a.md; commit
marker="$work/injected"
run_case option-base false 0 "not a full commit SHA" "--upload-pack=touch $marker" "$HEAD_SHA"
if [ -e "$marker" ]; then fail "option-base: injected command ran"; else pass "option-base: marker never created"; fi
run_case option-head "" 1 "-x" "$BASE_SHA" "-x"

echo
if [ "$fails" -ne 0 ]; then echo "$fails failure(s)" >&2; exit 1; fi
echo "all passed"
