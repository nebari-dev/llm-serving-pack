#!/usr/bin/env bash
# Tests for tests/journeys/collect-diagnostics.sh (spec Test approach row
# "Diagnostics directory", Q105, Q106), with a stub kubectl on PATH that
# records its calls and can fail or hang per call. Needs no cluster.
#
#   bash tests/journeys/tests_lib/collect-diagnostics.test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
collector="$(cd "$here/.." && pwd)/collect-diagnostics.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

stubs="$work/bin"
mkdir -p "$stubs"

# kubectl: appends its arguments (one call per line) to $STUB_LOG/calls, then
# answers as a cluster. $STUB_FAIL and $STUB_HANG are extended regexes matched
# against the call's arguments: a match fails (exit 1, an error on stderr) or
# hangs (sleeps far past any timeout). $STUB_BARE=1 answers as a cluster with
# no Argo CD Applications and no provisioning record.
cat >"$stubs/kubectl" <<'EOF'
#!/usr/bin/env bash
args="$*"
printf '%s\n' "$args" | tr '\t\n' '  ' >>"$STUB_LOG/calls"
echo >>"$STUB_LOG/calls"
if [ -n "${STUB_HANG:-}" ] && printf '%s' "$args" | grep -Eq -- "$STUB_HANG"; then
  exec sleep 600
fi
if [ -n "${STUB_FAIL:-}" ] && printf '%s' "$args" | grep -Eq -- "$STUB_FAIL"; then
  echo "Unable to connect to the server: stub failure for this call" >&2
  exit 1
fi
case "$args" in
  *" get pods "*)
    # namespace, name, then the labels the collector classifies by.
    t="$(printf '\t')"
    cat <<PODS
llm-operator-system${t}llm-operator-abc${t}llm-operator${t}${t}${t}${t}
llm-operator-system${t}llm-key-manager-abc${t}llm-key-manager${t}${t}${t}${t}
llm-operator-system${t}llm-operator-usage-collector-abc${t}llm-operator-usage-collector${t}nebari-llm-serving${t}${t}${t}
llm-operator-system${t}mock-provider-abc${t}mock-provider${t}${t}${t}${t}
usage-openmeter${t}usage-openmeter-console-abc${t}${t}nebari-openmeter${t}console${t}${t}
usage-openmeter${t}usage-openmeter-api-abc${t}${t}nebari-openmeter${t}api${t}${t}
envoy-gateway-system${t}envoy-gateway-abc${t}${t}gateway-helm${t}${t}envoy-gateway${t}
envoy-gateway-system${t}envoy-proxy-external-abc${t}${t}envoy${t}proxy${t}${t}envoy-gateway
envoy-gateway-system${t}envoy-proxy-internal-abc${t}${t}envoy${t}proxy${t}${t}envoy-gateway
envoy-ai-gateway-system${t}ai-gateway-controller-abc${t}${t}ai-gateway-helm${t}${t}${t}
PODS
    ;;
  *" logs "*)
    # As kubectl logs --all-containers --prefix: log lines carry a
    # [pod/<pod>/<container>] prefix. A container whose log cannot be read
    # stops the call with an error on stderr, exit 1; with --ignore-errors
    # the error goes to stdout as an unprefixed "error: ..." line and the
    # call goes on and exits 0 (kubectl pkg/cmd/logs/logs.go:425-443).
    pod="$(printf '%s' "$args" | sed 's/.* logs \([^ ]*\) .*/\1/')"
    errs=""
    lines=""
    if [ -n "${STUB_LOG_ERROR:-}" ] && printf '%s' "$args" | grep -Eq -- "$STUB_LOG_ERROR"; then
      errs='Get "https://172.18.0.2:10250/containerLogs": dial tcp 172.18.0.2:10250: connect: connection refused'
    elif [ "${args%--previous*}" != "$args" ]; then
      case "$pod" in
        llm-operator-abc) lines="[pod/$pod/manager] previous log of $pod" ;;
        envoy-proxy-external-abc)
          # Two containers: envoy restarted, shutdown-manager did not.
          lines="[pod/$pod/envoy] previous log of $pod"
          errs="previous terminated container \"shutdown-manager\" in pod \"$pod\" not found"
          ;;
        *) errs="previous terminated container \"main\" in pod \"$pod\" not found" ;;
      esac
    else
      lines="[pod/$pod/main] current log of $args"
    fi
    if [ -n "$errs" ] && [ "${args%--ignore-errors*}" = "$args" ]; then
      echo "error: $errs" >&2
      exit 1
    fi
    [ -z "$lines" ] || echo "$lines"
    [ -z "$errs" ] || echo "error: $errs"
    ;;
  *" get events "*) echo "LAST SEEN   TYPE   REASON   OBJECT   MESSAGE" ;;
  *" get applications.argoproj.io "*)
    if [ "${STUB_BARE:-0}" = 1 ]; then
      echo 'error: the server doesn'"'"'t have a resource type "applications" in group "argoproj.io"' >&2
      exit 1
    fi
    echo "kind: List"
    ;;
  *" get configmap "*)
    # --ignore-not-found: an absent record prints nothing and exits 0.
    [ "${STUB_BARE:-0}" = 1 ] || echo "kind: ConfigMap"
    ;;
  *" get "*) echo "kind: List" ;;
  *)
    echo "unexpected kubectl call: $args" >&2
    exit 99
    ;;
