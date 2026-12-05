#!/usr/bin/env bash
# Tests for the dev targets that run the journey suite: `test-auth`,
# `test-model-scope`, `usage-e2e`, `usage-forgery-check`, `integration-test` and
# `nebari-test`.
#
#   bash dev/tests/profile-check-branch.test.sh
#
# It runs a copy of dev/Makefile in a temp tree with stub sub-steps, so it
# needs no cluster, no pixi and no network:
#   - the four targets run `integration-up` only when `profile-check` fails,
#     then the suite with their own --feature list; `integration-test` never
#     runs either;
#   - every run holds the checkout's run lock (tests/journeys/results/.run.lock)
#     from the profile check to the report, so a second run started while one
#     is in progress stops before it installs nebari_journeys or runs anything,
#     and a run killed with SIGKILL leaves no lock behind.
# The lock itself is the real llm_journeys.runlock, run with this machine's python3.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../.." && pwd)"

work="$(mktemp -d)"
cleanup() {
  touch "$work/release" 2>/dev/null || true
  wait 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

tree="$work/tree"
mkdir -p "$tree/dev/nic" "$tree/tests/journeys" "$work/bin"
cp "$repo/dev/Makefile" "$tree/dev/Makefile"
cp "$repo/versions.env" "$tree/versions.env"

stub() { # stub PATH BODY
  printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"
  chmod +x "$1"
}

# Every stub appends one line to $STUB_LOG/calls.
stub "$tree/dev/integration-up.sh" 'echo integration-up >>"$STUB_LOG/calls"'
stub "$tree/dev/nic/resolve-nic-tag.sh" 'echo v0.0.1'
stub "$tree/tests/journeys/install-helpers.sh" 'echo "install-helpers $*" >>"$STUB_LOG/calls"'
# run-suite.sh: with STUB_SUITE_BLOCK=1 it says it started and waits for
# $STUB_RELEASE (at most 60s), so a second run can be started beside it.
stub "$tree/tests/journeys/run-suite.sh" '
echo "run-suite $*" >>"$STUB_LOG/calls"
if [ "${STUB_SUITE_BLOCK:-0}" = 1 ]; then
  touch "$STUB_LOG/started"
  for _ in $(seq 1 600); do [ -e "$STUB_RELEASE" ] && break; sleep 0.1; done
fi
exit 0'
stub "$work/bin/pixi" '
[ "$1 $2" = "run --locked" ] || { echo "unexpected pixi call: $*" >&2; exit 99; }
shift 2
exec "$@"'
stub "$work/bin/pytest" 'echo "pytest $*" >>"$STUB_LOG/calls"'
stub "$work/bin/python" '
case "$1 ${2:-}" in
  "-m llm_journeys.preflight") echo "preflight" >>"$STUB_LOG/calls"; exit "${STUB_PREFLIGHT_CODE:-0}" ;;
  "-m llm_journeys.runlock") shift 2; PYTHONPATH="$REAL_SUITE" exec python3 -s -m llm_journeys.runlock "$@" ;;
  "../../dev/mock-vllm/test_server.py ") echo "mock-vllm-test" >>"$STUB_LOG/calls"; exit 0 ;;
esac
echo "unexpected python call: $*" >&2
exit 99'

failures=0
fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# run_make LOG TARGET [VAR=VALUE...]: run the copied Makefile; prints its exit code.
run_make() {
  local log="$1" code=0
  shift
  mkdir -p "$log"
  : >"$log/calls"
  env -u MAKEFLAGS -u MAKELEVEL -u MFLAGS -u CLUSTER_NAME -u FEATURES \
    PATH="$work/bin:$PATH" STUB_LOG="$log" REAL_SUITE="$repo/tests/journeys" STUB_RELEASE="$work/release" \
    make -C "$tree/dev" --no-print-directory "$@" >"$log/out" 2>&1 || code=$?
  echo "$code"
}

suite_line() { # suite_line FEATURE-ARGS
  echo "run-suite --tier integration --strict-known-failures $1-- journeys --target=kind-dev --kube-context=kind-llm-serving-test --gateway-https-port=48443"
}

