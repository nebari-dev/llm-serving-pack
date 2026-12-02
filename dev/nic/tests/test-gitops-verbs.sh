#!/usr/bin/env bash
# Tests for the two GitOps verbs, dev/nic/add-overlay.sh and
# dev/nic/add-access-log.sh (spec Test approach row "Provisioning verbs"; Q57,
# Q93, Q97): a second run with the same input exits 0 and makes no commit; a
# changed input makes exactly one commit; add-overlay.sh writes only under
# values/<app>/overlays/; nothing is written under apps/ and no pack directory
# is created; the access-log entry is replaced, not duplicated; both commit
# unsigned with the fixed identity `llm-serving-pack journeys
# <journeys@nebari.invalid>`, also where git has no identity at all.
#
#   bash dev/nic/tests/test-gitops-verbs.sh
#
# Works on a temp git repo shaped like NIC's GitOps repo. Needs bash, git, yq
# (mikefarah v4) and jq; no cluster.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
nic="$(cd "$here/.." && pwd)"
root="$(cd "$nic/../.." && pwd)"
add_overlay="$nic/add-overlay.sh"
add_access_log="$nic/add-access-log.sh"
example_overlay="$root/examples/envoy-gateway-overlay.yaml"
example_log="$root/examples/usage-access-log.yaml"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
eq() { [ "$1" = "$2" ] || { echo "     got [$1], want [$2]" >&2; return 1; }; }

# A GitOps repo shaped like ~/.nic/gitops/<project> at NIC v0.19.0: apps/,
# values/envoy-gateway/base.yaml and manifests/networking/envoyproxy.yaml
# (NIC's file, trimmed of its comments).
repo="$work/gitops"
g() { git -C "$repo" "$@"; }
mkdir -p "$repo/apps" "$repo/values/envoy-gateway" "$repo/manifests/networking"
g init -q -b main
g config user.name test
g config user.email test@example.test
# Signing is on with a key and a gpg that cannot sign, so a verb commit that
# does not pass -c commit.gpgsign=false fails; the test's own commits pass it.
g config commit.gpgsign true
g config user.signingkey 0000000000000000
g config gpg.program "$work/no-gpg"
printf '#!/bin/sh\necho "no-gpg: refusing to sign" >&2\nexit 1\n' >"$work/no-gpg"
chmod +x "$work/no-gpg"
echo "kind: Application" >"$repo/apps/envoy-gateway.yaml"
echo "config: {}" >"$repo/values/envoy-gateway/base.yaml"
cat >"$repo/manifests/networking/envoyproxy.yaml" <<'YAML'
# Sizing for the provisioned Envoy data-plane pods.
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata:
  name: nebari-proxy-config
  namespace: envoy-gateway-system
  labels:
    app.kubernetes.io/name: envoy-gateway
    app.kubernetes.io/managed-by: nebari-infrastructure-core
spec:
  provider:
    type: Kubernetes
    kubernetes:
      envoyDeployment:
        container:
          resources:
            requests:
              cpu: 100m
              memory: 128Mi
            limits:
              memory: 512Mi
      envoyService:
        # A fixed name.
        name: nebari-gateway
        type: NodePort
        externalTrafficPolicy: Cluster
        patch:
          type: StrategicMerge
          value:
            spec:
              ports:
                - port: 80
                  nodePort: 30080
                - port: 443
                  nodePort: 30443
YAML
g add -A
g -c commit.gpgsign=false commit -q -m bootstrap
cp "$repo/manifests/networking/envoyproxy.yaml" "$work/envoyproxy.orig.yaml"

head_of() { g rev-parse HEAD; }
count_commits() { g rev-list --count HEAD; }
changed_in_last_commit() { g diff-tree --no-commit-id --name-only -r HEAD; }
dirs_snapshot() { (cd "$repo" && find . -path ./.git -prune -o -type d -print | sort); }
tracked_snapshot() { g ls-files | sort; }

run() { # run SCRIPT ARGS...
  "$@" >"$work/out" 2>&1
  rc=$?
}

