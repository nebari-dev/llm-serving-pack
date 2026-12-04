#!/usr/bin/env bash
# Tests for dev/nic/apply-pack-app.sh, the local copy of the apply step of
# add-software-pack v0.4.0 (add-software-pack/action.yml:67-89; spec Q95).
# Pins the object it builds: the input Application plus a sync `operation`
# built from the Application's own sync policy.
#
#   bash dev/nic/tests/test-apply-pack-app.sh
#
# A stub kubectl on PATH records each call and the stdin of `apply`; the local
# YAML-to-JSON conversion (`kubectl patch --local`) is passed to the real
# kubectl with KUBECONFIG=/dev/null and its --context removed, so the test
# needs no cluster. The script must still name the context on that call: with
# a kubeconfig, `patch --local` looks up the Application type on the context's
# cluster. Needs bash, jq, yq and kubectl; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
apply="$(cd "$here/.." && pwd)/apply-pack-app.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

real_kubectl="$(command -v kubectl)" || { echo "kubectl not found" >&2; exit 1; }
mkdir -p "$work/bin"
calls="$work/calls"
applied="$work/applied"
cat >"$work/bin/kubectl" <<STUB
#!/usr/bin/env bash
echo "\$*" >>'$calls'
for a in "\$@"; do
  if [ "\$a" = "--local" ]; then
    args=(); skip=
    for b in "\$@"; do
      if [ -n "\$skip" ]; then skip=; continue; fi
      if [ "\$b" = "--context" ]; then skip=1; continue; fi
      args+=("\$b")
    done
    exec env KUBECONFIG=/dev/null '$real_kubectl' "\${args[@]}"
  fi
done
for a in "\$@"; do
  if [ "\$a" = "apply" ]; then
    n=\$(ls '$work' | grep -c '^applied\.' || true)
    cat >'$applied'.\$n
    echo "application.argoproj.io/\$(jq -r .metadata.name '$applied'.\$n)"
    exit 0
  fi
done
echo "stub kubectl: unexpected call: \$*" >&2
exit 1
STUB
chmod +x "$work/bin/kubectl"

run() { # run CONTEXT FILE
  : >"$calls"
  rm -f "$applied".*
  PATH="$work/bin:$PATH" "$apply" "$@" >"$work/out" 2>&1
  rc=$?
}
last_applied() { ls "$applied".* 2>/dev/null | tail -n 1; }

cat >"$work/app.yaml" <<'YAML'
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: nebari-llm-serving
  namespace: argocd
spec:
  project: nebari-apps
  source:
    repoURL: https://github.com/nebari-dev/llm-serving-pack.git
    path: charts/nebari-llm-serving
    targetRevision: 0123456789abcdef0123456789abcdef01234567
  destination:
    server: https://kubernetes.default.svc
    namespace: nebari-llm-serving-system
  syncPolicy:
    automated: { prune: true, selfHeal: true, allowEmpty: false }
    syncOptions: [CreateNamespace=true, ServerSideApply=true]
    retry:
      limit: 3
      backoff: { duration: 5s, factor: 2, maxDuration: 3m }
YAML
yq -o json "$work/app.yaml" >"$work/app.json"

# --- the applied object: the input plus the operation
run kind-test "$work/app.yaml"
check "apply: exit 0" [ "$rc" -eq 0 ]
obj="$(last_applied)"
check "exactly one object applied" eq "$(ls "$applied".* 2>/dev/null | wc -l | tr -d ' ')" "1"
check "applied object is the input plus .operation" \
  eq "$(jq -S -c 'del(.operation)' "$obj")" "$(jq -S -c . "$work/app.json")"
check "targetRevision untouched" \
  eq "$(jq -r .spec.source.targetRevision "$obj")" "0123456789abcdef0123456789abcdef01234567"
