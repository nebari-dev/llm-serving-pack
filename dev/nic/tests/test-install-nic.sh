#!/usr/bin/env bash
# Tests for dev/nic/install-nic.sh <tag> <dest-dir> (Q29): the release tarball
# is used only when its SHA-256 matches the release's checksums.txt.
#
#   bash dev/nic/tests/test-install-nic.sh
#
# The release is a fake directory handed over with the GH_RELEASE_DIR test hook,
# so no network and no gh are needed.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
installer="$(cd "$here/.." && pwd)/install-nic.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fails=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1" >&2; fails=$((fails + 1)); }
check() { local name="$1"; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }

case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) echo "unsupported OS" >&2; exit 1 ;; esac
case "$(uname -m)" in x86_64 | amd64) arch=x86_64 ;; aarch64 | arm64) arch=arm64 ;; *) echo "unsupported arch" >&2; exit 1 ;; esac
asset="nebari-infrastructure-core_0.19.0_${os}_${arch}.tar.gz"

sha256() { if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi; }

# A release dir holding a tarball with a fake `nic` and a checksums.txt.
make_release() { # make_release DIR CHECKSUM_MODE(good|bad|missing)
  local dir="$1" mode="$2" src
  src="$(mktemp -d "$work/src.XXXX")"
  mkdir -p "$dir"
  printf '#!/bin/sh\necho fake nic "$@"\n' >"$src/nic"
  chmod +x "$src/nic"
  echo "readme" >"$src/README.md"
  tar -czf "$dir/$asset" -C "$src" nic README.md
  local sum
  sum="$(sha256 "$dir/$asset")"
  case "$mode" in
    good) printf '%s  %s\n%s  %s\n' "0000000000000000000000000000000000000000000000000000000000000000" "other.tar.gz" "$sum" "$asset" >"$dir/checksums.txt" ;;
    bad) printf '%s  %s\n' "$(printf '%s' "$sum" | tr '0-9a-f' '1-9a-f0')" "$asset" >"$dir/checksums.txt" ;;
    missing) printf '%s  %s\n' "$sum" "something-else.tar.gz" >"$dir/checksums.txt" ;;
  esac
}

# --- a tarball that matches checksums.txt is accepted
make_release "$work/rel-good" good
out="$(GH_RELEASE_DIR="$work/rel-good" "$installer" v0.19.0 "$work/dest-good" 2>"$work/err")"
rc=$?
check "matching checksum: exit 0" [ "$rc" -eq 0 ]
check "matching checksum: prints the binary path" [ "$out" = "$work/dest-good/nic" ]
check "matching checksum: binary is executable" [ -x "$work/dest-good/nic" ]
check "matching checksum: binary runs" [ "$("$work/dest-good/nic" version)" = "fake nic version" ]

# --- a tarball whose hash differs is refused, and no binary is installed
make_release "$work/rel-bad" bad
out="$(GH_RELEASE_DIR="$work/rel-bad" "$installer" v0.19.0 "$work/dest-bad" 2>"$work/err")"
rc=$?
check "differing checksum: refused" [ "$rc" -ne 0 ]
check "differing checksum: prints no path" [ -z "$out" ]
check "differing checksum: names the asset" grep -q "$asset" "$work/err"
check "differing checksum: no binary" [ ! -e "$work/dest-bad/nic" ]

# --- a tarball checksums.txt does not list is refused
make_release "$work/rel-missing" missing
out="$(GH_RELEASE_DIR="$work/rel-missing" "$installer" v0.19.0 "$work/dest-missing" 2>"$work/err")"
rc=$?
check "asset not in checksums.txt: refused" [ "$rc" -ne 0 ]
check "asset not in checksums.txt: no binary" [ ! -e "$work/dest-missing/nic" ]

# --- a refused install over an earlier binary removes it, so the caller never
# runs a binary this call did not verify
cp -r "$work/dest-good" "$work/dest-again"
GH_RELEASE_DIR="$work/rel-bad" "$installer" v0.19.0 "$work/dest-again" >/dev/null 2>&1
check "refused install over an earlier binary: binary removed" [ ! -e "$work/dest-again/nic" ]

if [ "$fails" -gt 0 ]; then
  echo "$fails check(s) failed" >&2
  exit 1
fi
