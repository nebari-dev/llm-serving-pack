#!/usr/bin/env bash
# journeys-verdict.sh - The verdict of the required check "User journeys".
#
# Reads the needs context of the verdict job as JSON on stdin (toJSON(needs))
# and accepts it only when every needed job ended as allowed:
#
#   changes      success
#   tooling      success
#   integration  success; skipped only when changes' docs_only is "true"
#   journey      success; skipped only on pull_request, or when docs_only is "true"
#
# Anything else, failure and cancelled included, is refused. It fails closed:
# a result it does not know is refused, and so is an event other than
# pull_request, merge_group and workflow_dispatch.
#
# Usage: echo "$NEEDS" | scripts/journeys-verdict.sh <event-name>
# Exits 0 accepted; 1 refused, with one line per refused job
# ("<job>: <result> is not accepted on <event>"); 2 on a usage error, input
# that is not one JSON object, or a job missing from or unknown to the input.
set -euo pipefail

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
    echo "usage: journeys-verdict.sh <event-name>   (stdin: toJSON(needs))" >&2
    exit 2
fi
event="$1"

if ! command -v jq >/dev/null 2>&1; then
    echo "journeys-verdict.sh: jq is required" >&2
    exit 2
fi

input="$(cat)"

# Shape: exactly one JSON object whose keys are the four needed jobs, each an
# object with a string result. A job outside the four is refused too, so a job
# added to needs cannot pass unchecked.
shape='
  length == 1
  and (.[0] | type == "object")
  and (.[0] | keys == ["changes", "integration", "journey", "tooling"])
  and ([.[0][] | type == "object" and (.result | type == "string")] | all)
'
if ! printf '%s' "$input" | jq -e -s "$shape" >/dev/null 2>&1; then
    echo "journeys-verdict.sh: stdin is not toJSON(needs) with exactly the jobs changes, tooling, integration and journey, each with a string result" >&2
    exit 2
fi

# The verdict. Values from the JSON and the event are data only: the event is
# passed with --arg, and a value that is not a plain word is printed quoted.
verdict='
  def show: if test("\\A[A-Za-z_]+\\z") then . else tojson end;
  (((.changes.outputs | objects | .docs_only) // null) == "true") as $docs
  | ($event == "pull_request" or $event == "merge_group" or $event == "workflow_dispatch") as $known
  | (if $known then empty else "event: \($event | show) is not accepted" end),
    ( ["changes", "tooling", "integration", "journey"][] as $job
      | .[$job].result as $r
      | select(
          ( $r == "success"
            or ($r == "skipped" and $job == "integration" and $docs)
            or ($r == "skipped" and $job == "journey" and ($event == "pull_request" or $docs))
          ) | not)
      | "\($job): \($r | show) is not accepted on \($event | show)" )
'
refused="$(printf '%s' "$input" | jq -r --arg event "$event" "$verdict")"

if [ -n "$refused" ]; then
    printf '%s\n' "$refused"
    exit 1
fi