esac
EOF
chmod +x "$stubs/kubectl"

failures=0
fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

CTX=kind-collector-test
COMPONENTS="operator key-manager usage-console usage-collector envoy-gateway ai-gateway-controller gateway-proxy"
KINDS="llmmodels passthroughmodels securitypolicies httproutes applications"

# run NAME [ENV=VALUE ...]: runs the collector with the stub into $work/NAME/out,
# leaving its exit code in $work/NAME/code, its output in $work/NAME/output
# and its wall time in seconds in $work/NAME/elapsed.
run() {
  local name="$1" dir start end code
  shift
  dir="$work/$name"
  mkdir -p "$dir/log"
  : >"$dir/log/calls"
  start="$(date +%s)"
  code=0
  env PATH="$stubs:$PATH" STUB_LOG="$dir/log" "$@" "$collector" "$CTX" "$dir/out" >"$dir/output" 2>&1 || code=$?
  end="$(date +%s)"
  echo "$code" >"$dir/code"
  echo $((end - start)) >"$dir/elapsed"
}

# The stated bound the collector prints for this run, in seconds.
stated_bound() {
  sed -n 's/.*bound: [0-9]* items x [0-9]*s = \([0-9]*\)s.*/\1/p' "$work/$1/output" | head -n 1
}

# expect_file NAME PATH PATTERN: the file exists and matches the pattern.
expect_file() {
  local file="$work/$1/out/$2"
  if [ ! -f "$file" ]; then
    fail "$1: missing $2"
    return
  fi
  grep -Eq -- "$3" "$file" || fail "$1: $2 does not match /$3/: $(head -c 300 "$file")"
}

# Checks every run makes of its calls: each names the context and a request
# timeout, and none names a Secret.
check_calls() {
  local calls="$work/$1/log/calls" line
  [ -s "$calls" ] || { fail "$1: no kubectl call was made"; return; }
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    case " $line " in
      *" --context $CTX "*) ;;
      *) fail "$1: call does not name --context $CTX: $line" ;;
    esac
    case " $line " in
      *" --request-timeout="[0-9]*s" "*) ;;
      *) fail "$1: call has no --request-timeout: $line" ;;
    esac
    if printf '%s' "$line" | grep -iq secret; then
      fail "$1: call names a Secret: $line"
    fi
  done <"$calls"
}

# --- A healthy cluster: every item collected.
run healthy COLLECT_DIAGNOSTICS_TIMEOUT=5
[ "$(cat "$work/healthy/code")" = 0 ] || fail "healthy: exit $(cat "$work/healthy/code"), want 0: $(cat "$work/healthy/output")"
check_calls healthy
for c in $COMPONENTS; do
  n="$(find "$work/healthy/out/logs/$c" -name '*.log' ! -name '*.previous.log' 2>/dev/null | wc -l | tr -d ' ' || true)"
  p="$(find "$work/healthy/out/logs/$c" -name '*.previous.log' 2>/dev/null | wc -l | tr -d ' ' || true)"
  [ "$n" -ge 1 ] || fail "healthy: no current log file for $c"
  [ "$n" = "$p" ] || fail "healthy: $c has $n current and $p previous log files"
