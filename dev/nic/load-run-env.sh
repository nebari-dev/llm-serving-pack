# Read the run directory record into the current bash shell. Source it:
#
#   . dev/nic/load-run-env.sh <run-dir>     (run-dir: dev/.nebari)
#
# Sets and exports NIC_TAG, NIC_DOMAIN, NIC_PROJECT and NIC_VERSION_OVERRIDE
# from <run-dir>/run.env, and the values that follow from the project name by
# NIC's rules (Q98): NIC_CONTEXT=kind-$NIC_PROJECT (kube context),
# NIC_CLUSTER=$NIC_PROJECT (kind cluster name, for `kind load`) and
# NIC_GITOPS_DIR=$HOME/.nic/gitops/$NIC_PROJECT.
#
# Returns non-zero, naming the file and dev/nic/write-run-env.sh, when the file
# or one of the four keys is missing. A key is checked for being defined, never
# for being non-empty (Q99): NIC_VERSION_OVERRIDE is empty on a run that used
# the latest NIC release. Values already in the environment do not count; only
# the file does. The file is parsed, not executed.

_nic_load_run_env() {
  local dir="${1:-}" file key value line
  if [ -z "$dir" ]; then
    echo "load-run-env.sh: usage: . dev/nic/load-run-env.sh <run-dir>" >&2
    return 2
  fi
  file="$dir/run.env"
  if [ ! -f "$file" ]; then
    echo "load-run-env.sh: $file not found; it is written by dev/nic/write-run-env.sh (run make -C dev nebari-up)" >&2
    return 1
  fi
  unset NIC_TAG NIC_DOMAIN NIC_PROJECT NIC_VERSION_OVERRIDE
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in '' | '#'*) continue ;; esac
    key="${line%%=*}"
    value="${line#*=}"
    case "$key" in
      NIC_TAG | NIC_DOMAIN | NIC_PROJECT | NIC_VERSION_OVERRIDE) export "$key=$value" ;;
    esac
  done <"$file"
  for key in NIC_TAG NIC_DOMAIN NIC_PROJECT NIC_VERSION_OVERRIDE; do
    if [ -z "${!key+x}" ]; then
      echo "load-run-env.sh: $file has no $key; it is written by dev/nic/write-run-env.sh (run make -C dev nebari-up)" >&2
      return 1
    fi
  done
  export NIC_CONTEXT="kind-$NIC_PROJECT"
  export NIC_CLUSTER="$NIC_PROJECT"
  export NIC_GITOPS_DIR="$HOME/.nic/gitops/$NIC_PROJECT"
}
# Not a bare call: under set -e, bash 3.2 (macOS) exits right here when it
# fails, even when the caller wrote `. load-run-env.sh ... || handler`.
_nic_load_run_env "$@" && _nic_load_run_env_rc=0 || _nic_load_run_env_rc=$?
unset -f _nic_load_run_env
eval "unset _nic_load_run_env_rc; return $_nic_load_run_env_rc"
