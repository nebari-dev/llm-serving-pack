#!/usr/bin/env bash
# Run the journey suite and its report with the spec's run-status rule (Q71).
#
#   run-suite.sh --tier integration|journey|release [--feature F4,F8]
#       [--strict-known-failures] [--pins PATH] [--report-out PATH] -- <pytest args>
#
# Runs from tests/journeys/ inside the suite environment (pytest and python on
# PATH, as `pixi run` gives them). pytest writes results/junit.xml; its exit
# code is captured, and the report always runs after it, whatever pytest
# returned. The final status is the report's exit code when pytest exited 0
# or 1, and pytest's own code otherwise (2 interrupted, 3 internal error,
# 4 usage error, 5 no tests collected), with the report still run for its
# output. --feature goes to both pytest and the report. The pins file is
# --pins, else $PINS_FILE, else versions.env at the repo root.
#
# --report-out PATH (else $REPORT_OUT, else none): the report is printed to
# stdout as always and the same text is also appended to PATH, never written
# over it (a CI step summary is shared by every step of a job). The status
# rule is unchanged, except that a PATH that cannot be written makes the run
# exit 2 after the report has printed.
#
# Diagnostics (Q105, Q106): results/diagnostics/ is removed before pytest
# starts, and collect-diagnostics.sh writes it after pytest and before the
# report, whatever pytest returned, with the kube context pytest was given:
# the --kube-context=CTX (or --kube-context CTX) among the pytest args. Its
# exit code is not used, so it never changes the run's status. With no
# --kube-context in the pytest args nothing is collected (no current context
# is ever used), and pytest itself fails the run for the missing option.
# Before collecting, the context goes through the suite's own guard,
# llm_journeys.target.require_local_kind_context (kind-* with a loopback API
# server and no proxy, Q47); a context it refuses, or a guard that cannot
# run, means nothing is collected and results/diagnostics/not-collected.txt
# says why. The run's status is unchanged either way.
#
# Release stages (R12-F3): with --release-stage=STAGE (or --release-stage
# STAGE) among the pytest args, the run's results go under results/STAGE/
# instead: results/STAGE/junit.xml, results/STAGE/run-info.json (written there
# by the suite's pytest_sessionfinish) and results/STAGE/diagnostics/.
# results/STAGE/ is removed before pytest starts and the other stage's
# directory is left alone, so the after stage keeps the before stage's
# evidence. The report of an after stage merges both JUnit files
# (--junit results/before/junit.xml --junit results/after/junit.xml, the
# before one only when it exists) with the after run's run-info.json, and its
# status follows the rule above (Q59, Q71). The report of a before stage reads
# its own file only, so F13 and F1 read "not run" there until the after stage;
# a before stage's status is therefore pytest's exit code, with the report
# still run and printed (user decision 2026-12-03).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "$here/../.." && pwd)"

usage() {
  echo "usage: $0 --tier integration|journey|release [--feature LIST] [--strict-known-failures] [--pins PATH] [--report-out PATH] -- <pytest args>" >&2
  exit 2
}

tier=""
feature=""
strict=0
pins="${PINS_FILE:-$repo_root/versions.env}"
report_out="${REPORT_OUT:-}"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tier) [ "$#" -ge 2 ] || usage; tier="$2"; shift 2 ;;
    --feature) [ "$#" -ge 2 ] || usage; feature="$2"; shift 2 ;;
    --strict-known-failures) strict=1; shift ;;
    --pins) [ "$#" -ge 2 ] || usage; pins="$2"; shift 2 ;;
    --report-out) [ "$#" -ge 2 ] || usage; report_out="$2"; shift 2 ;;
    --) shift; break ;;
    *) echo "run-suite.sh: unknown option $1" >&2; usage ;;
  esac
done
case "$tier" in
  integration | journey | release) ;;
  *) usage ;;
esac

