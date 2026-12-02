#!/usr/bin/env bash
# Make sure a group exists in the `nebari` realm of NIC's Keycloak
# (installation.md 7.2: the pack references the `llm` group and does not
# create it).
#
#   dev/nic/keycloak-group.sh <kube-context> <group>
#
# Reads the admin user and password from the Secret keycloak-admin-credentials
# in the keycloak namespace (keys admin-username and admin-password, the names
# installation.md 7.2 gives) and runs Keycloak's own admin CLI, kcadm.sh, in
# the Keycloak pod (StatefulSet keycloak-keycloakx) against
# http://localhost:8080, the in-cluster URL with NIC v0.19.0's empty base
# path. The credentials reach the pod on stdin, never in an argument of
# kubectl; kcadm keeps its token in a temp config file it removes on exit. The
# group is created only when no group of exactly that name exists, so a second
# run changes nothing. Prints `group <name>: created` or `group <name>: exists`.
# Every kubectl call names <kube-context>.
#
# NIC creates Keycloak late and `make nebari-up` returns while NIC's
# Applications are still converging, so before anything else it waits for the
# StatefulSet keycloak/keycloak-keycloakx to be rolled out (the rule of
# `kubectl rollout status` for a StatefulSet, read from its status:
# generation observed, readyReplicas at spec.replicas and at least 1, the
# current revision equal to the update revision) and then for the Secret to
# hold both keys. NotFound counts as not ready and is waited for. Each wait is
# bounded by KEYCLOAK_TIMEOUT seconds (default 600; Keycloak took about 100 s
# from pod creation to Ready on a fresh local cluster), polling every
# KEYCLOAK_INTERVAL seconds (default 5), and prints `ready after Ns: <what>`.
# A timeout exits 1, naming what it waited for and what it last saw; nothing
# is run in the pod.
set -euo pipefail

me="keycloak-group.sh"
if [ $# -ne 2 ]; then
  echo "usage: $me <kube-context> <group>" >&2
  exit 2
fi
context="$1"
group="$2"
realm=nebari
if [ -z "$context" ]; then
  echo "$me: empty kube context" >&2
  exit 2
fi
if ! [[ "$group" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ ]]; then
  echo "$me: '$group' is not a plain group name ([A-Za-z0-9._-])" >&2
  exit 1
fi

timeout="${KEYCLOAK_TIMEOUT:-600}" interval="${KEYCLOAK_INTERVAL:-5}"
[[ "$timeout" =~ ^[0-9]+$ ]] || { echo "$me: KEYCLOAK_TIMEOUT [$timeout] is not a whole number of seconds" >&2; exit 1; }
[[ "$interval" =~ ^[0-9]+(\.[0-9]+)?$ ]] || { echo "$me: KEYCLOAK_INTERVAL [$interval] is not a number of seconds" >&2; exit 1; }

kc=(kubectl --context "$context" -n keycloak)
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
err() { tail -n 1 "$work/err" 2>/dev/null; }

detail=""
wait_for() { # wait_for <what> <check>: <check> returns 0 when ready, sets $detail
  local what="$1" check="$2" start=$SECONDS
  until "$check"; do
    if [ $((SECONDS - start)) -ge "$timeout" ]; then
      echo "$me: timed out after ${timeout}s waiting for $what: $detail; nothing run in Keycloak" >&2
      exit 1
    fi
    sleep "$interval"
  done
  echo "$me: ready after $((SECONDS - start))s: $what"
}

statefulset_ready() {
  local j
  j=$("${kc[@]}" get statefulset keycloak-keycloakx -o json 2>"$work/err") ||
    { detail="not found or unreadable: $(err)"; return 1; }
  detail=$(jq -r '(.spec.replicas // 1) as $want | (.status // {}) as $s
    | if ($s.observedGeneration // 0) < .metadata.generation then "generation \(.metadata.generation) not observed yet"
      elif ($s.readyReplicas // 0) < $want or ($s.readyReplicas // 0) < 1 then "\($s.readyReplicas // 0) of \($want) replicas ready"
      elif (.spec.updateStrategy.type // "RollingUpdate") == "RollingUpdate"
           and ($s.currentRevision // "") != ($s.updateRevision // "") then "revision \($s.updateRevision // "?") not rolled out (current \($s.currentRevision // "?"))"
      else "rolled out" end' <<<"$j")
  [ "$detail" = "rolled out" ]
}

secret_ready() {
  local j
  j=$("${kc[@]}" get secret keycloak-admin-credentials -o json 2>"$work/err") ||
    { detail="not found or unreadable: $(err)"; return 1; }
  jq -r '.data["admin-username"] // ""' <<<"$j" | base64 -d >"$work/user"
  jq -r '.data["admin-password"] // ""' <<<"$j" | base64 -d >"$work/password"
  [ -s "$work/user" ] && [ -s "$work/password" ] ||
    { detail="admin-username or admin-password missing or empty"; return 1; }
}

wait_for "StatefulSet keycloak/keycloak-keycloakx rolled out with a ready replica" statefulset_ready
wait_for "Secret keycloak/keycloak-admin-credentials with admin-username and admin-password" secret_ready
user="$(cat "$work/user")"
password="$(cat "$work/password")"

# Runs in the Keycloak pod: $1 realm, $2 group; stdin: user, then password.
# shellcheck disable=SC2016 # expanded in the pod, not here
in_pod='set -euo pipefail
IFS= read -r user
IFS= read -r password
cfg="$(mktemp)"
trap '\''rm -f "$cfg"'\'' EXIT
kcadm=/opt/keycloak/bin/kcadm.sh
"$kcadm" config credentials --config "$cfg" --server http://localhost:8080 --realm master \
  --user "$user" --password "$password" >/dev/null
names="$("$kcadm" get groups --config "$cfg" -r "$1" -q search="$2" -q exact=true --fields name --format csv --noquotes)"
if printf "%s\n" "$names" | grep -qxF -- "$2"; then
  echo "group $2: exists"
else
  "$kcadm" create groups --config "$cfg" -r "$1" -s name="$2" >/dev/null
  echo "group $2: created"
fi'

printf '%s\n%s\n' "$user" "$password" |
  "${kc[@]}" exec -i statefulset/keycloak-keycloakx -- bash -c "$in_pod" kcgroup "$realm" "$group"
