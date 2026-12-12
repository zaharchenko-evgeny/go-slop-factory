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

# The pin is `engine: <version>` or `engine: {version, repo}`. sh has no YAML parser, so read the
# two keys by their place in the block.
read -r ENGINE ENGINE_REPO <<EOF
$(awk '
	/^engine:[[:space:]]*$/ { block = 1; next }
	block && /^[^[:space:]#]/ { block = 0 }
	block && $1 == "version:" { version = $2 }
	block && $1 == "repo:" { repo = $2 }
	/^engine:[[:space:]]*[^[:space:]#]/ { version = $0; sub(/^engine:[[:space:]]*/, "", version) }
	END {
		gsub(/["\047]/, "", version)
		gsub(/["\047]/, "", repo)
		print version " " repo
	}
' "$TEAM/factory.yaml")
EOF
ENGINE_REPO=${ENGINE_REPO:-}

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