user1="$(jq -r '.operation.initiatedBy.username // ""' "$obj")"
check "operation.initiatedBy.username is set" [ -n "$user1" ]
check "operation.retry is spec.syncPolicy.retry" \
  eq "$(jq -S -c .operation.retry "$obj")" "$(jq -S -c .spec.syncPolicy.retry "$work/app.json")"
check "operation.sync.prune is spec.syncPolicy.automated.prune" eq "$(jq -c .operation.sync.prune "$obj")" "true"
check "operation.sync.syncOptions is spec.syncPolicy.syncOptions" \
  eq "$(jq -c .operation.sync.syncOptions "$obj")" '["CreateNamespace=true","ServerSideApply=true"]'
check "operation has exactly initiatedBy, retry and sync" \
  eq "$(jq -c '.operation | keys' "$obj")" '["initiatedBy","retry","sync"]'
check "operation.sync has exactly prune and syncOptions" \
  eq "$(jq -c '.operation.sync | keys' "$obj")" '["prune","syncOptions"]'
check "the apply names the given context" grep -q -- "--context kind-test" <(grep -w apply "$calls")
check "the apply runs in namespace argocd" grep -q -- "-n argocd" <(grep -w apply "$calls")
check "the patch --local call names the context" grep -q -- "--context kind-test" <(grep -- "--local" "$calls")
check "every kubectl call names the context" bash -c "[ -s '$calls' ] && ! grep -v -q -- '--context kind-test' '$calls'"
check "prints the applied name" grep -q "nebari-llm-serving" "$work/out"
check "prints the sync request id" grep -qF "$user1" "$work/out"

# --- a unique username on every call
run kind-test "$work/app.yaml"
user2="$(jq -r '.operation.initiatedBy.username // ""' "$(last_applied)")"
check "second call: a different username" [ -n "$user2" ] && [ "$user2" != "$user1" ]

# --- defaults when the sync policy names none
yq 'del(.spec.syncPolicy.retry) | del(.spec.syncPolicy.automated.prune)' "$work/app.yaml" >"$work/defaults.yaml"
run kind-test "$work/defaults.yaml"
obj="$(last_applied)"
check "no retry: limit 5" eq "$(jq -c .operation.retry "$obj")" '{"limit":5}'
check "no automated.prune: prune false" eq "$(jq -c .operation.sync.prune "$obj")" "false"
yq 'del(.spec.syncPolicy)' "$work/app.yaml" >"$work/nopolicy.yaml"
run kind-test "$work/nopolicy.yaml"
obj="$(last_applied)"
check "no sync policy: exit 0" [ "$rc" -eq 0 ]
check "no sync policy: retry limit 5, prune false, syncOptions null" \
  eq "$(jq -c '[.operation.retry, .operation.sync.prune, .operation.sync.syncOptions]' "$obj")" '[{"limit":5},false,null]'

# --- refusals: nothing applied
{ cat "$work/app.yaml"; echo "---"; cat "$work/app.yaml"; } >"$work/two.yaml"
run kind-test "$work/two.yaml"
check "two documents: refused" [ "$rc" -ne 0 ]
check "two documents: nothing applied" [ -z "$(last_applied)" ]
check "two documents: says why" grep -q "exactly one Argo CD Application" "$work/out"
cat >"$work/cm.yaml" <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: not-an-application
data: {}
YAML
run kind-test "$work/cm.yaml"
check "a non-Application: refused" [ "$rc" -ne 0 ]
check "a non-Application: nothing applied" [ -z "$(last_applied)" ]
run kind-test "$work/missing.yaml"
check "a missing file: refused" [ "$rc" -ne 0 ]
check "a missing file: nothing applied" [ -z "$(last_applied)" ]
run "" "$work/app.yaml"
check "an empty context: refused" [ "$rc" -ne 0 ]
check "an empty context: nothing applied" [ -z "$(last_applied)" ]
PATH="$work/bin:$PATH" "$apply" kind-test >/dev/null 2>&1
check "one argument: usage error (exit 2)" [ "$?" -eq 2 ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
