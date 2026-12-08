#!/usr/bin/env bash
# Tests for the dev targets that run the journey suite: `test-auth`,
# `test-model-scope`, `usage-e2e`, `usage-forgery-check`, `integration-test`,
# `nebari-test` and `test-journey-tooling`.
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
stub "$tree/dev/nic/resolve-nic-tag.sh" '
echo "resolve NIC_VERSION=${NIC_VERSION:-}" >>"$STUB_LOG/calls"
echo "${NIC_VERSION:-v0.0.1}"'
stub "$tree/tests/journeys/install-helpers.sh" 'echo "install-helpers $*" >>"$STUB_LOG/calls"'
# run-suite.sh: with STUB_SUITE_BLOCK=1 it says it started and waits for
# $STUB_RELEASE (at most 60s), so a second run can be started beside it.
stub "$tree/tests/journeys/run-suite.sh" '
echo "run-suite $* NIC_VERSION=${NIC_VERSION-<unset>}" >>"$STUB_LOG/calls"
if [ "${STUB_SUITE_BLOCK:-0}" = 1 ]; then
  touch "$STUB_LOG/started"
  for _ in $(seq 1 600); do [ -e "$STUB_RELEASE" ] && break; sleep 0.1; done
fi
exit 0'
stub "$work/bin/pixi" '
[ "$1 $2" = "run --locked" ] || { echo "unexpected pixi call: $*" >&2; exit 99; }
shift 2
exec "$@"'
stub "$work/bin/pytest" 'echo "pytest $* NIC_VERSION=${NIC_VERSION-<unset>}" >>"$STUB_LOG/calls"'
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
  env -u MAKEFLAGS -u MAKELEVEL -u MFLAGS -u CLUSTER_NAME -u FEATURES -u REPORT_OUT -u STAGE \
    PATH="$work/bin:$PATH" STUB_LOG="$log" REAL_SUITE="$repo/tests/journeys" STUB_RELEASE="$work/release" \
    make -C "$tree/dev" --no-print-directory "$@" >"$log/out" 2>&1 || code=$?
  echo "$code"
}

# run_make_env LOG ENV... -- TARGET [VAR=VALUE...]: run_make with extra environment.
run_make_env() {
  local log="$1" code=0 envs=()
  shift
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  mkdir -p "$log"
  : >"$log/calls"
  env -u MAKEFLAGS -u MAKELEVEL -u MFLAGS -u CLUSTER_NAME -u FEATURES -u REPORT_OUT -u STAGE \
    PATH="$work/bin:$PATH" STUB_LOG="$log" REAL_SUITE="$repo/tests/journeys" STUB_RELEASE="$work/release" \
    "${envs[@]}" make -C "$tree/dev" --no-print-directory "$@" >"$log/out" 2>&1 || code=$?
  echo "$code"
}

suite_line() { # suite_line FEATURE-ARGS
  echo "run-suite --tier integration --strict-known-failures $1-- journeys --target=kind-dev --kube-context=kind-llm-serving-test --gateway-https-port=48443 NIC_VERSION="
}

