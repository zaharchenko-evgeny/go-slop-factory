#!/usr/bin/env bash
# accio (JetBrains/accio, code search for agents) for the review-plan and accio skills. Role setup runs this from
# the team root. Pinned version, checked by sha256, idempotent.
# Optional by design: JetBrains/accio is an internal repository, so the release comes through the GitHub API with
# GH_TOKEN or GITHUB_TOKEN. Without a token, or when a step fails, this prints why and exits 0: review-plan then
# runs without accio and says so in its output, and agents search with grep.
set -euo pipefail

version=0.30.0
bin="${ACCIO_BIN_DIR:-$HOME/.local/bin}"
marker="$bin/.accio-$version"

skip() { echo "install-accio: accio not installed: $*" >&2; exit 0; }

[ -x "$bin/accio" ] && [ -e "$marker" ] && exit 0
[ "$(uname -s)" = Linux ] || skip "no pinned build for $(uname -s); install it by hand (README of JetBrains/accio)"
case "$(uname -m)" in
  x86_64 | amd64) arch=x86_64 sha=d7038e829a838a70245e44a7ed8a7c45b9cbdf54dd805dec9f3433a1bf3d980a ;;
  aarch64 | arm64) arch=aarch64 sha=605c1d030f3be89ea7058316c8502a465faaa17af6a0f9f0ca15d7f37fd34ea4 ;;
  *) skip "no pinned build for $(uname -m)" ;;
esac
token="${GH_TOKEN:-${GITHUB_TOKEN:-}}"
[ -n "$token" ] || skip "no GH_TOKEN or GITHUB_TOKEN to read the internal release of JetBrains/accio"

name="accio-v$version-linux-$arch.tar.gz"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
api=https://api.github.com/repos/JetBrains/accio/releases/tags/v$version
curl -fsSL --retry 3 -H "Authorization: Bearer $token" -o "$tmp/release.json" "$api" \
  || skip "the token cannot read release v$version of JetBrains/accio"
url=$(tr -d '\n' <"$tmp/release.json" | sed 's/{/\n{/g' | grep "\"name\": *\"$name\"" \
  | grep -o '"url": *"[^"]*/assets/[0-9]*"' | head -n 1 | cut -d'"' -f4 || true)
[ -n "$url" ] || skip "no asset $name in release v$version"
curl -fsSL --retry 3 -H "Authorization: Bearer $token" -H "Accept: application/octet-stream" -o "$tmp/$name" "$url" \
  || skip "download failed: $name"
echo "$sha  $tmp/$name" | sha256sum -c --quiet - || skip "sha256 mismatch: $name"
tar -xzf "$tmp/$name" -C "$tmp" || skip "unpack failed: $name"
ACCIO_BIN_DIR="$bin" sh "$tmp/accio-v$version-linux-$arch/install.sh" >/dev/null || skip "the archive's install.sh failed"
rm -f "$bin/.accio-"*
: >"$marker"
echo "install-accio: accio $version in $bin"
