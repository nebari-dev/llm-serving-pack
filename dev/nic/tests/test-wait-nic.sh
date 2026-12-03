#!/usr/bin/env bash
# Tests for dev/nic/wait-nic.sh <kube-context>, the convergence wait `make
# nebari-up` runs after `nic deploy`. It mirrors deploy-nebari-action v0.4.0's
# `wait` (src/nic.ts waitForApplications, lines 408-636): converged means at
# least one Application, nebari-root Synced and every Application Healthy, and
# that state must hold for 3 consecutive polls with an unchanged set of
# Application names. Checks:
#   - a converged state passes after exactly 3 polls, printing the duration;
#   - a poll that is not converged, or a changed Application set, restarts the
#     count;
#   - nebari-root missing or not Synced, an Application not Healthy, or no
#     Application at all is not converged;
#   - a Healthy but OutOfSync Application other than nebari-root does not stop
#     it (the action only warns), and it is named;
#   - a failed kubectl poll is retried;
#   - at the timeout it exits non-zero naming nebari-root's sync and each
#     Application not Healthy with its sync and health;
#   - NIC_WAIT_TIMEOUT defaults to 1200 and must be a positive integer;
#   - every kubectl call names the context.
#
#   bash dev/nic/tests/test-wait-nic.sh
#
# kubectl is a stub on PATH that answers poll N from file $work/polls/N (the
# last file again once they run out); no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
verb="$(cd "$here/.." && pwd)/wait-nic.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

mkdir -p "$work/bin"
log="$work/calls"
cat >"$work/bin/kubectl" <<STUB
#!/usr/bin/env bash
echo "kubectl \$*" >>'$log'
n=\$(grep -c . '$log')
f='$work/polls/'\$n
if [ ! -e "\$f" ]; then f="\$(ls '$work/polls' | sort -n | tail -n1)"; f='$work/polls/'\$f; fi
if [ "\$(head -n1 "\$f")" = FAIL ]; then echo "connection refused" >&2; exit 1; fi
cat "\$f"
STUB
chmod +x "$work/bin/kubectl"

# polls STATE...: poll 1 answers STATE 1, and so on. A STATE is a file of
# lines "name sync health namespace", or FAIL.
polls() {
  rm -rf "$work/polls"; mkdir -p "$work/polls"
  local i=0 s
  for s in "$@"; do i=$((i + 1)); printf '%s' "$s" >"$work/polls/$i"; done
}
ok_set=$'nebari-root Synced Healthy argocd\ncert-manager Synced Healthy cert-manager\nkeycloak Synced Healthy keycloak\n'
progressing=$'nebari-root Synced Healthy argocd\ncert-manager Synced Healthy cert-manager\nkeycloak Synced Progressing keycloak\n'
root_out=$'nebari-root OutOfSync Healthy argocd\ncert-manager Synced Healthy cert-manager\n'
no_root=$'cert-manager Synced Healthy cert-manager\nkeycloak Synced Healthy keycloak\n'
bigger_set=$'nebari-root Synced Healthy argocd\ncert-manager Synced Healthy cert-manager\nkeycloak Synced Healthy keycloak\nenvoy-gateway Synced Healthy envoy-gateway-system\n'
child_out=$'nebari-root Synced Healthy argocd\ngateway-config OutOfSync Healthy envoy-gateway-system\nhttproutes OutOfSync Healthy nebari-system\n'

run() {
  : >"$log"
  env -u NIC_WAIT_TIMEOUT PATH="$work/bin:$PATH" NIC_WAIT_POLL_INTERVAL=0.05 "$@" >"$work/out" 2>&1
  rc=$?
}
calls() { grep -c . "$log"; }

# --- converged from the first poll: done after 3 polls
polls "$ok_set"
run "$verb" kind-llm-nebari
check "converged: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "converged: exactly 3 polls" [ "$(calls)" -eq 3 ]
check "converged: every kubectl call names the context and argocd" \
  bash -c "! grep -v -- '^kubectl --context kind-llm-nebari -n argocd get applications.argoproj.io ' '$log'"
