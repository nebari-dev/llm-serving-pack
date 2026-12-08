#!/usr/bin/env bash
# Tests for tests/journeys/run-suite.sh's run-status rule (Q71), with stub
# pytest and python commands on PATH. Needs no cluster and no pixi.
#
#   bash tests/journeys/tests_lib/run-suite.test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
real_suite_dir="$(cd "$here/.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Every case runs a copy of the suite directory's two scripts: run-suite.sh
# does `cd` to its own directory and `rm -rf results/diagnostics`, so running
# the real one would delete a developer's results/diagnostics/.
copy="$work/copy/tests/journeys"
mkdir -p "$copy"
cp "$real_suite_dir/run-suite.sh" "$real_suite_dir/collect-diagnostics.sh" "$copy/"
suite="$copy/run-suite.sh"

stubs="$work/bin"
mkdir -p "$stubs"

# pytest: records its arguments, exits with $STUB_PYTEST_CODE.
cat >"$stubs/pytest" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >"$STUB_LOG/pytest.args"
exit "$STUB_PYTEST_CODE"
EOF

# python: only `python -m llm_journeys.report ...` is expected. Records that it
# ran and its arguments, exits with $STUB_REPORT_CODE.
cat >"$stubs/python" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" != "-m" ] || [ "${2:-}" != "llm_journeys.report" ]; then
  echo "unexpected python call: $*" >&2
  exit 99
fi
shift 2
printf '%s\n' "$*" >"$STUB_LOG/report.args"
exit "$STUB_REPORT_CODE"
EOF
chmod +x "$stubs/pytest" "$stubs/python"

failures=0

fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# check PYTEST_CODE REPORT_CODE EXPECTED
check() {
  local pytest_code="$1" report_code="$2" expected="$3" log code
  log="$work/log-$pytest_code-$report_code"
  mkdir -p "$log"
  code=0
  PATH="$stubs:$PATH" STUB_LOG="$log" STUB_PYTEST_CODE="$pytest_code" STUB_REPORT_CODE="$report_code" \
    PINS_FILE="$work/no-such-versions.env" \
    "$suite" --tier integration --feature F4 --strict-known-failures -- journeys --target=kind-dev \
    >"$log/out" 2>&1 || code=$?

  if [ "$code" != "$expected" ]; then
    fail "(pytest $pytest_code, report $report_code): exit $code, want $expected"
    sed 's/^/    /' "$log/out" >&2
  fi
  if [ ! -f "$log/report.args" ]; then
    fail "(pytest $pytest_code, report $report_code): the report did not run"
    return
  fi
  local pytest_args report_args
  pytest_args="$(cat "$log/pytest.args")"
  report_args="$(cat "$log/report.args")"
  case "$pytest_args" in
    *"--junitxml=results/junit.xml"*"--feature=F4"*"journeys --target=kind-dev"*) ;;
    *) fail "(pytest $pytest_code, report $report_code): pytest args: $pytest_args" ;;
  esac
  case "$report_args" in
    *"--junit results/junit.xml"*"--tier integration"*"--feature F4"*"--strict-known-failures"*) ;;
    *) fail "(pytest $pytest_code, report $report_code): report args: $report_args" ;;
  esac
  case "$report_args" in
    *"--pins $work/no-such-versions.env"*) ;;
    *) fail "(pytest $pytest_code, report $report_code): report not given PINS_FILE: $report_args" ;;
  esac
}

# (pytest, report) -> final status, per the spec's Run status (Q71).
check 0 0 0
check 1 0 0
check 1 1 1
check 2 0 2
check 5 0 5

# Usage errors of run-suite.sh itself exit 2 and run nothing.
usage_log="$work/usage"
mkdir -p "$usage_log"
code=0
PATH="$stubs:$PATH" STUB_LOG="$usage_log" STUB_PYTEST_CODE=0 STUB_REPORT_CODE=0 \
  "$suite" -- journeys >/dev/null 2>&1 || code=$?