done
expect_file healthy logs/operator/llm-operator-system_llm-operator-abc.log "current log of"
expect_file healthy logs/operator/llm-operator-system_llm-operator-abc.previous.log "previous log of llm-operator-abc"
expect_file healthy logs/key-manager/llm-operator-system_llm-key-manager-abc.previous.log "no previous container"
expect_file healthy logs/gateway-proxy/envoy-gateway-system_envoy-proxy-external-abc.log "current log of"
expect_file healthy logs/gateway-proxy/envoy-gateway-system_envoy-proxy-internal-abc.log "current log of"
expect_file healthy events.txt "LAST SEEN"
for k in $KINDS; do
  expect_file healthy "objects/$k.yaml" "kind: List"
done
expect_file healthy provision-record.yaml "kind: ConfigMap"
# Pods of no listed component are not collected.
if find "$work/healthy/out" -name '*mock-provider*' 2>/dev/null | grep -q .; then
  fail "healthy: collected a pod of no listed component"
fi
grep -q -- " logs .*--previous" "$work/healthy/log/calls" || fail "healthy: previous containers not read with kubectl logs --previous"
if grep " logs " "$work/healthy/log/calls" | grep -qv -- "--ignore-errors"; then
  fail "healthy: a kubectl logs call has no --ignore-errors, so one container's error can hide another's log"
fi
# A two-container pod where only one container restarted: the restarted
# container's previous log is kept, beside the other's error, and the item is ok.
expect_file healthy logs/gateway-proxy/envoy-gateway-system_envoy-proxy-external-abc.previous.log "previous log of envoy-proxy-external-abc"
expect_file healthy logs/gateway-proxy/envoy-gateway-system_envoy-proxy-external-abc.previous.log 'container "shutdown-manager"'
grep -q "^ok	logs/gateway-proxy/envoy-gateway-system_envoy-proxy-external-abc.previous.log" "$work/healthy/out/index.txt" ||
  fail "healthy: the two-container previous log is not indexed ok: $(grep external "$work/healthy/out/index.txt" | cut -f1,2)"
grep -q "^absent	logs/key-manager/llm-operator-system_llm-key-manager-abc.previous.log" "$work/healthy/out/index.txt" ||
  fail "healthy: a pod with no previous container is not indexed absent"
grep -q "bound: [0-9]* items x [0-9]*s = [0-9]*s" "$work/healthy/output" || fail "healthy: the collector did not state its bound"

# --- A cluster with no Applications and no provisioning record is not an error.
run bare COLLECT_DIAGNOSTICS_TIMEOUT=5 STUB_BARE=1
[ "$(cat "$work/bare/code")" = 0 ] || fail "bare: exit $(cat "$work/bare/code"), want 0: $(cat "$work/bare/output")"
check_calls bare
expect_file bare objects/applications.yaml "not present"
expect_file bare provision-record.yaml "not present"
expect_file bare objects/llmmodels.yaml "kind: List"

# --- A failing call leaves a file holding the command and the error; the rest are collected.
run failing COLLECT_DIAGNOSTICS_TIMEOUT=5 STUB_FAIL=" get events "
[ "$(cat "$work/failing/code")" = 1 ] || fail "failing: exit $(cat "$work/failing/code"), want 1"
check_calls failing
expect_file failing events.txt "kubectl --context $CTX"
expect_file failing events.txt "stub failure for this call"
expect_file failing objects/httproutes.yaml "kind: List"
expect_file failing provision-record.yaml "kind: ConfigMap"
expect_file failing logs/operator/llm-operator-system_llm-operator-abc.log "current log of"

# --- A log call that exits 0 but reports a container error other than "no
# previous container" (--ignore-errors) is a failed item, not ok.
run logerr COLLECT_DIAGNOSTICS_TIMEOUT=5 STUB_LOG_ERROR=" logs llm-key-manager-abc "
[ "$(cat "$work/logerr/code")" = 1 ] || fail "logerr: exit $(cat "$work/logerr/code"), want 1"
expect_file logerr logs/key-manager/llm-operator-system_llm-key-manager-abc.log "^# FAILED"
expect_file logerr logs/key-manager/llm-operator-system_llm-key-manager-abc.log "connection refused"
expect_file logerr logs/key-manager/llm-operator-system_llm-key-manager-abc.previous.log "^# FAILED"
expect_file logerr logs/operator/llm-operator-system_llm-operator-abc.log "current log of"

