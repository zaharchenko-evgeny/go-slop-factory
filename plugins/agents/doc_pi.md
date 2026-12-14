# pi harness

Runs `pi -p --mode json [--model M] [--thinking R] [--mcp-config <run config dir>/mcp-config.json]`. The prompt arrives on stdin.

## Config options (`agents.<name>`)

| Key | Type | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `role` | string | no | | Optional key in `roles`. Supplies the prompt, skills, and role settings. |
| `harness` | string | no | surface `harness`, then `defaults.harness` | Set `pi` to use the Pi coding agent. |
| `model` | string | no | `defaults.model` | Alias in `models`, else passed as-is to `--model`. |
| `reasoning` | string | no | | Passed as-is to `--thinking`. |
| `tools` | list | no | | Tool bundle names from `tools`, merged after `defaults.tools` and `environments.<env>.tools`. |
| `mcps` | list | no | | MCP server names from `mcps`, merged after `defaults.mcps` and `environments.<env>.mcps`. |
| `env` | map | no | | Agent-scoped environment variables (`EnvVarSpec`), merged after `defaults.env` and `environments.<env>.env`. |
| `settings` | map | no | | Merged into node settings: `defaults.settings`, environment, role, agent, workflow, node. Later layers win. |

## Environment

- Set on every run: `FACTORY_DIR`, `FACTORY_SURFACE`, `FACTORY_ENV`, `FACTORY_TRACKER`, `FACTORY_TASK`, `FACTORY_NODE`, `FACTORY_STAGE`, `FACTORY_RUN_ID`, `FACTORY_SKILLS_DIR`.
- The local surface also sets `GIT_TERMINAL_PROMPT=0` and a git identity (`GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME`, `GIT_COMMITTER_EMAIL`) from `defaults.git`, else host `GIT_*` env or `git config` evaluated in the factory definition directory, falling back to `factory <factory@localhost>`.
- `defaults.env`, `environments.<env>.env`, and `agents.<name>.env` add variables: `value`, else the host variable of the same name. A `required` variable that is unset fails the run.
- Executors pass only an allowlist of host variables. Put agent credentials in `executors.<name>.secrets` or `env`, or in `defaults.env`.

## Prerequisites

- `pi` is a tool of the run: the engine installs it from npm (`@earendil-works/pi-coding-agent`, pinned in Go) unless `factory.yaml` declares a `tools.pi` entry, which replaces the default. On `worktree`, the installed default tool goes first on `PATH` and shadows a `pi` CLI the user installed.
- MCP servers from defaults, the environment, and the agent are written to `mcp-config.json` (mode 0600) and passed with `--mcp-config`.

## Example

```yaml factory
name: demo
roles:
  developer:
    prompt: roles/developer.md
agents:
  dev:
    role: developer
    harness: pi
    model: anthropic/claude-sonnet-4-5
    reasoning: high
```