check "converged: says so with the count" grep -q "all 3 Applications Healthy and nebari-root Synced" "$work/out"
check "converged: prints the duration" grep -Eq "after [0-9]+s" "$work/out"
check "converged: says the default timeout" grep -q "up to 1200s" "$work/out"

# --- a poll that is not converged restarts the count
polls "$ok_set" "$progressing" "$ok_set"
run "$verb" kind-llm-nebari
check "flap: exit 0" [ "$rc" -eq 0 ]
check "flap: 2 + 3 polls" [ "$(calls)" -eq 5 ]

# --- a changed Application set restarts the count
polls "$ok_set" "$bigger_set"
run "$verb" kind-llm-nebari
check "set changed: exit 0" [ "$rc" -eq 0 ]
check "set changed: 1 + 3 polls" [ "$(calls)" -eq 4 ]

# --- failed polls are retried
polls FAIL FAIL "$ok_set"
run "$verb" kind-llm-nebari
check "kubectl failing at first: exit 0" [ "$rc" -eq 0 ]
check "kubectl failing at first: 2 + 3 polls" [ "$(calls)" -eq 5 ]
check "kubectl failing at first: says so" grep -q "connection refused" "$work/out"

# --- Healthy but OutOfSync children: converged, and named
polls "$child_out"
run "$verb" kind-llm-nebari
check "children OutOfSync, root Synced: exit 0" [ "$rc" -eq 0 ]
check "children OutOfSync: named" bash -c "grep -q 'gateway-config (OutOfSync)' '$work/out' && grep -q 'httproutes (OutOfSync)' '$work/out'"

# --- never converged: timeout, exit non-zero, naming what is not
polls "$progressing"
run NIC_WAIT_TIMEOUT=1 "$verb" kind-llm-nebari
check "Progressing: exit non-zero" [ "$rc" -ne 0 ]
check "Progressing: says the timeout" grep -q "not converged within 1s" "$work/out"
check "Progressing: names the Application with sync and health" grep -q "keycloak: sync=Synced health=Progressing" "$work/out"
check "Progressing: Healthy ones not listed" bash -c "! grep -q 'cert-manager: sync' '$work/out'"

polls "$root_out"
run NIC_WAIT_TIMEOUT=1 "$verb" kind-llm-nebari
check "nebari-root OutOfSync: exit non-zero" [ "$rc" -ne 0 ]
check "nebari-root OutOfSync: named" grep -q "nebari-root: sync=OutOfSync (must be Synced)" "$work/out"

polls "$no_root"
run NIC_WAIT_TIMEOUT=1 "$verb" kind-llm-nebari
check "no nebari-root: exit non-zero" [ "$rc" -ne 0 ]
check "no nebari-root: says so" grep -q "nebari-root: not found" "$work/out"

polls ""
run NIC_WAIT_TIMEOUT=1 "$verb" kind-llm-nebari
check "no Applications: exit non-zero" [ "$rc" -ne 0 ]
check "no Applications: says so" grep -q "no Applications found" "$work/out"

# --- the timeout and the arguments
for bad in 0 -5 abc 1.5 012; do
  polls "$ok_set"
  run NIC_WAIT_TIMEOUT="$bad" "$verb" kind-llm-nebari
  check "NIC_WAIT_TIMEOUT=[$bad]: refused" [ "$rc" -ne 0 ]
  check "NIC_WAIT_TIMEOUT=[$bad]: no kubectl call" [ ! -s "$log" ]
done
polls "$ok_set"
run NIC_WAIT_TIMEOUT=30 "$verb" kind-llm-nebari
check "NIC_WAIT_TIMEOUT=30: says it" grep -q "up to 30s" "$work/out"
run "$verb"
check "no context: usage exit 2" [ "$rc" -eq 2 ]
run "$verb" ""
check "empty context: usage exit 2" [ "$rc" -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