# --- add-overlay.sh -------------------------------------------------------
overlay_rel="values/envoy-gateway/overlays/20-ai-gateway.yaml"
dirs_before="$(dirs_snapshot)"
n0="$(count_commits)"
run "$add_overlay" "$repo" envoy-gateway "$example_overlay" 20-ai-gateway.yaml
check "overlay first run: exit 0" [ "$rc" -eq 0 ]
check "overlay first run: exactly one commit" eq "$(count_commits)" "$((n0 + 1))"
check "overlay first run: file equals the source" cmp -s "$repo/$overlay_rel" "$example_overlay"
check "overlay first run: the commit touches only the overlay file" eq "$(changed_in_last_commit)" "$overlay_rel"
check "overlay commit is unsigned and committed through git (clean tree after)" \
  eq "$(g status --porcelain)" ""
check "overlay commit made with signing on in the repo: unsigned" eq "$(g log -1 --format=%G?)" "N"
check "overlay first run: only values/envoy-gateway/overlays is a new directory" \
  eq "$(comm -13 <(echo "$dirs_before") <(dirs_snapshot))" "./values/envoy-gateway/overlays"

h1="$(head_of)"
run "$add_overlay" "$repo" envoy-gateway "$example_overlay" 20-ai-gateway.yaml
check "overlay second run: exit 0" [ "$rc" -eq 0 ]
check "overlay second run: no commit" eq "$(head_of)" "$h1"
check "overlay second run: says nothing changed" grep -qi "unchanged" "$work/out"

sed 's/port: 1063/port: 1064/' "$example_overlay" >"$work/changed-overlay.yaml"
run "$add_overlay" "$repo" envoy-gateway "$work/changed-overlay.yaml" 20-ai-gateway.yaml
check "overlay changed input: exit 0" [ "$rc" -eq 0 ]
check "overlay changed input: exactly one commit" eq "$(count_commits)" "$((n0 + 2))"
check "overlay changed input: file equals the new source" cmp -s "$repo/$overlay_rel" "$work/changed-overlay.yaml"
check "overlay changed input: the commit touches only the overlay file" eq "$(changed_in_last_commit)" "$overlay_rel"
h2="$(head_of)"
run "$add_overlay" "$repo" envoy-gateway "$work/changed-overlay.yaml" 20-ai-gateway.yaml
check "overlay changed input, again: no commit" eq "$(head_of)" "$h2"

# Another app writes under its own overlays directory only.
run "$add_overlay" "$repo" keycloak "$example_overlay" 30-x.yaml
check "overlay other app: exit 0" [ "$rc" -eq 0 ]
check "overlay other app: the commit touches only values/keycloak/overlays/30-x.yaml" \
  eq "$(changed_in_last_commit)" "values/keycloak/overlays/30-x.yaml"

# An unrelated dirty file in the GitOps repo is not committed by the verb.
echo "# local edit" >>"$repo/apps/envoy-gateway.yaml"
cp "$example_overlay" "$work/third.yaml"; echo "# third" >>"$work/third.yaml"
run "$add_overlay" "$repo" envoy-gateway "$work/third.yaml" 20-ai-gateway.yaml
check "overlay with a dirty apps/ file: exit 0" [ "$rc" -eq 0 ]
check "overlay with a dirty apps/ file: the commit touches only the overlay file" \
  eq "$(changed_in_last_commit)" "$overlay_rel"
check "overlay with a dirty apps/ file: apps/ left as it was (still dirty, not committed)" \
  eq "$(g status --porcelain)" " M apps/envoy-gateway.yaml"
g checkout -q -- apps/envoy-gateway.yaml

# Refusals: nothing written, no commit.
h3="$(head_of)"; tracked3="$(tracked_snapshot)"; dirs3="$(dirs_snapshot)"
for bad in "../escape.yaml" "a/b.yaml" "" ".hidden.yaml" ".." "x.txt"; do
  run "$add_overlay" "$repo" envoy-gateway "$example_overlay" "$bad"
  check "overlay name [$bad]: refused" [ "$rc" -ne 0 ]
