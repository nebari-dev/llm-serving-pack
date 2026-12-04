#!/usr/bin/env bash
# The source check (spec: "Source check", Q94, Q95): the first step of
# `make nebari-pack`, before anything is rendered, built or applied.
#
#   dev/nic/check-source.sh <repo-root> <repo-url> <sha>
#
# Argo CD reads the chart and the install files from <repo-url> at <sha>, so it
# sees neither an unpushed commit nor an uncommitted edit. The check refuses,
# naming each finding, when:
#   - <sha> is not a full commit SHA (40 lowercase hex characters);
#   - the working tree under charts/nebari-llm-serving or tests/journeys/install
#     differs from <sha> (an edit, staged or not, a deletion, or an untracked
#     file; ignored files do not count, so the run directory dev/.nebari/ never
#     does);
#   - <sha> cannot be fetched by its SHA from <repo-url>. A fork commit that
#     has never been in a pull request on <repo-url> is not served and is
#     refused; a commit from a pull request, open or closed, is served by
#     GitHub through refs/pull/<n>/head and passes (user decision after DR35,
#     2026-12-01).
# A dirty tree anywhere else passes. Exit 0 when it passes, 1 when it refuses,
# 2 for a usage error.
#
# The fetch is the question "does <repo-url> serve this commit by SHA", asked
# the way Argo CD's repo-server asks it: anonymously, with no global or system
# git config (so no credential helper, token or insteadOf rewrite of the
# developer's applies) and no prompt. It fetches the commit object only
# (--depth=1 --filter=tree:0) into a temporary bare repo that is removed again.
set -uo pipefail

me="check-source.sh"
if [ "$#" -ne 3 ]; then
  echo "usage: $me <repo-root> <repo-url> <sha>" >&2
  exit 2
fi
root="$1" url="$2" sha="$3"
paths=(charts/nebari-llm-serving tests/journeys/install)

findings=()
finding() { findings+=("$1"); }

if ! top="$(git -C "$root" rev-parse --show-toplevel 2>/dev/null)" || [ -z "$top" ]; then
  echo "$me: $root is not inside a git working tree" >&2
  exit 1
fi
# The paths are relative to the top of the working tree, whatever <repo-root>
# names inside it.
root="$top"

if [[ ! "$sha" =~ ^[0-9a-f]{40}$ ]]; then
  finding "revision '$sha' is not a full commit SHA (40 lowercase hex characters); Argo CD must get the exact commit"
else
  # The working tree under the two paths against the commit: edits (staged or
  # not) and deletions, then untracked files.
  if changed="$(git -C "$root" -c core.quotePath=false diff --no-renames --name-only "$sha" -- "${paths[@]}" 2>&1)"; then
    while IFS= read -r f; do
      [ -n "$f" ] && finding "$f differs from commit $sha (uncommitted change); Argo CD reads only what is committed and pushed"
    done <<<"$changed"
  else
    finding "cannot compare the working tree with commit $sha: $(tail -n 1 <<<"$changed")"
  fi
  untracked="$(git -C "$root" -c core.quotePath=false ls-files --others --exclude-standard -- "${paths[@]}")"
  while IFS= read -r f; do
    [ -n "$f" ] && finding "$f is untracked; Argo CD reads only what is committed and pushed"
  done <<<"$untracked"

  # Does <repo-url> serve the commit by its SHA?
  probe="$(mktemp -d)"
  trap 'rm -rf "$probe"' EXIT
  if ! fetch_err="$(
    export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=
    git init -q --bare "$probe" &&
      git -C "$probe" -c credential.helper= fetch --quiet --no-tags --no-write-fetch-head \
        --depth=1 --filter=tree:0 "$url" "$sha" 2>&1
  )"; then
    finding "commit $sha cannot be fetched from $url (not pushed there; a fork commit is served only once a pull request from it has been opened there, open or closed); push it to $url, or open the pull request, first. git said: $(grep -v '^warning:' <<<"$fetch_err" | tail -n 1)"
  fi
fi

if [ "${#findings[@]}" -gt 0 ]; then
  for f in "${findings[@]}"; do
    echo "$me: $f" >&2
  done
  echo "$me: refused (${#findings[@]} finding(s)): Argo CD installs charts/nebari-llm-serving and tests/journeys/install from $url at the commit, so they must be committed and pushed there" >&2
  exit 1
fi
echo "$me: $sha is on $url and the tree is clean under ${paths[*]}"
