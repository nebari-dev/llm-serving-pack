#!/usr/bin/env bash
# Run every dev/nic/tests/test-*.sh and exit non-zero if any of them fails.
#
#   bash dev/nic/tests/run.sh
#
# The tests need no cluster and no network: each one uses stubs, temp files and
# the real scripts under dev/nic/.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
failed=()
ran=0
for t in "$here"/test-*.sh; do
  [ -e "$t" ] || continue
  ran=$((ran + 1))
  echo "=== $(basename "$t")"
  if bash "$t"; then
    echo "--- PASS $(basename "$t")"
  else
    echo "--- FAIL $(basename "$t")"
    failed+=("$(basename "$t")")
  fi
done

if [ "$ran" -eq 0 ]; then
  echo "no test-*.sh found in $here" >&2
  exit 1
fi
if [ "${#failed[@]}" -gt 0 ]; then
  echo "FAILED (${#failed[@]} of $ran): ${failed[*]}" >&2
  exit 1
fi
echo "all $ran dev/nic test files passed"
