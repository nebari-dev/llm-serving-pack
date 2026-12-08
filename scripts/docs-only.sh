#!/usr/bin/env bash
# docs-only.sh - Decide whether a change touches documentation only.
#
# Prints "true" when at least one path changed between the merge base of
# BASE and HEAD and HEAD, and every changed path is under docs/ or ends in
# .md (examples/** is never docs). Otherwise prints "false". Renames count as
# a delete and an add. It never prints "true" when it could not compare the
# two commits: an empty or unknown BASE prints "false" (run every tier), with
# a warning on stderr for an unknown one.
#
# Usage: scripts/docs-only.sh <base-sha> <head-sha>
# Exits 0 on an answer, 1 when git cannot read HEAD, 2 on a usage error.
set -euo pipefail

if [ "$#" -ne 2 ]; then
    echo "usage: docs-only.sh <base-sha> <head-sha>" >&2
    exit 2
fi
base="$1"
head="$2"

# Both arguments must be full hex object names before any git call, so no
# argument can be parsed by git as an option (e.g. --upload-pack=...).
hex_re='^[0-9a-fA-F]{40}([0-9a-fA-F]{24})?$'

if ! [[ "$head" =~ $hex_re ]] || ! git rev-parse --verify --quiet "${head}^{commit}" >/dev/null; then
    echo "docs-only.sh: cannot read head commit $head" >&2
    exit 1
fi

if [ -z "$base" ]; then
    echo false
    exit 0
fi

if ! [[ "$base" =~ $hex_re ]]; then
    echo "docs-only.sh: base commit $base is not a full commit SHA; running every tier" >&2
    echo false
    exit 0
fi

git fetch --quiet origin "$base" 2>/dev/null || true
if ! git rev-parse --verify --quiet "${base}^{commit}" >/dev/null; then
    echo "docs-only.sh: base commit $base is unknown; running every tier" >&2
    echo false
    exit 0
fi

if ! merge_base="$(git merge-base "$base" "$head" 2>/dev/null)"; then
    echo "docs-only.sh: no merge base between $base and $head; running every tier" >&2
    echo false
    exit 0
fi

result=true
seen=false
while IFS= read -r -d '' p; do
    seen=true
    case "$p" in
        examples/*) result=false; break ;;
        docs/*|*.md) ;;
        *) result=false; break ;;
    esac
done < <(git diff --name-only -z --no-renames "$merge_base" "$head" --)
[ "$seen" = true ] || result=false
echo "$result"