done
for bad in "../apps" "a/b" "" ".." "Envoy_Gateway"; do
  run "$add_overlay" "$repo" "$bad" "$example_overlay" 20-ai-gateway.yaml
  check "app name [$bad]: refused" [ "$rc" -ne 0 ]
done
run "$add_overlay" "$repo" envoy-gateway "$work/missing.yaml" 20-ai-gateway.yaml
check "overlay missing source: refused" [ "$rc" -ne 0 ]
run "$add_overlay" "$work/not-a-repo" envoy-gateway "$example_overlay" 20-ai-gateway.yaml
check "overlay gitops dir missing: refused" [ "$rc" -ne 0 ]
check "refusals: no commit" eq "$(head_of)" "$h3"
check "refusals: no file added" eq "$(tracked_snapshot)" "$tracked3"
check "refusals: no directory created" eq "$(dirs_snapshot)" "$dirs3"
check "refusals: clean tree" eq "$(g status --porcelain)" ""
"$add_overlay" "$repo" envoy-gateway "$example_overlay" >/dev/null 2>&1
check "overlay three arguments: usage error (exit 2)" [ "$?" -eq 2 ]

# --- add-access-log.sh ----------------------------------------------------
ep_rel="manifests/networking/envoyproxy.yaml"
ep="$repo/$ep_rel"
svc=nebari-llm-serving-usage-collector
ns=nebari-llm-serving-system

