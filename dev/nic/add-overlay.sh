#!/usr/bin/env bash
# Commit a values overlay to a NIC cluster's GitOps repo (spec Q51, Q57, Q95;
# installation.md 6.1).
#
#   dev/nic/add-overlay.sh <gitops-dir> <app> <source-file> <overlay-name>
#
# Copies <source-file> to <gitops-dir>/values/<app>/overlays/<overlay-name>,
# the directory NIC's Applications read overlays from and never write
# (installation.md 6.1), and commits that one file, unsigned
# (`-c commit.gpgsign=false`) and as `llm-serving-pack journeys
# <journeys@nebari.invalid>` (author and committer, so a CI runner with no git
# identity commits too), only when `git status` shows a change to it. A
# second run with the same input exits 0 and makes no commit. Nothing outside
# values/<app>/overlays/ is written, and nothing else in the repo is committed,
# even when other files there have changes. The commit alone does not change
# the cluster: for envoy-gateway, dev/nic/refresh-envoy-gateway.sh follows.
#
# <app> is a lowercase DNS label (a NIC Application name, such as
# envoy-gateway); <overlay-name> is a plain file name ending in .yaml.
set -euo pipefail

me="add-overlay.sh"
if [ "$#" -ne 4 ]; then
  echo "usage: $me <gitops-dir> <app> <source-file> <overlay-name>" >&2
  exit 2
fi
gitops="$1" app="$2" source="$3" name="$4"

[[ "$app" =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] ||
  { echo "$me: app [$app] is not a lowercase DNS label" >&2; exit 1; }
[[ "$name" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*\.yaml$ ]] ||
  { echo "$me: overlay name [$name] is not a plain file name ending in .yaml" >&2; exit 1; }
[ -f "$source" ] || { echo "$me: source file $source not found" >&2; exit 1; }
[ -d "$gitops" ] && top=$(git -C "$gitops" rev-parse --show-toplevel 2>/dev/null) ||
  { echo "$me: $gitops is not a git repository" >&2; exit 1; }

rel="values/$app/overlays/$name"
mkdir -p "$top/values/$app/overlays"
cp "$source" "$top/$rel"
git -C "$top" add -- "$rel"
if [ -z "$(git -C "$top" status --porcelain -- "$rel")" ]; then
  echo "$me: $rel unchanged in $top, no commit"
  exit 0
fi
git -C "$top" -c user.name='llm-serving-pack journeys' -c user.email='journeys@nebari.invalid' \
  -c commit.gpgsign=false commit -q \
  -m "Add values overlay $rel (dev/nic/add-overlay.sh)" -- "$rel"
echo "$me: committed $rel in $top ($(git -C "$top" rev-parse --short HEAD))"
