#!/usr/bin/env bash
# Tests for scripts/journeys-verdict.sh (spec "Aggregator verdict" and the
# "What the verdict job accepts" table): exit 0 only when every needed job's
# result is accepted for the event, 1 with one line per refused job, 2 for a
# usage error, input that is not JSON, or an expected job missing. It fails
# closed on results and events it does not know.
#
#   bash scripts/tests/test-journeys-verdict.sh
#
# Hand-written needs JSON only; no network.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/../journeys-verdict.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }

# needs CHANGES TOOLING INTEGRATION JOURNEY DOCS_ONLY: a toJSON(needs) document.
# DOCS_ONLY "-" leaves out changes.outputs entirely.
needs() {
    local outputs
    if [ "$5" = "-" ]; then
        outputs=""
    else
        outputs=", \"outputs\": {\"docs_only\": \"$5\"}"
    fi
    printf '{"changes": {"result": "%s"%s}, "tooling": {"result": "%s", "outputs": {}}, "integration": {"result": "%s", "outputs": {}}, "journey": {"result": "%s", "outputs": {}}}\n' \
        "$1" "$outputs" "$2" "$3" "$4"
}

# check NAME WANT_EXIT WANT_LINES STDIN [ARGS...]: WANT_LINES is the exact
# stdout, lines joined by "|" ("" for none).
check() {
    local name="$1" want_rc="$2" want_lines="$3" input="$4"; shift 4
    local out rc got
    out="$(printf '%s' "$input" | bash "$script" "$@" 2>"$work/err")"; rc=$?
    got="$(printf '%s' "$out" | paste -sd'|' -)"
    if [ "$rc" = "$want_rc" ] && [ "$got" = "$want_lines" ]; then
        pass "$name"
    else
        fail "$name"
        echo "     got rc=[$rc] out=[$got] err=[$(cat "$work/err")]; want rc=[$want_rc] out=[$want_lines]" >&2
    fi
}

# row NAME EVENT CHANGES TOOLING INTEGRATION JOURNEY DOCS_ONLY WANT_EXIT WANT_LINES
row() { check "$1" "$8" "$9" "$(needs "$3" "$4" "$5" "$6" "$7")" "$2"; }

# The accepted-results table, for each of the three events.
for ev in pull_request merge_group workflow_dispatch; do
    row "$ev all-success"            "$ev" success success success success false 0 ""
    row "$ev all-success docs"       "$ev" success success success success true  0 ""
    row "$ev docs-only skips"        "$ev" success success skipped skipped true  0 ""
    row "$ev changes failure"        "$ev" failure success success success false 1 "changes: failure is not accepted on $ev"
    row "$ev changes skipped"        "$ev" skipped success success success false 1 "changes: skipped is not accepted on $ev"
    row "$ev changes skipped docs"   "$ev" skipped success success success true  1 "changes: skipped is not accepted on $ev"
    row "$ev tooling failure"        "$ev" success failure success success false 1 "tooling: failure is not accepted on $ev"
    row "$ev tooling skipped docs"   "$ev" success skipped skipped skipped true  1 "tooling: skipped is not accepted on $ev"
    row "$ev integration failure"    "$ev" success success failure success false 1 "integration: failure is not accepted on $ev"
    row "$ev integration skip"       "$ev" success success skipped success false 1 "integration: skipped is not accepted on $ev"
    row "$ev integration fail docs"  "$ev" success success failure skipped true  1 "integration: failure is not accepted on $ev"
    row "$ev journey failure"        "$ev" success success success failure false 1 "journey: failure is not accepted on $ev"
    row "$ev journey failure docs"   "$ev" success success skipped failure true  1 "journey: failure is not accepted on $ev"
    row "$ev journey cancelled"      "$ev" success success success cancelled false 1 "journey: cancelled is not accepted on $ev"
done
# journey skipped without docs_only: accepted only on pull_request.
row pr-green                     pull_request      success success success skipped false 0 ""
row queue-journey-skipped        merge_group       success success success skipped false 1 "journey: skipped is not accepted on merge_group"
row dispatch-journey-skipped     workflow_dispatch success success success skipped false 1 "journey: skipped is not accepted on workflow_dispatch"

row docs-only-pr                 pull_request success success skipped skipped true  0 ""
row docs-only-queue              merge_group  success success skipped skipped true  0 ""
row integration-skipped-not-docs pull_request success success skipped skipped false 1 "integration: skipped is not accepted on pull_request"

# changes failed: no outputs at all, and an empty outputs object. Never exit 2.
row changes-failed               merge_group  failure success skipped skipped - 1 \
    "changes: failure is not accepted on merge_group|integration: skipped is not accepted on merge_group|journey: skipped is not accepted on merge_group"
