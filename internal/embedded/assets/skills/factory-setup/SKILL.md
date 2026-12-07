---
name: factory-setup
description: Set up a new go-slop-factory definition directory from a template and check it. Use when the user wants to create a factory, scaffold factory.yaml and workflow.yaml, or pick a template.
---

# factory-setup

Create a factory definition and confirm it is valid before anything is deployed.

## Steps

1. Pick a template. `minimal` is one repo, one dev role, one node. `multi-repo` adds a read-only repo and a reviewer node.
2. Scaffold the definition with `go-slop-factory init`. Pass the factory name, the tracker adapter, and the surface. Run `go-slop-factory init --help` for the exact flags.
3. Edit `factory.yaml`: replace the example repo URLs, the tracker settings, and the model aliases. Keep the agent names that `workflow.yaml` refers to.
4. Edit `workflow.yaml` only to match the stages you need. Every `outcome` a node reports must have a matching entry under `outcomes`.
5. Run `go-slop-factory doctor` in the definition directory. It loads and compiles both files and checks registry names (trackers, VCS, surfaces, agents, skills). Fix each reported error and run it again.

## Rules

- Do not commit real tokens into `factory.yaml`. Tokens come from environment variables named in the config.
- A definition must pass `doctor` before `deploy`.
- Run `go-slop-factory <command> --help` for flags. Do not guess them.
