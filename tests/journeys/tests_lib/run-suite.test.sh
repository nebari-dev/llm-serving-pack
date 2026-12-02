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

if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "run-suite.test.sh: all passed"
