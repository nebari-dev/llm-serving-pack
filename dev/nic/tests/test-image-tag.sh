#!/usr/bin/env bash
# Tests for dev/nic/image-tag.sh (spec "Images", Q81): the tag of the images
# `make nebari-pack` builds is the commit SHA for a clean tree and
# <sha>-dirty-<first 12 hex of the sha256 of `git diff <sha>`> otherwise, so a
# rebuild of changed code never reuses a tag and the same change gives the
# same tag.
#
#   bash dev/nic/tests/test-image-tag.sh
#
# Works on a temp git repo; no cluster, no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tagger="$here/../image-tag.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }
ne() { [ "$1" != "$2" ] || { echo "     both [$1]" >&2; return 1; }; }

repo="$work/repo"
g() { git -C "$repo" "$@"; }
mkdir -p "$repo/src"
g init -q -b main
g config user.name test
g config user.email test@example.test
g config commit.gpgsign false
printf 'one\n' >"$repo/src/a.txt"
printf 'two\n' >"$repo/src/b.txt"
g add -A
g commit -q -m init
sha="$(g rev-parse HEAD)"

tag() { "$tagger" "$repo" "$sha" 2>"$work/err"; }

# --- clean tree: the SHA itself
check "clean tree: tag is the SHA" eq "$(tag)" "$sha"

# --- dirty tree: <sha>-dirty-<12 hex of sha256 of git diff>
printf 'one changed\n' >"$repo/src/a.txt"
want_hash="$(g diff --no-ext-diff --no-textconv --no-color --binary "$sha" | sha256sum | cut -c1-12)"
dirty1="$(tag)"
check "dirty tree: tag is <sha>-dirty-<hash>" eq "$dirty1" "$sha-dirty-$want_hash"
check "dirty tree: hash is 12 lowercase hex" bash -c "[[ '$dirty1' =~ ^$sha-dirty-[0-9a-f]{12}\$ ]]"

# --- the same diff gives the same tag (run twice; and after undo and redo)
check "same diff, second run: same tag" eq "$(tag)" "$dirty1"
g checkout -q -- src/a.txt
check "reverted: back to the SHA" eq "$(tag)" "$sha"
printf 'one changed\n' >"$repo/src/a.txt"
check "same diff made again: same tag" eq "$(tag)" "$dirty1"

# --- two different diffs give two tags
printf 'one changed differently\n' >"$repo/src/a.txt"
dirty2="$(tag)"
check "different diff: different tag" ne "$dirty2" "$dirty1"
check "different diff: still <sha>-dirty-" bash -c "[[ '$dirty2' == '$sha-dirty-'* ]]"
g checkout -q -- src/a.txt

# --- a staged change counts (git diff <sha> compares the commit with the working tree)
printf 'two staged\n' >"$repo/src/b.txt"
g add src/b.txt
staged="$(tag)"
check "staged change: dirty tag" bash -c "[[ '$staged' == '$sha-dirty-'* ]]"
g reset -q --hard

# --- a binary change counts by content, not as "Binary files differ"
printf '\x00\x01one' >"$repo/src/bin.dat"
g add src/bin.dat
g commit -q -m bin
sha="$(g rev-parse HEAD)"
printf '\x00\x01two' >"$repo/src/bin.dat"
bin1="$(tag)"
printf '\x00\x01three' >"$repo/src/bin.dat"
bin2="$(tag)"
check "binary edits: dirty tags" bash -c "[[ '$bin1' == '$sha-dirty-'* && '$bin2' == '$sha-dirty-'* ]]"
check "two binary edits: two tags" ne "$bin1" "$bin2"
g reset -q --hard

# --- a same-size edit in the index's own clock tick counts. The file, the
# index and the edit all carry one mtime, as they do when a commit and an edit
# land in one tick of a coarse clock; ctime is left out, since a test can't
# set it.
g config core.trustctime false
touch -t 202001010000.00 "$work/stamp"
printf '\x00\x01one' >"$repo/src/tick.dat"
touch -r "$work/stamp" "$repo/src/tick.dat"
g add src/tick.dat
g commit -q -m tick
sha="$(g rev-parse HEAD)"
tick_index="$(g rev-parse --git-path index)"
case "$tick_index" in /*) ;; *) tick_index="$repo/$tick_index" ;; esac
touch -r "$work/stamp" "$tick_index"
printf '\x00\x01two' >"$repo/src/tick.dat"
touch -r "$work/stamp" "$repo/src/tick.dat"
tick="$(tag)"
check "same-size edit in the index's tick: dirty tag" bash -c "[[ '$tick' == '$sha-dirty-'* ]]"
g reset -q --hard
g config --unset core.trustctime

# --- an untracked, non-ignored file is built into the images, so it makes the
# tag dirty (spec "Images", Q81: a rebuild of changed code never reuses a tag)
index="$(g rev-parse --git-path index)"
case "$index" in /*) ;; *) index="$repo/$index" ;; esac
index_before="$(sha256sum <"$index")"
printf 'new\n' >"$repo/src/untracked.txt"
untracked1="$(tag)"
check "untracked file only: dirty tag" bash -c "[[ '$untracked1' =~ ^$sha-dirty-[0-9a-f]{12}\$ ]]"
printf 'other\n' >"$repo/src/untracked.txt"
untracked2="$(tag)"
check "two different untracked contents: two tags" ne "$untracked2" "$untracked1"
printf 'new\n' >"$repo/src/untracked.txt"
check "same untracked content again: same tag" eq "$(tag)" "$untracked1"
check "real index unchanged after the call (bytes)" eq "$(sha256sum <"$index")" "$index_before"
check "real index unchanged after the call (nothing staged)" eq "$(g diff --cached --name-only)" ""
check "untracked file still untracked" eq "$(g status --porcelain -- src/untracked.txt)" "?? src/untracked.txt"
rm -f "$repo/src/untracked.txt"

# --- an ignored file is not built from git's view and does not change the tag
printf 'ignored.log\n' >"$repo/.gitignore"
g add .gitignore
g commit -q -m ignore
sha="$(g rev-parse HEAD)"
printf 'noise\n' >"$repo/src/ignored.log"
check "ignored file only: tag is the SHA" eq "$(tag)" "$sha"
rm -f "$repo/src/ignored.log"

# --- the developer's git config does not change the hash (external diff, color)
printf 'one changed\n' >"$repo/src/a.txt"
plain="$(tag)"
g config diff.external /bin/false
g config color.diff always
check "diff.external and color.diff=always: same tag" eq "$(tag)" "$plain"
g config --unset diff.external
g config --unset color.diff
g checkout -q -- src/a.txt

# --- refusals
"$tagger" "$repo" "${sha:0:12}" >"$work/out" 2>"$work/err"
check "short SHA: refused" [ $? -ne 0 ]
check "short SHA: names the value" grep -q "${sha:0:12}" "$work/err"
"$tagger" "$work" "$sha" >"$work/out" 2>"$work/err"
check "not a git repo: refused" [ $? -ne 0 ]
"$tagger" "$repo" >"$work/out" 2>"$work/err"
check "missing argument: usage exit 2" [ $? -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
