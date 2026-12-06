#!/usr/bin/env bash
# Tests for dev/tracing-resilience.sh (`make tracing-resilience`).
#
#   bash dev/tests/tracing-resilience.test.sh
#
# It runs a copy of the script in a temp tree with kubectl, curl, make and yq
# stubbed on PATH, so it needs no cluster and no network. It checks:
#   - an incomplete profile stops the run before anything is deleted;
#   - the pass rule (scales_with_rate), as a function and through the exit code
#     with the failure-line counts the stub kubectl returns;
#   - the trap puts the collector back (the shared apply, then its rollout)
#     even when a chat request fails mid-run;
#   - every kubectl call is pinned to the kind context.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../.." && pwd)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

tree="$work/tree"
mkdir -p "$tree/dev/manifests" "$work/bin"
cp "$repo/dev/tracing-resilience.sh" "$tree/dev/tracing-resilience.sh" 2>/dev/null || true
cp "$repo/dev/apply-tracing-collector.sh" "$tree/dev/"
cp "$repo/dev/manifests/tracing-collector.yaml" "$repo/dev/manifests/test-model.yaml" "$tree/dev/manifests/"

stub() { # stub PATH BODY
  printf '#!/usr/bin/env bash\n%s\n' "$2" >"$1"
  chmod +x "$1"
}

# Every stub appends one line to $STUB_LOG/calls.
stub "$work/bin/kubectl" '
echo "kubectl $*" >>"$STUB_LOG/calls"
case "$*" in
  *"get secret demo-users"*) printf "%s" cHc= ;;
  *" exec "*) cat >/dev/null; echo token ;;
  *"apply -f -"*) cat >/dev/null ;;
  *"get llmmodel test-model"*) [ "${STUB_MODEL_EXISTS:-0}" = 1 ] || exit 1; echo llmmodel/test-model ;;
  *"get deploy"*) echo deployment.apps/test-model ;;
  *"get pods"*) echo pod/envoy-1 ;;
  *" logs "*)
    [ "${STUB_LOGS_FAIL:-0}" = 1 ] && { echo "error: pod not found" >&2; exit 1; }
    n="$(cat "$STUB_LOG/logs-n" 2>/dev/null || echo 0)"; n=$((n + 1)); echo "$n" >"$STUB_LOG/logs-n"
    c="$(echo "$STUB_COUNTS" | cut -d" " -f"$n")"
    for _ in $(seq 1 "$c"); do echo "failed to upload metrics: connection refused"; done
    echo "an unrelated line" ;;
esac
exit 0'
stub "$work/bin/helm" 'echo "helm $*" >>"$STUB_LOG/calls"'
# Like the real call (yq EXPR FILE), it reads the file argument, never stdin.
stub "$work/bin/yq" 'echo "yq $*" >>"$STUB_LOG/calls"; echo "# manifest"'
stub "$work/bin/make" 'echo "make $*" >>"$STUB_LOG/calls"; exit "${STUB_PROFILE_CODE:-0}"'
stub "$work/bin/curl" '
echo "curl $*" >>"$STUB_LOG/calls"
cat >/dev/null
# STUB_CURL_OK_CALLS=N: the first N calls answer 200, later ones 500 (the four
# chat checks come first, so 4 fails only the rate windows).
n="$(grep -c "^curl" "$STUB_LOG/calls")"
if [ "${STUB_CURL_FAIL:-0}" = 1 ] || { [ -n "${STUB_CURL_OK_CALLS:-}" ] && [ "$n" -gt "$STUB_CURL_OK_CALLS" ]; }; then echo 500; else echo 200; fi'

failures=0
fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# run_script LOG COUNTS [VAR=VALUE...]: runs the copied script; prints its exit code.
run_script() {
  local log="$1" counts="$2" code=0
  shift 2
  mkdir -p "$log"
  : >"$log/calls"
  rm -f "$log/logs-n"
  env PATH="$work/bin:$PATH" STUB_LOG="$log" STUB_COUNTS="$counts" \
    DURATION=1 CHAT_ATTEMPTS=1 CHAT_RETRY_DELAY=0 CLUSTER_NAME=llm-serving-test \
    GATEWAY_HOST_HTTPS_PORT=48443 "$@" \
    bash "$tree/dev/tracing-resilience.sh" >"$log/out" 2>&1 || code=$?
  echo "$code"
}

# --- scales_with_rate: 0 when c10 > 2 * max(c1, 1) + 5 -----------------------------
# shellcheck disable=SC1091
source "$repo/dev/tracing-resilience.sh" 2>/dev/null || fail "dev/tracing-resilience.sh cannot be sourced"
if declare -F scales_with_rate >/dev/null; then
  while read -r c1 c10 want; do
    code=0
    scales_with_rate "$c1" "$c10" || code=$?
    [ "$code" = "$want" ] || fail "scales_with_rate $c1 $c10: $code, want $want"
  done <<'ROWS'