[ "$code" = 2 ] || fail "missing --tier: exit $code, want 2"
[ ! -f "$usage_log/pytest.args" ] || fail "missing --tier: pytest ran"

# --- The diagnostics collector (Q105, Q106). These run the same copy of the
# suite directory's two scripts ($copy, made above), so results/diagnostics/ is
# the copy's and never the real suite's. The stubs append their name to
# $STUB_LOG/order, so the order of pytest, the collector's kubectl calls and
# the report can be read back.

order_stubs="$work/order-bin"
mkdir -p "$order_stubs"
# pytest: notes whether an earlier run's diagnostics directory is still there.
cat >"$order_stubs/pytest" <<'EOF'
#!/usr/bin/env bash
echo pytest >>"$STUB_LOG/order"
[ ! -e results/diagnostics ] || echo "stale diagnostics present at pytest start" >>"$STUB_LOG/order"
exit "$STUB_PYTEST_CODE"
EOF
# python: `python -c <guard> <context>` is the context guard: records the
# context and accepts it, or refuses it with $STUB_GUARD_REFUSE=1 (the real
# guard is tested in tests_lib/test_run_suite_guard.py). Any other call is the
# report.
cat >"$order_stubs/python" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" = "-c" ]; then
  echo guard >>"$STUB_LOG/order"
  printf '%s\n' "${3:-}" >>"$STUB_LOG/guard.args"
  if [ "${STUB_GUARD_REFUSE:-0}" = 1 ]; then
    echo "refusing kube context '${3:-}': stub refusal" >&2
    exit 1
  fi
  exit 0
fi
echo report >>"$STUB_LOG/order"
exit "$STUB_REPORT_CODE"
EOF
# kubectl: records its arguments; with $STUB_KUBECTL_FAIL=1 every call fails,
# so the collector exits non-zero.
cat >"$order_stubs/kubectl" <<'EOF'
#!/usr/bin/env bash
echo kubectl >>"$STUB_LOG/order"
printf '%s\n' "$*" >>"$STUB_LOG/kubectl.args"
if [ "${STUB_KUBECTL_FAIL:-0}" = 1 ]; then
  echo "Unable to connect to the server" >&2
  exit 1
fi
EOF
chmod +x "$order_stubs/pytest" "$order_stubs/python" "$order_stubs/kubectl"

# collect PYTEST_CODE REPORT_CODE KUBECTL_FAIL EXPECTED [CONTEXT_ARGS...]
collect() {
  local pytest_code="$1" report_code="$2" kubectl_fail="$3" expected="$4" log code name
  shift 4
  name="collect-$pytest_code-$report_code-$kubectl_fail"
  log="$work/$name"
  mkdir -p "$log" "$copy/results/diagnostics"
  echo "from an earlier run" >"$copy/results/diagnostics/stale.txt"
  code=0
  PATH="$order_stubs:$PATH" STUB_LOG="$log" STUB_PYTEST_CODE="$pytest_code" STUB_REPORT_CODE="$report_code" \
    STUB_KUBECTL_FAIL="$kubectl_fail" COLLECT_DIAGNOSTICS_TIMEOUT=5 PINS_FILE="$work/no-such-versions.env" \
    "$copy/run-suite.sh" --tier integration -- journeys --target=kind-dev "$@" >"$log/out" 2>&1 || code=$?

  if [ "$code" != "$expected" ]; then
    fail "$name: exit $code, want $expected"
    sed 's/^/    /' "$log/out" >&2
  fi
  # pytest, the context guard, then the collector (at least one kubectl
  # call), then the report.
  local seq
  seq="$(uniq <"$log/order" | tr '\n' ' ')"
  [ "$seq" = "pytest guard kubectl report " ] || fail "$name: order is '$seq', want 'pytest guard kubectl report '"
  [ "$(cat "$log/guard.args" 2>/dev/null)" = kind-diag ] || fail "$name: the guard was not given the run's context"
  if grep -qv -- "--context kind-diag" "$log/kubectl.args" 2>/dev/null; then
    fail "$name: a kubectl call does not name the run's context"
  fi
  [ ! -e "$copy/results/diagnostics/stale.txt" ] || fail "$name: an earlier run's diagnostics survived the run"
}

