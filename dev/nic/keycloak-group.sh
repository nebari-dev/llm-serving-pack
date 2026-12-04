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
# kubectl. In the pod the password goes to `kcadm.sh config credentials` in
# its environment as KC_CLI_PASSWORD, never in an argument: kcadm reads that
# variable when --password is absent (Keycloak 26.8.1,
# integration/client-cli/admin-cli/src/main/java/org/keycloak/client/cli/common/BaseConfigCredentialsCmd.java:104-110),
# and without it would prompt, which needs a console (a password piped to it
# is refused with "Console is not active, but password is required"). The
# script keeps the token in a temp config file it removes on exit. The
# group is created only when no group of exactly that name exists, so a second
# run changes nothing. Prints `group <name>: created` or `group <name>: exists`.
# Every kubectl call names <kube-context>.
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

kc=(kubectl --context "$context" -n keycloak)
secret_key() {
  "${kc[@]}" get secret keycloak-admin-credentials -o "jsonpath={.data.$1}" | base64 -d
}
user="$(secret_key admin-username)"
password="$(secret_key admin-password)"
if [ -z "$user" ] || [ -z "$password" ]; then
  echo "$me: Secret keycloak/keycloak-admin-credentials has no admin-username or admin-password" >&2
  exit 1
fi

# Runs in the Keycloak pod: $1 realm, $2 group; stdin: user, then password.
# shellcheck disable=SC2016 # expanded in the pod, not here
in_pod='set -euo pipefail
IFS= read -r user
IFS= read -r password
cfg="$(mktemp)"
trap '\''rm -f "$cfg"'\'' EXIT
kcadm=/opt/keycloak/bin/kcadm.sh
KC_CLI_PASSWORD="$password" "$kcadm" config credentials --config "$cfg" --server http://localhost:8080 \
  --realm master --user "$user" </dev/null >/dev/null
names="$("$kcadm" get groups --config "$cfg" -r "$1" -q search="$2" -q exact=true --fields name --format csv --noquotes)"
if printf "%s\n" "$names" | grep -qxF -- "$2"; then
  echo "group $2: exists"
else
  "$kcadm" create groups --config "$cfg" -r "$1" -s name="$2" >/dev/null
  echo "group $2: created"
fi'

printf '%s\n%s\n' "$user" "$password" |
  "${kc[@]}" exec -i statefulset/keycloak-keycloakx -- bash -c "$in_pod" kcgroup "$realm" "$group"
