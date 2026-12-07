---
name: factory-deploy
description: Deploy, start, stop, and undeploy a go-slop-factory surface. Use when the user asks to deploy a factory, start or stop it, or remove it.
---

# factory-deploy

Move a validated factory definition through its lifecycle on one surface.

## Order

1. `go-slop-factory doctor` passes. Do not deploy a definition that fails it.
2. `go-slop-factory deploy` creates or updates the surface. Review the plan it prints before confirming.
3. `go-slop-factory start` begins polling and running nodes. Use `stop` to halt it.
4. `go-slop-factory stop` halts new work. Active runs finish or are marked lost. Confirm before stopping a factory that others depend on.
5. `go-slop-factory undeploy` removes the surface. It is destructive: confirm with the user first, and say what it removes.

## Rules

- Deploy and undeploy change shared infrastructure. Get explicit approval in the current conversation first.
- Use `go-slop-factory ui` to inspect a running factory before you restart it.
- Run `go-slop-factory <command> --help` for flags. Do not guess them.