# pytest exits 1, 2 and 5: the collector still runs, after pytest and before
# the report, and the run's status is the one Q71 defines, whether the
# collector exits 0 or not.
for kubectl_fail in 0 1; do
  collect 1 0 "$kubectl_fail" 0 --kube-context=kind-diag
  collect 1 1 "$kubectl_fail" 1 --kube-context=kind-diag
  collect 2 0 "$kubectl_fail" 2 --kube-context=kind-diag
  collect 5 0 "$kubectl_fail" 5 --kube-context=kind-diag
done
[ -f "$copy/results/diagnostics/events.txt" ] || fail "collect: the collector wrote nothing to results/diagnostics/"
# The context is read from the pytest args in either spelling.
collect 0 0 0 0 --kube-context kind-diag

# refused PYTEST_CODE REPORT_CODE EXPECTED: the guard refuses the context the
# pytest args name: no kubectl call is made, a note names the context, the
# report still runs, and the run's status is the one Q71 defines.
refused() {
  local pytest_code="$1" report_code="$2" expected="$3" log code name seq
  name="refused-$pytest_code-$report_code"
  log="$work/$name"
  mkdir -p "$log"
  code=0
  PATH="$order_stubs:$PATH" STUB_LOG="$log" STUB_PYTEST_CODE="$pytest_code" STUB_REPORT_CODE="$report_code" \
    STUB_GUARD_REFUSE=1 COLLECT_DIAGNOSTICS_TIMEOUT=5 PINS_FILE="$work/no-such-versions.env" \
    "$copy/run-suite.sh" --tier integration -- journeys --target=kind-dev --kube-context=prod-eks >"$log/out" 2>&1 || code=$?
  [ "$code" = "$expected" ] || fail "$name: exit $code, want $expected"
  seq="$(uniq <"$log/order" | tr '\n' ' ')"
  [ "$seq" = "pytest guard report " ] || fail "$name: order is '$seq', want 'pytest guard report '"
  [ ! -e "$log/kubectl.args" ] || fail "$name: kubectl was called for a refused context: $(cat "$log/kubectl.args")"
  grep -q "prod-eks" "$copy/results/diagnostics/not-collected.txt" 2>/dev/null ||
    fail "$name: results/diagnostics/not-collected.txt does not name the refused context"
  grep -q "diagnostics not collected for kube context prod-eks" "$log/out" ||
    fail "$name: no note naming the refused context in the output"
}
refused 1 0 0
refused 1 1 1
refused 2 0 2
refused 5 0 5

# --- Release stages (R12-F3): a --release-stage run keeps its JUnit file,
# run-info.json and diagnostics under results/<stage>/, so the after stage
# leaves the before stage's in place; the after stage's report merges both
# JUnit files (--junit results/before/junit.xml --junit results/after/junit.xml)
# with the after run's run-info.json.

stage_stubs="$work/stage-bin"
mkdir -p "$stage_stubs"
# pytest: writes its JUnit file where --junitxml says and, as the suite's
# pytest_sessionfinish does on a --release-stage run, results/<stage>/run-info.json.
cat >"$stage_stubs/pytest" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >"$STUB_LOG/pytest.args"
junit="" stage="" prev=""
for arg in "$@"; do
  case "$arg" in
    --junitxml=*) junit="${arg#--junitxml=}" ;;
    --release-stage=*) stage="${arg#--release-stage=}" ;;
    *) [ "$prev" != "--release-stage" ] || stage="$arg" ;;
  esac
  prev="$arg"
