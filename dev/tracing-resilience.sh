#!/usr/bin/env bash
# `make tracing-resilience`: show, on the kind-dev profile, that the gateway
# keeps serving with its tracing collector gone or unreachable, and that the
# extproc's export-failure logging does not grow with the request rate (#315).
# Local only: it deletes the collector for a while. Run `make integration-up`
# first.
#
# Order: profile check; a trap that puts the profile back; delete the collector
# Deployment and Service; restart the mock LLMModel's Deployment and wait for
# the LLMModel and the mock PassthroughModel to be Ready; chat as alice to both
# (200); replace the Service with one whose targetPort is closed and repeat;
# then send 1 and 10 requests a second for DURATION seconds each and count the
# extproc's export-failure lines in each window. Pass: every request 200 (any other
# status in a window fails the run, as does an unreadable extproc log), and the
# count at 10 req/s is not above 2 * max(count at 1 req/s, 1) + 5.
#
# Knobs: DURATION (seconds per rate, default 300), CLUSTER_NAME,
# GATEWAY_HOST_HTTPS_PORT, CHAT_ATTEMPTS and CHAT_RETRY_DELAY (a chat is
# retried while the gateway settles; default 10 tries, 3 s apart).
# Exit 0: pass. Exit 1: a check failed or the profile is incomplete.
#
# The LLMModel checks use LLMModel test-model (manifests/test-model.yaml, the
# mock image), applied here if it is not there and deleted on exit only if this
# run applied it. The trap restores the profile as integration-up leaves it:
# the collector applied by the same helper (same dev/manifest-sha256
# annotation, so the next integration-up rolls nothing) and its rollout awaited.

# Matches the extproc log lines of a failed export; measured in the Task 1
# spike (48 lines at 1 req/s and 50 at 10 req/s over two minutes each).
FAILURE_REGEX='failed to upload metrics|traces export:'

# scales_with_rate C1 C10: 0 when the count at 10 req/s is above
# 2 * max(C1, 1) + 5, that is, when it grows with the request rate.
scales_with_rate() {
  local c1="$1" c10="$2"
  [ "$c1" -ge 1 ] || c1=1
  [ "$c10" -gt $((2 * c1 + 5)) ]
}

# Sourced (by the test): only the functions are wanted.
if [ "${BASH_SOURCE[0]}" != "$0" ]; then
  return 0
fi

set -euo pipefail
cd "$(dirname "$0")"

CLUSTER_NAME="${CLUSTER_NAME:-llm-serving-test}"
GATEWAY_HOST_HTTPS_PORT="${GATEWAY_HOST_HTTPS_PORT:-48443}"
DURATION="${DURATION:-300}"
CHAT_ATTEMPTS="${CHAT_ATTEMPTS:-10}"
CHAT_RETRY_DELAY="${CHAT_RETRY_DELAY:-3}"
export CLUSTER_NAME GATEWAY_HOST_HTTPS_PORT

CONTEXT="kind-${CLUSTER_NAME}"
NS=llm-operator-system
GW_NS=envoy-gateway-system
KUBECTL="kubectl --context ${CONTEXT}"
HOST=llm-internal.local
LLM_MODEL=test-model
LLM_SERVED=test/tiny-model
PASSTHROUGH=mock-provider
PASSTHROUGH_SERVED=mock/small
EXTPROC=ai-gateway-extproc
GW_SELECTOR=gateway.envoyproxy.io/owning-gateway-name=nebari-gateway

step() { printf '\n==> %s\n' "$*"; }
die() { echo "FAIL: $*" >&2; exit 1; }

# --- 1. the profile must be complete -------------------------------------------------
step "checking the kind-dev profile"
make -C . profile-check >/dev/null 2>&1 \
  || die "the kind-dev profile is incomplete: run make -C dev integration-up (make -C dev profile-check says what is missing)"