# --- A pod listing that fails leaves the error for every component; the rest are collected.
run nolist COLLECT_DIAGNOSTICS_TIMEOUT=5 STUB_FAIL=" get pods "
[ "$(cat "$work/nolist/code")" = 1 ] || fail "nolist: exit $(cat "$work/nolist/code"), want 1"
for c in $COMPONENTS; do
  f="$(find "$work/nolist/out/logs/$c" -type f 2>/dev/null | head -n 1 || true)"
  if [ -z "$f" ]; then
    fail "nolist: no file for $c"
  else
    grep -q "stub failure for this call" "$f" || fail "nolist: $f does not hold the listing error"
  fi
done
expect_file nolist events.txt "LAST SEEN"

# --- A hanging call ends at the per-command timeout; the rest are collected.
run hang_one COLLECT_DIAGNOSTICS_TIMEOUT=2 STUB_HANG=" get events "
[ "$(cat "$work/hang_one/code")" = 1 ] || fail "hang_one: exit $(cat "$work/hang_one/code"), want 1"
expect_file hang_one events.txt "kubectl --context $CTX"
expect_file hang_one events.txt "timed out"
expect_file hang_one objects/llmmodels.yaml "kind: List"
elapsed="$(cat "$work/hang_one/elapsed")"
# One hung call at 2s, plus its 1s kill grace, plus slack for the rest.
[ "$elapsed" -le 8 ] || fail "hang_one: took ${elapsed}s, want at most 8s"

# --- Every call after the pod listing hangs: each item ends at its timeout and
# the whole run ends within the bound the collector stated.
run hang_all COLLECT_DIAGNOSTICS_TIMEOUT=1 STUB_HANG=" (logs|get (events|llmmodels|passthroughmodels|securitypolicies|httproutes|applications|configmap))"
[ "$(cat "$work/hang_all/code")" = 1 ] || fail "hang_all: exit $(cat "$work/hang_all/code"), want 1"
check_calls hang_all
bound="$(stated_bound hang_all)"
elapsed="$(cat "$work/hang_all/elapsed")"
if [ -z "$bound" ]; then
  fail "hang_all: no stated bound in: $(cat "$work/hang_all/output")"
elif [ "$elapsed" -gt "$bound" ]; then
  fail "hang_all: took ${elapsed}s, over its stated bound ${bound}s"
fi
for k in $KINDS; do
  expect_file hang_all "objects/$k.yaml" "timed out"
done
expect_file hang_all events.txt "timed out"
expect_file hang_all provision-record.yaml "timed out"
expect_file hang_all logs/envoy-gateway/envoy-gateway-system_envoy-gateway-abc.log "timed out"
expect_file hang_all logs/envoy-gateway/envoy-gateway-system_envoy-gateway-abc.previous.log "timed out"

# --- The stated bound is the number of items times the per-command timeout
# (plus its kill grace), and the script header states it.
grep -q "bound" "$collector" || fail "the collector's header does not state its bound"

# --- Usage errors exit 2 and call nothing.
dir="$work/usage"
mkdir -p "$dir/log"
: >"$dir/log/calls"
code=0
env PATH="$stubs:$PATH" STUB_LOG="$dir/log" "$collector" "$CTX" >/dev/null 2>&1 || code=$?
[ "$code" = 2 ] || fail "usage: one argument: exit $code, want 2"
[ ! -s "$dir/log/calls" ] || fail "usage: kubectl was called"
code=0
env PATH="$stubs:$PATH" STUB_LOG="$dir/log" COLLECT_DIAGNOSTICS_TIMEOUT=abc "$collector" "$CTX" "$dir/out" >/dev/null 2>&1 || code=$?
[ "$code" = 2 ] || fail "usage: a non-numeric timeout: exit $code, want 2"

if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "collect-diagnostics.test.sh: all passed"