done
[ -z "$junit" ] || { mkdir -p "$(dirname "$junit")"; echo "<testsuites/>" >"$junit"; }
[ -z "$stage" ] || { mkdir -p "results/$stage"; echo "{\"target\": \"nebari\", \"stage\": \"$stage\"}" >"results/$stage/run-info.json"; }
echo pytest >>"$STUB_LOG/order"
exit "${STUB_PYTEST_CODE:-0}"
EOF
# python: the context guard accepts; the report records its arguments and
# exits $STUB_REPORT_CODE (default 0).
cat >"$stage_stubs/python" <<'EOF'
#!/usr/bin/env bash
[ "${1:-}" != "-c" ] || exit 0
shift 2
printf '%s\n' "$*" >"$STUB_LOG/report.args"
echo report >>"$STUB_LOG/order"
exit "${STUB_REPORT_CODE:-0}"
EOF
cat >"$stage_stubs/kubectl" <<'EOF'
#!/usr/bin/env bash
echo kubectl >>"$STUB_LOG/order"
exit 0
EOF
chmod +x "$stage_stubs/pytest" "$stage_stubs/python" "$stage_stubs/kubectl"

# stage NAME STAGE-ARGS...: one release-stage run in the copy; it must exit
# $WANT (default 0). STUB_PYTEST_CODE and STUB_REPORT_CODE pass through.
stage() {
  local name="$1" log code
  shift
  log="$work/$name"
  mkdir -p "$log"
  code=0
  PATH="$stage_stubs:$PATH" STUB_LOG="$log" COLLECT_DIAGNOSTICS_TIMEOUT=5 PINS_FILE="$work/no-such-versions.env" \
    "$copy/run-suite.sh" --tier release -- journeys --target=nebari --kube-context=kind-diag "$@" \
    >"$log/out" 2>&1 || code=$?
  [ "$code" = "${WANT:-0}" ] || { fail "$name: exit $code, want ${WANT:-0}"; sed 's/^/    /' "$log/out" >&2; }
}
results="$copy/results"
rm -rf "$results"
mkdir -p "$results/before" "$results/after"
echo "from an earlier before run" >"$results/before/stale.txt"
echo "from an earlier after run" >"$results/after/kept.txt"

stage stage-before --release-stage=before --state "$work/f13-state.json"
for f in junit.xml run-info.json diagnostics/events.txt; do
  [ -e "$results/before/$f" ] || fail "stage-before: results/before/$f missing"
done
[ ! -e "$results/before/stale.txt" ] || fail "stage-before: an earlier before run's file survived"
[ -e "$results/after/kept.txt" ] || fail "stage-before: the after stage's directory was touched"
[ ! -e "$results/junit.xml" ] || fail "stage-before: wrote results/junit.xml"
[ ! -e "$results/diagnostics" ] || fail "stage-before: wrote results/diagnostics/"
case "$(cat "$work/stage-before/pytest.args")" in
  *"--junitxml=results/before/junit.xml"*) ;;
  *) fail "stage-before: pytest args: $(cat "$work/stage-before/pytest.args")" ;;
esac
case "$(cat "$work/stage-before/report.args")" in
  "--junit results/before/junit.xml --features features.toml"*"--run-info results/before/run-info.json --tier release"*) ;;
  *) fail "stage-before: report args: $(cat "$work/stage-before/report.args")" ;;
esac

# The after stage, the stage named the other way (--release-stage after).
stage stage-after --release-stage after --state "$work/f13-state.json"
for s in before after; do
  for f in junit.xml run-info.json diagnostics/events.txt; do
    [ -e "$results/$s/$f" ] || fail "stage-after: results/$s/$f missing"
  done
done
[ "$(jq -r .stage "$results/before/run-info.json" 2>/dev/null)" = before ] ||
  fail "stage-after: results/before/run-info.json is not the before run's"
[ ! -e "$results/after/kept.txt" ] || fail "stage-after: an earlier after run's file survived"
case "$(cat "$work/stage-after/pytest.args")" in
  *"--junitxml=results/after/junit.xml"*) ;;
  *) fail "stage-after: pytest args: $(cat "$work/stage-after/pytest.args")" ;;
