#!/usr/bin/env bash
# Install jscpd 5.4.3 into ~/.local/bin for the duplication skill. Idempotent: skips when that version is there.
# The sha256 values are from the v5.4.3 release's checksums.txt.
set -euo pipefail

fail() { echo "jscpd setup: $*" >&2; exit 1; }
version=5.4.3
bin="$HOME/.local/bin"
export PATH="$bin:$PATH"
if [ "$(jscpd --version 2>/dev/null || true)" = "jscpd $version" ]; then
  exit 0
fi

case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) asset=jscpd-linux-x64-gnu.tar.gz sha=a19d719331b21a047a7537f982566dabcf6d6e5f51581c3b80d9c420979cc92c ;;
  Linux-aarch64 | Linux-arm64) asset=jscpd-linux-arm64-gnu.tar.gz sha=221a62a254ab4cc42f26e076943ca79ecd311ae41646a76a08e4b790ed8c5fbe ;;
  Darwin-arm64) asset=jscpd-darwin-arm64.tar.gz sha=e119c4c5388118ad348a799c478589f7ad0fa707c0b7c819d6febc94f6f98522 ;;
  Darwin-x86_64) asset=jscpd-darwin-x64.tar.gz sha=7e5b81a0b30f1d261bf9cd8d8e72be43f0ce55a54a9374f1111123bb29362362 ;;
  *) echo "jscpd setup: $(uname -s)-$(uname -m) has no pinned jscpd; skipped" >&2; exit 0 ;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/$asset" "https://github.com/kucherenko/jscpd/releases/download/v$version/$asset" ||
  fail "download failed: $asset"
if command -v sha256sum >/dev/null 2>&1; then
  echo "$sha  $tmp/$asset" | sha256sum -c --quiet - || fail "sha256 mismatch: $asset"
else
  echo "$sha  $tmp/$asset" | shasum -a 256 -c --quiet - || fail "sha256 mismatch: $asset"
fi
tar -xzf "$tmp/$asset" -C "$tmp" jscpd || fail "unpack failed: $asset"
mkdir -p "$bin"
install -m 755 "$tmp/jscpd" "$bin/jscpd"
[ "$(jscpd --version)" = "jscpd $version" ] || fail "installed jscpd does not print version $version"