steps_after_profile() { # the shared steps, then the suite
  printf '%s\n' "install-helpers v0.0.1" "mock-vllm-test" "pytest tests_lib -W error" "$(suite_line "$1")"
}

# expect NAME CODE WANT_CODE LOG WANT_CALLS
expect() {
  local name="$1" code="$2" want_code="$3" log="$4" want="$5"
  if [ "$code" != "$want_code" ]; then
    fail "$name: exit $code, want $want_code"
    sed 's/^/    /' "$log/out" >&2
  fi
  if [ "$(cat "$log/calls")" != "$want" ]; then
    fail "$name: calls were:"
    sed 's/^/    /' "$log/calls" >&2
    echo "  want:" >&2
    printf '%s\n' "$want" | sed 's/^/    /' >&2
  fi
}

# --- profile-check branch: target, its --feature list --------------------------
for row in "test-auth F4" "test-model-scope F8" "usage-e2e F10,F12" "usage-forgery-check F14" "tracing-e2e F15"; do
  target="${row% *}"
  features="${row#* }"

  # profile-check fails: integration-up runs, then the target's features.
  log="$work/$target-down"
  code="$(STUB_PREFLIGHT_CODE=1 run_make "$log" "$target")"
  expect "$target (profile down)" "$code" 0 "$log" \
    "$(printf '%s\n' preflight integration-up; steps_after_profile "--feature $features ")"

  # profile-check passes: no integration-up.
  log="$work/$target-up"
  code="$(STUB_PREFLIGHT_CODE=0 run_make "$log" "$target")"
  expect "$target (profile up)" "$code" 0 "$log" \
    "$(printf '%s\n' preflight; steps_after_profile "--feature $features ")"

  # A FEATURES given on the command line does not change the target's list.
  log="$work/$target-features"
  code="$(STUB_PREFLIGHT_CODE=0 run_make "$log" "$target" FEATURES=F2)"
  expect "$target FEATURES=F2" "$code" 0 "$log" \
    "$(printf '%s\n' preflight; steps_after_profile "--feature $features ")"
done

# integration-test never checks or provisions the profile.
log="$work/integration-test"
code="$(STUB_PREFLIGHT_CODE=1 run_make "$log" integration-test FEATURES=F4,F8)"
expect "integration-test FEATURES=F4,F8" "$code" 0 "$log" "$(steps_after_profile "--feature F4,F8 ")"
log="$work/integration-test-all"
code="$(STUB_PREFLIGHT_CODE=1 run_make "$log" integration-test)"
expect "integration-test" "$code" 0 "$log" "$(steps_after_profile "")"

# The shared steps are not a target to run on their own (no lock held).
log="$work/journeys-run"
code="$(run_make "$log" journeys-run)"
[ "$code" != 0 ] || fail "journeys-run without the lock: exit 0, want non-zero"
[ ! -s "$log/calls" ] || fail "journeys-run without the lock ran: $(tr '\n' ';' <"$log/calls")"

# --- nebari-test ---------------------------------------------------------------------
# It reads .nebari/run.env (the real loader), then, under the run lock, installs
# the helpers at NIC_TAG before the unit tests (they import nebari_journeys and
# pin its API at that tag), then runs the journey tier with the run.env project.
cp "$repo/dev/nic/load-run-env.sh" "$tree/dev/nic/load-run-env.sh"
mkdir -p "$tree/dev/.nebari"
printf '%s\n' "# test" NIC_TAG=v0.19.0 NIC_DOMAIN=nebari.local NIC_PROJECT=llm-nebari NIC_VERSION_OVERRIDE= \
  >"$tree/dev/.nebari/run.env"