steps_after_profile() { # the shared steps, then the suite
  printf '%s\n' "resolve NIC_VERSION=" "install-helpers v0.0.1" "mock-vllm-test" "pytest tests_lib -W error NIC_VERSION=<unset>" "$(suite_line "$1")"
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
  printf '%s\n' "install-helpers v0.19.0" "pytest tests_lib -W error NIC_VERSION=<unset>" \
    "run-suite --tier journey $1-- journeys --target=nebari --kube-context=kind-llm-nebari --tracing=retain-on-failure --output=results/playwright NIC_VERSION="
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

# --- REPORT_OUT -----------------------------------------------------------------------
# Passed to run-suite.sh as --report-out PATH by the integration and nebari
# targets, and not at all when empty.
log="$work/report-out-integration"
code="$(STUB_PREFLIGHT_CODE=1 run_make "$log" integration-test REPORT_OUT=/x/s.md)"
expect "report-out-integration" "$code" 0 "$log" "$(steps_after_profile "--report-out /x/s.md ")"
log="$work/report-out-nebari"
code="$(run_make "$log" nebari-test REPORT_OUT=/x/s.md)"
expect "report-out-nebari" "$code" 0 "$log" "$(nebari_steps "--report-out /x/s.md ")"
log="$work/report-out-nebari-feature"
code="$(run_make "$log" nebari-test FEATURES=F3 REPORT_OUT=/x/s.md)"
expect "report-out-nebari FEATURES=F3" "$code" 0 "$log" "$(nebari_steps "--feature F3 --report-out /x/s.md ")"

# --- nebari-release-test ---------------------------------------------------------------
# One F13 release stage under the run lock: run.env, the helpers at NIC_TAG, then
# the release tier with the stage and the state file; STAGE is checked first.
release_steps() { # release_steps STAGE REPORT-ARGS
  printf '%s\n' "install-helpers v0.19.0" \
    "run-suite --tier release $2-- journeys --target=nebari --kube-context=kind-llm-nebari --release-stage=$1 --state results/f13-state.json --tracing=retain-on-failure --output=results/playwright NIC_VERSION="
}
for stage in before after; do
  log="$work/release-$stage"
  code="$(run_make "$log" nebari-release-test STAGE=$stage)"
  expect "release-$stage" "$code" 0 "$log" "$(release_steps $stage "")"
done
log="$work/release-report-out"
code="$(run_make "$log" nebari-release-test STAGE=after REPORT_OUT=/x/s.md)"
expect "release-report-out" "$code" 0 "$log" "$(release_steps after "--report-out /x/s.md ")"
for bad in during ""; do
  log="$work/release-bad-stage-${bad:-none}"
  if [ -n "$bad" ]; then code="$(run_make "$log" nebari-release-test STAGE="$bad")"; else code="$(run_make "$log" nebari-release-test)"; fi
  [ "$code" = 2 ] || fail "release STAGE='$bad': exit $code, want 2"
  [ ! -s "$log/calls" ] || fail "release STAGE='$bad' ran: $(tr '\n' ';' <"$log/calls")"
  grep -q "before.*after" "$log/out" || fail "release STAGE='$bad': message does not name before and after"
done
# Not a target on its own (no lock held).
log="$work/nebari-release-run"
code="$(run_make "$log" nebari-release-run STAGE=before)"
[ "$code" != 0 ] || fail "nebari-release-run without the lock: exit 0, want non-zero"
[ ! -s "$log/calls" ] || fail "nebari-release-run without the lock ran: $(tr '\n' ';' <"$log/calls")"

# --- the NIC pin (dev/nic/nic-version.pin) -------------------------------------------
# A non-empty NIC_VERSION from the command line or the environment wins, else the
# pin, else empty (resolve-nic-tag.sh then takes the latest release). Only
# resolve-nic-tag.sh and the suite run see it; pytest tests_lib never does.
pin="$tree/dev/nic/nic-version.pin"
# has LOG LINE: the calls hold exactly LINE.
has() { grep -qxF -- "$2" "$1/calls"; }
show_calls() { sed 's/^/    /' "$1/calls" >&2; }

# Q50: an environment NIC_VERSION that is set but empty does not hide the pin.
printf 'v0.18.0\n' >"$pin"
log="$work/pin-env-empty"
code="$(run_make_env "$log" NIC_VERSION= -- integration-test)"
[ "$code" = 0 ] || { fail "pin-env-empty: exit $code, want 0"; sed 's/^/    /' "$log/out" >&2; }
has "$log" "resolve NIC_VERSION=v0.18.0" || { fail "pin-env-empty: resolve-nic-tag.sh did not get the pin:"; show_calls "$log"; }
grep '^run-suite ' "$log/calls" | grep -q ' NIC_VERSION=v0.18.0$' || { fail "pin-env-empty: run-suite did not get the pin:"; show_calls "$log"; }
grep '^pytest tests_lib ' "$log/calls" | grep -q ' NIC_VERSION=<unset>$' || { fail "pin-env-empty: pytest tests_lib inherited NIC_VERSION:"; show_calls "$log"; }

# Q55: a non-empty environment NIC_VERSION beats the pin, through the run lock's sub-make.
log="$work/env-beats-pin"
code="$(run_make_env "$log" NIC_VERSION=v0.17.0 -- integration-test)"
[ "$code" = 0 ] || { fail "env-beats-pin: exit $code, want 0"; sed 's/^/    /' "$log/out" >&2; }
has "$log" "resolve NIC_VERSION=v0.17.0" || { fail "env-beats-pin: resolve-nic-tag.sh did not get v0.17.0:"; show_calls "$log"; }
! grep -q 'v0\.18\.0' "$log/calls" || { fail "env-beats-pin: the pin leaked:"; show_calls "$log"; }

# A make argument beats the pin.
log="$work/arg-beats-pin"
code="$(run_make "$log" integration-test NIC_VERSION=v0.16.0)"
[ "$code" = 0 ] || { fail "arg-beats-pin: exit $code, want 0"; sed 's/^/    /' "$log/out" >&2; }
has "$log" "resolve NIC_VERSION=v0.16.0" || { fail "arg-beats-pin: resolve-nic-tag.sh did not get v0.16.0:"; show_calls "$log"; }

# An empty make argument does not hide the pin.
log="$work/arg-empty-pin"
code="$(run_make "$log" integration-test NIC_VERSION=)"
[ "$code" = 0 ] || { fail "arg-empty-pin: exit $code, want 0"; sed 's/^/    /' "$log/out" >&2; }
has "$log" "resolve NIC_VERSION=v0.18.0" || { fail "arg-empty-pin: resolve-nic-tag.sh did not get the pin:"; show_calls "$log"; }
grep '^run-suite ' "$log/calls" | grep -q ' NIC_VERSION=v0.18.0$' || { fail "arg-empty-pin: run-suite did not get the pin:"; show_calls "$log"; }

# Whitespace around the tag (CRLF, blank lines) is stripped.
printf ' v0.18.0 \r\n\n' >"$pin"
log="$work/pin-whitespace"
code="$(run_make "$log" integration-test)"
[ "$code" = 0 ] || { fail "pin-whitespace: exit $code, want 0"; sed 's/^/    /' "$log/out" >&2; }
has "$log" "resolve NIC_VERSION=v0.18.0" || { fail "pin-whitespace: resolve-nic-tag.sh did not get v0.18.0:"; show_calls "$log"; }

# A missing pin file reads as empty.
rm -f "$pin"
log="$work/no-pin-file"
code="$(run_make "$log" integration-test)"
[ "$code" = 0 ] || { fail "no-pin-file: exit $code, want 0"; sed 's/^/    /' "$log/out" >&2; }
has "$log" "resolve NIC_VERSION=" || { fail "no-pin-file: resolve-nic-tag.sh did not get an empty NIC_VERSION:"; show_calls "$log"; }
! grep -q "No such file or directory" "$log/out" || { fail "no-pin-file: make printed a shell redirect error:"; sed 's/^/    /' "$log/out" >&2; }
: >"$pin"

# --- test-journey-tooling ----------------------------------------------------------
# Under the run lock: the tag, install-helpers, the mock-vllm test, tests_lib,
# then the script tests; after the lock is released, profile-check-branch.test.sh
# (a stub at that path in the tree, not this file). Only the tag step sees
# NIC_VERSION; every script test runs without NIC_VERSION and the make variables.
script_stub() { # script_stub PATH NAME [EXIT-CODE-VARIABLE]
  stub "$1" "echo \"$2 NIC_VERSION=\${NIC_VERSION-<unset>} MAKEFLAGS=\${MAKEFLAGS-<unset>} LOCK=\${LLM_JOURNEYS_RUN_LOCK:+held}\" >>\"\$STUB_LOG/calls\"
exit \"\${${3:-STUB_NONE}:-0}\""
}
mkdir -p "$tree/dev/nic/tests" "$tree/dev/tests" "$tree/tests/journeys/tests_lib"
script_stub "$tree/dev/nic/tests/run.sh" nic-tests STUB_NIC_TESTS_CODE
for t in collect-diagnostics install-helpers run-suite; do
  script_stub "$tree/tests/journeys/tests_lib/$t.test.sh" "$t.test.sh"
done
script_stub "$tree/dev/tests/profile-check-branch.test.sh" profile-check-branch
tooling_scripts() { # the locked script tests, in order
  local f=" NIC_VERSION=<unset> MAKEFLAGS=<unset> LOCK=held"
  printf '%s\n' "nic-tests$f" "collect-diagnostics.test.sh$f" "install-helpers.test.sh$f" "run-suite.test.sh$f"
}
tooling_calls() { # tooling_calls TAG: every call of a passing run
  printf '%s\n' "resolve NIC_VERSION=$1" "install-helpers $1" "mock-vllm-test" "pytest tests_lib -W error NIC_VERSION=<unset>"
  tooling_scripts
  echo "profile-check-branch NIC_VERSION=<unset> MAKEFLAGS=<unset> LOCK="
}

# An environment NIC_VERSION beats the pin and reaches the tag step only.
printf 'v0.18.0\n' >"$pin"
log="$work/tooling-order"
code="$(run_make_env "$log" NIC_VERSION=v0.17.0 -- test-journey-tooling)"
expect "tooling-order" "$code" 0 "$log" "$(tooling_calls v0.17.0)"

# A failing step stops the target: nothing after it runs.
log="$work/tooling-stops"
code="$(run_make_env "$log" STUB_NIC_TESTS_CODE=1 -- test-journey-tooling)"
[ "$code" != 0 ] || fail "tooling-stops: exit 0, want non-zero"
[ "$(tail -n 1 "$log/calls")" = "nic-tests NIC_VERSION=<unset> MAKEFLAGS=<unset> LOCK=held" ] ||
  { fail "tooling-stops: a step ran after the failing nic-tests:"; show_calls "$log"; }

# A make argument reaches the tag step, and not the script tests through MAKEFLAGS.
log="$work/tooling-arg-form"
code="$(run_make "$log" test-journey-tooling NIC_VERSION=v0.16.0)"
expect "tooling-arg-form" "$code" 0 "$log" "$(tooling_calls v0.16.0)"
: >"$pin"

# The locked part is not a target to run on its own (no lock held).
log="$work/journey-tooling-run"
code="$(run_make "$log" journey-tooling-run)"
[ "$code" != 0 ] || fail "journey-tooling-run without the lock: exit 0, want non-zero"
[ ! -s "$log/calls" ] || fail "journey-tooling-run without the lock ran: $(tr '\n' ';' <"$log/calls")"
grep -q "make test-journey-tooling" "$log/out" || fail "journey-tooling-run without the lock: no message naming make test-journey-tooling"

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