kube_context=""
stage=""
prev=""
for arg in "$@"; do
  case "$arg" in
    --kube-context=*) kube_context="${arg#--kube-context=}" ;;
    --release-stage=*) stage="${arg#--release-stage=}" ;;
    *)
      [ "$prev" != "--kube-context" ] || kube_context="$arg"
      [ "$prev" != "--release-stage" ] || stage="$arg"
      ;;
  esac
  prev="$arg"
done
case "$stage" in
  "") out=results ;;
  before | after) out="results/$stage" ;;
  *) echo "run-suite.sh: --release-stage $stage: expected before or after" >&2; usage ;;
esac

cd "$here"
if [ -n "$stage" ]; then
  rm -rf "$out"
else
  rm -rf "$out/diagnostics"
fi
mkdir -p "$out"

pytest_args=("--junitxml=$out/junit.xml")
[ -z "$feature" ] || pytest_args+=("--feature=$feature")
pytest_code=0
pytest "${pytest_args[@]}" "$@" || pytest_code=$?

guard_py='import sys
from llm_journeys.target import UnsafeContext, require_local_kind_context
try:
    require_local_kind_context(sys.argv[1])
except UnsafeContext as error:
    sys.exit(str(error))'
if [ -n "$kube_context" ]; then
  guard_code=0
  guard_out="$(python -c "$guard_py" "$kube_context" 2>&1)" || guard_code=$?
  if [ "$guard_code" = 0 ]; then
    collect_code=0
    "$here/collect-diagnostics.sh" "$kube_context" "$out/diagnostics" || collect_code=$?
    [ "$collect_code" = 0 ] ||
      echo "run-suite.sh: collect-diagnostics.sh exited $collect_code; see $out/diagnostics/index.txt (the run's status is unchanged)" >&2
  else
    mkdir -p "$out/diagnostics"
    {
      echo "diagnostics not collected: the suite's context guard did not accept kube context $kube_context (exit $guard_code):"
      printf '%s\n' "$guard_out"
    } >"$out/diagnostics/not-collected.txt"
    echo "run-suite.sh: diagnostics not collected for kube context $kube_context: $(printf '%s\n' "$guard_out" | tail -n 1)" >&2
  fi
else
  echo "run-suite.sh: no --kube-context in the pytest args; diagnostics not collected" >&2
fi

report_args=()
# The after stage's verdict needs the before stage's results too (Q59).
[ "$stage" != after ] || [ ! -f results/before/junit.xml ] || report_args+=(--junit results/before/junit.xml)
report_args+=(
  --junit "$out/junit.xml"
  --features features.toml
  --pins "$pins"
  --run-info "$out/run-info.json"
  --tier "$tier"
)
[ -z "$feature" ] || report_args+=(--feature "$feature")
[ "$strict" = 0 ] || report_args+=(--strict-known-failures)
report_code=0
report_write_failed=0
if [ -n "$report_out" ]; then
  report_tmp="$(mktemp)"
  python -m llm_journeys.report "${report_args[@]}" >"$report_tmp" || report_code=$?
  cat "$report_tmp"
  { cat "$report_tmp" >>"$report_out"; } 2>/dev/null || report_write_failed=1
  rm -f "$report_tmp"
  [ "$report_write_failed" = 0 ] || echo "run-suite.sh: cannot write the report to $report_out" >&2
else
  python -m llm_journeys.report "${report_args[@]}" || report_code=$?
fi

if [ "$stage" = before ]; then
  [ "$report_code" = 0 ] ||
    echo "run-suite.sh: before stage: the run's status is pytest's ($pytest_code); the report (exit $report_code) cannot pass F13 or F1 without the after stage" >&2
  status="$pytest_code"
else
  case "$pytest_code" in
    0 | 1) status="$report_code" ;;
    *)
      echo "run-suite.sh: pytest exited $pytest_code; that is the run's status (report exited $report_code)" >&2
      status="$pytest_code"
      ;;
  esac
fi
[ "$report_write_failed" = 0 ] || exit 2
exit "$status"