# The entry the verb must write: the example's one settings entry with the
# OTLP sink's backendRef pointed at <svc>.<ns>, as JSON with sorted keys.
want_entry() { # want_entry SVC NS
  SVC="$1" NS="$2" yq -o json -I0 '
    .spec.telemetry.accessLog.settings[0]
    | (.sinks[] | select(.type == "OpenTelemetry") | .openTelemetry.backendRefs[0].name) = strenv(SVC)
    | (.sinks[] | select(.type == "OpenTelemetry") | .openTelemetry.backendRefs[0].namespace) = strenv(NS)
  ' "$example_log" | jq -S -c .
}
# Entries whose OpenTelemetry sink names <svc>.<ns>: the identity.
entries_for() { # entries_for SVC NS
  yq -o json "$ep" | jq -S -c --arg svc "$1" --arg ns "$2" '
    [(.spec.telemetry.accessLog.settings // [])[]
     | select(any(.sinks[]?; .type == "OpenTelemetry"
         and any(.openTelemetry.backendRefs[]?; .name == $svc and .namespace == $ns)))]'
}
all_entries() { yq -o json "$ep" | jq -S -c '.spec.telemetry.accessLog.settings // []'; }
rest_of() { yq -o json "$1" | jq -S -c 'del(.spec.telemetry)'; }

n0="$(count_commits)"
dirs_before="$(dirs_snapshot)"; tracked_before="$(tracked_snapshot)"
run "$add_access_log" "$repo" "$svc" "$ns"
check "access log first run: exit 0" [ "$rc" -eq 0 ]
check "access log first run: exactly one commit" eq "$(count_commits)" "$((n0 + 1))"
check "access log first run: the commit touches only envoyproxy.yaml" eq "$(changed_in_last_commit)" "$ep_rel"
check "access log first run: exactly one entry" eq "$(all_entries | jq length)" "1"
check "access log first run: the entry is the example's, sink at <svc>.<ns>" \
  eq "$(entries_for "$svc" "$ns" | jq -c '.[0]')" "$(want_entry "$svc" "$ns")"
check "access log first run: nothing else in the EnvoyProxy changed" \
  eq "$(rest_of "$ep")" "$(rest_of "$work/envoyproxy.orig.yaml")"
check "access log first run: NIC's comments kept" grep -q "# A fixed name." "$ep"
check "access log first run: no directory or file added" \
  eq "$(dirs_snapshot) $(tracked_snapshot)" "$dirs_before $tracked_before"
check "access log first run: clean tree" eq "$(g status --porcelain)" ""
check "access log commit made with signing on in the repo: unsigned" eq "$(g log -1 --format=%G?)" "N"

h1="$(head_of)"
run "$add_access_log" "$repo" "$svc" "$ns"
check "access log second run: exit 0" [ "$rc" -eq 0 ]
check "access log second run: no commit" eq "$(head_of)" "$h1"
check "access log second run: still one entry" eq "$(all_entries | jq length)" "1"
check "access log second run: says nothing changed" grep -qi "unchanged" "$work/out"

# A changed entry in the repo (same identity) is replaced, in one commit.
yq -i '.spec.telemetry.accessLog.settings[0].format.json.extra = "x"' "$ep"
g -c commit.gpgsign=false commit -q -am "hand edit"
n1="$(count_commits)"
run "$add_access_log" "$repo" "$svc" "$ns"
check "access log changed entry: exit 0" [ "$rc" -eq 0 ]
check "access log changed entry: exactly one commit" eq "$(count_commits)" "$((n1 + 1))"
check "access log changed entry: replaced, one entry" eq "$(all_entries | jq length)" "1"
check "access log changed entry: back to the example's" \
  eq "$(entries_for "$svc" "$ns" | jq -c '.[0]')" "$(want_entry "$svc" "$ns")"

# Two entries of the same identity (a hand-made duplicate) become one.
yq -i '.spec.telemetry.accessLog.settings += [.spec.telemetry.accessLog.settings[0]]' "$ep"
g -c commit.gpgsign=false commit -q -am "duplicate"
run "$add_access_log" "$repo" "$svc" "$ns"
check "access log duplicate: exit 0" [ "$rc" -eq 0 ]
check "access log duplicate: one entry left" eq "$(all_entries | jq length)" "1"

# An entry of another identity (another collector, or the user's own) is kept,
# in front of ours, and a second run changes nothing.
yq -i '.spec.telemetry.accessLog.settings = [{"sinks": [{"type": "File", "file": {"path": "/dev/stdout"}}]}] + .spec.telemetry.accessLog.settings' "$ep"
g -c commit.gpgsign=false commit -q -am "user entry"
h4="$(head_of)"
run "$add_access_log" "$repo" "$svc" "$ns"
check "access log with a user entry: exit 0" [ "$rc" -eq 0 ]
check "access log with a user entry: no commit (ours already there)" eq "$(head_of)" "$h4"
check "access log with a user entry: two entries, the user's first" \
  eq "$(all_entries | jq -c '[length, .[0].sinks[0].type]')" '[2,"File"]'
run "$add_access_log" "$repo" other-collector other-ns
check "access log for another collector: exit 0" [ "$rc" -eq 0 ]
check "access log for another collector: one commit" eq "$(count_commits)" "$(( $(g rev-list --count "$h4") + 1 ))"
check "access log for another collector: appended, ours kept" \
  eq "$(all_entries | jq length) $(entries_for "$svc" "$ns" | jq length) $(entries_for other-collector other-ns | jq length)" "3 1 1"

# A file without telemetry at all after a regeneration: the entry comes back.
cp "$work/envoyproxy.orig.yaml" "$ep"
g -c commit.gpgsign=false commit -q -am "Regenerate foundational ArgoCD applications"
run "$add_access_log" "$repo" "$svc" "$ns"
check "access log after a regeneration: exit 0" [ "$rc" -eq 0 ]
check "access log after a regeneration: one entry" eq "$(all_entries | jq length)" "1"

# Refusals: no commit.
h5="$(head_of)"
run "$add_access_log" "$repo" "" "$ns"
check "access log empty service: refused" [ "$rc" -ne 0 ]
run "$add_access_log" "$repo" "Bad_Name" "$ns"
check "access log invalid service name: refused" [ "$rc" -ne 0 ]
run "$add_access_log" "$repo" "$svc" "a.b"
check "access log invalid namespace: refused" [ "$rc" -ne 0 ]
run "$add_access_log" "$work/not-a-repo" "$svc" "$ns"
check "access log gitops dir missing: refused" [ "$rc" -ne 0 ]
check "access log argument refusals: no commit, clean tree" eq "$(head_of) $(g status --porcelain)" "$h5 "
yq -i '.metadata.name = "someone-else"' "$ep"; g -c commit.gpgsign=false commit -q -am "rename"
h6="$(head_of)"
run "$add_access_log" "$repo" "$svc" "$ns"
check "access log without EnvoyProxy nebari-proxy-config: refused" [ "$rc" -ne 0 ]
check "access log without EnvoyProxy nebari-proxy-config: names it" grep -q "nebari-proxy-config" "$work/out"
check "access log refusals: no commit" eq "$(head_of)" "$h6"
check "access log refusals: clean tree" eq "$(g status --porcelain)" ""
"$add_access_log" "$repo" "$svc" >/dev/null 2>&1
check "access log two arguments: usage error (exit 2)" [ "$?" -eq 2 ]

# --- the commit identity: fixed, so a CI runner with no git identity commits --
# A repo with no user.name or user.email, no global or system config, HOME a
# temp dir, the GIT_AUTHOR_*/GIT_COMMITTER_* variables unset, and
# user.useConfigOnly so git does not make an identity up from the host: a
# commit without the verbs' own identity fails here.
idrepo="$work/gitops-noid"
mkdir -p "$idrepo/manifests/networking" "$work/idhome"
cp "$work/envoyproxy.orig.yaml" "$idrepo/manifests/networking/envoyproxy.yaml"
noid() {
  env -u GIT_AUTHOR_NAME -u GIT_AUTHOR_EMAIL -u GIT_COMMITTER_NAME -u GIT_COMMITTER_EMAIL -u EMAIL \
    HOME="$work/idhome" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$@"
}
gi() { noid git -C "$idrepo" "$@"; }
gi init -q -b main
gi config user.useConfigOnly true
gi config commit.gpgsign true
gi config user.signingkey 0000000000000000
gi config gpg.program "$work/no-gpg"
gi add -A
gi -c user.name=bootstrap -c user.email=bootstrap@example.test -c commit.gpgsign=false commit -q -m bootstrap
check "no identity: a plain commit fails here" \
  bash -c "! env -u GIT_AUTHOR_NAME -u GIT_AUTHOR_EMAIL -u GIT_COMMITTER_NAME -u GIT_COMMITTER_EMAIL -u EMAIL \
    HOME='$work/idhome' GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    git -C '$idrepo' -c commit.gpgsign=false commit -q --allow-empty -m probe 2>/dev/null"
ident='llm-serving-pack journeys <journeys@nebari.invalid>'
run noid "$add_overlay" "$idrepo" envoy-gateway "$example_overlay" 20-ai-gateway.yaml
check "no identity, overlay: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "no identity, overlay: author" eq "$(gi log -1 --format='%an <%ae>')" "$ident"
check "no identity, overlay: committer" eq "$(gi log -1 --format='%cn <%ce>')" "$ident"
check "no identity, overlay: unsigned" eq "$(gi log -1 --format=%G?)" "N"
run noid "$add_access_log" "$idrepo" "$svc" "$ns"
check "no identity, access log: exit 0" [ "$rc" -eq 0 ] || sed 's/^/     out: /' "$work/out" >&2
check "no identity, access log: author" eq "$(gi log -1 --format='%an <%ae>')" "$ident"
check "no identity, access log: committer" eq "$(gi log -1 --format='%cn <%ce>')" "$ident"
check "no identity, access log: the commit touches only envoyproxy.yaml" \
  eq "$(gi diff-tree --no-commit-id --name-only -r HEAD)" "$ep_rel"
# A repo that has an identity of its own gets the same fixed one.
check "repo with an identity: the verbs' commits carry the fixed author" \
  eq "$(g log -1 --format='%an <%ae>' -- "$overlay_rel")" "$ident"

# --- no verb wrote under apps/ in this whole file ---------------------------
check "nothing under apps/ was ever committed after bootstrap" \
  eq "$(g log --format= --name-only "$(g rev-list --max-parents=0 HEAD)"..HEAD -- apps | sort -u)" ""

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