esac
case "$(cat "$work/stage-after/report.args")" in
  "--junit results/before/junit.xml --junit results/after/junit.xml --features features.toml"*"--run-info results/after/run-info.json --tier release"*) ;;
  *) fail "stage-after: report args: $(cat "$work/stage-after/report.args")" ;;
esac

# Run status of a stage (user decision 2026-12-03): a before stage's status is
# pytest's exit code, since its report cannot pass F13 or F1 (no after
# result); the report and the collector still run, in the Q71 order. The
# after stage keeps Q71: the merged report's code for pytest 0 or 1.
order_of() { uniq <"$work/$1/order" | tr '\n' ' '; }
WANT=0 STUB_PYTEST_CODE=0 STUB_REPORT_CODE=1 stage status-before-0 --release-stage=before --state "$work/f13-state.json"
[ "$(order_of status-before-0)" = "pytest kubectl report " ] ||
  fail "status-before-0: order is '$(order_of status-before-0)', want 'pytest kubectl report '"
grep -q "before stage" "$work/status-before-0/out" ||
  fail "status-before-0: no note that the before stage's status is pytest's"
WANT=1 STUB_PYTEST_CODE=1 STUB_REPORT_CODE=0 stage status-before-1 --release-stage before --state "$work/f13-state.json"
[ -f "$work/status-before-1/report.args" ] || fail "status-before-1: the report did not run"
WANT=2 STUB_PYTEST_CODE=2 STUB_REPORT_CODE=0 stage status-before-2 --release-stage=before --state "$work/f13-state.json"
WANT=1 STUB_PYTEST_CODE=0 STUB_REPORT_CODE=1 stage status-after-report-1 --release-stage=after --state "$work/f13-state.json"
WANT=0 STUB_PYTEST_CODE=1 STUB_REPORT_CODE=0 stage status-after-pytest-1 --release-stage=after --state "$work/f13-state.json"

# An after stage with no before JUnit file: the report gets the after file
# only (and reports F13 without its before stage).
rm -rf "$results/before"
stage stage-after-alone --release-stage=after --state "$work/f13-state.json"
case "$(cat "$work/stage-after-alone/report.args")" in
  "--junit results/after/junit.xml --features features.toml"*) ;;
  *) fail "stage-after-alone: report args: $(cat "$work/stage-after-alone/report.args")" ;;
esac

# --- --report-out PATH (else $REPORT_OUT): the report still goes to stdout and
# the same text is appended to PATH, never written over it (the step summary
# is shared by every step of a job). The status rule is unchanged; a PATH that
# cannot be written fails the run with exit 2 after the report has printed.

ro_stubs="$work/report-out-bin"
mkdir -p "$ro_stubs"
cat >"$ro_stubs/pytest" <<'EOF2'
#!/usr/bin/env bash
exit "${STUB_PYTEST_CODE:-0}"
EOF2
cat >"$ro_stubs/python" <<'EOF2'
#!/usr/bin/env bash
[ "${1:-}" != "-c" ] || exit 0
printf 'REPORT LINE 1\nREPORT LINE 2\n'
exit "${STUB_REPORT_CODE:-0}"
EOF2
chmod +x "$ro_stubs/pytest" "$ro_stubs/python"

# report_out NAME [ENV...] -- [SUITE-ARGS...]: one run with the stubs above in
# a fresh directory $work/NAME; the exit code is left in $ro_code and stdout
# in $work/NAME/out, stderr in $work/NAME/err.
report_out() {
  local name="$1"
  shift
  local envs=()
  while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do envs+=("$1"); shift; done
  shift
  mkdir -p "$work/$name"
  ro_code=0
  env "${envs[@]}" PATH="$ro_stubs:$PATH" PINS_FILE="$work/no-such-versions.env" \
    "$suite" --tier integration "$@" -- journeys >"$work/$name/out" 2>"$work/$name/err" || ro_code=$?
}
want_report="$(printf 'REPORT LINE 1\nREPORT LINE 2\n')"
want_summary="$(printf 'prior\nREPORT LINE 1\nREPORT LINE 2\n')"

