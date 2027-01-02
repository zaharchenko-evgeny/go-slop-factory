#!/bin/sh
# Runs in the pod before the agent. A fresh pod has none of the settings a laptop has: without them
# the CLIs refuse to run commands, because nobody is there to approve one. The pod is the sandbox.
set -eu
mkdir -p "$HOME/.claude" "$HOME/.codex" "$HOME/.pi/agent"
cp "$FACTORY_DIR/home/claude-settings.json" "$HOME/.claude/settings.json"
cp "$FACTORY_DIR/home/codex-config.toml" "$HOME/.codex/config.toml"
cp "$FACTORY_DIR/home/pi-models.json" "$HOME/.pi/agent/models.json"   # the address of the model in the cluster
