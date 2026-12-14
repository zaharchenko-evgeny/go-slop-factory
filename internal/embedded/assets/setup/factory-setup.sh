#!/bin/sh
# Team setup: the one entry point every surface runs after checkout and on every resume, before any
# agent work. It installs the pinned engine, then the environment's tools and skills, and leaves the
# bin dirs on the agent's PATH. Every step is idempotent, so a warm target with no network passes.
# It needs no factory binary on the target: it downloads the pinned one first.
set -eu

: "${FACTORY_ENV:?factory-setup: FACTORY_ENV is not set; deploy the factory to this target first}"

# The script sits beside factory.yaml, so its own dir is the definition dir.
TEAM=$(cd "$(dirname "$0")" && pwd)

# A stable path to the definition for an agent that starts above it.
rm -f "$HOME/factory-team"
ln -s "$TEAM" "$HOME/factory-team"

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

case "$(uname -s)" in
Linux) GOOS=linux ;;
Darwin) GOOS=darwin ;;
*)
	echo "factory-setup: unsupported platform $(uname -s)" >&2
	exit 1
	;;
esac
case "$(uname -m)" in
x86_64 | amd64) GOARCH=amd64 ;;
aarch64 | arm64) GOARCH=arm64 ;;
*)
	echo "factory-setup: unsupported architecture $(uname -m)" >&2
	exit 1
	;;
esac

# The layout is the one runtimekit.EnsureEngineBinary reads, so a container run reuses this download
# instead of fetching it again.
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/factory
ENGINE_DIR=$CACHE/engine/$ENGINE/$GOOS-$GOARCH
FACTORY=$ENGINE_DIR/factory

if [ -z "$ENGINE" ]; then
	echo "factory-setup: factory.yaml pins no engine; using the factory on PATH" >&2
elif [ "$("$FACTORY" version 2>/dev/null || true)" != "$ENGINE" ]; then
	REPO=${ENGINE_REPO:-zaharchenko-evgeny/go-slop-factory}
	REPO=${REPO#github.com/}
	# The base URL override points at a mirror; a test replaces it with a local release server.
	BASE=${FACTORY_ENGINE_BASE_URL:-https://github.com/$REPO/releases/download/v$ENGINE}
	ASSET=factory-$GOOS-$GOARCH
	URL=$BASE/$ASSET
	TMP=$(mktemp -d)
	trap 'rm -rf "$TMP"' EXIT
	echo "factory-setup: installing engine $ENGINE from $URL" >&2
	curl -fsSL "$URL" -o "$TMP/$ASSET"
	curl -fsSL "$URL.sha256" -o "$TMP/$ASSET.sha256"
	(cd "$TMP" && { sha256sum -c "$ASSET.sha256" 2>/dev/null || shasum -a 256 -c "$ASSET.sha256"; })
	chmod 0755 "$TMP/$ASSET"
	mkdir -p "$ENGINE_DIR"
	mv "$TMP/$ASSET" "$FACTORY"
	rm -rf "$TMP"
	trap - EXIT
fi
if [ -z "$FACTORY" ] || [ ! -x "$FACTORY" ]; then
	FACTORY=$(command -v factory || true)
fi
if [ -z "$FACTORY" ]; then
	echo "factory-setup: no factory binary: pin engine in factory.yaml" >&2
	exit 1
fi

TOOLS=${FACTORY_TOOLS_ROOT:-$HOME/.local/factory-tools}
SKILLS=${FACTORY_SKILLS_DIR:-$HOME/.agents/skills}
ENV_SH=${FACTORY_ENV_FILE:-$HOME/.config/factory/env.sh}

# No --role: an environment may start before a node picks its role, so install every role's tools. A
# node narrows to its own role with `factory setup --role` in its run.
OUT=$("$FACTORY" -C "$TEAM" setup --env "$FACTORY_ENV" --root "$TOOLS" --skills-dir "$SKILLS" --json)
# shortcut: a bin path holding a comma breaks this parse; pass the dirs another way if that bites.
BINS=$(printf '%s' "$OUT" | tr -d '\n' | sed -n 's/.*"bins": *\[\([^]]*\)\].*/\1/p' |
	tr ',' '\n' | sed 's/^[[:space:]]*"//; s/"[[:space:]]*$//' | grep -v '^$' || true)

# The agent session does not inherit this script's exports, so persist a loader for it.
DIRS=$ENGINE_DIR
for b in $BINS; do
	DIRS="$DIRS
$b"
done
mkdir -p "$(dirname "$ENV_SH")"
{
	echo '# Written by factory-setup.sh: the engine and tool bins of the last setup.'
	echo 'for d in \'
	printf '%s\n' "$DIRS" | while IFS= read -r d; do
		if [ -n "$d" ]; then printf '  %s \\\n' "'$d'"; fi
	done
	echo '; do'
	echo '	if [ -d "$d" ]; then PATH="$d:$PATH"; fi'
	echo 'done'
	echo 'export PATH'
} >"$ENV_SH"
grep -q 'factory/env.sh' "$HOME/.bashrc" 2>/dev/null || echo '. "$ENV_SH"' >>"$HOME/.bashrc"
. "$ENV_SH"

# Air puts $HOME/.jbcontext/bin on the agent's PATH, which a non-interactive agent command inherits.
# The loader above only reaches an interactive shell, so link the bins there too.
AIR_BIN=$HOME/.jbcontext/bin
if [ -d "$HOME/.jbcontext" ]; then
	mkdir -p "$AIR_BIN"
	for d in $DIRS; do
		if [ ! -d "$d" ]; then continue; fi
		for f in "$d"/*; do
			if [ -x "$f" ] && [ ! -d "$f" ]; then ln -sf "$f" "$AIR_BIN/$(basename "$f")"; fi
		done
	done
else
	echo "factory-setup: no $HOME/.jbcontext on PATH; an agent command must read $ENV_SH" >&2
fi