# --- 2. the trap puts the profile back ---------------------------------------------------
# shellcheck source=apply-tracing-collector.sh
. ./apply-tracing-collector.sh
CREATED_MODEL=0
WORK="$(mktemp -d)"
restore() {
  local code=$? bad=0
  trap - EXIT
  set +e
  jobs -p | xargs -r kill 2>/dev/null
  step "restoring the profile: the tracing collector${CREATED_MODEL:+ (and removing $LLM_MODEL if this run created it)}"
  apply_tracing_collector || bad=1
  $KUBECTL -n monitoring rollout status deploy/opentelemetry-collector --timeout=180s >/dev/null || bad=1
  if [ "$CREATED_MODEL" = 1 ]; then
    $KUBECTL -n "$NS" delete llmmodel "$LLM_MODEL" --timeout=180s >/dev/null || bad=1
  fi
  rm -rf "$WORK"
  [ "$bad" = 0 ] || echo "WARNING: the profile was not fully restored: run make -C dev integration-up" >&2
  [ "$code" != 0 ] || code=$bad
  exit "$code"
}
trap restore EXIT

# --- helpers ----------------------------------------------------------------------------
# mint_token: alice's login token, minted in-cluster as dev/usage-tracer/server.py
# does (so its issuer matches). The password goes through printf (a builtin) and
# stdin only: never an argument, never printed.
mint_token() {
  local pw script
  pw="$($KUBECTL -n keycloak get secret demo-users -o jsonpath='{.data.alice}' | base64 -d)"
  script="import json,sys,urllib.request,urllib.parse
u,p=sys.stdin.read().split('\\n')[:2]
d=urllib.parse.urlencode({'client_id':'nebari-frontend-spa','username':u,'password':p,'grant_type':'password'}).encode()
print(json.load(urllib.request.urlopen('http://keycloak.keycloak.svc.cluster.local:8080/realms/nebari/protocol/openid-connect/token',d))['access_token'])"
  printf 'alice\n%s\n' "$pw" | $KUBECTL -n "$NS" exec -i deploy/mock-provider -- python -c "$script"
}

# chat MODEL TOKEN: one chat completion through the internal endpoint; prints the status.
chat() {
  local model="$1" token="$2"
  printf 'Authorization: Bearer %s\n' "$token" | curl -sk -o /dev/null -w '%{http_code}\n' --max-time 20 \
    --resolve "${HOST}:${GATEWAY_HOST_HTTPS_PORT}:127.0.0.1" "https://${HOST}:${GATEWAY_HOST_HTTPS_PORT}/v1/chat/completions" \
    -H 'Content-Type: application/json' -H @- \
    -d "{\"model\":\"${model}\",\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}],\"max_tokens\":4}" || true
}

# expect_chat LABEL MODEL: 200 within CHAT_ATTEMPTS tries (the gateway may take a moment).
expect_chat() {
  local label="$1" model="$2" code=000 i
  for ((i = 1; i <= CHAT_ATTEMPTS; i++)); do
    code="$(chat "$model" "$TOKEN")"
    [ "$code" = 200 ] && { echo "  chat $model ($label): 200"; return 0; }
    sleep "$CHAT_RETRY_DELAY"
  done
  die "chat $model ($label): last status $code, want 200 (alice must reach $model; this script does not widen access)"
}

# send_at RATE SECONDS: RATE requests a second to mock/small for SECONDS, the token
# renewed every 60 s. Each request's status goes to a file in $WORK/window; the
# caller checks them.
send_at() {
  local rate="$1" seconds="$2" end tok="$TOKEN" renewed interval i n=0
  interval="$(awk -v r="$rate" 'BEGIN { printf "%.3f", 1 / r }')"
  rm -rf "$WORK/window"
  mkdir -p "$WORK/window"
  end=$((SECONDS + seconds)) renewed=$SECONDS
  while [ "$SECONDS" -lt "$end" ]; do
    if [ $((SECONDS - renewed)) -ge 60 ]; then tok="$(mint_token)" renewed=$SECONDS; fi
    for ((i = 0; i < rate; i++)); do
      n=$((n + 1))
      chat "$PASSTHROUGH_SERVED" "$tok" >"$WORK/window/$n" &
      sleep "$interval"
    done
  done
  wait
}

# failure_lines SINCE_SECONDS: export-failure lines in the extproc logs of every
# Envoy pod; an unreadable log (or no pod) fails the run rather than counting 0.
failure_lines() {
  local since="$1" pods pod logs total=0 n
  pods="$($KUBECTL -n "$GW_NS" get pods -l "$GW_SELECTOR" -o name)" || die "cannot list the Envoy pods"
  [ -n "$pods" ] || die "no Envoy pod matches $GW_SELECTOR"
  for pod in $pods; do
    logs="$($KUBECTL -n "$GW_NS" logs "$pod" -c "$EXTPROC" --since="${since}s")" || die "cannot read the extproc log of $pod"
    n="$(printf '%s\n' "$logs" | grep -Ec "$FAILURE_REGEX" || true)"
    total=$((total + n))
  done
  echo "$total"
}