nebari_steps() { # nebari_steps FEATURE-ARGS
  printf '%s\n' "install-helpers v0.19.0" "pytest tests_lib -W error" \
    "run-suite --tier journey $1-- journeys --target=nebari --kube-context=kind-llm-nebari --tracing=retain-on-failure --output=results/playwright"
}
log="$work/nebari-test"
code="$(run_make "$log" nebari-test FEATURES=F3)"
expect "nebari-test FEATURES=F3" "$code" 0 "$log" "$(nebari_steps "--feature F3 ")"
log="$work/nebari-test-all"
code="$(run_make "$log" nebari-test)"
expect "nebari-test" "$code" 0 "$log" "$(nebari_steps "")"
# Without run.env it stops before any step, naming the file and its writer.
mv "$tree/dev/.nebari/run.env" "$tree/dev/.nebari/run.env.away"
log="$work/nebari-test-no-run-env"
code="$(run_make "$log" nebari-test)"
[ "$code" != 0 ] || fail "nebari-test without run.env: exit 0, want non-zero"
[ ! -s "$log/calls" ] || fail "nebari-test without run.env ran: $(tr '\n' ';' <"$log/calls")"
grep -q "run.env not found.*write-run-env.sh" "$log/out" || fail "nebari-test without run.env: no message naming run.env and write-run-env.sh"
mv "$tree/dev/.nebari/run.env.away" "$tree/dev/.nebari/run.env"
# Not a target on its own (no lock held).
log="$work/nebari-journeys-run"
code="$(run_make "$log" nebari-journeys-run)"
[ "$code" != 0 ] || fail "nebari-journeys-run without the lock: exit 0, want non-zero"
[ ! -s "$log/calls" ] || fail "nebari-journeys-run without the lock ran: $(tr '\n' ';' <"$log/calls")"

# --- the run lock ------------------------------------------------------------------
# wait_started LOG: wait (at most 30s) for the blocking suite stub to start.
wait_started() {
  for _ in $(seq 1 300); do [ -e "$1/started" ] && return 0; sleep 0.1; done
  fail "the first run's suite never started"
  sed 's/^/    /' "$1/out" >&2
  return 1
}

# A first run is in its suite; a second one of each kind is refused at once,
# before it checks the profile, installs the helpers or runs anything.
rm -f "$work/release"
first="$work/first"
mkdir -p "$first"
STUB_SUITE_BLOCK=1 run_make "$first" test-auth >"$work/first.code" &
first_pid=$!
if wait_started "$first"; then
  for second in "integration-test FEATURES=F4" "usage-e2e"; do
    log="$work/second-${second%% *}"
    # shellcheck disable=SC2086 # the row is a target and its variables
    code="$(STUB_PREFLIGHT_CODE=1 run_make "$log" $second)"
    [ "$code" != 0 ] || fail "second run ($second) beside a running one: exit 0, want non-zero"
    [ ! -s "$log/calls" ] || fail "second run ($second) ran steps: $(tr '\n' ';' <"$log/calls")"
    grep -q "another journey run" "$log/out" || {
      fail "second run ($second) does not say why it stopped:"
      sed 's/^/    /' "$log/out" >&2
    }
  done
fi
touch "$work/release"
wait "$first_pid" || true
expect "first run (a second run refused beside it)" "$(cat "$work/first.code")" 0 "$first" \
  "$(printf '%s\n' preflight; steps_after_profile "--feature F4 ")"

# Once the first run has finished, the next one runs.
log="$work/after"
code="$(run_make "$log" integration-test FEATURES=F4)"
expect "run after the first finished" "$code" 0 "$log" "$(steps_after_profile "--feature F4 ")"

# A run killed with SIGKILL (every process of it) leaves no lock behind.
rm -f "$work/release"
killed="$work/killed"
mkdir -p "$killed"
set -m
STUB_SUITE_BLOCK=1 run_make "$killed" integration-test FEATURES=F4 >/dev/null &
killed_pid=$!
set +m
if wait_started "$killed"; then
  kill -9 -- "-$killed_pid" 2>/dev/null || fail "could not kill the run's process group"
  wait "$killed_pid" 2>/dev/null || true
  log="$work/after-kill"
  code="$(run_make "$log" integration-test FEATURES=F4)"
  expect "run after a killed run" "$code" 0 "$log" "$(steps_after_profile "--feature F4 ")"
fi
touch "$work/release"

if [ "$failures" -gt 0 ]; then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "profile-check-branch.test.sh: all passed"
