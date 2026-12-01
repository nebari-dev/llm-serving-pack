#!/usr/bin/env bash
# Run the journey suite and its report with the spec's run-status rule (Q71).
#
#   run-suite.sh --tier integration|journey|release [--feature F4,F8]
#       [--strict-known-failures] [--pins PATH] -- <pytest args>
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
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "$here/../.." && pwd)"

usage() {
  echo "usage: $0 --tier integration|journey|release [--feature LIST] [--strict-known-failures] [--pins PATH] -- <pytest args>" >&2
  exit 2
}

tier=""
feature=""
strict=0
pins="${PINS_FILE:-$repo_root/versions.env}"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tier) [ "$#" -ge 2 ] || usage; tier="$2"; shift 2 ;;
    --feature) [ "$#" -ge 2 ] || usage; feature="$2"; shift 2 ;;
    --strict-known-failures) strict=1; shift ;;
    --pins) [ "$#" -ge 2 ] || usage; pins="$2"; shift 2 ;;
    --) shift; break ;;
    *) echo "run-suite.sh: unknown option $1" >&2; usage ;;
  esac
done
case "$tier" in
  integration | journey | release) ;;
  *) usage ;;
esac

kube_context=""
prev=""
for arg in "$@"; do
  case "$arg" in
    --kube-context=*) kube_context="${arg#--kube-context=}" ;;
    *) [ "$prev" != "--kube-context" ] || kube_context="$arg" ;;
  esac
  prev="$arg"
done

cd "$here"
rm -rf results/diagnostics
mkdir -p results

pytest_args=(--junitxml=results/junit.xml)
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
    "$here/collect-diagnostics.sh" "$kube_context" results/diagnostics || collect_code=$?
    [ "$collect_code" = 0 ] ||
      echo "run-suite.sh: collect-diagnostics.sh exited $collect_code; see results/diagnostics/index.txt (the run's status is unchanged)" >&2
  else
    mkdir -p results/diagnostics
    {
      echo "diagnostics not collected: the suite's context guard did not accept kube context $kube_context (exit $guard_code):"
      printf '%s\n' "$guard_out"
    } >results/diagnostics/not-collected.txt
    echo "run-suite.sh: diagnostics not collected for kube context $kube_context: $(printf '%s\n' "$guard_out" | tail -n 1)" >&2
  fi
else
  echo "run-suite.sh: no --kube-context in the pytest args; diagnostics not collected" >&2
fi

report_args=(
  --junit results/junit.xml
  --features features.toml
  --pins "$pins"
  --run-info results/run-info.json
  --tier "$tier"
)
[ -z "$feature" ] || report_args+=(--feature "$feature")
[ "$strict" = 0 ] || report_args+=(--strict-known-failures)
report_code=0
python -m llm_journeys.report "${report_args[@]}" || report_code=$?

case "$pytest_code" in
  0 | 1) exit "$report_code" ;;
  *)
    echo "run-suite.sh: pytest exited $pytest_code; that is the run's status (report exited $report_code)" >&2
    exit "$pytest_code"
    ;;
esac