# count_window RATE: with a fresh token, send at RATE for DURATION, fail on any
# status that is not 200, then set WINDOW_COUNT to the failure lines of just
# that window. Called directly, not in a command substitution, so die ends the run.
count_window() {
  local rate="$1" start total bad
  TOKEN="$(mint_token)"
  start=$(date +%s)
  send_at "$rate" "$DURATION"
  total="$(find "$WORK/window" -type f | wc -l)"
  bad="$(cat "$WORK/window"/* 2>/dev/null | grep -vc '^200$' || true)"
  [ "$total" -gt 0 ] || die "no request was sent in the ${rate} req/s window"
  [ "$bad" = 0 ] || die "$bad of $total chats in the ${rate} req/s window were non-200"
  WINDOW_COUNT="$(failure_lines $(($(date +%s) - start + 1)))"
}

# --- 3. collector deleted: the gateway still reconciles and serves -----------------------
TOKEN="$(mint_token)"
step "deleting the tracing collector (Deployment and Service)"
$KUBECTL -n monitoring delete deploy/opentelemetry-collector svc/opentelemetry-collector --wait=true >/dev/null

step "reconcile with the collector gone: $LLM_MODEL and $PASSTHROUGH Ready"
if ! $KUBECTL -n "$NS" get llmmodel "$LLM_MODEL" -o name >/dev/null 2>&1; then
  CREATED_MODEL=1
  $KUBECTL apply -f manifests/test-model.yaml >/dev/null
fi
$KUBECTL -n "$NS" wait "llmmodel/$LLM_MODEL" --for=jsonpath='{.status.phase}'=Ready --timeout=300s >/dev/null
DEPLOY="$($KUBECTL -n "$NS" get deploy -l "llm.nebari.dev/model=$LLM_MODEL" -o name | head -1)"
[ -n "$DEPLOY" ] || DEPLOY="deployment.apps/$LLM_MODEL"
$KUBECTL -n "$NS" rollout restart "$DEPLOY" >/dev/null
$KUBECTL -n "$NS" rollout status "$DEPLOY" --timeout=300s >/dev/null
$KUBECTL -n "$NS" wait "llmmodel/$LLM_MODEL" --for=jsonpath='{.status.phase}'=Ready --timeout=300s >/dev/null
$KUBECTL -n "$NS" wait "passthroughmodel/$PASSTHROUGH" --for=jsonpath='{.status.phase}'=Ready --timeout=300s >/dev/null
echo "  $LLM_MODEL and $PASSTHROUGH: Ready"

step "chat with the collector gone"
expect_chat "collector deleted" "$LLM_SERVED"
expect_chat "collector deleted" "$PASSTHROUGH_SERVED"

# --- 4. collector unreachable: a Service whose target port is closed ------------------------
step "re-creating the Service with a closed target port (9)"
$KUBECTL apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Service
metadata:
  name: opentelemetry-collector
  namespace: monitoring
spec:
  selector:
    app: opentelemetry-collector
  ports:
    - {name: otlp-grpc, port: 4317, targetPort: 9}
    - {name: otlp-http, port: 4318, targetPort: 9}
YAML
step "chat with the collector unreachable"
expect_chat "collector unreachable" "$LLM_SERVED"
expect_chat "collector unreachable" "$PASSTHROUGH_SERVED"

# --- 5. failure logging against the request rate -----------------------------------------------
step "export-failure lines over ${DURATION}s at 1 req/s"
count_window 1
C1="$WINDOW_COUNT"
echo "  $C1 lines"
step "export-failure lines over ${DURATION}s at 10 req/s"
count_window 10
C10="$WINDOW_COUNT"
echo "  $C10 lines"

echo
echo "failure lines: $C1 at 1 req/s, $C10 at 10 req/s (limit at 10 req/s: $((2 * (C1 > 1 ? C1 : 1) + 5)))"
if scales_with_rate "$C1" "$C10"; then
  die "extproc export-failure logging grows with the request rate ($C1 at 1 req/s, $C10 at 10 req/s)"
fi
echo "PASS: models Ready, chat 200 with the collector deleted and unreachable, failure logging flat in the request rate"
