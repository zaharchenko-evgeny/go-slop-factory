#!/bin/sh
# Air startup: run the team's setup.sh, which installs the pinned engine and the environment's tools,
# and put their bin directories on the agent's PATH. Air runs this after checkout and on every
# resume, so each step is idempotent.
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

if [ ! -x "$TEAM/setup.sh" ]; then
	echo "startup: no executable setup.sh beside $TEAM/factory.yaml; copy it from factory init" >&2
	exit 1
fi
DIRS=$(FACTORY_SKILLS_DIR="$HOME/.agents/skills" "$TEAM/setup.sh")

# The agent session does not inherit this script's exports, so persist a loader for it.
ENV_SH="$HOME/.config/factory/env.sh"
mkdir -p "$(dirname "$ENV_SH")"
PREFIX=$(printf '%s\n' "$DIRS" | awk '{ printf "%s%s", sep, $0; sep = ":" }')
if [ -n "$PREFIX" ]; then PREFIX="'$PREFIX':"; fi
printf 'PATH=%s"$PATH"\nexport PATH\n' "$PREFIX" >"$ENV_SH"
grep -q 'factory/env.sh' "$HOME/.bashrc" 2>/dev/null || echo '. "$HOME/.config/factory/env.sh"' >>"$HOME/.bashrc"
. "$ENV_SH"

# Air puts $HOME/.jbcontext/bin on the agent's PATH, which a non-interactive agent command inherits.
# The loader above only reaches an interactive shell, so link the engine and the tools there too.
AIR_BIN="$HOME/.jbcontext/bin"
if [ -d "$HOME/.jbcontext" ]; then
	mkdir -p "$AIR_BIN"
	printf '%s\n' "$DIRS" | while IFS= read -r d; do
		if [ -z "$d" ]; then continue; fi
		for f in "$d"/*; do
			if [ -x "$f" ] && [ ! -d "$f" ]; then ln -sf "$f" "$AIR_BIN/$(basename "$f")"; fi
		done
	done
else
	echo "startup: no $HOME/.jbcontext on PATH; an agent command must read ~/.config/factory/env.sh" >&2
fi