row changes-failed-pr            pull_request failure success skipped skipped - 1 \
    "changes: failure is not accepted on pull_request|integration: skipped is not accepted on pull_request"
check changes-failed-empty-outputs 1 \
    "changes: failure is not accepted on pull_request|integration: skipped is not accepted on pull_request" \
    '{"changes": {"result": "failure", "outputs": {}}, "tooling": {"result": "success"}, "integration": {"result": "skipped"}, "journey": {"result": "skipped"}}' \
    pull_request

# docs_only must be the string "true"; anything else is not docs-only.
row docs-only-not-true           merge_group success success skipped skipped TRUE 1 \
    "integration: skipped is not accepted on merge_group|journey: skipped is not accepted on merge_group"
check docs-only-boolean 1 "integration: skipped is not accepted on pull_request" \
    '{"changes": {"result": "success", "outputs": {"docs_only": true}}, "tooling": {"result": "success"}, "integration": {"result": "skipped"}, "journey": {"result": "skipped"}}' \
    pull_request

row cancelled                    pull_request success cancelled success skipped false 1 "tooling: cancelled is not accepted on pull_request"
row unknown-result               pull_request success neutral   success skipped false 1 "tooling: neutral is not accepted on pull_request"
row several-refused              merge_group  failure cancelled failure failure false 1 \
    "changes: failure is not accepted on merge_group|tooling: cancelled is not accepted on merge_group|integration: failure is not accepted on merge_group|journey: failure is not accepted on merge_group"

# Unknown events are refused, even with every job green.
row unknown-event                push success success success skipped false 1 \
    "event: push is not accepted|journey: skipped is not accepted on push"
row unknown-event-all-success    push success success success success false 1 "event: push is not accepted"
row unknown-event-docs           push success success skipped skipped true  1 "event: push is not accepted"

# A result that is not a plain word is quoted, so it cannot forge a line.
check result-with-newline 1 'tooling: "neutral\njourney: success" is not accepted on pull_request' \
    '{"changes": {"result": "success"}, "tooling": {"result": "neutral\njourney: success"}, "integration": {"result": "success"}, "journey": {"result": "success"}}' \
    pull_request

# A trailing newline is quoted too: still exactly one line for that job.
check result-trailing-newline 1 'tooling: "neutral\n" is not accepted on pull_request' \
    '{"changes": {"result": "success"}, "tooling": {"result": "neutral\n"}, "integration": {"result": "success"}, "journey": {"result": "success"}}' \
    pull_request
check event-trailing-newline 1 'event: "pull_request\n" is not accepted' \
    "$(needs success success success success false)" $'pull_request\n'

# A value from the JSON never runs as a command.
marker="$work/injected"
check result-injection 1 "tooling: \"\$(touch $marker)\" is not accepted on pull_request" \
    "{\"changes\": {\"result\": \"success\"}, \"tooling\": {\"result\": \"\$(touch $marker)\"}, \"integration\": {\"result\": \"success\"}, \"journey\": {\"result\": \"success\"}}" \
    pull_request
if [ -e "$marker" ]; then fail "result-injection: command ran"; else pass "result-injection: marker never created"; fi

# Bad input: exit 2.
check missing-job 2 "" \
    '{"changes": {"result": "success", "outputs": {"docs_only": "false"}}, "integration": {"result": "success"}, "journey": {"result": "success"}}' \
    pull_request
check missing-result 2 "" \
    '{"changes": {"result": "success"}, "tooling": {}, "integration": {"result": "success"}, "journey": {"result": "success"}}' \
    pull_request
check result-not-string 2 "" \
    '{"changes": {"result": "success"}, "tooling": {"result": null}, "integration": {"result": "success"}, "journey": {"result": "success"}}' \
    pull_request
check job-not-object 2 "" \
    '{"changes": {"result": "success"}, "tooling": "success", "integration": {"result": "success"}, "journey": {"result": "success"}}' \
    pull_request
check unexpected-job 2 "" \
    '{"changes": {"result": "success"}, "tooling": {"result": "success"}, "integration": {"result": "success"}, "journey": {"result": "success"}, "lint": {"result": "failure"}}' \
    pull_request
check bad-json 2 "" '{"changes": ' pull_request
check empty-input 2 "" '' pull_request
check not-an-object 2 "" '["changes"]' pull_request
check two-documents 2 "" "$(needs success success success success false)$(needs success success success success false)" pull_request
check no-argument 2 "" "$(needs success success success success false)"
check two-arguments 2 "" "$(needs success success success success false)" pull_request merge_group
check empty-argument 2 "" "$(needs success success success success false)" ""

echo
if [ "$fails" -ne 0 ]; then echo "$fails failure(s)" >&2; exit 1; fi
echo "all passed"