# report-out-none: neither flag nor variable: nothing written, stdout as today.
mkdir -p "$work/report-out-none"
printf 'prior\n' >"$work/report-out-none/summary.md"
report_out report-out-none STUB_REPORT_CODE=0 --
[ "$ro_code" = 0 ] || fail "report-out-none: exit $ro_code, want 0"
[ "$(cat "$work/report-out-none/out")" = "$want_report" ] || fail "report-out-none: stdout is not the report"
[ "$(cat "$work/report-out-none/summary.md")" = prior ] || fail "report-out-none: a file was changed"
[ "$(find "$work/report-out-none" -type f | wc -l | tr -d ' ')" = 3 ] || fail "report-out-none: an extra file was written"

# report-out-flag: appended after the prior content, stdout unchanged, same
# exit code as without the option.
mkdir -p "$work/report-out-flag"
printf 'prior\n' >"$work/report-out-flag/summary.md"
report_out report-out-flag STUB_REPORT_CODE=0 -- --report-out "$work/report-out-flag/summary.md"
[ "$ro_code" = 0 ] || fail "report-out-flag: exit $ro_code, want 0"
[ "$(cat "$work/report-out-flag/out")" = "$want_report" ] || fail "report-out-flag: stdout is not the report"
[ "$(cat "$work/report-out-flag/summary.md")" = "$want_summary" ] || fail "report-out-flag: the file is not prior + report"

# report-out-env: $REPORT_OUT alone does the same; the flag wins when both are
# given.
mkdir -p "$work/report-out-env"
printf 'prior\n' >"$work/report-out-env/summary.md"
report_out report-out-env STUB_REPORT_CODE=0 "REPORT_OUT=$work/report-out-env/summary.md" --
[ "$ro_code" = 0 ] || fail "report-out-env: exit $ro_code, want 0"
[ "$(cat "$work/report-out-env/out")" = "$want_report" ] || fail "report-out-env: stdout is not the report"
[ "$(cat "$work/report-out-env/summary.md")" = "$want_summary" ] || fail "report-out-env: the file is not prior + report"
printf 'prior\n' >"$work/report-out-env/flag.md"
printf 'prior\n' >"$work/report-out-env/summary.md"
report_out report-out-env STUB_REPORT_CODE=0 "REPORT_OUT=$work/report-out-env/summary.md" -- --report-out "$work/report-out-env/flag.md"
[ "$(cat "$work/report-out-env/flag.md")" = "$want_summary" ] || fail "report-out-env: the flag's file did not get the report"
[ "$(cat "$work/report-out-env/summary.md")" = prior ] || fail "report-out-env: the variable's file was written though the flag was given"

# report-out-unwritable: the report still prints; the run exits 2 with a note.
report_out report-out-unwritable STUB_REPORT_CODE=0 -- --report-out "$work/report-out-unwritable/missing-dir/summary.md"
[ "$ro_code" = 2 ] || fail "report-out-unwritable: exit $ro_code, want 2"
[ "$(cat "$work/report-out-unwritable/out")" = "$want_report" ] || fail "report-out-unwritable: the report did not print"
grep -q "run-suite.sh: cannot write the report to $work/report-out-unwritable/missing-dir/summary.md" "$work/report-out-unwritable/err" ||
  fail "report-out-unwritable: no note on stderr"

# report-out-status: a failed feature (report exit 1) stays status 1.
mkdir -p "$work/report-out-status"
report_out report-out-status STUB_REPORT_CODE=1 -- --report-out "$work/report-out-status/summary.md"
[ "$ro_code" = 1 ] || fail "report-out-status: exit $ro_code, want 1"
[ "$(cat "$work/report-out-status/summary.md")" = "$want_report" ] || fail "report-out-status: the report was not appended"

# A --report-out with no value is a usage error.
report_out report-out-novalue STUB_REPORT_CODE=0 -- --report-out
[ "$ro_code" = 2 ] || fail "report-out-novalue: exit $ro_code, want 2"

if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "run-suite.test.sh: all passed"
