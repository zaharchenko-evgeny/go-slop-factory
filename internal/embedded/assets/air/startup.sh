#!/bin/sh
# Air startup: install the pinned engine and the environment's tools before the agent starts.
# Air runs this after checkout and on every resume, so each step is idempotent.
set -eu

: "${FACTORY_ENV:?startup: FACTORY_ENV is not set; deploy the factory to Air first}"

# The definition sits at the checkout root or one directory below it, and the checkout is shallow.
TEAM=
for d in "$PWD" "$PWD"/*/; do
	if [ -f "$d/factory.yaml" ] && [ -f "$d/workflow.yaml" ]; then
		TEAM=$d
		break
	fi
done
if [ -z "$TEAM" ]; then
	echo "startup: no factory.yaml and workflow.yaml under $PWD" >&2
	exit 1
fi
TEAM=$(cd "$TEAM" && pwd)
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

BIN="$HOME/.local/factory-bin"
TOOLS="$HOME/.local/factory-tools"
SKILLS="$HOME/.agents/skills"
FACTORY="$BIN/factory"
mkdir -p "$BIN"

if [ -z "$ENGINE" ]; then
	echo "startup: factory.yaml pins no engine; using the factory on PATH" >&2
elif [ "$("$FACTORY" version 2>/dev/null || true)" != "$ENGINE" ]; then
	case "$(uname -m)" in
		x86_64 | amd64) ARCH=amd64 ;;
		aarch64 | arm64) ARCH=arm64 ;;
		*)
			echo "startup: unsupported architecture $(uname -m)" >&2
			exit 1
			;;
	esac
	REPO=${ENGINE_REPO:-zaharchenko-evgeny/go-slop-factory}
	REPO=${REPO#github.com/}
	ASSET="factory-linux-$ARCH"
	URL="https://github.com/$REPO/releases/download/v$ENGINE/$ASSET"
	TMP=$(mktemp -d)
	trap 'rm -rf "$TMP"' EXIT
	echo "startup: installing engine $ENGINE from $URL"
	curl -fsSL "$URL" -o "$TMP/$ASSET"
	curl -fsSL "$URL.sha256" -o "$TMP/$ASSET.sha256"
	(cd "$TMP" && { sha256sum -c "$ASSET.sha256" 2>/dev/null || shasum -a 256 -c "$ASSET.sha256"; })
	chmod 0755 "$TMP/$ASSET"
	mv "$TMP/$ASSET" "$FACTORY"
	rm -rf "$TMP"
	trap - EXIT
fi

if [ ! -x "$FACTORY" ]; then
	FACTORY=$(command -v factory || true)
fi
if [ -z "$FACTORY" ]; then
	echo "startup: no factory binary: pin engine in factory.yaml" >&2
	exit 1
fi

"$FACTORY" -C "$TEAM" setup --env "$FACTORY_ENV" --root "$TOOLS" --skills-dir "$SKILLS"

# The agent session does not inherit this script's exports, so persist a loader for it.
ENV_SH="$HOME/.config/factory/env.sh"
mkdir -p "$(dirname "$ENV_SH")"
cat >"$ENV_SH" <<'SH'
for d in "$HOME/.local/factory-bin" "$HOME"/.local/factory-tools/*/*/bin; do
	if [ -d "$d" ]; then PATH="$d:$PATH"; fi
done
export PATH
SH
grep -q 'factory/env.sh' "$HOME/.bashrc" 2>/dev/null || echo '. "$HOME/.config/factory/env.sh"' >>"$HOME/.bashrc"
. "$ENV_SH"

# Air puts $HOME/.jbcontext/bin on the agent's PATH, which a non-interactive agent command inherits.
# The loader above only reaches an interactive shell, so link the engine and the tools there too.
AIR_BIN="$HOME/.jbcontext/bin"
if [ -d "$HOME/.jbcontext" ]; then
	mkdir -p "$AIR_BIN"
	for d in "$BIN" "$TOOLS"/*/*/bin; do
		if [ ! -d "$d" ]; then continue; fi
		for f in "$d"/*; do
			if [ -x "$f" ] && [ ! -d "$f" ]; then ln -sf "$f" "$AIR_BIN/$(basename "$f")"; fi
		done
	done
else
	echo "startup: no $HOME/.jbcontext on PATH; an agent command must read ~/.config/factory/env.sh" >&2
fi