6 7 1
48 50 1
5 60 0
6 17 1
6 18 0
0 7 1
0 8 0
ROWS
else
  fail "scales_with_rate is not defined"
fi

# --- incomplete profile: exit 1, nothing deleted -----------------------------------
log="$work/incomplete"
code="$(run_script "$log" "6 7" STUB_PROFILE_CODE=1)"
[ "$code" = 1 ] || fail "incomplete-profile: exit $code, want 1"
if grep -q "kubectl.* delete" "$log/calls"; then fail "incomplete-profile: kubectl delete ran"; fi
grep -q "make.*profile-check" "$log/calls" || fail "incomplete-profile: profile-check was not run"

# --- rate flat: exit 0 ---------------------------------------------------------------
log="$work/flat"
code="$(run_script "$log" "6 7")"
[ "$code" = 0 ] || { fail "rate-flat: exit $code, want 0"; sed 's/^/    /' "$log/out" >&2; }

# --- rate scales: exit 1, both counts named -------------------------------------------
log="$work/scales"
code="$(run_script "$log" "5 60")"
[ "$code" = 1 ] || fail "rate-scales: exit $code, want 1"
grep -Eq "(^|[^0-9])5 .*1 req/s" "$log/out" && grep -Eq "(^|[^0-9])60 .*10 req/s" "$log/out" \
  || { fail "rate-scales: output does not name counts 5 and 60"; sed 's/^/    /' "$log/out" >&2; }

# --- a rate window whose chats are not 200 fails, however flat the log ------------------
log="$work/rate-non200"
code="$(run_script "$log" "6 7" STUB_CURL_OK_CALLS=4)"
[ "$code" = 1 ] || fail "rate-non200: exit $code, want 1"
grep -q "non-200" "$log/out" || { fail "rate-non200: output does not name the non-200 chats"; sed 's/^/    /' "$log/out" >&2; }
grep -q "^kubectl.* rollout status deploy/opentelemetry-collector" "$log/calls" || fail "rate-non200: the collector was not restored"

# --- an unreadable extproc log fails rather than counting 0 -------------------------------
log="$work/logs-unreadable"
code="$(run_script "$log" "6 7" STUB_LOGS_FAIL=1)"
[ "$code" = 1 ] || fail "logs-unreadable: exit $code, want 1"
grep -q "extproc log" "$log/out" || { fail "logs-unreadable: output does not say the extproc log is unreadable"; sed 's/^/    /' "$log/out" >&2; }

# --- trap restores the collector after a failure mid-run ------------------------------
log="$work/trap"
code="$(run_script "$log" "6 7" STUB_CURL_FAIL=1)"
[ "$code" = 1 ] || fail "trap-restores: exit $code, want 1"
del="$(grep -n "kubectl.* delete deploy.*opentelemetry-collector" "$log/calls" | head -1 | cut -d: -f1)"
yqn="$(grep -n "^yq .*manifests/tracing-collector.yaml" "$log/calls" | tail -1 | cut -d: -f1)"
app="$(grep -n "^kubectl.* apply -f -" "$log/calls" | tail -1 | cut -d: -f1)"
rol="$(grep -n "^kubectl.* rollout status deploy/opentelemetry-collector" "$log/calls" | tail -1 | cut -d: -f1)"
if [ -z "$del" ] || [ -z "$yqn" ] || [ -z "$app" ] || [ -z "$rol" ] || [ "$yqn" -lt "$del" ] || [ "$app" -lt "$del" ] || [ "$rol" -lt "$app" ] || [ "$rol" -lt "$yqn" ]; then
  fail "trap-restores: want delete, then the manifest apply (yq and apply -f -), then the rollout wait; calls were:"
  sed 's/^/    /' "$log/calls" >&2
fi

# --- a model this run created is deleted; one already there is kept -------------------
if ! grep -q "kubectl.* delete llmmodel test-model" "$log/calls"; then fail "trap-restores: the LLMModel this run created was not deleted"; fi
log="$work/keep-model"
code="$(run_script "$log" "6 7" STUB_MODEL_EXISTS=1)"
[ "$code" = 0 ] || fail "keep-model: exit $code, want 0"
if grep -q "kubectl.* delete llmmodel test-model" "$log/calls"; then fail "keep-model: deleted an LLMModel it did not create"; fi

# --- every kubectl call is pinned to the kind context -----------------------------------
for d in incomplete flat scales trap keep-model rate-non200 logs-unreadable; do
  if grep "^kubectl" "$work/$d/calls" | grep -qv -- "--context kind-llm-serving-test"; then
    fail "context-pinned ($d): kubectl calls without --context kind-llm-serving-test:"
    grep "^kubectl" "$work/$d/calls" | grep -v -- "--context kind-llm-serving-test" | sed 's/^/    /' >&2
  fi
done
# The token's password is never on a command line.
if grep -q "cHc=\|pw" "$work/flat/calls"; then fail "the demo password appeared in a command line"; fi

if [ "$failures" -gt 0 ]; then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "tracing-resilience.test.sh: all passed"
