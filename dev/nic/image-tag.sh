#!/usr/bin/env bash
# Print the tag of the images `make nebari-pack` builds (spec "Images", Q81).
#
#   dev/nic/image-tag.sh <repo-root> <sha>
#
# <sha> is the commit under test (the HEAD the caller read once for the run).
# Prints <sha> when the working tree is clean against it: no tracked change
# (staged or not) and no untracked file that is not git-ignored. Otherwise it
# prints <sha>-dirty-<the first 12 hex digits of the sha256 of the diff of the
# whole working tree against <sha>>, untracked non-ignored files included, so
# a rebuild of changed code never reuses a tag and the same change always
# gives the same tag (spec "Images", Q81; docker build sees untracked files
# too). The diff is made in a temporary index (GIT_INDEX_FILE, seeded from
# the real one, `git add -A` into it), so the real index is never touched,
# and taken with --binary (a binary edit counts by content) and with the
# developer's external diff, textconv and colour settings off, so only the
# tree decides the tag. Ignored files do not count.
set -euo pipefail

me="image-tag.sh"
if [ $# -ne 2 ]; then
  echo "usage: $me <repo-root> <sha>" >&2
  exit 2
fi
root="$1"
sha="$2"

if ! [[ "$sha" =~ ^[0-9a-f]{40}$ ]]; then
  echo "$me: '$sha' is not a full commit SHA (40 lowercase hex)" >&2
  exit 1
fi
if ! git -C "$root" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  echo "$me: $root is not inside a git working tree" >&2
  exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
diff_file="$work/diff"
real_index="$(git -C "$root" rev-parse --path-format=absolute --git-path index)"
if [ -f "$real_index" ]; then
  # -p keeps the index's own mtime. git rereads a file whose mtime is not
  # older than the index's, since its cached stat may predate an edit made in
  # the same clock tick. A copy with a new mtime would turn that check off,
  # and a same-size edit right after a commit would read as clean.
  cp -p "$real_index" "$work/index"
fi
GIT_INDEX_FILE="$work/index" git -C "$root" add -A -- "$(git -C "$root" rev-parse --show-toplevel)"
GIT_INDEX_FILE="$work/index" git -C "$root" -c core.quotePath=true \
  diff --cached --no-ext-diff --no-textconv --no-color --binary "$sha" >"$diff_file"
if [ ! -s "$diff_file" ]; then
  printf '%s\n' "$sha"
else
  printf '%s-dirty-%s\n' "$sha" "$(sha256sum <"$diff_file" | cut -c1-12)"
fi
