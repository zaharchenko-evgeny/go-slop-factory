#!/bin/sh
# Team setup: install the pinned factory binary and the environment's tools on this target, before
# any factory exists here and before the role is known. Each step is idempotent and a warm run needs
# no network.
#
#   FACTORY_ENV=<env> ./setup.sh               print the bin directories, one per line
#   FACTORY_ENV=<env> ./setup.sh COMMAND...    run COMMAND with them first on PATH
#
# FACTORY_SKILLS_DIR also materializes the environment's skills there, FACTORY_OFFLINE=1 fails
# instead of downloading, and FACTORY_RELEASE_URL replaces the release download root. Everything is
# written under ${XDG_CACHE_HOME:-$HOME/.cache}/factory, never into a checkout.
set -eu

: "${FACTORY_ENV:?setup: FACTORY_ENV names the environment to set up}"
TEAM=$(cd "$(dirname "$0")" && pwd)
CACHE="${XDG_CACHE_HOME:-$HOME/.cache}/factory"
OFFLINE=${FACTORY_OFFLINE:-}

fail() {
	echo "setup: $*" >&2
	exit 1
}

sha256_of() {
	{ sha256sum "$1" 2>/dev/null || shasum -a 256 "$1"; } | awk '{ print $1 }'
}

# The pin is `engine: <version>` or `engine: {version, repo}`, in block or flow form. The script
# runs before a factory binary exists, so a small awk program reads it; the markers let
# internal/embedded run this exact program on each form.
ENGINE_PIN=$(awk '
# >>> engine-pin-parser
function trim(s) { sub(/^[ \t]+/, "", s); sub(/[ \t]+$/, "", s); return s }
function bare(s) { gsub(/["\047]/, "", s); return trim(s) }
function pair(part,   key, i) {
	i = index(part, ":")
	if (i == 0) return
	key = trim(substr(part, 1, i - 1))
	if (key == "version") version = bare(substr(part, i + 1))
	else if (key == "repo") repo = bare(substr(part, i + 1))
}
{
	line = $0
	sub(/[ \t]#.*/, "", line)
	sub(/[ \t]+$/, "", line)
	if (line ~ /^[ \t]*$/ || line ~ /^[ \t]*#/) next
	if (block) {
		if (line ~ /^[ \t]/) { pair(trim(line)); next }
		block = 0
	}
	if (line ~ /^[ \t]/) next
	if (line !~ /^engine[ \t]*:/) next
	rest = trim(substr(line, index(line, ":") + 1))
	if (rest == "") { block = 1; next }
	if (substr(rest, 1, 1) == "{") {
		gsub(/[{}]/, "", rest)
		n = split(rest, parts, ",")
		for (i = 1; i <= n; i++) pair(parts[i])
		next
	}
	version = bare(rest)
}
END { printf "%s %s\n", bare(version), bare(repo) }
# <<< engine-pin-parser
' "$TEAM/factory.yaml")
ENGINE=${ENGINE_PIN%% *}
ENGINE_REPO=${ENGINE_PIN#* }

if [ -z "$ENGINE" ]; then
	FACTORY=$(command -v factory || true)
	[ -n "$FACTORY" ] || fail "factory.yaml pins no engine and no factory is on PATH"
	echo "setup: factory.yaml pins no engine; using $FACTORY" >&2
	BIN= # already on PATH
else
	case "$(uname -s)" in
		Linux) OS=linux ;;
		Darwin) OS=darwin ;;
		*) fail "unsupported platform $(uname -s)" ;;
	esac
	case "$(uname -m)" in
		x86_64 | amd64) ARCH=amd64 ;;
		aarch64 | arm64) ARCH=arm64 ;;
		*) fail "unsupported architecture $(uname -m)" ;;
	esac
	BIN="$CACHE/engine/$ENGINE/$OS-$ARCH"
	FACTORY="$BIN/factory"
	# The digest saved beside the binary re-verifies a cached engine on every run, offline too.
	if [ ! -f "$FACTORY.sha256" ] || [ "$(sha256_of "$FACTORY" 2>/dev/null)" != "$(cat "$FACTORY.sha256")" ]; then
		[ -z "$OFFLINE" ] || fail "FACTORY_OFFLINE is set and engine $ENGINE for $OS/$ARCH is not cached in $BIN"
		REPO=${ENGINE_REPO:-zaharchenko-evgeny/go-slop-factory}
		URL="${FACTORY_RELEASE_URL:-https://github.com/${REPO#github.com/}/releases/download/v$ENGINE}/factory-$OS-$ARCH"
		mkdir -p "$BIN"
		TMP=$(mktemp -d "$BIN/.download-XXXXXX")
		trap 'rm -rf "$TMP"' EXIT
		echo "setup: installing engine $ENGINE from $URL" >&2
		curl -fsSL "$URL" -o "$TMP/factory" || fail "download $URL failed"
		curl -fsSL "$URL.sha256" -o "$TMP/sidecar" || fail "download $URL.sha256 failed"
		WANT=$(awk '{ print tolower($1); exit }' "$TMP/sidecar")
		GOT=$(sha256_of "$TMP/factory")
		[ "$GOT" = "$WANT" ] || fail "engine $ENGINE: factory-$OS-$ARCH digest $GOT does not match $WANT"
		chmod 0755 "$TMP/factory"
		echo "$WANT" >"$TMP/factory.sha256"
		mv "$TMP/factory" "$FACTORY"
		mv "$TMP/factory.sha256" "$FACTORY.sha256"
		rm -rf "$TMP"
		trap - EXIT
	fi
fi

TOOL_DIRS=$(
	set -- -C "$TEAM" setup --env "$FACTORY_ENV" --root "$CACHE/tools"
	if [ -n "${FACTORY_SKILLS_DIR:-}" ]; then set -- "$@" --skills-dir "$FACTORY_SKILLS_DIR"; fi
	if [ -n "$OFFLINE" ]; then set -- "$@" --offline; fi
	"$FACTORY" "$@"
) || fail "factory setup --env $FACTORY_ENV failed"
DIRS=$(printf '%s\n%s\n' "$BIN" "$TOOL_DIRS" | awk 'NF && !seen[$0]++')

if [ $# -eq 0 ]; then
	if [ -n "$DIRS" ]; then printf '%s\n' "$DIRS"; fi
	exit 0
fi
PREFIX=$(printf '%s\n' "$DIRS" | awk '{ printf "%s%s", sep, $0; sep = ":" }')
PATH="${PREFIX:+$PREFIX:}$PATH"
export PATH
exec "$@"
