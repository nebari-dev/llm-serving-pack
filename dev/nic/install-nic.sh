#!/usr/bin/env bash
# Download the `nic` binary of a NIC release and verify it before use (Q29).
#
#   dev/nic/install-nic.sh <tag> <dest-dir>
#
# Downloads nebari-infrastructure-core_<version>_<os>_<arch>.tar.gz and
# checksums.txt of release <tag> from nebari-dev/nebari-infrastructure-core
# with `gh release download`, checks the tarball's SHA-256 against its line in
# checksums.txt, extracts `nic` into <dest-dir> and prints its path. A tarball
# that checksums.txt does not list, or whose hash differs, is refused and no
# binary is left in <dest-dir>. Local runs only: in CI deploy-nebari-action
# acquires nic itself (Q93). Downloads every time, so the binary it prints was
# always verified by this call.
#
# Test hook: GH_RELEASE_DIR=<dir> copies the two files from <dir> instead of
# downloading them.
set -euo pipefail

me="install-nic.sh"
if [ "$#" -ne 2 ]; then
  echo "usage: $me <tag> <dest-dir>" >&2
  exit 2
fi
tag="$1" dest="$2"
repo="nebari-dev/nebari-infrastructure-core"

if ! [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]]; then
  echo "$me: '$tag' is not a NIC release tag (vX.Y.Z or vX.Y.Z-rc.N)" >&2
  exit 1
fi
case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "$me: unsupported OS $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=x86_64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "$me: unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac
asset="nebari-infrastructure-core_${tag#v}_${os}_${arch}.tar.gz"

mkdir -p "$dest"
rm -f "$dest/nic"
dl="$(mktemp -d)"
trap 'rm -rf "$dl"' EXIT

if [ -n "${GH_RELEASE_DIR:-}" ]; then
  cp "$GH_RELEASE_DIR/$asset" "$GH_RELEASE_DIR/checksums.txt" "$dl/"
else
  gh release download "$tag" --repo "$repo" --pattern "$asset" --pattern checksums.txt --dir "$dl" >&2
fi

expected="$(awk -v a="$asset" '$2 == a { print $1 }' "$dl/checksums.txt")"
if [ -z "$expected" ]; then
  echo "$me: checksums.txt of $repo $tag does not list $asset; refusing it" >&2
  exit 1
fi
if command -v sha256sum >/dev/null; then
  actual="$(sha256sum "$dl/$asset" | cut -d' ' -f1)"
else
  actual="$(shasum -a 256 "$dl/$asset" | cut -d' ' -f1)"
fi
if [ "$actual" != "$expected" ]; then
  echo "$me: $asset has SHA-256 $actual, checksums.txt of $repo $tag says $expected; refusing it" >&2
  exit 1
fi
echo "$me: $asset verified against checksums.txt ($actual)" >&2

tar -xzf "$dl/$asset" -C "$dl" nic
install -m 0755 "$dl/nic" "$dest/nic"
printf '%s\n' "$dest/nic"
