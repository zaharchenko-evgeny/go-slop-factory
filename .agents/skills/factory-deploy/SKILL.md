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

## Air authentication

`factory deploy`, `start`, `stop`, `status` and `overview` on an `air` surface need a token for each Air backend. Resolution order: `AIR_BACKEND_TOKEN` / `AIR_AUTOMATIONS_TOKEN` / `AIR_GATEWAY_TOKEN`, then `AIR_API_TOKEN`, then the surface's `extra.token_cmd` (default `jcp-mcp-bridge token --env prod --audience {audience}`), cached per audience for `extra.token_ttl` (default `10m`).

- Unattended runs: set the env vars (CI, the Air sessions themselves). The command is never consulted then.
- A developer machine: run `jcp-mcp-bridge login` once so the bridge can mint tokens; the surface then works without exported tokens. Sandboxed shells may lack the bridge config directory: pass `JCP_MCP_CONFIG_DIR` through.
- `extra.token_cmd: none` disables minting and keeps the old env-only error.
- The command runs in the same process as the factory command; a new process mints again.

## Rules

- Deploy and undeploy change shared infrastructure. Get explicit approval in the current conversation first.
- Use `go-slop-factory ui` to inspect a running factory before you restart it.
- Run `go-slop-factory <command> --help` for flags. Do not guess them.
